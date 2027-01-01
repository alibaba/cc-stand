package pluginruntime

import (
	"context"

	"github.com/alibaba/cc-stand/internal/trigger"
)

// 事件源契约定义在中性包 internal/trigger（设计见 docs/plugin-heartbeat-design.md），
// 这里以类型别名重导出，让插件与非插件事件源平级依赖同一契约。

type (
	TriggerSource = trigger.Source
	TriggerWatch  = trigger.Watch
	TriggerHit    = trigger.Hit
	TriggerError  = trigger.Error
)

// CheckFailed 是查询平台失败时来源要返回的错误：超时交给框架说明，其余换成可以给用户看的说明。
func CheckFailed(ctx context.Context, message string, err error) error {
	return trigger.CheckFailed(ctx, message, err)
}
