// Package mission 是事项的规则：一件事归谁、谁能写，台账怎么追加、怎么折成现状。
//
// 规则：
//   - 一件事归建立它的那条 CC（来源 CC）。写只归它，读随对话共享。
//   - 来源 CC 换给别的 Stand 之后先停，本人确认过才由新的 Stand 接着写。
//   - 台账只追加：更正是一条新记录，被覆盖的内容先抄进来。
//   - 这个包只做判断，不认识 HTTP、不读配置、不碰状态库；事实由调用方给。
package mission

import (
	"errors"
	"time"
)

var (
	// ErrCCRequired：只有来源 CC 的轮次能写这件事。
	ErrCCRequired = errors.New("mission_cc_required")
	// ErrStandUnconfirmed：来源 CC 换了 Stand，本人还没有确认由它接着跟。
	ErrStandUnconfirmed = errors.New("mission_stand_unconfirmed")
	// ErrStandChanged：本人确认的那个 Stand 已经不是来源 CC 现在的 Stand。
	ErrStandChanged = errors.New("mission_stand_changed")
	// ErrRequestConflict：同一个请求标识换了内容。
	ErrRequestConflict = errors.New("request_id_conflict")
)

// Owner 是一件事的归属：建立它的 CC 和当时的 Stand，加上这条 CC 此刻的去向。
type Owner struct {
	CCID        string // 来源 CC；没有归属的旧事项为空
	OriginStand string // 建立时的 Stand
	LastConfirm string // 台账里最近一条 stand_confirmed 记的 Stand；没有确认过为空
	Current     string // 来源 CC 现在交给的 Stand；CC 已经删除时为空
}

// State 是归属此刻的样子，读的时候算，不落库。
type State string

const (
	StateNone        State = ""            // 没有来源 CC 的旧事项，不适用
	StateActive      State = "active"      // 由确认过的 Stand 负责
	StateUnconfirmed State = "unconfirmed" // 已改派，等本人确认
	StateCCMissing   State = "cc_missing"  // 来源 CC 已经删除
)

// ConfirmedStand 是本人认可的那个 Stand：最近一次确认的，没有确认过就是建立时的。
func (o Owner) ConfirmedStand() string {
	if o.LastConfirm != "" {
		return o.LastConfirm
	}
	return o.OriginStand
}

func (o Owner) State() State {
	switch {
	case o.CCID == "":
		return StateNone
	case o.Current == "":
		return StateCCMissing
	case o.Current != o.ConfirmedStand():
		return StateUnconfirmed
	}
	return StateActive
}

// Check 判断来源 CC 此刻能不能接着办这件事。替它起轮次、多听之前都用这一处；
// CC 有没有暂停、对话有没有改绑由调用方另查。
func (o Owner) Check() error {
	switch o.State() {
	case StateCCMissing:
		return ErrCCRequired
	case StateUnconfirmed:
		return ErrStandUnconfirmed
	}
	return nil
}

// CheckWrite 判断 cc 名下由 stand 跑的一轮能不能写这件事。三样要一致：这一轮的 Stand、
// CC 现在的 Stand、本人确认过的 Stand；改派之前就在跑的那一轮因此也写不了。
func (o Owner) CheckWrite(cc, stand string) error {
	if o.CCID == "" {
		return nil
	}
	if cc != o.CCID {
		return ErrCCRequired
	}
	if err := o.Check(); err != nil {
		return err
	}
	if stand != o.Current {
		return ErrStandUnconfirmed
	}
	return nil
}

// CheckConfirm 判断本人能不能确认由 stand 接着跟；stand 是本人看到的那个。
func (o Owner) CheckConfirm(stand string) error {
	if o.CCID == "" || stand == "" || stand != o.Current {
		return ErrStandChanged
	}
	return nil
}

// Kind 是台账记录的种类。
type Kind string

