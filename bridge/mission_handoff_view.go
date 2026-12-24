package bridge

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// 交接、回合和值守在事项详情里的样子。和 mission_view.go 一样读时现算，不落库。
const (
	missionStatusPickup    = "待接手"
	missionStatusConfirm   = "待你确认"
	missionStatusUnclaimed = "已交接，未认领"
	missionStatusRunning   = "执行中"
	missionStatusAnswer    = "等待回答"
	missionStatusReview    = "待验收"
	missionStatusSilent    = "很久没有动静"

	missionMarkGrant       = "授权失效"
	missionMarkRebound     = "对话已改绑"
	missionMarkWatchPaused = "值守已暂停"
	missionMarkRunStopped  = "回合中断"
	missionMarkUntold      = "结果还没有告诉发起人"

	missionUnreadText = "有新内容，执行体还没读或者不在"
)

type MissionHandoffView struct {
	ID        string           `json:"id"`
	Ordinal   int              `json:"ordinal"`
	Open      bool             `json:"open"`
	Dir       string           `json:"dir"`
	Access    string           `json:"access"`
	ClaimedAt *time.Time       `json:"claimed_at,omitempty"`
	EndReason string           `json:"end_reason,omitempty"`
	Unread    []int64          `json:"unread,omitempty"` // 已经生效、执行体还没读到的
	Attention string           `json:"attention,omitempty"`
	Runs      []MissionRunView `json:"runs,omitempty"`
}

type MissionRunView struct {
	ID         string    `json:"id"`
	Origin     string    `json:"origin"`
	State      string    `json:"state"`
	Interim    bool      `json:"interim,omitempty"` // 结果未知只是眼下读到的，还可能变回来
	Text       string    `json:"text"`
	Recovers   string    `json:"recovers,omitempty"`
	FromSeq    int64     `json:"from_seq,omitempty"`
	ToSeq      int64     `json:"to_seq,omitempty"`
	StartedAt  time.Time `json:"started_at"`
	Outcome    string    `json:"outcome,omitempty"`
	ExitCode   *int      `json:"exit_code,omitempty"`
	DurationMS int64     `json:"duration_ms,omitempty"`
	Empty      bool      `json:"empty,omitempty"`
	Records    []int64   `json:"records,omitempty"`
}

type MissionWatchView struct {
	MissionWatch
	Text   string `json:"text,omitempty"`
	Today  int    `json:"today"`
	Streak int    `json:"streak"`
	Online bool   `json:"online"` // 有没有值守进程连着
}

type MissionPendingInstruction struct {
	Seq    int64          `json:"seq"`
	Text   string         `json:"text"`
	Reason string         `json:"reason,omitempty"`
	Basis  []MissionQuote `json:"basis,omitempty"`
	Hint   string         `json:"hint,omitempty"`
}

func missionStatus(r *MissionRecord, ledger missionLedger, handoffs []*MissionHandoff, now time.Time) string {
	if r.ArchivedAt != nil {
		return missionStatusEnded
	}
	h, waiting := openHandoff(handoffs), ledger.openConditions()
	switch {
	case len(ledger.pendingInstructions()) != 0:
		return missionStatusConfirm
	case slices.ContainsFunc(waiting, func(c *missionCondition) bool { return c.question.Expects == missionExpectsAnswer }):
		return missionStatusAnswer
	case len(waiting) != 0:
		return missionStatusWaiting
	case h == nil && len(ledger.instructions()) != 0:
		return missionStatusPickup
	case h == nil:
		return missionStatusStand
	case ledger.awaitingReview() != nil:
		return missionStatusReview
	case h.ClaimedAt.IsZero():
		return missionStatusUnclaimed
	case h.silent(now):
		return missionStatusSilent
	}
	return missionStatusRunning
}

// silent：认领过、不在等，却很久没有调用。值守进程连着的不算——它在等该起的回合。
func (h *MissionHandoff) silent(now time.Time) bool {
	return !h.ClaimedAt.IsZero() && now.Sub(h.LastCallAt) > handoffStaleAfter && now.After(h.WaitingUntil) && !h.Lease.alive(now)
}

