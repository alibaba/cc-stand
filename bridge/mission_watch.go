package bridge

import (
	"errors"
	"slices"
	"strings"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
)

// 值守：本人允许这件事在交接之后，不经他每次动手就起下一个回合。开关在这件事上，次数从台账现算。
const (
	watchOn     = "on"
	watchPaused = "paused"

	watchPauseDailyBudget  = "daily_budget"
	watchPauseNoHuman      = "no_human"
	watchPauseEmptyRuns    = "empty_runs"
	watchPauseRunUnknown   = "run_unknown"
	watchPauseHandoffEnded = "handoff_ended"
	watchPauseNoOutbound   = "no_outbound"

	watchDefaultDaily  = 12
	watchDefaultStreak = 3
	watchEmptyRunLimit = 2

	exchangeHuman = "human"
	exchangeAgent = "agent"
)

type MissionWatch struct {
	State       string    `json:"state"`
	DailyLimit  int       `json:"daily_limit"`
	StreakLimit int       `json:"streak_limit"`
	PauseReason string    `json:"pause_reason,omitempty"`
	OpenedAt    time.Time `json:"opened_at"`
}

// holdsRuns：暂停着也照样起回合，只要内容是本人确认过的；这三种原因除外。
func (w *MissionWatch) holdsRuns() bool {
	return w.PauseReason == watchPauseRunUnknown || w.endsProcess()
}

// endsProcess：这两种原因下值守进程要退出，本人恢复之后要重新起。
func (w *MissionWatch) endsProcess() bool {
	return w.PauseReason == watchPauseEmptyRuns || w.PauseReason == watchPauseHandoffEnded
}

func watchPauseText(reason string) string {
	return map[string]string{
		watchPauseDailyBudget:  "今天的自动来回用完了，要你看过再恢复",
		watchPauseNoHuman:      "连续几个来回都没有真人参与，要你看过再恢复",
		watchPauseEmptyRuns:    "连续两个回合什么都没有留下，值守进程已经停了。看一下启动命令和回合时限，再重新起值守",
		watchPauseRunUnknown:   "一个回合断在不能重做的动作上，或者补起一次还是断了。请先核对现场，再选：我核对过了接着做、重新交接、收回",
		watchPauseHandoffEnded: "交接已经结束，值守跟着停了",
		watchPauseNoOutbound:   "这个对话现在不能外发，值守先停着",
	}[reason]
}

func (m *missionTx) watchChanged(data MissionLedgerData) error {
	if w := m.record.Watch; w != nil {
		c := *w
		data.Watch, data.State = &c, c.State
	} else {
		data.State = "off"
	}
	if data.By == "" {
		data.By = missionByBridge
	}
	m.touch()
	_, err := m.append(missionKindWatchChanged, "", data)
	return err
}

func (m *missionTx) pauseWatch(reason string) error {
	w := m.record.Watch
	if w == nil || w.State == watchPaused && w.PauseReason == reason {
		return nil
	}
	w.State, w.PauseReason = watchPaused, reason
	m.paused = reason
	return m.watchChanged(MissionLedgerData{Change: "paused", Reason: reason})
}

// watchHandoffClosed：交接结束对值守的影响。重新交接是本人定的，值守照旧。
func (m *missionTx) watchHandoffClosed(reason string) error {
	w := m.record.Watch
	if w == nil {
		return nil
	}
	switch reason {
	case handoffDone, handoffCancelled:
		m.record.Watch = nil
		return m.watchChanged(MissionLedgerData{Change: "off", Reason: reason})
	case handoffReplaced:
		if w.State != watchPaused || w.PauseReason != watchPauseRunUnknown {
			return nil
		}
		w.State, w.PauseReason = watchOn, ""
		return m.watchChanged(MissionLedgerData{Change: "resumed", Reason: reason})
	default:
		return m.pauseWatch(watchPauseHandoffEnded)
	}
}