const (
	KindFollowup       Kind = "followup"        // 经过：跟进记录，和抄下的目标、背景、进展、摘要
	KindQuestion       Kind = "question"        // 这件事在等的一样东西；现在只有等待条件
	KindPending        Kind = "pending"         // 等本人定的一样东西；现在只有结束提议
	KindDismissed      Kind = "dismissed"       // 撤掉一条等待条件，或者不采纳一条结束提议
	KindFollowChanged  Kind = "follow_changed"  // 本人开、关长期跟进，或改提醒天数
	KindMembersChanged Kind = "members_changed" // 本人改关注成员或发起人
	KindStateChanged   Kind = "state_changed"   // 结束或重新打开
	KindStandConfirmed Kind = "stand_confirmed" // 本人确认由哪个 Stand 接着跟
	KindCleared        Kind = "cleared"         // 本人清理了对话的处理记录，此前带正文的记录已删除
)

// 记录是谁写的。
const (
	ByStand  = "stand"
	ByOwner  = "owner"
	ByBridge = "bridge"
)

const (
	StateArchived = "archived"
	StateReopened = "reopened"

	ReasonDone      = "done"
	ReasonCancelled = "cancelled"

	ExpectsCondition = "condition" // question 等的是一个条件成立
	PurposeEnd       = "end"       // pending 是 Stand 提议结束这件事

	StateOn        = "on"
	StateOff       = "off"
	StateAdded     = "added"
	StateRemoved   = "removed"
	StateRequester = "requester"
)

// Entry 是台账里的一条记录。序号在一件事里单调递增，由状态库在写入时分配。
type Entry struct {
	Seq       int64     `json:"seq"`
	Kind      Kind      `json:"kind"`
	CreatedAt time.Time `json:"created_at"`
	Data

	// EventID、Digest 用来认出重放：同一个标识、同样的内容只记一次。
	EventID string `json:"-"`
	Digest  string `json:"-"`
}

type Data struct {
	By      string `json:"by,omitempty"`
	ByRound string `json:"by_round,omitempty"`
	StandID string `json:"stand_id,omitempty"` // 写这条的 Stand；stand_confirmed 里是本人确认的那个

	Part     string `json:"part,omitempty"` // followup 抄的是哪一部分
	Text     string `json:"text,omitempty"`
	Baseline bool   `json:"baseline,omitempty"` // 第一次被覆盖之前的原文

	State  string `json:"state,omitempty"`
	Reason string `json:"reason,omitempty"`

	Ref          int64    `json:"ref,omitempty"` // 这条了结的是第几条
	Expects      string   `json:"expects,omitempty"`
	Purpose      string   `json:"purpose,omitempty"`
	WaitFor      *WaitFor `json:"wait_for,omitempty"`
	Message      *Quote   `json:"message,omitempty"` // 依据的群消息；换发起人时是原来那位的来源消息
	Person       *Person  `json:"person,omitempty"`
	ReminderDays int      `json:"reminder_days,omitempty"`
}

// CheckReplay 判断带着同一个标识再来的内容：和第一次一样是重放，不一样是冲突。
func (e Entry) CheckReplay(digest string) error {
	if e.Digest != digest {
		return ErrRequestConflict
	}
	return nil
}

// Part 是事项里可以整段覆盖的一部分。Next 为空指针表示这次不改；Copied 表示台账里抄过它的某一版。
type Part struct {
	Name   string
	Text   string
	Next   *string
	Copied bool
}

// Revise 把一次覆盖变成要追加的记录：改了哪一部分就抄哪一部分的新内容。从没抄过、原来又写着东西的，
// 先把原文抄下，免得第一版丢掉。内容没有变的部分不记。
func Revise(parts []Part, by Data) []Entry {
	var out []Entry
	for _, p := range parts {
		if p.Next == nil || *p.Next == p.Text {
			continue
		}
		if !p.Copied && p.Text != "" {
			out = append(out, Entry{Kind: KindFollowup, Data: Data{By: ByBridge, Part: p.Name, Text: p.Text, Baseline: true}})
		}
		data := by
		data.Part, data.Text = p.Name, *p.Next
		out = append(out, Entry{Kind: KindFollowup, Data: data})
	}
	return out
}
