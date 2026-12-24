package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"

	"github.com/alibaba/cc-stand/bridge/dispatch"
	"github.com/alibaba/cc-stand/bridge/eventinbox"
	"github.com/alibaba/cc-stand/dingconfig"
)

// MissionEvent 是事项事件轮次的标记：执行体提了问、报了进度或交了结果，来源 CC 的 Stand 起一轮
// 去告诉发起人。没有触发消息；上报的正文从台账读，不抄在这里。
type MissionEvent struct {
	MissionID string `json:"mission_id"`
	HandoffID string `json:"handoff_id"`
	Seq       int64  `json:"seq"`
	Kind      string `json:"kind"`
}

// missionScope 是这一轮能动的事项：多听轮次是所听的几件，事项事件轮次是那一件；普通轮次返回 nil，不限。
// 多听轮次一件都没有时返回空的，不是 nil：那是什么都不能动。
func (i *InboxItem) missionScope() []string {
	switch {
	case i == nil:
		return nil
	case i.Listen != nil:
		return append([]string{}, i.Listen.MissionIDs...)
	case i.MissionEvent != nil:
		return []string{i.MissionEvent.MissionID}
	}
	return nil
}

type missionEventPayload struct {
	MissionID string `json:"mission_id"`
	Seq       int64  `json:"seq"`
}

func missionEventRow(missionID, subID string, seq int64) (eventinbox.Event, error) {
	payload, err := encodeEventPayload(missionEventPayload{MissionID: missionID, Seq: seq})
	return eventinbox.Event{
		Source: eventSourceMission, Kind: eventKindMissionEvent, SourceKey: fmt.Sprintf("%s/%d", missionID, seq),
		Scope: subID, Actor: missionByExecutor, Payload: payload,
	}, err
}

// raise 把一条上报排进事件收件箱，和台账同一次提交。
func (m *missionTx) raise(seq int64) error {
	ev, err := missionEventRow(m.record.ID, m.record.OriginSubscriptionID, seq)
	if err != nil {
		return err
	}
	stored, created, err := m.inbox.PutTx(m.ctx, m.tx, ev, eventinbox.PutOnce)
	if err == nil && created {
		m.raised = append(m.raised, stored.ID)
	}
	return err
}

func (e *Engine) dispatchMissionEvent(id int64) {
	if _, err := e.eventDispatcher().DispatchStored(context.Background(), id); err != nil {
		slog.Error("mission: dispatch executor report", "event", id, "error", err)
	}
}

// handleMissionEvent 给一条上报起一轮。台账记着它起过的轮次，重复交付不再起；来源 CC 或对话用不了时
// 不起，上报照样在台账里，恢复之后由 recoverMissionEvents 补。
func (e *Engine) handleMissionEvent(ctx context.Context, ev eventinbox.Event) (dispatch.Outcome, error) {
	var payload missionEventPayload
	if err := json.Unmarshal(ev.Payload, &payload); err != nil {
		return dispatch.Outcome{}, fmt.Errorf("decode mission event: %w", err)
	}
	mission, err := e.store.missionWithLedger(ctx, payload.MissionID)
	if err != nil {
		return dispatch.Outcome{}, err
	}
	record, entry := &mission.record, mission.ledger.entry(payload.Seq)
	switch {
	case entry == nil:
		return dispatch.Outcome{}, fmt.Errorf("mission event %s/%d has no ledger entry", payload.MissionID, payload.Seq)
	case entry.RoundItemID != "":
		return dispatch.Outcome{Ref: entry.RoundItemID}, nil
	case record.ArchivedAt != nil:
		return dispatch.Outcome{Ref: "dropped: mission has ended"}, nil
	}
	base, ok := e.rawSubscription(record.OriginSubscriptionID)
	if !ok || !base.IsEnabled() || record.Endpoints[base.ID] != missionEndpointRef(base) {
		return dispatch.Outcome{Ref: "dropped: conversation is unavailable"}, nil
	}
	b, ok := e.ccBinding(record.OriginCCID)
	if !ok || b.broken != "" {
		return dispatch.Outcome{Ref: "dropped: source cc is unavailable"}, nil
	}
	takeover, hasTakeover := e.ccTakeoverFor(base.ID)
	item := newRoundItem(base, nil, nil)
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d", record.ID, entry.Seq)))
	item.ID, item.EventID = "mission_event_"+hex.EncodeToString(sum[:12]), ev.ID
	item.CCID, item.StandID, item.CCStacked = b.rule.ID, b.rule.StandID, !hasTakeover || takeover.rule.ID != b.rule.ID
	item.MissionEvent = &MissionEvent{MissionID: record.ID, HandoffID: entry.HandoffID, Seq: entry.Seq, Kind: entry.Kind}
	created, err := e.store.admitMissionEvent(ctx, item)
	if err != nil {
		return dispatch.Outcome{}, err
	}
	if created == nil {
		return dispatch.Outcome{Ref: item.ID}, nil // 别的交付已经起过
	}
	e.emit("inbox_created", created)
	if sub, ok := e.subscriptionForItem(created); ok {
		w := e.workerFor(sub)
		if w.beginRound(created.ID) {
			w.launchClaimedRound(w.subscriptionSnapshot(), created.ID)
		}
	}
	return dispatch.Outcome{Ref: created.ID, Value: created}, nil
}

