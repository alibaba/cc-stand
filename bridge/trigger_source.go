package bridge

import (
	"context"
	"errors"
	"reflect"
	"time"
)

// 事件源契约（设计见 docs/plugin-heartbeat-design.md）。
//
// 框架按时间调用来源的 Check，来源只回答「现在有哪些命中」；去重、入箱和开轮次由框架负责
// （见 trigger_scheduler.go）。这里的接口由插件一侧实现，框架调用。

// triggerGroupScript 是脚本来源的限流分组；内置来源不进这个分组，不会被慢脚本拖住。
const triggerGroupScript = "script"

// TriggerSource 检查一次外部状态。实现要遵守：
//
//   - 返回当前满足条件的全部命中，不用记住上次报过什么：重复的由框架去掉，这次没收下的下次还会再问。
//   - 不返回 CC 创建（TriggerWatch.CreatedAt）之前就已经发生的变化；尚未发生的照常返回。
//   - 同一次变化的 EntityID 和 Occurrence 保持不变，不能用当前时间。
//   - 没有命中返回空列表和 nil；返回错误只表示检查本身失败，会引起降频。可以同时返回部分命中和错误。
//   - 响应 ctx 取消；不调用模型，不执行动作，不直接写收件箱。
type TriggerSource interface {
	Check(ctx context.Context, now time.Time, watches []TriggerWatch) ([]TriggerHit, error)
}

// TriggerWatch 是一条要检查的 CC：来源按 Params 判断是否命中。
type TriggerWatch struct {
	CCID      string // 只作标识，命中时原样带回
	CreatedAt time.Time
	PluginID  string
	TriggerID string
	Params    map[string]any // CC 的 plugin_params
}

// TriggerHit 是一次命中。
type TriggerHit struct {
	CCID       string
	EntityID   string // 外部对象，必填
	Occurrence string // 哪一次变化；空表示同一对象只触发一次
	Title      string
	Context    string // 给 Stand 看的外部内容，只当资料，不形成授权
}

// TriggerBinding 说明一个触发器怎样检查。
type TriggerBinding struct {
	Source TriggerSource
	// PerCC 为真时每条 CC 单独检查；为假时同一插件的这类触发器合成一次检查，
	// 它们的 Binding 必须相同，Source 要用可比较的类型（例如指针）。
	PerCC    bool
	Interval time.Duration
	Timeout  time.Duration
	Group    string // 限流分组，空表示不限
}

// BindTrigger 根据插件清单返回一个触发器的检查方式；返回 false 表示没有对应的来源。
type BindTrigger func(PluginManifest, PluginTrigger) (TriggerBinding, bool)

// TriggerError 是可以给用户看的检查错误。Message 会显示在界面和日志里，不能包含脚本原始输出、
// 凭据或消息正文；其他类型的错误只显示「检查失败」。
type TriggerError struct {
	Message string
	Err     error
}

func (e *TriggerError) Error() string { return e.Message }
func (e *TriggerError) Unwrap() error { return e.Err }

// TriggerStatus 是一条 CC 的检查状态。
type TriggerStatus struct {
	CCID string `json:"cc_id"`
	// CheckingFrom 是正在执行的这次检查的开始时间；零值表示没有在执行。
	CheckingFrom time.Time `json:"checking_from,omitzero"`
	LastSuccess  time.Time `json:"last_success,omitzero"`
	// NextCheck 在执行期间为零值。
	NextCheck  time.Time `json:"next_check,omitzero"`
	LastError  string    `json:"last_error,omitempty"`
	BackingOff bool      `json:"backing_off,omitempty"`
	// PendingHits 是超出单次上限、等下次检查再受理的命中数。
	PendingHits int `json:"pending_hits,omitempty"`
	// FailedHits 是重试后仍然没能交给 Stand 的命中数。
	FailedHits   int    `json:"failed_hits,omitempty"`
	LastHitError string `json:"last_hit_error,omitempty"`
}

// publicTriggerError 把来源返回的错误换成可以给用户看的说明。
func publicTriggerError(err error) string {
	var public *TriggerError
	switch {
	case errors.As(err, &public) && public.Message != "":
		return public.Message
	case errors.Is(err, context.DeadlineExceeded):
		return "检查超时"
	default:
		return "检查失败"
	}
}

func (b TriggerBinding) problem() string {
	if b.Source == nil || b.Interval <= 0 || b.Timeout <= 0 {
		return "触发器的检查方式不完整"
	}
	return ""
}

// sameAs 判断两个触发器能不能合成一次检查。
func (b TriggerBinding) sameAs(other TriggerBinding) bool {
	if b.Interval != other.Interval || b.Timeout != other.Timeout || b.Group != other.Group {
		return false
	}
	return reflect.ValueOf(b.Source).Comparable() && reflect.ValueOf(other.Source).Comparable() && b.Source == other.Source
}
