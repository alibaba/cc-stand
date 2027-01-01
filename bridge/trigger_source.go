package bridge

import (
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/alibaba/cc-stand/internal/trigger"
)

// 触发器来源的检查方式和状态（设计见 docs/plugin-heartbeat-design.md）。
// 事件源契约在中性包 internal/trigger，由插件和文档变化等来源共同实现，框架调用（见 trigger_scheduler.go）。

type (
	TriggerSource = trigger.Source
	TriggerWatch  = trigger.Watch
	TriggerHit    = trigger.Hit
	TriggerError  = trigger.Error
)

// triggerGroupScript 是脚本来源的限流分组；内置来源不进这个分组，不会被慢脚本拖住。
const triggerGroupScript = "script"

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
