package bridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/eventinbox"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// 事项台账：只追加，只由 bridge 写；更正是一条新记录。见 docs/mission-continuity-prototype.md。
const (
	missionListenWindow         = 7 * 24 * time.Hour
	missionDefaultReminderDays  = 7
	missionMaxMembers           = 5
	missionMaxStandExpectations = 3
	missionSummaryMaxRunes      = 2000
	missionNoteMaxRunes         = 4000
	missionExpectMaxRunes       = 300
	missionExcerptMaxRunes      = 500
	missionSourceMaxRunes       = 2000
	missionListenPerHour        = 6
)

const (
	missionKindQuestion        = "question"
	missionKindAnswer          = "answer"
	missionKindAnswerRetracted = "answer_retracted"
	missionKindPending         = "pending"
	missionKindDismissed       = "dismissed"
	missionKindFollowup        = "followup"
	missionKindOutbound        = "outbound"
	missionKindStateChanged    = "state_changed"
	missionKindFollowChanged   = "follow_changed"
	missionKindMembersChanged  = "members_changed"
	missionKindBlocked         = "blocked"

	missionKindInstruction      = "instruction"
	missionKindHandoffSubmitted = "handoff_submitted"
	missionKindHandoffClaimed   = "handoff_claimed"
	missionKindHandoffClosed    = "handoff_closed"
	missionKindProgress         = "progress"
	missionKindCheckpoint       = "checkpoint"
	missionKindEffectIntent     = "effect_intent"
	missionKindEffectDone       = "effect_done"
	missionKindResult           = "result"
	missionKindLateResult       = "late_result"
	missionKindWatchChanged     = "watch_changed"
	missionKindRunStarted       = "run_started"
	missionKindRunFetched       = "run_fetched"
	missionKindRunEnded         = "run_ended"
)

const (
	missionByStand    = "stand"
	missionByOwner    = "owner"
	missionByAgent    = "agent" // 批准来自证明不了是本人的请求
	missionByBridge   = "bridge"
	missionByExecutor = "executor"

	missionExpectsCondition = "condition" // 等待条件：对话里等一句话成立
	missionExpectsAnswer    = "answer"    // 执行体的提问

	missionPurposeAnswer      = "answer"
	missionPurposeArchive     = "archive"
	missionPurposeInstruction = "instruction"

	missionStateArchived = "archived"
	missionStateReopened = "reopened"

	missionViaReply  = "reply"
	missionViaListen = "listen"
	missionViaEvent  = "mission_event"

	missionWaitRequester = "requester"
	missionWaitMember    = "member"
	missionWaitOwner     = "owner"
	missionWaitExternal  = "external"
)

type MissionPerson struct {
	UserID string `json:"user_id,omitempty"`
	Name   string `json:"name,omitempty"`
}

// MissionRequester 冻结建事项时的来源消息：消息历史以后被清理，出处和定位字段还在。
type MissionRequester struct {
	MissionPerson
	SourceMessageID string              `json:"source_message_id,omitempty"`
	Source          platformapi.Message `json:"source,omitzero"`
}

type MissionFollow struct {
	Since        time.Time `json:"since"`
	ReminderDays int       `json:"reminder_days"`
}

