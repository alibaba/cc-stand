package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
)

const (
	missionStatusStand   = "Stand 跟进中"
	missionStatusWaiting = "等对方"
	missionStatusEnded   = "已结束"

	missionMarkFollow             = "长期跟进"
	missionMarkNoProgress         = "很久没有进展"
	missionMarkListenStopped      = "多听已停"
	missionMarkCCMissing          = "没有归属的 CC"
	missionMarkCCPaused           = "CC 已暂停"
	missionMarkConversationPaused = "对话已暂停"

	missionUnwritten       = "还没有写"
	missionNoFeedback      = "台账里还没有对方的原话"
	missionStatusStale     = "状态可能已过期"
	missionAwaitingApprove = "awaiting_approval"

	missionFollowupsNote = "这是经过，不是说明"
	missionNotYours      = "不归你处理"

	missionViewFollowups     = 5
	missionViewFollowupRunes = 300
	missionTurnOwnLimit      = 8
	missionTurnOtherLimit    = 8
)

// MissionView 是读的时候现算的投影：状态、标记、摘要都不落库，拨时钟只改变它，不引起写入。
type MissionView struct {
	Status        string               `json:"status"`
	Marks         []string             `json:"marks,omitempty"`
	Follow        *MissionFollow       `json:"follow,omitempty"`
	Members       []MissionPerson      `json:"members,omitempty"`
	Waiting       []MissionWaiting     `json:"waiting,omitempty"`
	Stopped       []MissionStopped     `json:"stopped,omitempty"` // 「事项停住了」
	Summary       MissionSummary       `json:"summary"`
	FollowupsNote string               `json:"followups_note,omitempty"`
	Followups     []MissionLedgerEntry `json:"followups,omitempty"`
	Replies       []MissionReply       `json:"replies,omitempty"`

	// 交给执行体的那一半，见 mission_handoff_view.go。
	Pending []MissionPendingInstruction `json:"pending,omitempty"`

	// 以下只给本人。
	Handoff  *MissionHandoffView  `json:"handoff,omitempty"`
	Watch    *MissionWatchView    `json:"watch,omitempty"`
	Reserved []string             `json:"reserved,omitempty"`
	Ledger   []MissionLedgerEntry `json:"ledger,omitempty"`
}

type MissionWaiting struct {
	Seq        int64              `json:"seq"`
	WaitFor    MissionWaitFor     `json:"wait_for"`
	Text       string             `json:"text"`
	Since      time.Time          `json:"since"`
	By         string             `json:"by"`
	Expects    string             `json:"expects"`
	Candidates []MissionCandidate `json:"candidates,omitempty"`
}

type MissionCandidate struct {
	Seq     int64         `json:"seq"`
	Reason  string        `json:"reason,omitempty"`
	Text    string        `json:"text,omitempty"` // Stand 自己答的那句，没有原话可引
	Message *MissionQuote `json:"message,omitempty"`
}

type MissionStopped struct {
	Kind    string        `json:"kind"`
	Text    string        `json:"text"`
	Seq     int64         `json:"seq,omitempty"`
	Round   string        `json:"round,omitempty"`
	Message *MissionQuote `json:"message,omitempty"`
}

