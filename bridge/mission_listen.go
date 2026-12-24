package bridge

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// MissionListen 是多听轮次的标记：说话的这个人，加上这条 CC 名下此刻正在听他的几件事。
// 它决定这一轮归谁、能用哪些命令、认领发送时多查什么；回复关联到哪件事记在行动方案上。
type MissionListen struct {
	UserID     string   `json:"user_id"`
	Name       string   `json:"name,omitempty"`
	MissionIDs []string `json:"mission_ids"`
	At         int64    `json:"at"` // 起这一轮的时刻，毫秒；每小时的上限按它数
}

// dispatchMissionListening 和叠加 CC 的分发在同一处：一条没命中触发条件的消息，如果有事项正在听
// 说话的这个人，就在事项的来源 CC 名下起一轮。判断不出是不是本人发的，不听。
func (e *Engine) dispatchMissionListening(base dingconfig.SubscriptionConfig, msg platformapi.Message, verifiedMention, isSelf bool, identityErr error) {
	speaker := strings.TrimSpace(msg.SenderUserID)
	if isSelf || identityErr != nil || speaker == "" || msg.ID == "" {
		return
	}
	if taken := e.applyCCTakeover(base); taken.EffectiveTriggerScope() == dingconfig.TriggerScopeNone {
		return // 对话设成了「先不处理」
	}
	listening, err := e.store.missionsListeningTo(context.Background(), base.ID, missionEndpointRef(base), msg)
	if err != nil {
		slog.Error("mission: read listening missions", "subscription", base.ID, "error", err)
		return
	}
	for _, group := range listening {
		b, ok := e.ccBinding(group.ccID)
		if !ok || b.broken != "" {
			continue // 来源 CC 用不了时不起轮次，也不换别的 CC 顶上
		}
		ccSub := deriveCCSub(base, b)
		if ccSub.EffectiveTriggerScope() == dingconfig.TriggerScopeNone || e.messageTriggers(ccSub, msg, verifiedMention, isSelf, identityErr) {
			continue // 命中了来源 CC 的触发条件，照常处理，不另起
		}
		e.startMissionListenRound(base, b, msg, group.missionIDs)
	}
}

func (e *Engine) startMissionListenRound(base dingconfig.SubscriptionConfig, b ccBinding, msg platformapi.Message, missionIDs []string) {
	takeover, hasTakeover := e.ccTakeoverFor(base.ID)
	stacked := !hasTakeover || takeover.rule.ID != b.rule.ID
	item, created, err := e.store.admitMissionListening(context.Background(), base, b.rule, stacked, msg, missionIDs)
	if err != nil {
		slog.Error("mission: create listening round", "cc", b.rule.ID, "subscription", base.ID, "error", err)
		return
	}
	if item == nil {
		return // 处理过的消息，或者这个小时已经起满，留给下一轮
	}
	if !created {
		e.emit("inbox_updated", item)
		return // 并进了还没开始的那一轮
	}
	e.emit("inbox_created", item)
	sub, ok := e.subscriptionForItem(item)
	if !ok {
		return
	}
	w := e.workerFor(sub)
	if w.beginRound(item.ID) {
		w.launchClaimedRound(w.subscriptionSnapshot(), item.ID)
	}
}

type missionListenGroup struct {
	ccID       string
	missionIDs []string
}

// missionsListeningTo 找出这个对话里此刻正在听这个人的事项，按来源 CC 分组。只读。
func (s *Store) missionsListeningTo(ctx context.Context, subID, endpoint string, msg platformapi.Message) ([]missionListenGroup, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, ErrStoreClosed
	}
	speaker := strings.TrimSpace(msg.SenderUserID)
	records, err := readConversationMissions(ctx, s.db.db, subID)
	if err != nil {
		return nil, err
	}
	var groups []missionListenGroup
	for i := range records {
		r := &records[i]
		if r.OriginCCID == "" || !r.requesterIs(speaker) && r.member(speaker) == nil {
			continue
		}
		// 建事项之前说的话已经在来源消息里了；历史重放不补听。
		if msg.CreateTimeUnixMilli > 0 && msg.CreateTimeUnixMilli < r.CreatedAt.Truncate(time.Second).UnixMilli() || containsMissionString(r.SourceMessageIDs, msg.ID) {
			continue
		}
		if r.Endpoints[subID] != endpoint {
			continue // 对话改绑到了别的群或账号
		}
		ledger, err := readMissionLedger(ctx, s.db.db, r.ID)
		if err != nil {
			return nil, err
		}
		if listening, _ := missionListening(r, ledger, s.db.missionNow()); !listening {
			continue
		}
		at := slices.IndexFunc(groups, func(g missionListenGroup) bool { return g.ccID == r.OriginCCID })
		if at < 0 {
			groups = append(groups, missionListenGroup{ccID: r.OriginCCID})
			at = len(groups) - 1
		}
		groups[at].missionIDs = append(groups[at].missionIDs, r.ID)
	}
	return groups, nil
}