// MissionWorkBrief 是当前工作摘要里人写的三部分，加上这一版是谁、哪一轮、台账到第几条时写的。
type MissionWorkBrief struct {
	Agreed      string    `json:"agreed,omitempty"`
	Blocked     string    `json:"blocked,omitempty"`
	Next        string    `json:"next,omitempty"`
	By          string    `json:"by,omitempty"`
	RoundItemID string    `json:"round_item_id,omitempty"`
	LedgerSeq   int64     `json:"ledger_seq"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type MissionWaitFor struct {
	Who string `json:"who"`
	MissionPerson
}

// MissionQuote 是抄进台账的群消息：引用内容，不是指令。
type MissionQuote struct {
	MessageID string `json:"message_id"`
	MissionPerson
	SentAt    string                     `json:"sent_at,omitempty"`
	AgentSent platformapi.AgentSentState `json:"agent_sent,omitempty"`
	Excerpt   string                     `json:"excerpt"`
}

type MissionLedgerEntry struct {
	MissionID string    `json:"mission_id"`
	Seq       int64     `json:"seq"`
	Kind      string    `json:"kind"`
	CreatedAt time.Time `json:"created_at"`
	MissionLedgerData

	// HandoffID、RoundItemID 是列，不在 data 里：前者和 eventID 一起去重，后者标出这条上报引出了哪一轮。
	HandoffID   string `json:"handoff_id,omitempty"`
	RoundItemID string `json:"round_item_id,omitempty"`

	eventID    string
	bodyDigest string
}

type MissionLedgerData struct {
	By         string          `json:"by,omitempty"`
	ByRound    string          `json:"by_round,omitempty"`
	Listening  bool            `json:"listening,omitempty"`
	Text       string          `json:"text,omitempty"`
	Reason     string          `json:"reason,omitempty"`
	Ref        int64           `json:"ref,omitempty"`
	Expects    string          `json:"expects,omitempty"`
	WaitFor    *MissionWaitFor `json:"wait_for,omitempty"`
	TriggerIDs []string        `json:"trigger_ids,omitempty"`
	Purpose    string          `json:"purpose,omitempty"`
	Adopted    int64           `json:"adopted,omitempty"`
	Message    *MissionQuote   `json:"message,omitempty"`
	Part       string          `json:"part,omitempty"`
	State      string          `json:"state,omitempty"`
	Follow     *MissionFollow  `json:"follow,omitempty"`
	Change     string          `json:"change,omitempty"`
	Person     *MissionPerson  `json:"person,omitempty"`

	Via      string     `json:"via,omitempty"`
	ItemID   string     `json:"item_id,omitempty"`
	PlanID   string     `json:"plan_id,omitempty"`
	ActionID string     `json:"action_id,omitempty"`
	Status   string     `json:"status,omitempty"`
	Approval string     `json:"approval,omitempty"`
	SentAt   *time.Time `json:"sent_at,omitempty"`

	// 说明
	EffectiveBy string         `json:"effective_by,omitempty"`
	Basis       []MissionQuote `json:"basis,omitempty"`

	// 执行体的上报
	Effect string             `json:"effect,omitempty"`
	Repos  []MissionRepoState `json:"repos,omitempty"`
	Dir    string             `json:"dir,omitempty"`

	// 回合：RunID 也标在执行体的每条上报上
	RunID      string `json:"run_id,omitempty"`
	Origin     string `json:"origin,omitempty"`
	Recovers   string `json:"recovers,omitempty"`
	FromSeq    int64  `json:"from_seq,omitempty"`
	ToSeq      int64  `json:"to_seq,omitempty"`
	LeaseID    string `json:"lease_id,omitempty"`
	ExitCode   *int   `json:"exit_code,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
	Empty      bool   `json:"empty,omitempty"`

	// 值守。Exchange 标出这一条算一次自动来回，以及有没有真人参与
	Watch    *MissionWatch `json:"watch,omitempty"`
	Exchange string        `json:"exchange,omitempty"`
	Reviewed []int64       `json:"reviewed,omitempty"`
}