// outboundRefused：对话停用了，或者来源 CC 的边界不许回复。
func (m *missionTx) outboundRefused() (bool, error) {
	if m.noSend {
		return true, nil
	}
	rule, ok, err := getCCTx(m.tx, m.record.OriginCCID)
	return !ok || !rule.allows(ActionTypeReply), err
}

func (m *missionTx) checkOutbound() error {
	if w := m.record.Watch; w == nil || w.State != watchOn {
		return nil
	}
	refused, err := m.outboundRefused()
	if err != nil || !refused {
		return err
	}
	return m.pauseWatch(watchPauseNoOutbound)
}

func (l missionLedger) lastWatchChange(changes ...string) *MissionLedgerEntry {
	for i := len(l) - 1; i >= 0; i-- {
		if l[i].Kind == missionKindWatchChanged && slices.Contains(changes, l[i].Change) {
			return &l[i]
		}
	}
	return nil
}

// watchResumedAt 是本人最近一次开启、恢复或核对的那一条：各种次数从它之后重新数。
func (l missionLedger) watchResumedAt() int64 {
	if e := l.lastWatchChange("on", "resumed", "verified"); e != nil {
		return e.Seq
	}
	return 0
}

// exchanges 现数两个数：今天的自动来回，和最近一次真人参与之后连续的没有真人的来回。
func (l missionLedger) exchanges(now time.Time) (today, streak int) {
	resumed := l.watchResumedAt()
	day := now.Local().Format(time.DateOnly)
	for i := range l {
		e := &l[i]
		if e.Seq <= resumed {
			continue
		}
		if e.Exchange != "" && e.CreatedAt.Local().Format(time.DateOnly) == day {
			today++
		}
		switch {
		case e.Exchange == exchangeAgent:
			streak++
		case e.Exchange == exchangeHuman || e.ownerHandled():
			streak = 0
		}
	}
	return today, streak
}

// ownerHandled：本人经手过的记录——他确认或写的说明、作的答、点的满足、写的跟进记录、批准后发出的消息。
func (e *MissionLedgerEntry) ownerHandled() bool {
	switch e.Kind {
	case missionKindInstruction, missionKindAnswer, missionKindFollowup:
		return e.By == missionByOwner
	case missionKindOutbound:
		return e.Approval == missionByOwner
	}
	return false
}

// needsApproval：多听引出的内容还没有经过本人的手，之后这件事的回复一律等批准，不看 CC 的发送设置。
func (l missionLedger) needsApproval() bool {
	pending := false
	for i := range l {
		e := &l[i]
		if e.ownerHandled() {
			pending = false
		} else if e.Listening && e.By == missionByStand && (e.Kind == missionKindAnswer || e.Kind == missionKindInstruction) {
			pending = true
		}
	}
	return pending
}

// admit 在值守开着时给一次自动来回过预算，和写台账在同一次提交里。返回不放行的原因。
func (m *missionTx) admit(data *MissionLedgerData, human bool) (string, error) {
	w := m.record.Watch
	if w == nil {
		return "", nil
	}
	if w.State == watchPaused {
		return "watch_paused", nil
	}
	today, streak := m.ledger.exchanges(m.now)
	switch {
	case today >= w.DailyLimit:
		return watchPauseDailyBudget, m.pauseWatch(watchPauseDailyBudget)
	case human:
		data.Exchange = exchangeHuman
	case streak >= w.StreakLimit:
		return watchPauseNoHuman, m.pauseWatch(watchPauseNoHuman)
	default:
		data.Exchange = exchangeAgent
	}
	return "", nil
}

func (c *missionChange) exchange(data *MissionLedgerData) (string, error) {
	return c.admit(data, missionRoundHuman(c.record, c.item))
}

// missionRoundHuman：引发这一轮的新消息里，有没有发起人自己发的、平台标明不是 Agent 代发的。没有标明不算。
func missionRoundHuman(r *MissionRecord, item *InboxItem) bool {
	return slices.ContainsFunc(missionTriggerMessages(item), func(m platformapi.Message) bool {
		return m.AgentSent == platformapi.AgentSentNo && r.requesterIs(strings.TrimSpace(m.SenderUserID))
	})
}