func (v *MissionView) addHandoff(r *MissionRecord, ledger missionLedger, handoffs []*MissionHandoff, now time.Time) {
	for _, p := range ledger.pendingInstructions() {
		pending := MissionPendingInstruction{Seq: p.Seq, Text: p.Text, Reason: p.Reason, Basis: p.Basis}
		if p.Reason == "dir_busy" {
			pending.Hint = "同一个目录里还有别的事项没有交完"
		}
		v.Pending = append(v.Pending, pending)
	}
	if w := r.Watch; w != nil {
		v.Watch = &MissionWatchView{MissionWatch: *w, Text: watchPauseText(w.PauseReason)}
		v.Watch.Today, v.Watch.Streak = ledger.exchanges(now)
	}
	if len(handoffs) == 0 {
		return
	}
	h := handoffs[len(handoffs)-1]
	v.Handoff = &MissionHandoffView{ID: h.ID, Ordinal: h.Ordinal, Open: h.Open, Dir: h.Grant.Dir, Access: h.Grant.Access, EndReason: h.EndReason}
	if !h.ClaimedAt.IsZero() {
		v.Handoff.ClaimedAt = &h.ClaimedAt
	}
	online := h.Open && h.Lease.alive(now)
	if v.Watch != nil {
		v.Watch.Online = online
	}
	for _, past := range handoffs {
		for _, run := range ledger.runs(past.ID) {
			v.Handoff.Runs = append(v.Handoff.Runs, ledger.runView(past, run, now))
		}
	}
	if !h.Open {
		return
	}
	for _, e := range ledger.news(h.Delivered) {
		if e.Kind == missionKindInstruction || e.Kind == missionKindAnswer && ledger.effectiveAnswer(e) {
			v.Handoff.Unread = append(v.Handoff.Unread, e.Seq)
		}
	}
	if len(v.Handoff.Unread) != 0 && !h.ClaimedAt.IsZero() && (v.Watch == nil || !online) {
		v.Handoff.Attention = missionUnreadText
		if v.Watch != nil {
			v.Handoff.Attention += "；值守进程不在线"
		}
	}
}

func (l missionLedger) runView(h *MissionHandoff, run *missionRun, now time.Time) MissionRunView {
	state, interim := l.state(h, run, now)
	v := MissionRunView{ID: run.ID, Origin: run.Origin, State: state, Interim: interim, Text: l.runText(run), Recovers: run.Recovers,
		FromSeq: run.started.FromSeq, ToSeq: run.started.ToSeq, StartedAt: run.started.CreatedAt}
	for _, e := range run.records {
		v.Records = append(v.Records, e.Seq)
	}
	if run.ended != nil {
		v.Outcome, v.ExitCode, v.DurationMS, v.Empty = run.ended.Status, run.ended.ExitCode, run.ended.DurationMS, run.ended.Empty
	}
	return v
}

// stopHandoff 是「事项停住了」里和执行体有关的几行。
func (v *MissionView) stopHandoff(r *MissionRecord, ledger missionLedger, handoffs []*MissionHandoff, now time.Time) {
	if w := r.Watch; w != nil && w.State == watchPaused {
		v.Marks = append(v.Marks, missionMarkWatchPaused)
		text := watchPauseText(w.PauseReason)
		if w.PauseReason == watchPauseRunUnknown {
			text += "。" + ledger.whereItStopped(handoffs)
		}
		v.Stopped = append(v.Stopped, MissionStopped{Kind: missionMarkWatchPaused, Text: text})
	}
	h := openHandoff(handoffs)
	if h == nil {
		return
	}
	last := ledger.lastRun(h.ID)
	if missionStatus(r, ledger, handoffs, now) == missionStatusSilent {
		v.Stopped = append(v.Stopped, MissionStopped{Kind: missionStatusSilent, Text: "执行体很久没有调用了。" + ledger.whereItStopped(handoffs)})
	} else if last != nil && last.Origin != runOriginAttended && last.ended != nil && !ledger.accounted(last) && len(ledger.news(h.Delivered)) == 0 &&
		ledger.awaitingReview() == nil && !ledger.needsRecovery(last) && (r.Watch == nil || r.Watch.PauseReason == "") {
		how := "回合结束了"
		if last.ended.Status == runTimeout {
			how = "回合超过时限，被值守进程结束了"
		}
		v.Marks = append(v.Marks, missionMarkRunStopped)
		next := "要接着做就写一份说明，或者重新交接"
		if ledger.unverified(h.ID) {
			next = "请先核对现场，再选：我核对过了接着做、重新交接、收回"
		}
		v.Stopped = append(v.Stopped, MissionStopped{Kind: missionMarkRunStopped, Seq: last.ended.Seq,
			Text: how + "，没有交结果也没有提问。" + ledger.whereItStopped(handoffs) + next})
	}
}