// admitMissionEvent 建轮次，并在台账那一条上记下轮次，同一次提交。已经记过就返回 nil。
func (s *Store) admitMissionEvent(ctx context.Context, item *InboxItem) (*InboxItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, ErrStoreClosed
	}
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	result, err := tx.ExecContext(ctx, "UPDATE mission_ledger SET round_item_id=? WHERE mission_id=? AND seq=? AND round_item_id=''",
		item.ID, item.MissionEvent.MissionID, item.MissionEvent.Seq)
	if err != nil {
		return nil, err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return nil, err
	}
	size, err := s.db.persistInboxItem(tx, item.ID, item)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.state.Inbox[item.ID] = item
	s.noteResidentItemLocked(item.ID, item, size)
	return cloneInboxItem(item), nil
}

// missionEventInput 是这一轮的输入里关于上报的那一段，每次按台账现读，重跑也是。
func (m missionWithLedger) missionEventInput(ev *MissionEvent) *MissionTurnEvent {
	entry := m.ledger.entry(ev.Seq)
	if entry == nil {
		return nil
	}
	return &MissionTurnEvent{MissionID: m.record.ID, Seq: entry.Seq, Kind: entry.Kind, Label: missionEventLabel(entry.Kind), Text: entry.Text}
}

// recoverMissionEvents 补上该起而没起的轮次：没有回答的提问、等验收的最新结果。过时的进度不补。
// 启动时、来源 CC 或对话恢复之后调用。
func (e *Engine) recoverMissionEvents(ctx context.Context) {
	if e.store == nil {
		return
	}
	missing, err := e.store.missionReportsWithoutRound(ctx)
	if err != nil {
		slog.Error("mission: read reports without a round", "error", err)
		return
	}
	for _, ev := range missing {
		if _, err := e.eventDispatcher().Submit(ctx, ev, eventinbox.PutAgain); err != nil {
			slog.Error("mission: raise executor report again", "source_key", ev.SourceKey, "error", err)
		}
	}
}

func subscriptionReenabled(old, next *dingconfig.Config) bool {
	disabled := map[string]bool{}
	for _, sub := range old.Subscriptions {
		disabled[sub.ID] = !sub.IsEnabled()
	}
	return slices.ContainsFunc(next.Subscriptions, func(sub dingconfig.SubscriptionConfig) bool { return sub.IsEnabled() && disabled[sub.ID] })
}

func (s *Store) missionReportsWithoutRound(ctx context.Context) ([]eventinbox.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, ErrStoreClosed
	}
	rows, err := s.db.db.QueryContext(ctx, `SELECT DISTINCT l.mission_id FROM mission_ledger l JOIN mission_records r ON r.id=l.mission_id
 WHERE l.kind IN (?,?) AND l.handoff_id<>'' AND l.round_item_id=''`, missionKindQuestion, missionKindResult)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	var out []eventinbox.Event
	for _, id := range ids {
		record, err := readMissionRecord(ctx, s.db.db, id)
		if err != nil {
			return nil, err
		}
		ledger, err := readMissionLedger(ctx, s.db.db, id)
		if err != nil {
			return nil, err
		}
		if record.ArchivedAt != nil {
			continue
		}
		var due []*MissionLedgerEntry
		for _, c := range ledger.openConditions() {
			if c.question.By == missionByExecutor {
				due = append(due, c.question)
			}
		}
		if result := ledger.awaitingReview(); result != nil {
			due = append(due, result)
		}
		for _, entry := range due {
			if entry.RoundItemID != "" {
				continue
			}
			ev, err := missionEventRow(id, record.OriginSubscriptionID, entry.Seq)
			if err != nil {
				return nil, err
			}
			out = append(out, ev)
		}
	}
	return out, nil
}

// missionEventRefusal 在认领发送时重查这一轮为的那件事还在不在：提问已经有了生效的回答，就不用再问一遍。
func (l missionLedger) missionEventRefusal(ev *MissionEvent) string {
	if ev == nil {
		return ""
	}
	for _, c := range l.conditions() {
		if c.question.Seq == ev.Seq && c.answer != nil {
			return "这个问题已经有回答了"
		}
	}
	return ""
}

// missionEventNeedsApproval 判断这一轮的回复要不要压成等批准。台账读不出来就按要。
func (e *Engine) missionEventNeedsApproval(item *InboxItem) bool {
	if item.MissionEvent == nil {
		return false
	}
	mission, err := e.store.missionWithLedger(context.Background(), item.MissionEvent.MissionID)
	return err != nil || mission.ledger.needsApproval()
}

type approvedByAgentContextKey struct{}

// withApprovalSource 记下这次批准能不能证明来自本人。
func withApprovalSource(ctx context.Context, byOwner bool) context.Context {
	return context.WithValue(ctx, approvedByAgentContextKey{}, !byOwner)
}

func approvedByAgent(ctx context.Context) bool {
	agent, _ := ctx.Value(approvedByAgentContextKey{}).(bool)
	return agent
}

// missionEventLabel 用在这一轮的输入里：说明来的是执行体的什么，不是本人的指令。
func missionEventLabel(kind string) string {
	return map[string]string{
		missionKindQuestion: "执行体提了一个问题，等人回答", missionKindProgress: "执行体报了进度", missionKindResult: "执行体交了结果",
	}[kind]
}