// watch 是本人对值守的操作。
func (c *missionChange) watch(req MissionRecordRequest) (*MissionCommandResult, error) {
	w := c.record.Watch
	data := MissionLedgerData{By: missionByOwner, Change: req.Change}
	switch req.Change {
	case "off":
		if w == nil {
			return &MissionCommandResult{Status: "unchanged"}, nil
		}
		c.record.Watch = nil
	case "on", "resume":
		if (req.Change == "on") != (w == nil) {
			return nil, errors.New("invalid watch change")
		}
		if req.Change == "resume" && w.State != watchPaused {
			return &MissionCommandResult{Status: "unchanged"}, nil
		}
		if h := openHandoff(c.handoffs); w != nil && w.PauseReason == watchPauseRunUnknown || h != nil && c.ledger.openRun(h.ID) == nil && c.ledger.unverified(h.ID) {
			return nil, errors.New("verify_required")
		}
		if err := c.watchConditions(req.Reviewed); err != nil {
			return nil, err
		}
		if w == nil {
			w = &MissionWatch{DailyLimit: watchDefaultDaily, StreakLimit: watchDefaultStreak, OpenedAt: c.now.UTC()}
			data.Reviewed = req.Reviewed
		} else {
			data.Change = "resumed"
		}
		w.State, w.PauseReason = watchOn, ""
		if err := w.limits(req); err != nil {
			return nil, err
		}
		c.record.Watch = w
		if req.Reserved != nil {
			c.record.Reserved = req.Reserved
		}
	case "verified":
		h := openHandoff(c.handoffs)
		if h == nil {
			return nil, errors.New("handoff_required")
		}
		if (w == nil || w.PauseReason != watchPauseRunUnknown) && !c.ledger.unverified(h.ID) {
			return nil, errors.New("nothing_to_verify")
		}
		if w != nil && w.PauseReason == watchPauseRunUnknown {
			w.State, w.PauseReason = watchOn, ""
		}
	case "limits":
		if w == nil {
			return nil, errors.New("watch_off")
		}
		if err := w.limits(req); err != nil {
			return nil, err
		}
	case "reserved":
		c.record.Reserved = req.Reserved
	default:
		return nil, errors.New("invalid watch change")
	}
	if err := c.watchChanged(data); err != nil {
		return nil, err
	}
	return &MissionCommandResult{Seq: c.ledger.seq(), Status: c.ledger.last().State}, nil
}

func (w *MissionWatch) limits(req MissionRecordRequest) error {
	if req.DailyLimit < 0 || req.DailyLimit > 1000 || req.StreakLimit < 0 || req.StreakLimit > 1000 {
		return errors.New("invalid watch limits")
	}
	if req.DailyLimit != 0 {
		w.DailyLimit = req.DailyLimit
	}
	if req.StreakLimit != 0 {
		w.StreakLimit = req.StreakLimit
	}
	return nil
}

// watchConditions 是开值守要满足的几条：授权在用、有本人看过的说明、有没结束的交接、对话发得出去。
func (c *missionChange) watchConditions(reviewed []int64) error {
	if _, refused, err := c.grant(); err != nil || refused != "" {
		return errors.Join(err, refusal(refused))
	}
	instructions := c.ledger.instructions()
	if len(instructions) == 0 {
		return errors.New("instruction_required")
	}
	for _, entry := range c.ledger {
		if entry.Kind == missionKindWatchChanged {
			reviewed = append(slices.Clone(reviewed), entry.Reviewed...)
		}
	}
	for _, i := range instructions {
		if i.EffectiveBy != effectiveByOwner && !slices.Contains(reviewed, i.Seq) {
			return errors.New("instructions_unreviewed")
		}
	}
	if openHandoff(c.handoffs) == nil {
		return errors.New("handoff_required")
	}
	if refused, err := c.outboundRefused(); err != nil {
		return err
	} else if refused {
		return errors.New("no_outbound")
	}
	return nil
}

func refusal(reason string) error {
	if reason == "" {
		return nil
	}
	return errors.New(reason)
}