// whereItStopped 说清最近一个回合取走了什么、最后留下了什么、有没有悬着的不可重复动作。
func (l missionLedger) whereItStopped(handoffs []*MissionHandoff) string {
	var last *missionRun
	for _, h := range handoffs {
		if run := l.lastRun(h.ID); run != nil {
			last = run
		}
	}
	var b strings.Builder
	switch {
	case last == nil:
		return ""
	case last.fetched == nil:
		b.WriteString("最近一个回合没有取走内容。")
	default:
		fmt.Fprintf(&b, "最近一个回合取走了台账%s，", l.fetchedRange(last))
		if n := len(last.records); n == 0 {
			b.WriteString("之后没有任何记录。")
		} else {
			b.WriteString("最后留下的是" + missionEntryText(last.records[n-1]) + "。")
		}
	}
	for _, e := range l.unresolvedEffects("") {
		fmt.Fprintf(&b, "动作 %s（%s）说了要做、没说做完，结果未知。", e.Effect, e.Text)
	}
	return b.String()
}

// stopOrigin 补上要查库才知道的两件：授权还在不在、最新的结果有没有告诉发起人。
func (v *MissionView) stopOrigin(ctx context.Context, s *Store, r *MissionRecord, ledger missionLedger, rebound bool) error {
	if len(ledger.instructions()) == 0 || r.OriginCCID == "" {
		return nil
	}
	grant, err := s.ExecutionGrant(ctx, r.OriginCCID)
	if err != nil {
		return err
	}
	if rebound {
		v.Marks = append(v.Marks, missionMarkRebound)
		v.Stopped = append(v.Stopped, MissionStopped{Kind: missionMarkRebound, Text: "这个对话已经换成了别的群或账号，说明不能再交给执行体"})
	} else if grant == nil || grant.State != grantActive {
		v.Marks = append(v.Marks, missionMarkGrant)
		v.Stopped = append(v.Stopped, MissionStopped{Kind: missionMarkGrant, Text: "这条 CC 的执行授权被撤销或挂起了，执行体不能再接着做"})
	}
	result := ledger.awaitingReview()
	if result == nil || ledger.settled(result.Seq) {
		return nil
	}
	untold, err := s.missionResultUntold(ctx, ledger, result)
	if err == nil && untold {
		v.Marks = append(v.Marks, missionMarkUntold)
		v.Stopped = append(v.Stopped, MissionStopped{Kind: missionMarkUntold, Seq: result.Seq, Round: result.RoundItemID,
			Text: "执行体交了结果，还没有告诉发起人。可以重跑那一轮、结束这件事，或者选「不用汇报」"})
	}
	return err
}

// missionResultUntold：没有发出去的对外消息，为它起的那一轮也不在处理、不在等批准。
func (s *Store) missionResultUntold(ctx context.Context, ledger missionLedger, result *MissionLedgerEntry) (bool, error) {
	for _, sent := range ledger.outbound() {
		if sent.ItemID == result.RoundItemID && sent.ItemID != "" && sent.Status == string(ActionDeliverySent) {
			return false, nil
		}
	}
	if result.RoundItemID == "" {
		return true, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return false, ErrStoreClosed
	}
	var status string
	err := s.db.db.QueryRowContext(ctx, "SELECT json_extract(data,'$.status') FROM inbox WHERE id=?", result.RoundItemID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	return !slices.Contains([]InboxStatus{StatusQueued, StatusProcessing, StatusDraft}, InboxStatus(status)), err
}
