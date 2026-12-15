package bridge

import (
	"context"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
)

// TestProfileRepairTwinBlankBoundGroupUnfixable 复现 v2.5.3 的「空白+已绑定
// 孪生」死角（issue：一键修复显示完成但 blank_profile_unresolved 不收敛）：
//
// 同一 platform + Source.Type + Source.Target 下存在两个订阅——A 空 profile、
// B 已绑定到 P。统一修复（/api/dws/fix one_click）对 A 探测出唯一证据候选 P，
// appendRepaired 后进入 applyProfileRepairs；conflict 守卫发现 B 已占用
// P+target 路由，break 不绑定（避免制造完全重复路由）。changed=false →
// errConfigIncrementUnchanged → commitConfigIncrement 视为 no-op 返回 nil。
// 回到 RunProfileRepair 的 live 核对：A 仍为空 profile ≠ entry.Profile，
// 条目从 Repaired 降级为 Skipped（reason=「live 配置已被并发保存更新」）。
//
// 断言当前（fail-closed）行为：Repaired 为空、Skipped 恰好 1 条且指向 A、
// A 的 Source.Profile 仍为空、B 原样不动、零落盘、无 issue。重复运行结果
// 不变（引擎层永久不可自动改绑——不制造重复路由、不猜跨组织）。
//
// 注（v2.5.4）：本测试只断言引擎层报告诚实（把 A 降级为 Skipped，绝不虚报
// Repaired）。汇总/弹窗层的诚实——profileRepairPayload 带出 skipped_items、
// unifiedRepairFromProfileRepair 把仍空白的 skipped 折进 manual_required、
// 单弹窗渲染「N 个需手动处理」——由 stock_migration_twin_test.go 的 #2 测试
// 另行覆盖，此处不重复。
//
// 注：ActiveProfileSelectors 返回 canonical corpId（见 dws.go），所以这里用
// 既有 fake 的 corp-secondary 充当任务描述中的 "corpX:user1"（repair.profile
// == B 的显式 profile 才是触发 conflict 守卫的充要条件）。群类型是统一触发
// 下唯一走到探测+改绑的空 profile 路径（user 类型在 unified 下走存量固化
// 预览 unresolved，不进 applyProfileRepairs）。
func TestProfileRepairTwinBlankBoundGroupUnfixable(t *testing.T) {
	// 双组织 fake：corp-primary（primary）+ corp-secondary；群 cid-twin 只有
	// corp-secondary 能读到（corp-primary 返回跨组织权限错）→ 唯一候选。
	bin := writeRepairFakeDWS(t, t.TempDir(), nil, map[string]bool{"corp-secondary": true}, "cid-twin")

	blankSource := dingconfig.SourceConfig{Type: "group", Target: "cid-twin"}
	boundSource := dingconfig.SourceConfig{Type: "group", Target: "cid-twin", Profile: "corp-secondary"}
	blankID := deriveSubscriptionID(blankSource)
	boundID := deriveSubscriptionID(boundSource)
	if blankID == boundID {
		t.Fatalf("twin IDs collide: %q", blankID)
	}
	engine, cfg, saves := repairTestEngine(t, bin,
		dingconfig.SubscriptionConfig{ID: blankID, Name: "空白群订阅", Platform: "dingtalkdws", Source: blankSource},
		dingconfig.SubscriptionConfig{ID: boundID, Name: "已绑定孪生", Platform: "dingtalkdws", Source: boundSource},
	)

	report, err := engine.RunProfileRepair(context.Background(), ProfileRepairTriggerUnified)
	if err != nil {
		t.Fatalf("RunProfileRepair(unified) error = %v", err)
	}

	// 当前行为：决定改绑 A→corp-secondary，但 conflict 守卫放弃写入，live
	// 核对把条目降级为 Skipped，报告不虚报 Repaired。
	if len(report.Repaired) != 0 {
		t.Fatalf("report.Repaired = %+v, want empty (conflict guard dropped the bind)", report.Repaired)
	}
	if len(report.Unresolved) != 0 || len(report.Issues) != 0 {
		t.Fatalf("report.Unresolved = %+v issues = %+v, want empty (A never re-enters fail-closed reporting)", report.Unresolved, report.Issues)
	}
	if len(report.Skipped) != 1 {
		t.Fatalf("report.Skipped = %+v, want exactly 1 demoted entry for A", report.Skipped)
	}
	skipped := report.Skipped[0]
	if skipped.SubscriptionID != blankID {
		t.Fatalf("skipped entry = %+v, want it attributed to blank twin A %q", skipped, blankID)
	}
	if skipped.Action != "skipped" || skipped.Profile != "corp-secondary" || skipped.Reason != "live 配置已被并发保存更新" {
		t.Fatalf("skipped entry = %+v, want action=skipped profile=corp-secondary reason=「live 配置已被并发保存更新」", skipped)
	}
	if report.Merged != 0 {
		t.Fatalf("report.Merged = %d, want 0 (blank+bound twins are never merged in the repair run)", report.Merged)
	}

	// A 仍空、B 原样、零落盘。
	if got := cfg.Subscriptions[0].Source.Profile; got != "" {
		t.Fatalf("A profile = %q, want still blank after repair round", got)
	}
	bound := cfg.Subscriptions[1]
	if bound.Source.Profile != "corp-secondary" || bound.Source.Target != "cid-twin" || bound.ID != boundID {
		t.Fatalf("B = %#v, want untouched bound twin", bound)
	}
	if *saves != 0 {
		t.Fatalf("config saves = %d, want 0 (errConfigIncrementUnchanged is a silent no-op)", *saves)
	}

	// 永久不可修复：重复运行得到同样的 Skipped-only 报告，A 永远绑不上。
	again, err := engine.RunProfileRepair(context.Background(), ProfileRepairTriggerUnified)
	if err != nil {
		t.Fatalf("second RunProfileRepair(unified) error = %v", err)
	}
	if len(again.Repaired) != 0 || len(again.Skipped) != 1 || again.Skipped[0].SubscriptionID != blankID {
		t.Fatalf("second report = %+v, want identical Skipped-only outcome (permanently unfixable)", again)
	}
	if got := cfg.Subscriptions[0].Source.Profile; got != "" {
		t.Fatalf("A profile after rerun = %q, want still blank", got)
	}
}