// admitMissionListening 在一次提交里记下「这条消息已经给这条 CC 听过」和它落到的那一轮，重放不会起
// 第二轮。返回 nil 表示这次没有轮次；created 为 false 表示并进了还没开始的一轮。
func (s *Store) admitMissionListening(ctx context.Context, base dingconfig.SubscriptionConfig, cc CCRule, stacked bool, msg platformapi.Message, missionIDs []string) (*InboxItem, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, false, ErrStoreClosed
	}
	speaker := strings.TrimSpace(msg.SenderUserID)
	now := s.db.missionNow()
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()
	progress, err := ensureProgress(ctx, tx, s.archiveRefLocked(base.ID))
	if err != nil {
		return nil, false, err
	}
	const receipt = `INSERT INTO im_receipts(binding_id,message_id,reason) VALUES(?,?,?) ON CONFLICT DO NOTHING`
	result, err := tx.ExecContext(ctx, receipt, progress.binding, msg.ID, "listen:"+cc.ID)
	if err != nil {
		return nil, false, err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return nil, false, err
	}

	var item *InboxItem
	created := false
	if queued := s.queuedMissionListenLocked(base.ID, cc.ID, speaker); queued != nil {
		item = cloneInboxItem(queued)
		item.Messages = append(item.AllMessages(), msg)
		item.TriggeredMessageIDs = appendUniqueStrings(item.TriggeredMessageIDs, msg.ID)
		item.Listen.MissionIDs = appendUniqueStrings(item.Listen.MissionIDs, missionIDs...)
		item.UpdatedAt = time.Now()
	} else {
		waiting := "listen_wait:" + cc.ID + ":" + speaker
		opened, err := missionListenRoundsSince(ctx, tx, base.ID, cc.ID, speaker, now.Add(-time.Hour))
		if err != nil {
			return nil, false, err
		}
		if opened >= missionListenPerHour {
			if _, err := tx.ExecContext(ctx, receipt, progress.binding, msg.ID, waiting); err != nil {
				return nil, false, err
			}
			return nil, false, tx.Commit()
		}
		held, err := takeWaitingMissionMessages(ctx, tx, progress, waiting)
		if err != nil {
			return nil, false, err
		}
		messages := append(held, msg)
		item = newRoundItem(base, messages, nil)
		sum := sha256.Sum256([]byte(cc.ID + "\x00" + base.ID + "\x00" + msg.ID))
		item.ID = "listen_" + hex.EncodeToString(sum[:12])
		item.CCID, item.StandID, item.CCStacked = cc.ID, cc.StandID, stacked
		item.SendPolicy = dingconfig.SendPolicyApproval
		for _, m := range messages {
			item.TriggeredMessageIDs = appendUniqueStrings(item.TriggeredMessageIDs, m.ID)
		}
		item.Listen = &MissionListen{UserID: speaker, Name: msg.Sender, MissionIDs: slices.Clone(missionIDs), At: now.UnixMilli()}
		created = true
	}
	size, err := s.db.persistInboxItem(tx, item.ID, item)
	if err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	s.state.Inbox[item.ID] = item
	s.noteResidentItemLocked(item.ID, item, size)
	return cloneInboxItem(item), created, nil
}

func (s *Store) queuedMissionListenLocked(subID, ccID, speaker string) *InboxItem {
	for _, item := range s.state.Inbox {
		if item.Listen != nil && item.SubscriptionID == subID && item.CCID == ccID && item.Listen.UserID == speaker &&
			item.Status == StatusQueued && !item.UserInterrupted {
			return item
		}
	}
	return nil
}

func missionListenRoundsSince(ctx context.Context, tx *sql.Tx, subID, ccID, speaker string, since time.Time) (int, error) {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM inbox WHERE json_extract(data,'$.subscription_id')=?
 AND json_extract(data,'$.cc_id')=? AND json_extract(data,'$.listen.user_id')=? AND json_extract(data,'$.listen.at')>?`,
		subID, ccID, speaker, since.UnixMilli()).Scan(&n)
	return n, err
}

// takeWaitingMissionMessages 取走上限之外留下来的消息，按先后放进新的一轮。
func takeWaitingMissionMessages(ctx context.Context, tx *sql.Tx, progress messageProgress, reason string) ([]platformapi.Message, error) {
	rows, err := tx.QueryContext(ctx, `SELECT m.payload FROM im_receipts r JOIN messages m ON m.stream_id=? AND m.message_id=r.message_id
 WHERE r.binding_id=? AND r.reason=? ORDER BY m.sent_ms,m.seq`, progress.id, progress.binding, reason)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var messages []platformapi.Message
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		m, err := decodeArchiveMessage(raw)
		if err != nil {
			return nil, err
		}
		messages = append(messages, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM im_receipts WHERE binding_id=? AND reason=?`, progress.binding, reason)
	return messages, err
}