// MissionSummary 是当前工作摘要的六个部分。阻塞的读出来那一半和最近的实际反馈只来自台账和 Inbox。
type MissionSummary struct {
	Goal     string          `json:"goal"`
	Progress string          `json:"progress"`
	Agreed   string          `json:"agreed"`
	Blocked  MissionBlocked  `json:"blocked"`
	Next     string          `json:"next"`
	Feedback MissionFeedback `json:"feedback"`

	By        string     `json:"by,omitempty"`
	Round     string     `json:"round,omitempty"`
	LedgerSeq int64      `json:"ledger_seq,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	Stale     string     `json:"stale,omitempty"`
}

type MissionBlocked struct {
	Read    []string `json:"read"`
	Written string   `json:"written"`
}

type MissionFeedback struct {
	Text         string              `json:"text,omitempty"`
	Quotes       []MissionQuotedWord `json:"quotes,omitempty"`
	LastOutbound *MissionReply       `json:"last_outbound,omitempty"`
}

type MissionQuotedWord struct {
	Kind string `json:"kind"`
	Seq  int64  `json:"seq"`
	MissionQuote
}

// MissionReply 是关联到这件事的一条对外消息。状态以 Inbox 为准。
type MissionReply struct {
	ItemID   string     `json:"item_id"`
	PlanID   string     `json:"plan_id"`
	ActionID string     `json:"action_id"`
	Via      string     `json:"via"`
	Text     string     `json:"text"`
	Status   string     `json:"status"`
	Approval string     `json:"approval,omitempty"`
	SentAt   *time.Time `json:"sent_at,omitempty"`
	Stale    string     `json:"stale,omitempty"`
}

// MissionTurnEntry 是轮次上下文里的一件事。别的 CC 名下的只有标题、状态和发起人。
type MissionTurnEntry struct {
	ID        string         `json:"id"`
	Goal      string         `json:"goal"`
	Requester *MissionPerson `json:"requester,omitempty"`
	Status    string         `json:"status"`
	Note      string         `json:"note,omitempty"`
	Listening bool           `json:"listening,omitempty"`
	EndedAt   *time.Time     `json:"ended_at,omitempty"`
	Context   string         `json:"context,omitempty"`
	View      *MissionView   `json:"view,omitempty"`
}

// missionView 现算一件事的投影。conversationPaused 由调用方按它手里的配置给出。
func (e *Engine) missionView(ctx context.Context, m missionWithLedger, conversationPaused, rebound bool) (*MissionView, error) {
	r := &m.record
	replies, err := e.store.missionReplies(ctx, r.ID, m.ledger)
	if err != nil {
		return nil, err
	}
	v := newMissionView(r, m.ledger, m.handoffs, replies, e.store.missionNow())
	if r.ArchivedAt == nil {
		v.markOrigin(e, r, conversationPaused)
		err = v.stopOrigin(ctx, e.store, r, m.ledger, rebound)
	}
	return v, err
}

func newMissionView(r *MissionRecord, ledger missionLedger, handoffs []*MissionHandoff, replies []MissionReply, now time.Time) *MissionView {
	v := &MissionView{Status: missionStatus(r, ledger, handoffs, now), Follow: r.Follow, Members: r.Members, Replies: replies, Reserved: r.Reserved}
	_, stopped := missionListening(r, ledger, now)
	for _, c := range ledger.openConditions() {
		waiting := MissionWaiting{Seq: c.question.Seq, Text: c.question.Text, Since: c.question.CreatedAt, By: c.question.By, Expects: c.question.Expects}
		if c.question.WaitFor != nil {
			waiting.WaitFor = *c.question.WaitFor
		}
		for _, p := range c.candidates {
			waiting.Candidates = append(waiting.Candidates, MissionCandidate{Seq: p.Seq, Reason: p.Reason, Text: p.Text, Message: p.Message})
		}
		v.Waiting = append(v.Waiting, waiting)
	}
	v.addHandoff(r, ledger, handoffs, now)
	if r.ArchivedAt == nil {
		v.stop(r, ledger, stopped, missionNoProgress(r, ledger, now))
		v.stopHandoff(r, ledger, handoffs, now)
	}
	v.Summary = v.summary(r, ledger, stopped)
	for i := range ledger {
		if ledger[i].Kind == missionKindFollowup {
			v.Followups = append(v.Followups, ledger[i])
		}
	}
	if len(v.Followups) != 0 {
		v.FollowupsNote = missionFollowupsNote
	}
	return v
}

func (v *MissionView) markOrigin(e *Engine, r *MissionRecord, conversationPaused bool) {
	if r.OriginCCID != "" {
		if b, ok := e.ccBinding(r.OriginCCID); !ok {
			v.Marks = append(v.Marks, missionMarkCCMissing)
			v.Stopped = append(v.Stopped, MissionStopped{Kind: missionMarkCCMissing, Text: "来源 CC 已经删除：不再起轮次，也不再外发。可以结束这件事，或者在另一条 CC 名下新建"})
		} else if b.rule.State != CCStateActive {
			v.Marks = append(v.Marks, missionMarkCCPaused)
		}
	}
	if conversationPaused {
		v.Marks = append(v.Marks, missionMarkConversationPaused)
	}
}

func (v *MissionView) stop(r *MissionRecord, ledger missionLedger, listenStopped, noProgress bool) {
	if r.Follow != nil {
		v.Marks = append(v.Marks, missionMarkFollow)
	}
	if noProgress {
		v.Marks = append(v.Marks, missionMarkNoProgress)
		v.Stopped = append(v.Stopped, MissionStopped{Kind: missionMarkNoProgress, Seq: ledger.last().Seq,
			Text: fmt.Sprintf("%d 天没有新记录。最后一条：%s。%s", r.Follow.ReminderDays, missionEntryText(ledger.last()), v.waitingText())})
	}
	if listenStopped {
		v.Marks = append(v.Marks, missionMarkListenStopped)
		text := "已经不再多听。" + v.waitingText()
		if last := ledger.last(); last != nil {
			text = fmt.Sprintf("已经不再多听。最后一条：%s。%s", missionEntryText(last), v.waitingText())
		}
		v.Stopped = append(v.Stopped, MissionStopped{Kind: missionMarkListenStopped, Text: text + "。可以再听 7 天、开长期跟进或者结束"})
	}
	if p := ledger.endProposal(); p != nil {
		text := "Stand 提议结束这件事"
		if p.Reason != "" {
			text += "（" + p.Reason + "）"
		}
		if p.Message != nil {
			text += "，依据的是" + p.Message.Name + "的这句话：" + p.Message.Excerpt
		}
		v.Stopped = append(v.Stopped, MissionStopped{Kind: "结束提议", Text: text, Seq: p.Seq, Round: p.ByRound, Message: p.Message})
	}
}

func (v *MissionView) waitingText() string {
	if len(v.Waiting) == 0 {
		return "没有在等的条件"
	}
	lines := make([]string, 0, len(v.Waiting))
	for _, w := range v.Waiting {
		lines = append(lines, w.text())
	}
	return strings.Join(lines, "；")
}

func (w MissionWaiting) text() string {
	who := w.WaitFor.Name
	switch {
	case w.WaitFor.Who == missionWaitOwner:
		who = "本人"
	case w.WaitFor.Who == missionWaitExternal:
		who = "对话之外的事"
	case who == "":
		who = w.WaitFor.UserID
	}
	if w.Expects == missionExpectsAnswer {
		return fmt.Sprintf("执行体在等%s回答：%s（从 %s 起）", who, w.Text, w.Since.Local().Format("2006-01-02 15:04"))
	}
	return fmt.Sprintf("在等%s：%s（从 %s 起）", who, w.Text, w.Since.Local().Format("2006-01-02 15:04"))
}

func missionEntryText(entry *MissionLedgerEntry) string {
	kind := map[string]string{
		missionKindQuestion: "建等待条件", missionKindAnswer: "条件满足", missionKindAnswerRetracted: "撤回了一条回答",
		missionKindPending: "待本人确认", missionKindDismissed: "否决或撤掉", missionKindFollowup: "跟进记录",
		missionKindOutbound: "对外消息", missionKindStateChanged: "结束或重开", missionKindFollowChanged: "改长期跟进",
		missionKindMembersChanged: "改人员", missionKindBlocked: "没有发出",
		missionKindInstruction: "说明", missionKindHandoffSubmitted: "交接", missionKindHandoffClaimed: "认领", missionKindHandoffClosed: "交接结束",
		missionKindProgress: "进度", missionKindCheckpoint: "检查点", missionKindEffectIntent: "要做一个不能重来的动作", missionKindEffectDone: "动作做完了",
		missionKindResult: "交了结果", missionKindLateResult: "交接结束之后才到的结果", missionKindWatchChanged: "改值守",
		missionKindRunStarted: "回合开始", missionKindRunFetched: "回合读取", missionKindRunEnded: "回合结束",
	}[entry.Kind]
	if entry.Expects == missionExpectsAnswer {
		kind = map[string]string{missionKindQuestion: "执行体提问", missionKindAnswer: "回答"}[entry.Kind]
	}
	text := entry.Text
	if text == "" && entry.Message != nil {
		text = entry.Message.Excerpt
	}
	if text == "" {
		text = entry.Reason
	}
	line := entry.CreatedAt.Local().Format("2006-01-02 15:04") + " " + kind
	if text != "" {
		line += "「" + truncatePromptRunes(text, 80) + "」"
	}
	return line
}

func written(text string) string {
	if strings.TrimSpace(text) == "" {
		return missionUnwritten
	}
	return text
}

func (v *MissionView) summary(r *MissionRecord, ledger missionLedger, listenStopped bool) MissionSummary {
	brief := MissionWorkBrief{}
	if r.Brief != nil {
		brief = *r.Brief
	}
	s := MissionSummary{
		Goal: written(r.Goal), Progress: written(r.Progress), Agreed: written(brief.Agreed), Next: written(brief.Next),
		Blocked: MissionBlocked{Read: v.blocked(ledger, listenStopped), Written: written(brief.Blocked)},
	}
	if r.Brief != nil {
		s.By, s.Round, s.LedgerSeq, s.UpdatedAt = brief.By, brief.RoundItemID, brief.LedgerSeq, &brief.UpdatedAt
		s.Stale = missionSummaryStale(ledger, brief.LedgerSeq)
	}
	s.Feedback.Quotes = missionFeedbackQuotes(ledger)
	if len(s.Feedback.Quotes) == 0 {
		s.Feedback.Text = missionNoFeedback
	}
	for i := len(v.Replies) - 1; i >= 0; i-- {
		if v.Replies[i].Status != missionAwaitingApprove {
			s.Feedback.LastOutbound = &v.Replies[i]
			break
		}
	}
	return s
}

// blocked 是阻塞里由 bridge 读出来的一半，谁都写不进去。
func (v *MissionView) blocked(ledger missionLedger, listenStopped bool) []string {
	lines := []string{}
	for _, w := range v.Waiting {
		lines = append(lines, w.text())
		if n := len(w.Candidates); n != 0 {
			lines = append(lines, fmt.Sprintf("有 %d 句候选回答等本人确认（%s %d）", n, map[bool]string{true: "提问", false: "条件"}[w.Expects == missionExpectsAnswer], w.Seq))
		}
	}
	if n := len(v.Pending); n != 0 {
		lines = append(lines, fmt.Sprintf("%d 份说明在等本人确认", n))
	}
	if ledger.endProposal() != nil {
		lines = append(lines, "结束提议等本人定")
	}
	awaiting := 0
	for _, reply := range v.Replies {
		if reply.Status == missionAwaitingApprove {
			awaiting++
		}
	}
	if awaiting != 0 {
		lines = append(lines, fmt.Sprintf("%d 条回复在等本人批准", awaiting))
	}
	if listenStopped {
		lines = append(lines, missionMarkListenStopped)
	}
	return lines
}

// missionSummaryStale 只看摘要写下之后台账多了什么；update 自己抄的那几版不算。
func missionSummaryStale(ledger missionLedger, seq int64) string {
	answers, satisfied, instructions, results, followups, outbound := 0, 0, 0, 0, 0, 0
	for i := range ledger {
		if ledger[i].Seq <= seq {
			continue
		}
		switch {
		case ledger[i].Kind == missionKindAnswer && ledger[i].Expects == missionExpectsAnswer:
			answers++
		case ledger[i].Kind == missionKindAnswer:
			satisfied++
		case ledger[i].Kind == missionKindInstruction:
			instructions++
		case ledger[i].Kind == missionKindResult:
			results++
		case ledger[i].Kind == missionKindFollowup && ledger[i].Part == "":
			followups++
		}
	}
	for _, entry := range ledger.outbound() {
		if entry.Seq > seq {
			outbound++
		}
	}
	var added []string
	for _, part := range []struct {
		n    int
		name string
	}{{answers, "回答"}, {satisfied, "条件满足"}, {instructions, "说明"}, {results, "结果"}, {outbound, "对外消息"}, {followups, "跟进记录"}} {
		if part.n != 0 {
			added = append(added, fmt.Sprintf("%d 条%s", part.n, part.name))
		}
	}
	if len(added) == 0 {
		return ""
	}
	return "摘要可能已落后：写下之后台账又多了 " + strings.Join(added, "、")
}

// missionFeedbackQuotes 取最近的原话：满足条件的那句和跟进记录指明的那句，各取最近一条。
func missionFeedbackQuotes(ledger missionLedger) []MissionQuotedWord {
	var answer, note *MissionLedgerEntry
	for _, c := range ledger.conditions() {
		if c.answer != nil && c.answer.Message != nil && (answer == nil || c.answer.Seq > answer.Seq) {
			answer = c.answer
		}
	}
	for i := range ledger {
		if ledger[i].Kind == missionKindFollowup && ledger[i].Message != nil {
			note = &ledger[i]
		}
	}
	var quotes []MissionQuotedWord
	for _, entry := range []*MissionLedgerEntry{answer, note} {
		if entry != nil {
			quotes = append(quotes, MissionQuotedWord{Kind: entry.Kind, Seq: entry.Seq, MissionQuote: *entry.Message})
		}
	}
	slices.SortFunc(quotes, func(a, b MissionQuotedWord) int { return int(b.Seq - a.Seq) })
	return quotes
}

// missionReplies 现读 Inbox，再和台账对一遍：台账有而 Inbox 对不上的，标「状态可能已过期」。
func (s *Store) missionReplies(ctx context.Context, missionID string, ledger missionLedger) ([]MissionReply, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, ErrStoreClosed
	}
	return missionRepliesFrom(ctx, s.db.db, missionID, ledger)
}

func missionRepliesFrom(ctx context.Context, q missionQuerier, missionID string, ledger missionLedger) ([]MissionReply, error) {
	items := map[string]*InboxItem{}
	var order []string
	rows, err := q.QueryContext(ctx, `SELECT data FROM inbox WHERE json_extract(data,'$.action_plan.mission_id')=? ORDER BY json_extract(data,'$.created_at'),id`, missionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		item := &InboxItem{}
		if err := json.Unmarshal(data, item); err != nil {
			return nil, err
		}
		items[item.ID] = item
		order = append(order, item.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var replies []MissionReply
	seen := map[string]bool{}
	for _, entry := range ledger.outbound() {
		reply := MissionReply{ItemID: entry.ItemID, PlanID: entry.PlanID, ActionID: entry.ActionID, Via: entry.Via,
			Text: entry.Text, Status: entry.Status, Approval: entry.Approval, SentAt: entry.SentAt}
		seen[reply.ItemID+"\x00"+reply.PlanID+"\x00"+reply.ActionID] = true
		attempt := missionAttempt(items[entry.ItemID], entry.PlanID, entry.ActionID)
		switch {
		case attempt == nil:
			reply.Stale = missionStatusStale
		case string(attempt.Status) != entry.Status:
			reply.Status, reply.SentAt, reply.Stale = string(attempt.Status), attempt.SentAt, missionStatusStale
		}
		replies = append(replies, reply)
	}
	for _, id := range order {
		item := items[id]
		for _, action := range item.ActionPlan.Actions {
			if action.Type != ActionTypeReply || seen[id+"\x00"+item.ActionPlan.PlanID+"\x00"+action.ActionID] {
				continue
			}
			reply := MissionReply{ItemID: id, PlanID: item.ActionPlan.PlanID, ActionID: action.ActionID, Via: item.ActionPlan.MissionVia,
				Text: action.Content, Status: string(item.Status)}
			if attempt := missionAttempt(item, reply.PlanID, reply.ActionID); attempt != nil && attempt.Status != ActionDeliveryPending {
				reply.Status, reply.SentAt = string(attempt.Status), attempt.SentAt
			} else if item.Status == StatusDraft && !item.ActionPlanApproved {
				reply.Status = missionAwaitingApprove
			}
			replies = append(replies, reply)
		}
	}
	return replies, nil
}

func missionAttempt(item *InboxItem, planID, actionID string) *ActionAttempt {
	if item == nil {
		return nil
	}
	for i := range item.ActionAttempts {
		if item.ActionAttempts[i].PlanID == planID && item.ActionAttempts[i].ActionID == actionID {
			return &item.ActionAttempts[i]
		}
	}
	return nil
}

// forStand 是带给 Stand 的那一份：没有完整台账，条数和篇幅有限，也不带平台的 Agent 代发标识——
// 那个标识 4.0 不进轮次输入。
func (v *MissionView) forStand() *MissionView {
	c := *v
	c.Ledger, c.Handoff, c.Watch, c.Reserved = nil, nil, nil, nil
	if n := len(c.Followups); n > missionViewFollowups {
		c.Followups = c.Followups[n-missionViewFollowups:]
	}
	c.Followups = slices.Clone(c.Followups)
	for i := range c.Followups {
		c.Followups[i].Text = truncatePromptRunes(c.Followups[i].Text, missionViewFollowupRunes)
		c.Followups[i].Message = c.Followups[i].Message.withoutAgentSent()
	}
	c.Waiting = slices.Clone(c.Waiting)
	for i := range c.Waiting {
		c.Waiting[i].Candidates = slices.Clone(c.Waiting[i].Candidates)
		for j := range c.Waiting[i].Candidates {
			c.Waiting[i].Candidates[j].Message = c.Waiting[i].Candidates[j].Message.withoutAgentSent()
		}
	}
	c.Pending = slices.Clone(c.Pending)
	for i := range c.Pending {
		c.Pending[i].Text, c.Pending[i].Basis = truncatePromptRunes(c.Pending[i].Text, missionViewFollowupRunes), nil
	}
	// 值守的事不给 Stand 看：它不该因为开着值守就换一种说法。
	c.Marks = slices.DeleteFunc(slices.Clone(c.Marks), func(mark string) bool { return mark == missionMarkWatchPaused })
	c.Stopped = slices.DeleteFunc(slices.Clone(c.Stopped), func(s MissionStopped) bool { return s.Kind == missionMarkWatchPaused })
	for i := range c.Stopped {
		c.Stopped[i].Message = c.Stopped[i].Message.withoutAgentSent()
	}
	c.Summary.Feedback.Quotes = slices.Clone(c.Summary.Feedback.Quotes)
	for i := range c.Summary.Feedback.Quotes {
		c.Summary.Feedback.Quotes[i].AgentSent = platformapi.AgentSentUnknown
	}
	if n := len(c.Replies); n > missionViewFollowups {
		c.Replies = c.Replies[n-missionViewFollowups:]
	}
	c.Replies = slices.Clone(c.Replies)
	for i := range c.Replies {
		c.Replies[i].Text = truncatePromptRunes(c.Replies[i].Text, missionViewFollowupRunes)
	}
	return &c
}

// clean 过一遍进提示的文字：标题、背景、跟进记录和引用原话都来自轮次之外。
func (m *MissionTurnEntry) clean(clean func(string) string) {
	m.Goal, m.Context = clean(m.Goal), clean(m.Context)
	if m.Requester != nil {
		m.Requester = &MissionPerson{UserID: m.Requester.UserID, Name: clean(m.Requester.Name)}
	}
	if m.View == nil {
		return
	}
	v := *m.View
	m.View = &v
	quote := func(q *MissionQuote) *MissionQuote {
		if q == nil {
			return nil
		}
		c := *q
		c.Name, c.Excerpt = clean(c.Name), clean(c.Excerpt)
		return &c
	}
	v.Members = slices.Clone(v.Members)
	for i := range v.Members {
		v.Members[i].Name = clean(v.Members[i].Name)
	}
	v.Waiting = slices.Clone(v.Waiting)
	for i := range v.Waiting {
		w := &v.Waiting[i]
		w.Text, w.WaitFor.Name, w.Candidates = clean(w.Text), clean(w.WaitFor.Name), slices.Clone(w.Candidates)
		for j := range w.Candidates {
			w.Candidates[j].Text, w.Candidates[j].Message = clean(w.Candidates[j].Text), quote(w.Candidates[j].Message)
		}
	}
	v.Pending = slices.Clone(v.Pending)
	for i := range v.Pending {
		v.Pending[i].Text = clean(v.Pending[i].Text)
	}
	v.Stopped = slices.Clone(v.Stopped)
	for i := range v.Stopped {
		v.Stopped[i].Text, v.Stopped[i].Message = clean(v.Stopped[i].Text), quote(v.Stopped[i].Message)
	}
	v.Followups = slices.Clone(v.Followups)
	for i := range v.Followups {
		v.Followups[i].Text, v.Followups[i].Message = clean(v.Followups[i].Text), quote(v.Followups[i].Message)
	}
	v.Replies = slices.Clone(v.Replies)
	for i := range v.Replies {
		v.Replies[i].Text = clean(v.Replies[i].Text)
	}
	s := &v.Summary
	s.Goal, s.Progress, s.Agreed, s.Next, s.Blocked.Written = clean(s.Goal), clean(s.Progress), clean(s.Agreed), clean(s.Next), clean(s.Blocked.Written)
	s.Blocked.Read = slices.Clone(s.Blocked.Read)
	for i := range s.Blocked.Read {
		s.Blocked.Read[i] = clean(s.Blocked.Read[i])
	}
	s.Feedback.Quotes = slices.Clone(s.Feedback.Quotes)
	for i := range s.Feedback.Quotes {
		s.Feedback.Quotes[i].Name, s.Feedback.Quotes[i].Excerpt = clean(s.Feedback.Quotes[i].Name), clean(s.Feedback.Quotes[i].Excerpt)
	}
	if s.Feedback.LastOutbound != nil {
		last := *s.Feedback.LastOutbound
		last.Text = clean(truncatePromptRunes(last.Text, missionViewFollowupRunes))
		s.Feedback.LastOutbound = &last
	}
}

func (q *MissionQuote) withoutAgentSent() *MissionQuote {
	if q == nil {
		return nil
	}
	c := *q
	c.AgentSent = platformapi.AgentSentUnknown
	return &c
}

// missionForReader 按谁在读裁剪一条记录：本人看全部；来源 CC 的轮次看得到新字段；同一对话里别的
// CC 只看到标题、状态和发起人；别的对话的参与者只看到原有字段。
func missionForReader(r MissionRecord, subID, ccID string, owner bool) (MissionRecord, bool) {
	r = publicMissionRecord(r)
	if !owner {
		r.Watch, r.Reserved = nil, nil
	}
	if owner || r.OriginCCID == "" || r.OriginSubscriptionID == subID && r.OriginCCID == ccID {
		return r, owner || r.OriginCCID != ""
	}
	requester := r.Requester
	r.Requester, r.Follow, r.Members, r.Brief = nil, nil, nil, nil
	if r.OriginSubscriptionID != subID {
		return r, false
	}
	shown := MissionRecord{ID: r.ID, OriginSubscriptionID: subID, OriginCCID: r.OriginCCID, Goal: r.Goal,
		Participants: r.Participants, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, ArchivedAt: r.ArchivedAt}
	if requester != nil {
		shown.Requester = &MissionRequester{MissionPerson: requester.MissionPerson}
	}
	return shown, false
}

// missionTurnEntries 是这一轮带给 Stand 的事项清单：这条 CC 名下的带全，别的 CC 名下的只有标题、状态和
// 发起人；多听轮次只带所听的那几件；普通轮次另带最近 7 天结束的，好让 Stand 判断要不要重新打开。
func (e *Engine) missionTurnEntries(ctx context.Context, subID, endpoint string, item *InboxItem) (entries []MissionTurnEntry, truncated bool, err error) {
	if item == nil || item.CCID == "" {
		return nil, false, nil
	}
	now, scope := e.store.missionNow(), item.missionScope()
	all, err := e.store.conversationMissions(ctx, subID, now.Add(-missionListenWindow))
	if err != nil {
		return nil, true, err
	}
	own, other := 0, 0
	for i := range all {
		r := &all[i].record
		if r.OriginCCID == "" || r.Endpoints[subID] != endpoint || scope != nil && !slices.Contains(scope, r.ID) {
			continue
		}
		entry := MissionTurnEntry{ID: r.ID, Goal: truncatePromptRunes(r.Goal, 1200), Status: missionStatus(r, all[i].ledger, all[i].handoffs, now), EndedAt: r.ArchivedAt, Listening: item.Listen != nil}
		if r.Requester != nil {
			person := r.Requester.MissionPerson
			entry.Requester = &person
		}
		switch {
		case r.OriginCCID != item.CCID:
			if other++; other > missionTurnOtherLimit {
				truncated = true
				continue
			}
			entry.Note = missionNotYours
		case r.ArchivedAt != nil:
			entry.Note = "已经结束；对方又提起时可以用 mission reopen 重新打开"
		default:
			if own++; own > missionTurnOwnLimit {
				truncated = true
				continue
			}
			view, err := e.missionView(ctx, all[i], false, false)
			if err != nil {
				return nil, true, err
			}
			entry.Context, entry.View = truncatePromptRunes(r.Context, 1200), view.forStand()
		}
		entries = append(entries, entry)
	}
	return entries, truncated, nil
}

func (e *Engine) missionDetailView(ctx context.Context, r *MissionRecord, owner bool) (*MissionView, error) {
	m, err := e.store.missionWithLedger(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	sub, ok := e.subscriptionWithConfigLockHeld(r.OriginSubscriptionID)
	view, err := e.missionView(ctx, m, !ok || !sub.IsEnabled(), !ok || m.record.Endpoints[sub.ID] != missionEndpointRef(sub))
	if err != nil {
		return nil, err
	}
	if !owner {
		return view.forStand(), nil
	}
	view.Ledger = m.ledger
	return view, nil
}

func (e *Engine) addMissionTurnEntries(ctx context.Context, result *MissionTurnContext, subID, endpoint string, item *InboxItem) {
	entries, truncated, err := e.missionTurnEntries(ctx, subID, endpoint, item)
	if err != nil && !errors.Is(err, ErrStoreClosed) {
		slog.Error("mission: read turn context", "subscription", subID, "error", err)
	}
	result.Missions, result.Truncated = entries, result.Truncated || truncated
	if item == nil || item.MissionEvent == nil {
		return
	}
	mission, err := e.store.missionWithLedger(ctx, item.MissionEvent.MissionID)
	if err != nil {
		slog.Error("mission: read executor report", "mission", item.MissionEvent.MissionID, "error", err)
		return
	}
	result.Event = mission.missionEventInput(item.MissionEvent)
}