func createMissionLedgerSchema(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS mission_ledger (
 mission_id TEXT NOT NULL, seq INTEGER NOT NULL CHECK(seq>0), kind TEXT NOT NULL,
 handoff_id TEXT NOT NULL DEFAULT '', event_id TEXT NOT NULL DEFAULT '', body_digest TEXT NOT NULL DEFAULT '',
 data TEXT NOT NULL, round_item_id TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL,
 PRIMARY KEY(mission_id,seq)
) WITHOUT ROWID;
CREATE UNIQUE INDEX IF NOT EXISTS mission_ledger_event ON mission_ledger(handoff_id,event_id) WHERE event_id<>'';
CREATE TABLE IF NOT EXISTS mission_handoffs (
 handoff_id TEXT PRIMARY KEY, mission_id TEXT NOT NULL, ordinal INTEGER NOT NULL, open INTEGER NOT NULL,
 code_digest TEXT NOT NULL DEFAULT '', data TEXT NOT NULL, UNIQUE(mission_id,ordinal)
);
CREATE UNIQUE INDEX IF NOT EXISTS mission_handoffs_open ON mission_handoffs(mission_id) WHERE open=1;
CREATE UNIQUE INDEX IF NOT EXISTS mission_handoffs_code ON mission_handoffs(code_digest) WHERE code_digest<>'';
CREATE TABLE IF NOT EXISTS execution_grants (cc_id TEXT PRIMARY KEY, data TEXT NOT NULL);`)
	return err
}

// ensureMissionLedgerSchema 给已有的库补上这几张表。它们没有升 schema 版本号，走不到上面那条建表的路；
// 表都在就不写库。只加表，不动别的数据，旧二进制照样能打开。
func (b *sqliteBackend) ensureMissionLedgerSchema() error {
	var tables int
	if err := b.db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('mission_ledger','mission_handoffs','execution_grants')").Scan(&tables); err != nil {
		return fmt.Errorf("bridge: inspect mission ledger schema: %w", err)
	}
	if tables == 3 {
		return nil
	}
	tx, err := b.beginTx()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := createMissionLedgerSchema(tx); err != nil {
		return fmt.Errorf("bridge: create mission ledger schema: %w", err)
	}
	return tx.Commit()
}

// prototypeClock 只供原型：测试给一个偏移量，事项层和轮询的「现在」跟着往前走。
// 主干怎么注入时钟由 D1 定。
func prototypeClock() func() time.Time {
	seconds, err := strconv.ParseInt(os.Getenv("CC_STAND_C0_CLOCK_OFFSET_SECONDS"), 10, 64)
	if err != nil || seconds == 0 {
		return time.Now
	}
	offset := time.Duration(seconds) * time.Second
	return func() time.Time { return time.Now().Add(offset) }
}

func (b *sqliteBackend) missionNow() time.Time {
	if b != nil && b.clock != nil {
		return b.clock()
	}
	return time.Now()
}

func (s *Store) missionNow() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.db.missionNow()
}

type missionLedger []MissionLedgerEntry

type missionQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readMissionLedger(ctx context.Context, q missionQuerier, missionID string) (missionLedger, error) {
	rows, err := q.QueryContext(ctx, "SELECT seq,kind,handoff_id,event_id,body_digest,data,round_item_id,created_at FROM mission_ledger WHERE mission_id=? ORDER BY seq", missionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	ledger := missionLedger{}
	for rows.Next() {
		entry := MissionLedgerEntry{MissionID: missionID}
		var data, createdAt string
		if err := rows.Scan(&entry.Seq, &entry.Kind, &entry.HandoffID, &entry.eventID, &entry.bodyDigest, &data, &entry.RoundItemID, &createdAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(data), &entry.MissionLedgerData); err != nil {
			return nil, fmt.Errorf("bridge: mission ledger %s/%d: %w", missionID, entry.Seq, err)
		}
		if entry.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt); err != nil {
			return nil, fmt.Errorf("bridge: mission ledger %s/%d: %w", missionID, entry.Seq, err)
		}
		ledger = append(ledger, entry)
	}
	return ledger, rows.Err()
}

func insertMissionLedgerTx(ctx context.Context, tx *sql.Tx, entry *MissionLedgerEntry) error {
	data, err := json.Marshal(entry.MissionLedgerData)
	if err != nil {
		return err
	}
	return tx.QueryRowContext(ctx, `INSERT INTO mission_ledger(mission_id,seq,kind,handoff_id,event_id,body_digest,data,created_at)
SELECT ?,COALESCE(MAX(seq),0)+1,?,?,?,?,?,? FROM mission_ledger WHERE mission_id=? RETURNING seq`,
		entry.MissionID, entry.Kind, entry.HandoffID, entry.eventID, entry.bodyDigest, string(data), entry.CreatedAt.UTC().Format(time.RFC3339Nano), entry.MissionID).Scan(&entry.Seq)
}

func (l missionLedger) last() *MissionLedgerEntry {
	if len(l) == 0 {
		return nil
	}
	return &l[len(l)-1]
}

func (l missionLedger) event(eventID string) *MissionLedgerEntry { return l.handoffEvent("", eventID) }

func (l missionLedger) handoffEvent(handoffID, eventID string) *MissionLedgerEntry {
	for i := range l {
		if eventID != "" && l[i].HandoffID == handoffID && l[i].eventID == eventID {
			return &l[i]
		}
	}
	return nil
}

func (l missionLedger) entry(seq int64) *MissionLedgerEntry {
	for i := range l {
		if l[i].Seq == seq {
			return &l[i]
		}
	}
	return nil
}

// missionCondition 是一条等待条件折叠后的现状；它不会被时钟改变。
type missionCondition struct {
	question   *MissionLedgerEntry
	answer     *MissionLedgerEntry
	dropped    bool
	candidates []*MissionLedgerEntry
}

func (c *missionCondition) open() bool { return c.answer == nil && !c.dropped }

func (l missionLedger) conditions() []*missionCondition {
	var all []*missionCondition
	bySeq := map[int64]*missionCondition{}
	pending := map[int64]*missionCondition{}
	settle := func(c *missionCondition, seq int64) {
		for i, candidate := range c.candidates {
			if candidate.Seq == seq {
				c.candidates = append(c.candidates[:i:i], c.candidates[i+1:]...)
				return
			}
		}
	}
	for i := range l {
		entry := &l[i]
		switch entry.Kind {
		case missionKindQuestion:
			c := &missionCondition{question: entry}
			all, bySeq[entry.Seq] = append(all, c), c
		case missionKindAnswer:
			if c := bySeq[entry.Ref]; c != nil {
				c.answer = entry
				settle(c, entry.Adopted)
			}
		case missionKindAnswerRetracted:
			if c := bySeq[entry.Ref]; c != nil {
				c.answer = nil
			}
		case missionKindPending:
			if c := bySeq[entry.Ref]; c != nil && entry.Purpose == missionPurposeAnswer {
				c.candidates = append(c.candidates, entry)
				pending[entry.Seq] = c
			}
		case missionKindDismissed:
			if c := bySeq[entry.Ref]; c != nil {
				c.dropped = true
			} else if c := pending[entry.Ref]; c != nil {
				settle(c, entry.Ref)
			}
		}
	}
	return all
}

func (l missionLedger) condition(seq int64) *missionCondition {
	for _, c := range l.conditions() {
		if c.question.Seq == seq {
			return c
		}
	}
	return nil
}

func (l missionLedger) openConditions() []*missionCondition {
	var open []*missionCondition
	for _, c := range l.conditions() {
		if c.open() {
			open = append(open, c)
		}
	}
	return open
}

// endProposal 返回还没处理的结束提议；结束或重新打开都让旧提议作废。
func (l missionLedger) endProposal() *MissionLedgerEntry {
	var proposal *MissionLedgerEntry
	for i := range l {
		entry := &l[i]
		switch {
		case entry.Kind == missionKindPending && entry.Purpose == missionPurposeArchive:
			proposal = entry
		case entry.Kind == missionKindStateChanged:
			proposal = nil
		case entry.Kind == missionKindDismissed && proposal != nil && entry.Ref == proposal.Seq:
			proposal = nil
		}
	}
	return proposal
}

// outbound 把同一次投递的几条记录折成最后看到的那一条，按第一次出现的先后排。
func (l missionLedger) outbound() []*MissionLedgerEntry {
	var out []*MissionLedgerEntry
	index := map[string]int{}
	for i := range l {
		entry := &l[i]
		if entry.Kind != missionKindOutbound {
			continue
		}
		key := entry.ItemID + "\x00" + entry.PlanID + "\x00" + entry.ActionID
		if at, ok := index[key]; ok {
			out[at] = entry
			continue
		}
		index[key] = len(out)
		out = append(out, entry)
	}
	return out
}

// missionListening 只读：听不听由开关、在等的条件和最后一条记录现算，拨时钟不引起写入。
func missionListening(r *MissionRecord, ledger missionLedger, now time.Time) (listening, stopped bool) {
	if r.ArchivedAt != nil {
		return false, false
	}
	if r.Follow != nil {
		return true, false
	}
	if len(ledger.openConditions()) == 0 && ledger.openHandoffID() == "" {
		return false, false
	}
	last := ledger.last()
	listening = last != nil && now.Sub(last.CreatedAt) < missionListenWindow
	return listening, !listening
}

func missionNoProgress(r *MissionRecord, ledger missionLedger, now time.Time) bool {
	last := ledger.last()
	if r.ArchivedAt != nil || r.Follow == nil || last == nil {
		return false
	}
	return now.Sub(last.CreatedAt) >= time.Duration(r.Follow.ReminderDays)*24*time.Hour
}

func (r *MissionRecord) requesterIs(userID string) bool {
	return userID != "" && r.Requester != nil && r.Requester.UserID == userID
}

func (r *MissionRecord) member(userID string) *MissionPerson {
	for i := range r.Members {
		if userID != "" && r.Members[i].UserID == userID {
			return &r.Members[i]
		}
	}
	return nil
}

func missionQuote(m platformapi.Message) *MissionQuote {
	sentAt := m.CreateTime
	if sentAt == "" && m.CreateTimeUnixMilli > 0 {
		sentAt = time.UnixMilli(m.CreateTimeUnixMilli).Format(time.RFC3339)
	}
	return &MissionQuote{
		MessageID:     m.ID,
		MissionPerson: MissionPerson{UserID: strings.TrimSpace(m.SenderUserID), Name: m.Sender},
		SentAt:        sentAt, AgentSent: m.AgentSent,
		Excerpt: truncatePromptRunes(m.Content, missionExcerptMaxRunes),
	}
}

func missionRequester(m platformapi.Message) *MissionRequester {
	return &MissionRequester{
		MissionPerson:   MissionPerson{UserID: strings.TrimSpace(m.SenderUserID), Name: m.Sender},
		SourceMessageID: m.ID,
		Source: platformapi.Message{
			Platform: m.Platform, ID: m.ID, OpenMessageID: m.OpenMessageID, ConversationID: m.ConversationID,
			Sender: m.Sender, SenderUserID: m.SenderUserID, SenderOpenID: m.SenderOpenID, AgentSent: m.AgentSent,
			Content: truncatePromptRunes(m.Content, missionSourceMaxRunes), CreateTime: m.CreateTime,
			CreateTimeUnixMilli: m.CreateTimeUnixMilli, Profile: m.Profile,
		},
	}
}

// missionTurn 指明是哪一轮在写；itemID 为空是本人。
type missionTurn struct {
	subID, itemID string
	revision      int64
}

type missionTx struct {
	ctx         context.Context
	tx          *sql.Tx
	now         time.Time
	record      *MissionRecord
	ledger      missionLedger
	recordDirty bool
	appended    bool

	handoffs []*MissionHandoff // 这件事的历次交接，按次序；最后一条可能还没结束
	rebound  bool              // 对话已经指向别处（改绑）
	noSend   bool              // 对话规则变成不外发
	inbox    *eventinbox.Inbox
	raised   []int64 // 这次提交写下、提交之后要派发的事件
	paused   string  // 这次提交让值守暂停的原因，提交之后通知本人
}

func (m *missionTx) dirty() bool {
	return m.recordDirty || m.appended || slices.ContainsFunc(m.handoffs, func(h *MissionHandoff) bool { return h.dirty })
}

// append 同一个 eventID 只落一条；重放返回第一次的结果。
func (m *missionTx) append(kind, eventID string, data MissionLedgerData) (*MissionLedgerEntry, error) {
	return m.appendTo("", kind, eventID, data)
}

// appendTo 追加一条属于某次交接的记录：执行体的上报、回合、交接本身的变化。
func (m *missionTx) appendTo(handoffID, kind, eventID string, data MissionLedgerData) (*MissionLedgerEntry, error) {
	if old := m.ledger.handoffEvent(handoffID, eventID); old != nil {
		return old, nil
	}
	entry := MissionLedgerEntry{
		MissionID: m.record.ID, Kind: kind, CreatedAt: m.now.UTC(), MissionLedgerData: data,
		HandoffID: handoffID, eventID: eventID, bodyDigest: missionDigest(data.Text),
	}
	if err := insertMissionLedgerTx(m.ctx, m.tx, &entry); err != nil {
		return nil, err
	}
	m.ledger, m.appended = append(m.ledger, entry), true
	return m.ledger.last(), nil
}

// touch 只在事项记录自己的字段变了时调用；台账追加不动 UpdatedAt。
func (m *missionTx) touch() {
	m.record.UpdatedAt, m.recordDirty = m.now.UTC(), true
}

// mutateMission 把事项记录和台账放在同一次提交里；fn 什么都没改（重放、拒绝）就不提交。
func (s *Store) mutateMission(ctx context.Context, turn missionTurn, id string, fn func(*missionTx) error) (*MissionRecord, missionLedger, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.missionTurnCurrentLocked(turn.subID, turn.itemID, turn.revision) {
		return nil, nil, errors.New("stale_turn")
	}
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()
	record, err := readMissionRecord(ctx, tx, id)
	if err != nil {
		return nil, nil, err
	}
	ledger, err := readMissionLedger(ctx, tx, id)
	if err != nil {
		return nil, nil, err
	}
	m := &missionTx{ctx: ctx, tx: tx, now: s.db.missionNow(), record: record, ledger: ledger, inbox: s.EventInbox()}
	if m.handoffs, err = readMissionHandoffs(ctx, tx, id); err != nil {
		return nil, nil, err
	}
	if err := fn(m); err != nil {
		return nil, nil, err
	}
	if !m.dirty() {
		return m.record, m.ledger, nil
	}
	for _, h := range m.handoffs {
		if err := writeMissionHandoff(ctx, tx, h); err != nil {
			return nil, nil, err
		}
	}
	if m.recordDirty {
		if err := writeMissionRecord(ctx, tx, m.record); err != nil {
			return nil, nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	if m.recordDirty {
		s.state.MissionRecords[id] = cloneMissionRecord(m.record)
	}
	return m.record, m.ledger, nil
}

func (s *Store) MissionLedger(ctx context.Context, id string) ([]MissionLedgerEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, ErrStoreClosed
	}
	return readMissionLedger(ctx, s.db.db, id)
}

// missionsWaitingOn 数这个对话里有几件没结束的事正在等这个人，不论在哪条 CC 名下。
func (m *missionTx) missionsWaitingOn(userID string) (int, error) {
	records, err := readConversationMissions(m.ctx, m.tx, m.record.OriginSubscriptionID)
	if err != nil {
		return 0, err
	}
	waiting := 0
	for i := range records {
		ledger := m.ledger
		if records[i].ID != m.record.ID {
			if ledger, err = readMissionLedger(m.ctx, m.tx, records[i].ID); err != nil {
				return 0, err
			}
		}
		for _, c := range ledger.openConditions() {
			wait := c.question.WaitFor
			if wait == nil {
				continue
			}
			if wait.Who == missionWaitRequester && records[i].requesterIs(userID) || wait.Who == missionWaitMember && wait.UserID == userID {
				waiting++
				break
			}
		}
	}
	return waiting, nil
}

func readConversationMissions(ctx context.Context, q missionQuerier, subID string) ([]MissionRecord, error) {
	return scanMissionRecords(q.QueryContext(ctx, "SELECT data FROM mission_records WHERE json_extract(data,'$.origin_subscription_id')=? AND json_extract(data,'$.archived_at') IS NULL ORDER BY json_extract(data,'$.created_at'),id", subID))
}

// recordMissionOutboundTx 和发送结果写在同一次提交里：台账抄的是 Inbox 刚写下的状态，不作发送依据。
func recordMissionOutboundTx(tx *sql.Tx, item *InboxItem, now time.Time) error {
	if item == nil || item.ActionPlan == nil || item.ActionPlan.MissionID == "" {
		return nil
	}
	plan := item.ActionPlan
	for _, attempt := range item.ActionAttempts {
		if attempt.Type != ActionTypeReply || attempt.PlanID != plan.PlanID {
			continue
		}
		switch attempt.Status {
		case ActionDeliverySent, ActionDeliveryFailed, ActionDeliveryPartialFailed, ActionDeliveryUnknown:
		default:
			continue
		}
		eventID := strings.Join([]string{missionKindOutbound, item.ID, plan.PlanID, attempt.ActionID, string(attempt.Status)}, ":")
		var seen int
		if err := tx.QueryRow("SELECT COUNT(*) FROM mission_ledger WHERE handoff_id='' AND event_id=?", eventID).Scan(&seen); err != nil {
			return err
		}
		if seen != 0 {
			continue
		}
		approval := "auto"
		if item.ActionPlanApproved {
			approval = missionByOwner
			if item.ApprovedByAgent {
				approval = missionByAgent
			}
		}
		entry := MissionLedgerEntry{MissionID: plan.MissionID, Kind: missionKindOutbound, CreatedAt: now.UTC(), eventID: eventID, MissionLedgerData: MissionLedgerData{
			By: missionByBridge, Via: plan.MissionVia, ItemID: item.ID, PlanID: plan.PlanID, ActionID: attempt.ActionID,
			Status: string(attempt.Status), Approval: approval, SentAt: attempt.SentAt,
		}}
		for _, action := range plan.Actions {
			if action.ActionID == attempt.ActionID {
				entry.Text = action.Content
			}
		}
		entry.bodyDigest = missionDigest(entry.Text)
		if err := insertMissionLedgerTx(context.Background(), tx, &entry); err != nil {
			return err
		}
	}
	return nil
}
