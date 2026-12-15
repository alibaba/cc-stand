package bridge

import (
	"context"
	"time"
)

// 空 profile 订阅的启动期一次性解析（issue #692955，#686876 遗留缺口），
// 现已收编进 profile 绑定修复引擎（profile_repair.go）。这里只保留启动
// 入口与预算常量：引擎以"启动触发"模式运行，单聊订阅逐 active profile 做
// 轻量 list-direct 探测，恰好唯一候选绑定；无证据时按既有语义钉到当前
// primary；多候选或探测不可判定不改配置，fail-closed 生成
// blank_profile_unresolved issue 并通过 DWS 状态暴露。启动期不探测空
// profile 群订阅（由采集证据触发器和手动修复处理），不做运行时动态 rebind。

const (
	// blankProfileResolutionBudget 约束整轮启动解析，DWS 卡住时不无限阻塞启动。
	blankProfileResolutionBudget = 30 * time.Second
)

// resolveBlankProfileSubscriptions 以引擎的启动触发模式解析空 profile 订阅。
// fail-soft：任何失败只记录并返回提示，不阻塞启动。落盘由引擎通过
// commitConfigIncrement 完成（engine 的 config saver 必须在调用前设置）。
func resolveBlankProfileSubscriptions(ctx context.Context, engine *Engine) *RepairReport {
	report, err := engine.RunProfileRepair(ctx, ProfileRepairTriggerStartup)
	if err != nil {
		// 落盘失败：配置保持旧值，下一次启动或手动修复会重试。
		return &RepairReport{Trigger: string(ProfileRepairTriggerStartup)}
	}
	return report
}