// missionListenRoutes 是多听轮次和事项事件轮次里能用的内部接口。前者由没命中触发条件的话引起，后者由
// 执行体的上报引起，都只能办那几件事，所以按名单放行，名单之外一律拒绝。
var errMissionListenRefused = errors.New("listen_round_command_refused")

var missionListenRoutes = []string{
	"/api/internal/reply", "/api/internal/ignore", "/api/internal/proxy/context", "/api/notify",
	"/api/internal/mission/list", "/api/internal/mission/show", "/api/internal/mission/update",
	"/api/internal/mission/note", "/api/internal/mission/expect", "/api/internal/mission/answer",
	"/api/internal/mission/archive", "/api/internal/mission/submit",
}

func missionListenAllows(path string) bool { return slices.Contains(missionListenRoutes, path) }

func (e *Engine) listenRefusal(itemID string) error {
	if item := e.store.ItemSnapshot(itemID); item.missionScope() != nil {
		return errMissionListenRefused
	}
	return nil
}

// validateListenActions：多听轮次和事项事件轮次里由 Stand 提交的方案只能是回复，不能额外 @ 别人。
func validateListenActions(item *InboxItem, request ActionPlanRequest, authorization ActionPlanAuthorization) error {
	if item.missionScope() == nil || authorization.HumanAuthorized {
		return nil
	}
	for _, action := range request.Actions {
		if action.Type != ActionTypeReply || len(action.AdditionalOpenIDs) != 0 {
			return errMissionListenRefused
		}
	}
	return nil
}

// linkReplyMission 在提交方案时定下这条回复关联到哪件事，多听轮次和事项事件轮次顺带检查动作在不在允许的
// 范围内。
func (e *Engine) linkReplyMission(ctx context.Context, item *InboxItem, plan *ActionPlan, request ActionPlanRequest, authorization ActionPlanAuthorization) error {
	if err := validateListenActions(item, request, authorization); err != nil {
		return err
	}
	if !actionPlanHasReply(plan) {
		return nil
	}
	var err error
	plan.MissionID, plan.MissionVia, err = e.store.resolveReplyMission(ctx, item, replyMissionFromContext(ctx))
	return err
}

type replyMissionContextKey struct{}

// withReplyMission 带上 Stand 用 --mission 指明的事项；能不能关联由 bridge 校验。
func withReplyMission(ctx context.Context, missionID string) context.Context {
	if missionID = strings.TrimSpace(missionID); missionID == "" {
		return ctx
	}
	return context.WithValue(ctx, replyMissionContextKey{}, missionID)
}

func replyMissionFromContext(ctx context.Context) string {
	id, _ := ctx.Value(replyMissionContextKey{}).(string)
	return id
}

// resolveReplyMission 决定这条回复关联到哪件事：多听轮次只听一件的、普通轮次恰好新建了一件的，默认就是
// 它；其余要指明。校验不过就拒绝，回复不进草稿。关联不改这条回复怎么发。
func (s *Store) resolveReplyMission(ctx context.Context, item *InboxItem, requested string) (missionID, via string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return "", "", ErrStoreClosed
	}
	fallback := ""
	via = missionViaReply
	if item.Listen != nil {
		via = missionViaListen
		if len(item.Listen.MissionIDs) == 1 {
			fallback = item.Listen.MissionIDs[0]
		}
	} else if item.MissionEvent != nil {
		fallback, via = item.MissionEvent.MissionID, missionViaEvent
	} else if item.CCID != "" {
		if fallback, err = missionCreatedByRound(ctx, s.db.db, item.ID); err != nil {
			return "", "", err
		}
	}
	if requested == "" || requested == fallback {
		if fallback == "" {
			return "", "", nil
		}
		return fallback, via, nil
	}
	if scope := item.missionScope(); scope != nil && !slices.Contains(scope, requested) {
		return "", "", errors.New("mission_not_in_round")
	}
	record, err := readMissionRecord(ctx, s.db.db, requested)
	if err != nil {
		return "", "", err
	}
	if record.OriginSubscriptionID != item.SubscriptionID || record.OriginCCID == "" || record.OriginCCID != item.CCID {
		return "", "", errors.New("mission_cc_required")
	}
	if record.ArchivedAt != nil {
		return "", "", errors.New("mission_archived")
	}
	return record.ID, via, nil
}

