package mission

import (
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// 长期跟进、等待条件、结束提议和当前工作摘要。现状都从台账折出来，读的时候算：
// 过了多久只改变读到的样子，不写任何东西。摘要只给人和 Agent 读，这里没有一处判断看它写了什么。

const (
	listenWindow        = 7 * 24 * time.Hour // 没开长期跟进的事，这么久没有新记录就不再多听
	defaultReminderDays = 7
	maxReminderDays     = 365
	maxMembers          = 5
	maxPersonRunes      = 100
	maxStandWaits       = 3
	maxBriefRunes       = 1000
	maxNoteRunes        = 4000
	recentNotes         = 5
)

var (
	ErrFollowDays      = errors.New("invalid reminder days")
	ErrUserIDRequired  = errors.New("user_id_required")
	ErrTooManyMembers  = errors.New("too_many_members")
	ErrInvalidWaitFor  = errors.New("invalid wait_for")
	ErrNoRequester     = errors.New("requester_missing")
	ErrMemberNotFound  = errors.New("member_not_found")
	ErrTooManyWaits    = errors.New("throttled")
	ErrWaitNotFound    = errors.New("condition_not_found")
	ErrWaitNotOwn      = errors.New("condition_not_own")
	ErrProposalSettled = errors.New("proposal_settled")
	ErrTextRequired    = errors.New("text is required")
	ErrTextTooLong     = errors.New("text is too long")
	ErrBriefTooLong    = errors.New("mission brief is too long")
)

// Person 是平台上的一个人。只有显示名、没有稳定用户 ID 的不算。
type Person struct {
	UserID string `json:"user_id,omitempty"`
	Name   string `json:"name,omitempty"`
}

// Clean 去掉首尾空白，截短名字。
func (p Person) Clean() (Person, error) {
	p.UserID, p.Name = strings.TrimSpace(p.UserID), strings.TrimSpace(p.Name)
	if p.UserID == "" {
		return p, ErrUserIDRequired
	}
	if runes := []rune(p.Name); len(runes) > maxPersonRunes {
		p.Name = string(runes[:maxPersonRunes])
	}
	return p, nil
}

// Quote 是抄进台账的一条群消息：引用内容，不是指令。
type Quote struct {
	MessageID string `json:"message_id,omitempty"`
	UserID    string `json:"user_id,omitempty"`
	Name      string `json:"name,omitempty"`
	SentAt    string `json:"sent_at,omitempty"`
	AgentSent string `json:"agent_sent,omitempty"` // 平台标的是不是 Agent 代发：yes、no，没有标明为空
	Self      bool   `json:"self,omitempty"`       // 本人账号发的
	Text      string `json:"text,omitempty"`
}

// Follow 是长期跟进，只有本人能开、能关、能改。
type Follow struct {
	Since        time.Time `json:"since"`
	ReminderDays int       `json:"reminder_days"` // 这么多天没有新记录就提醒本人
}

// NextFollow 算出拨了开关之后的样子；changed 为 false 表示和现在一样。days 为 0 取默认值。
func NextFollow(current *Follow, on bool, days int, now time.Time) (next *Follow, changed bool, err error) {
	if !on {
		return nil, current != nil, nil
	}
	if days == 0 {
		days = defaultReminderDays
	}
	if days < 1 || days > maxReminderDays {
		return current, false, ErrFollowDays
	}
	if current == nil {
		return &Follow{Since: now, ReminderDays: days}, true, nil
	}
	return &Follow{Since: current.Since, ReminderDays: days}, current.ReminderDays != days, nil
}

// AddMember 把一个人加进关注成员。名单只决定听谁，不给任何人执行上的权限。
func AddMember(members []Person, p Person) (next []Person, changed bool, err error) {
	if slices.ContainsFunc(members, func(m Person) bool { return m.UserID == p.UserID }) {
		return members, false, nil
	}
	if len(members) >= maxMembers {
		return members, false, ErrTooManyMembers
	}
	return append(slices.Clone(members), p), true, nil
}

// RemoveMember 把一个人移出关注成员，返回名单里原来记的那个人；不在名单里的返回 nil。
func RemoveMember(members []Person, userID string) (next []Person, removed *Person) {
	i := slices.IndexFunc(members, func(m Person) bool { return m.UserID == userID })
	if i < 0 {
		return members, nil
	}
	p := members[i]
	return slices.Delete(slices.Clone(members), i, i+1), &p
}

// Brief 是当前工作摘要里由人写的三部分，和这一版是谁、什么时候写的。
type Brief struct {
	Agreed  string `json:"agreed,omitempty"`  // 最新共识
	Blocked string `json:"blocked,omitempty"` // 阻塞的一句话
	Next    string `json:"next,omitempty"`    // 下一步

	By        string    `json:"by"`
	ByRound   string    `json:"by_round,omitempty"`
	StandID   string    `json:"stand_id,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
	LedgerSeq int64     `json:"ledger_seq"` // 写的时候台账到了第几条
}

// CheckBrief 查摘要里要写的一部分有没有超长。
func CheckBrief(text *string) error {
	if text != nil && utf8.RuneCountInString(*text) > maxBriefRunes {
		return ErrBriefTooLong
	}
	return nil
}

// CheckNote 查一条跟进记录的正文。本人可以不写正文：表示看过了，提醒和多听从这时重新算。
func CheckNote(text string, owner bool) error {
	if text == "" && !owner {
		return ErrTextRequired
	}
	if utf8.RuneCountInString(text) > maxNoteRunes {
		return ErrTextTooLong
	}
	return nil
}

// 等谁。
const (
	WaitRequester = "requester" // 发起人
	WaitMember    = "member"    // 某一个关注成员
	WaitOwner     = "owner"     // 本人
	WaitExternal  = "external"  // 对话之外的事，只能由本人点满足
)

// WaitFor 是一条等待条件在等谁。
type WaitFor struct {
	Who string `json:"who"`
	Person
}

// Resolve 对着事项核实等的是谁。成员用用户 ID 或名字指明，要恰好对上一个；其他几种不带人，
// 发起人以后换了，等的就是换过的那位。
func (w WaitFor) Resolve(hasRequester bool, members []Person) (WaitFor, error) {
	switch w.Who {
	case WaitRequester:
		if !hasRequester {
			return w, ErrNoRequester
		}
	case WaitOwner, WaitExternal:
	case WaitMember:
		var found []Person
		for _, m := range members {
			if id := strings.TrimSpace(w.UserID); id != "" && m.UserID == id || id == "" && m.Name != "" && m.Name == strings.TrimSpace(w.Name) {
				found = append(found, m)
			}
		}
		if len(found) != 1 {
			return w, ErrMemberNotFound
		}
		return WaitFor{Who: w.Who, Person: found[0]}, nil
	default:
		return w, ErrInvalidWaitFor
	}
	return WaitFor{Who: w.Who}, nil
}

// Ledger 是一件事的台账，按序号从小到大。
type Ledger []Entry

func (l Ledger) last() *Entry {
	if len(l) == 0 {
		return nil
	}
	return &l[len(l)-1]
}

// Event 找带着同一个标识的那条；标识为空或者没有时返回 nil。
func (l Ledger) Event(id string) *Entry {
	if i := slices.IndexFunc(l, func(e Entry) bool { return id != "" && e.EventID == id }); i >= 0 {
		return &l[i]
	}
	return nil
}

// open 折出还没了结的等待条件和结束提议。结束或重新打开都让旧的提议作废，等待条件不受影响，也不会过期。
func (l Ledger) open() (waits []Entry, proposal *Entry) {
	for i := range l {
		switch e := l[i]; e.Kind {
		case KindQuestion:
			if e.Expects == ExpectsCondition {
				waits = append(waits, e)
			}
		case KindPending:
			if e.Purpose == PurposeEnd {
				proposal = &l[i]
			}
		case KindDismissed:
			waits = slices.DeleteFunc(waits, func(w Entry) bool { return w.Seq == e.Ref })
			if proposal != nil && proposal.Seq == e.Ref {
				proposal = nil
			}
		case KindStateChanged:
			proposal = nil
		}
	}
	return waits, proposal
}

// Waiting 报告第 seq 条等待条件还在不在等。
func (l Ledger) Waiting(seq int64) bool {
	waits, _ := l.open()
	return slices.ContainsFunc(waits, func(w Entry) bool { return w.Seq == seq })
}

// EndProposal 是还没处理的结束提议，没有就是 nil。
func (l Ledger) EndProposal() *Entry {
	_, proposal := l.open()
	return proposal
}

// CheckExpect 判断还能不能再建一条等待条件。上限只管 Stand 建的，本人建的不占数。
func (l Ledger) CheckExpect(by string) error {
	waits, _ := l.open()
	n := 0
	for _, w := range waits {
		if w.By == ByStand {
			n++
		}
	}
	if by == ByStand && n >= maxStandWaits {
		return ErrTooManyWaits
	}
	return nil
}

// CheckDrop 判断 by 能不能撤第 seq 条等待条件：Stand 只能撤 Stand 建的，本人都能撤。
func (l Ledger) CheckDrop(seq int64, by string) error {
	i := slices.IndexFunc(l, func(e Entry) bool { return e.Seq == seq && e.Kind == KindQuestion && e.Expects == ExpectsCondition })
	if i < 0 {
		return ErrWaitNotFound
	}
	if by == ByStand && l[i].By != ByStand {
		return ErrWaitNotOwn
	}
	return nil
}

// Listening 判断这件事还在不在多听的范围里：开着长期跟进一直听；没开的，有没满足的等待条件，并且最近
// 有过新记录才听。stopped 表示本来该听、太久没有新记录停了。没有 @ 的消息现在还没有谁去听，眼下只用它算停没停。
// 事项结束没有、来源 CC 能不能接着办由调用方另查。
func (l Ledger) Listening(follow *Follow, now time.Time) (listening, stopped bool) {
	if follow != nil {
		return true, false
	}
	if waits, _ := l.open(); len(waits) == 0 {
		return false, false
	}
	recent := now.Sub(l.last().CreatedAt) <= listenWindow
	return recent, !recent
}

func (l Ledger) noProgress(follow *Follow, now time.Time) bool {
	if follow == nil {
		return false
	}
	since := follow.Since
	if last := l.last(); last != nil {
		since = last.CreatedAt
	}
	return now.Sub(since) > time.Duration(follow.ReminderDays)*24*time.Hour
}

// Status 是一件事此刻的状态。
type Status string

const (
	StatusFollowing Status = "following" // Stand 跟进中
	StatusWaiting   Status = "waiting"   // 等对方
	StatusEnded     Status = "ended"     // 已结束
)

// 一件事停住了、要本人看一眼的原因。
const (
	StopNoProgress    = "no_progress"    // 开着长期跟进，超过提醒天数没有新记录
	StopListenStopped = "listen_stopped" // 没开长期跟进，还有等待条件，太久没有新记录，不再多听
	StopEndProposed   = "end_proposed"   // Stand 提议结束
)

// Stop 是停住的一个原因。Entry 是它的依据：最后一条记录，或者那条提议。
type Stop struct {
	Reason string `json:"reason"`
	Entry  *Entry `json:"entry,omitempty"`
}

// Wait 是一条还没满足的等待条件：等谁、等什么、从什么时候等起。
type Wait struct {
	Seq int64 `json:"seq"`
	WaitFor
	Text  string    `json:"text"`
	Since time.Time `json:"since"`
	By    string    `json:"by"`
}

// Feedback 是对方最近一次实际说的话，只抄台账里的原话。
type Feedback struct {
	Seq     int64 `json:"seq"`
	Message Quote `json:"message"`
}

// Facts 是折现状要的、台账之外的事实。
type Facts struct {
	Ended      bool
	Follow     *Follow
	Active     bool  // 来源 CC 此刻由确认过的 Stand 负责
	Summarized bool  // 写过摘要
	SummarySeq int64 // 摘要写到台账第几条为止
}

// Work 是一件事此刻的样子，全部现算，谁也写不进来。
type Work struct {
	Status   Status       `json:"status"`
	Waiting  []Wait       `json:"waiting,omitempty"`
	Stopped  []Stop       `json:"stopped,omitempty"`
	Feedback *Feedback    `json:"feedback,omitempty"`
	Behind   map[Kind]int `json:"behind,omitempty"` // 摘要写下之后台账多了几条什么，有就是可能已落后
	Recent   []Entry      `json:"recent,omitempty"` // 最近几条跟进记录，是经过，不是说明
}

func (e Entry) note() bool { return e.Kind == KindFollowup && e.Part == "" && e.Text != "" }

// Work 把台账折成此刻的样子。
func (l Ledger) Work(f Facts, now time.Time) Work {
	w := Work{Status: StatusEnded}
	if !f.Ended {
		waits, proposal := l.open()
		w.Status = StatusFollowing
		for _, e := range waits {
			w.Status = StatusWaiting
			wait := Wait{Seq: e.Seq, Text: e.Text, Since: e.CreatedAt, By: e.By}
			if e.WaitFor != nil {
				wait.WaitFor = *e.WaitFor
			}
			w.Waiting = append(w.Waiting, wait)
		}
		if l.noProgress(f.Follow, now) {
			w.Stopped = append(w.Stopped, Stop{StopNoProgress, l.last()})
		}
		if _, stopped := l.Listening(f.Follow, now); stopped && f.Active {
			w.Stopped = append(w.Stopped, Stop{StopListenStopped, l.last()})
		}
		if proposal != nil {
			w.Stopped = append(w.Stopped, Stop{StopEndProposed, proposal})
		}
	}
	for _, e := range l {
		if e.Kind == KindFollowup && e.Message != nil && !e.Message.Self && e.Message.Text != "" {
			w.Feedback = &Feedback{Seq: e.Seq, Message: *e.Message}
		}
		if !e.note() {
			continue
		}
		w.Recent = append(w.Recent, e)
		if f.Summarized && e.Seq > f.SummarySeq {
			if w.Behind == nil {
				w.Behind = map[Kind]int{}
			}
			w.Behind[e.Kind]++
		}
	}
	w.Recent = w.Recent[max(0, len(w.Recent)-recentNotes):]
	return w
}

// ForAgent 去掉不给 Agent 的几样：平台上的用户 ID、内部的轮次 ID，和「是不是 Agent 代发」的标识。
func (e Entry) ForAgent() Entry {
	e.ByRound = ""
	if e.WaitFor != nil {
		e.WaitFor = &WaitFor{Who: e.WaitFor.Who, Person: Person{Name: e.WaitFor.Name}}
	}
	if e.Person != nil {
		e.Person = &Person{Name: e.Person.Name}
	}
	if e.Message != nil {
		message := e.Message.forAgent()
		e.Message = &message
	}
	return e
}

func (q Quote) forAgent() Quote {
	q.UserID, q.AgentSent = "", ""
	return q
}

// ForAgent 是给 Agent 的那一份。「很久没有进展」「不再多听」是给本人的提醒，不给它。
func (w Work) ForAgent() Work {
	w.Waiting = slices.Clone(w.Waiting)
	for i := range w.Waiting {
		w.Waiting[i].UserID = ""
	}
	stopped := w.Stopped
	w.Stopped = nil
	for _, s := range stopped {
		if s.Reason == StopEndProposed {
			entry := s.Entry.ForAgent()
			w.Stopped = append(w.Stopped, Stop{s.Reason, &entry})
		}
	}
	if w.Feedback != nil {
		w.Feedback = &Feedback{Seq: w.Feedback.Seq, Message: w.Feedback.Message.forAgent()}
	}
	w.Recent = slices.Clone(w.Recent)
	for i := range w.Recent {
		w.Recent[i] = w.Recent[i].ForAgent()
		w.Recent[i].Message = nil // 最近的原话在 Feedback
	}
	return w
}
