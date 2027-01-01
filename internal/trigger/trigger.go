// Package trigger 定义跨来源共用的事件触发契约（设计见 docs/plugin-heartbeat-design.md）。
//
// 该包独立于 bridge 与 plugins/runtime，供插件触发器、知识库文档变化触发器以及其他事件源共同实现，
// 避免非插件事件源反向依赖插件运行时。
package trigger

import (
	"context"
	"time"
)

// Source 检查一次外部状态。实现要遵守：
//
//   - 返回当前满足条件的全部命中，不用记住上次报过什么：重复的由框架去掉，这次没收下的下次还会再问。
//   - 不返回 CC 创建（Watch.CreatedAt）之前就已经发生的变化；尚未发生的照常返回。
//   - 同一次变化的 EntityID 和 Occurrence 保持不变，不能用当前时间。
//   - 没有命中返回空列表和 nil；返回错误只表示检查本身失败，会引起降频。可以同时返回部分命中和错误。
//   - 响应 ctx 取消；不调用模型，不执行动作，不直接写收件箱。
type Source interface {
	Check(ctx context.Context, now time.Time, watches []Watch) ([]Hit, error)
}

// Watch 是一条要检查的 CC：来源按 Params 判断是否命中。
type Watch struct {
	CCID      string // 只作标识，命中时原样带回
	CreatedAt time.Time
	PluginID  string
	TriggerID string
	Params    map[string]any // CC 的触发参数（如 plugin_params 或文档 path/baseline_commit）
}

// Hit 是一次命中。
type Hit struct {
	CCID       string
	EntityID   string // 外部对象，必填
	Occurrence string // 哪一次变化；空表示同一对象只触发一次
	Title      string
	Context    string // 给 Stand 看的外部内容，只当资料，不形成授权
}

// Error 是可以给用户看的检查错误。Message 会显示在界面和日志里，不能包含脚本原始输出、
// 凭据或消息正文；其他类型的错误只显示「检查失败」。
type Error struct {
	Message string
	Err     error
}

func (e *Error) Error() string { return e.Message }
func (e *Error) Unwrap() error { return e.Err }

// CheckFailed 是查询外部状态失败时来源要返回的错误：超时或取消交给框架说明，其余换成可以给用户看的说明。
// 原始错误可能带着底层命令输出或凭据，不直接暴露给用户。
func CheckFailed(ctx context.Context, message string, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return &Error{Message: message, Err: err}
}