func missionCreatedByRound(ctx context.Context, q missionQuerier, itemID string) (string, error) {
	rows, err := q.QueryContext(ctx, `SELECT id FROM mission_records WHERE json_extract(data,'$.origin_item_id')=? AND COALESCE(json_extract(data,'$.origin_cc_id'),'')<>'' LIMIT 2`, itemID)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return "", err
		}
		ids = append(ids, id)
	}
	if len(ids) != 1 {
		return "", rows.Err()
	}
	return ids[0], rows.Err()
}

// missionDeliveryRefusal 在认领发送时重查多听轮次和事项事件轮次的归属，不看是否已经批准：批准的是内容，
// 不是此后无论发生什么都要发出去。调用方持有 pollMu 的读锁。
func (e *Engine) missionDeliveryRefusal(item *InboxItem, actionID string) (string, error) {
	scope := item.missionScope()
	if scope == nil || item.ActionPlan == nil {
		return "", nil
	}
	// 读库里此刻的设置，不用 ccActionAllowed：来源 CC 有轮次在跑时，它看到的是那一轮开跑时固定下来的旧设置。
	rule, found, err := e.store.GetCC(item.CCID)
	if err != nil {
		return "", err
	}
	for _, action := range item.ActionPlan.Actions {
		if action.ActionID == actionID && (!found || !rule.allows(action.Type)) {
			return "来源 CC 已不可用，或它的边界不再允许这个动作", nil
		}
	}
	sub, ok := e.subscriptionWithConfigLockHeld(item.SubscriptionID)
	if !ok || !sub.IsEnabled() {
		return "对话已不可用", nil
	}
	endpoint, open := missionEndpointRef(sub), 0
	for _, id := range scope {
		mission, err := e.store.missionWithLedger(context.Background(), id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return "", err
		}
		if mission.record.Endpoints[item.SubscriptionID] != endpoint {
			return "对话已改绑到别的群或账号", nil
		}
		if mission.record.ArchivedAt == nil || mission.ledger.endedBy(item.ID) {
			open++
		}
		if reason := mission.ledger.missionEventRefusal(item.MissionEvent); reason != "" {
			return reason, nil
		}
	}
	if open == 0 {
		return "这一轮要说的事项都已结束", nil
	}
	return "", nil
}

// endedBy 说明这件事是不是由这一轮自己结束的：它顺带的那句回话照常可以发。
func (l missionLedger) endedBy(itemID string) bool {
	for i := len(l) - 1; i >= 0; i-- {
		if l[i].Kind == missionKindStateChanged {
			return l[i].State == missionStateArchived && l[i].ByRound == itemID
		}
	}
	return false
}

func (s *Store) missionWithLedger(ctx context.Context, id string) (missionWithLedger, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return missionWithLedger{}, ErrStoreClosed
	}
	record, err := readMissionRecord(ctx, s.db.db, id)
	if err != nil {
		return missionWithLedger{}, err
	}
	return withLedger(ctx, s.db.db, *record)
}

// blockMissionDelivery 退回草稿、清掉批准标记、写明原因，并在台账记一条 blocked：同一次提交。方案留着，
// 不自动重发；拦它的条件解除之后要本人重新批准。
func (s *Store) blockMissionDelivery(ctx context.Context, itemID, reason string) (*InboxItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, err := s.rehydrateItemLocked(itemID)
	if err != nil {
		return nil, err
	}
	if old == nil {
		return nil, fmt.Errorf("inbox item %q not found", itemID)
	}
	if old.ActionPlan == nil || old.UserInterrupted || isUserFinalStatus(old.Status) {
		return cloneInboxItem(old), nil
	}
	item := cloneInboxItem(old)
	item.Status, item.ActionPlanApproved = StatusDraft, false
	item.Error, item.UpdatedAt = "没有发出："+reason, time.Now()
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	size, err := s.db.persistInboxItem(tx, itemID, item)
	if err != nil {
		return nil, err
	}
	missions := item.missionScope()
	if item.ActionPlan.MissionID != "" {
		missions = []string{item.ActionPlan.MissionID}
	}
	for _, id := range missions {
		entry := MissionLedgerEntry{MissionID: id, Kind: missionKindBlocked, CreatedAt: s.db.missionNow().UTC(), MissionLedgerData: MissionLedgerData{
			By: missionByBridge, Reason: reason, ItemID: itemID, PlanID: item.ActionPlan.PlanID,
		}}
		if err := insertMissionLedgerTx(ctx, tx, &entry); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.state.Inbox[itemID] = item
	s.noteResidentItemLocked(itemID, item, size)
	return cloneInboxItem(item), nil
}
