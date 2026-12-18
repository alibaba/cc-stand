package bridge

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func TestPluginManagerSQLiteLifecycleReapprovalAndDataIsolation(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer store.Close()

	pm := NewPluginManager(dir, store)
	if err := pm.EnsurePluginsGuide(); err != nil {
		t.Fatalf("EnsurePluginsGuide: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "plugins", "AGENTS.md")); err != nil {
		t.Fatalf("expected plugins/AGENTS.md guide: %v", err)
	}

	// 初始目录包含官方待办与日历，均未安装
	list, err := pm.List("stars")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) < 2 || !list[0].Official || list[0].Installed || list[0].Status != "available" {
		t.Fatalf("unexpected initial catalog: %+v", list)
	}

	// 安装必须显式传入授权快照
	if _, err := pm.Install("todos", nil, ""); err == nil {
		t.Fatalf("expected Install without granted_permissions rejected")
	}
	installed, err := pm.Install("todos", []string{"todo.read", "todo.write"}, "")
	if err != nil {
		t.Fatalf("Install todos: %v", err)
	}
	if !installed.Installed || !installed.Enabled || installed.Status != "active" {
		t.Fatalf("expected active todos, got %+v", installed)
	}

	// 验证状态已落入 SQLite plugins 表
	rec, ok, err := store.GetPluginState("todos")
	if err != nil || !ok || !rec.Installed || !rec.Enabled {
		t.Fatalf("expected todos persisted in SQLite plugins table: rec=%+v ok=%v err=%v", rec, ok, err)
	}

	// 模拟有状态插件在 plugin-data/todos/ 写入独立数据，验证默认卸载不误删数据
	pluginDataFile := filepath.Join(pm.PluginDataDir("todos"), "custom.db")
	if err := os.MkdirAll(filepath.Dir(pluginDataFile), 0o755); err != nil {
		t.Fatalf("mkdir plugin-data: %v", err)
	}
	if err := os.WriteFile(pluginDataFile, []byte("sqlite-placeholder"), 0o600); err != nil {
		t.Fatalf("write plugin-data: %v", err)
	}

	// Stand 白名单校验
	stands := []string{"stand_review"}
	updated, err := pm.Update("todos", PluginPatch{StandIDs: &stands})
	if err != nil {
		t.Fatalf("Update stand_ids: %v", err)
	}
	if updated.StandIDs == nil || len(*updated.StandIDs) != 1 || (*updated.StandIDs)[0] != "stand_review" {
		t.Fatalf("unexpected stand_ids: %+v", updated.StandIDs)
	}
	if _, _, _, err := pm.AuthorizeAction("todos", "todo_create", "stand_other"); err == nil {
		t.Fatalf("expected stand_other denied by stand_ids allowlist")
	}
	if _, _, _, err := pm.AuthorizeAction("todos", "todo_create", "stand_review"); err != nil {
		t.Fatalf("expected stand_review allowed, got: %v", err)
	}

	// 修改 plugin.yaml 新增未授权权限，自动进入 pending_reapproval 并阻断执行
	manifestPath := filepath.Join(dir, "plugins", "todos", "plugin.yaml")
	expanded := `api_version: cc-stand.plugin/v1
id: todos
name: 待办
permissions:
  - id: todo.read
    label: 读取待办
    risk: read
  - id: todo.write
    label: 写入待办
    risk: external_write
  - id: todo.delete
    label: 删除待办
    risk: external_write
actions:
  - id: todo_create
    name: 创建待办
    requires_permission: todo.write
`
	if err := os.WriteFile(manifestPath, []byte(expanded), 0o644); err != nil {
		t.Fatalf("write expanded manifest: %v", err)
	}
	entry, ok, err := pm.Get("todos")
	if err != nil || !ok || entry.Status != "pending_reapproval" {
		t.Fatalf("expected pending_reapproval, got entry=%+v ok=%v err=%v", entry, ok, err)
	}
	if _, _, _, err := pm.AuthorizeAction("todos", "todo_create", "stand_review"); err == nil {
		t.Fatalf("expected action blocked during pending_reapproval")
	}

	// 默认卸载（purgeData=false）：代码目录与 SQLite 行清理，但保留 plugin-data/todos/
	if err := pm.Uninstall("todos", false); err != nil {
		t.Fatalf("Uninstall todos: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "plugins", "todos")); !os.IsNotExist(err) {
		t.Fatalf("expected plugins/todos removed")
	}
	if _, err := os.Stat(pluginDataFile); err != nil {
		t.Fatalf("expected plugin-data preserved on default uninstall: %v", err)
	}
	if _, ok, _ := store.GetPluginState("todos"); ok {
		t.Fatalf("expected SQLite row removed on uninstall")
	}

	// purgeData=true 时一并清除 plugin-data
	if err := pm.Uninstall("todos", true); err != nil {
		t.Fatalf("Uninstall todos purge: %v", err)
	}
	if _, err := os.Stat(pluginDataFile); !os.IsNotExist(err) {
		t.Fatalf("expected plugin-data purged when purgeData=true")
	}
}

func TestPluginCheckAndSkillsInjection(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer store.Close()

	pluginDir := filepath.Join(dir, "plugins", "crm-helper")
	if err := os.MkdirAll(filepath.Join(pluginDir, "skills"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "skills", "SKILL.md"), []byte("# CRM Skill\nUse CRM carefully."), 0o644); err != nil {
		t.Fatalf("write skill: %v", err)
	}
	validManifest := `api_version: cc-stand.plugin/v1
id: crm-helper
name: 客户跟进
permissions:
  - id: crm.read
    label: 读取客户信息
    risk: read
skills:
  - skills/SKILL.md
triggers:
  - id: stage_changed
    name: 商机阶段变化时
    requires_permission: crm.read
`
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), []byte(validManifest), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	report := CheckPluginDir(pluginDir)
	if !report.OK {
		t.Fatalf("expected valid plugin check, errors=%v", report.Errors)
	}

	pm := NewPluginManager(dir, store)
	if _, err := pm.Install("crm-helper", []string{"crm.read"}, ""); err != nil {
		t.Fatalf("Install crm-helper: %v", err)
	}
	allowed := []string{"stand_sales"}
	if _, err := pm.Update("crm-helper", PluginPatch{StandIDs: &allowed}); err != nil {
		t.Fatalf("Update stand_ids: %v", err)
	}
	if got := pm.ActiveSkillsForStand("stand_sales"); len(got) != 1 {
		t.Fatalf("expected 1 skill for stand_sales, got %d", len(got))
	}
	if got := pm.ActiveSkillsForStand("stand_other"); len(got) != 0 {
		t.Fatalf("expected 0 skills for stand_other, got %d", len(got))
	}

	// 静态校验拦截：引用未声明权限与路径穿越
	bad := CheckPluginYAML("bad-plugin", `api_version: cc-stand.plugin/v1
id: bad-plugin
name: 坏插件
skills:
  - ../../etc/passwd
actions:
  - id: hack
    name: 越权
    requires_permission: undeclared.perm
`)
	if bad.OK || len(bad.Errors) < 2 {
		t.Fatalf("expected errors for path escape and undeclared perm, got %+v", bad)
	}
}

func TestReconcilePluginTriggersCalendarRescheduleAndDedup(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer store.Close()

	pm := NewPluginManager(dir, store)
	if _, err := pm.Install("calendar", []string{"calendar.read", "calendar.write"}, ""); err != nil {
		t.Fatalf("Install calendar: %v", err)
	}

	cc := CCRule{
		ID:      "cc-cal-prep",
		StandID: "stand_review",
		Folder:  "meeting-prep",
		State:   CCStateActive,
		Source:  CCSource{Kind: CCSourcePlugin, Ref: "calendar:before_event"},
		When: dingconfig.CCWhen{
			PluginParams: map[string]any{
				"lead_minutes":   30,
				"title_keywords": []string{"评审"},
			},
		},
		Prompt: "准备评审材料",
	}
	if _, err := store.PutCC(cc, time.Now()); err != nil {
		t.Fatalf("PutCC: %v", err)
	}

	now := time.Date(2026, 12, 18, 17, 10, 0, 0, time.FixedZone("CST", 8*3600))
	events := []platformapi.CalendarEvent{
		{ID: "ev-1", Title: "产品评审会", Start: "2026-12-18T17:30:00+08:00", End: "2026-12-18T18:30:00+08:00"},
		{ID: "ev-2", Title: "闲聊咖啡", Start: "2026-12-18T17:20:00+08:00", End: "2026-12-18T17:50:00+08:00"},
	}
	deps := PluginTriggerDependencies{
		ListCalendarEvents: func(_ context.Context, _, _ string) ([]platformapi.CalendarEvent, error) {
			return events, nil
		},
	}

	// 第一次对账：仅命中带「评审」的 ev-1
	matches, err := ReconcilePluginTriggers(context.Background(), store, pm, deps, now)
	if err != nil {
		t.Fatalf("ReconcilePluginTriggers 1: %v", err)
	}
	if len(matches) != 1 || matches[0].EntityID != "ev-1" {
		t.Fatalf("expected 1 match for ev-1, got %+v", matches)
	}

	// 同一时间点重复对账：去重不重复触发
	matches, err = ReconcilePluginTriggers(context.Background(), store, pm, deps, now.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("ReconcilePluginTriggers 2: %v", err)
	}
	if len(matches) != 0 {
		t.Fatalf("expected dedup to suppress repeat fire, got %+v", matches)
	}

	// 日程改期到 19:00：18:40 再次对账时因 occurrence_time 改变，自动重新触发！
	events[0].Start = "2026-12-18T19:00:00+08:00"
	events[0].End = "2026-12-18T20:00:00+08:00"
	later := time.Date(2026, 12, 18, 18, 40, 0, 0, time.FixedZone("CST", 8*3600))
	matches, err = ReconcilePluginTriggers(context.Background(), store, pm, deps, later)
	if err != nil {
		t.Fatalf("ReconcilePluginTriggers rescheduled: %v", err)
	}
	if len(matches) != 1 || matches[0].EntityID != "ev-1" {
		t.Fatalf("expected rescheduled ev-1 to trigger again, got %+v", matches)
	}
}

func TestGallerySortingByStarsAndUpdated(t *testing.T) {
	items := []PluginEntry{
		{ID: "a", Stars: 12, UpdatedAt: "2026-12-18T10:00:00Z"},
		{ID: "b", Stars: 120, UpdatedAt: "2026-12-10T10:00:00Z"},
		{ID: "c", Stars: 45, UpdatedAt: "2026-12-17T10:00:00Z"},
	}
	sortCommunityEntries(items, "stars")
	if items[0].ID != "b" || items[1].ID != "c" || items[2].ID != "a" {
		t.Fatalf("stars sort wrong: %+v", items)
	}
	sortCommunityEntries(items, "updated")
	if items[0].ID != "a" || items[1].ID != "c" || items[2].ID != "b" {
		t.Fatalf("updated sort wrong: %+v", items)
	}
}

func TestOfficialRecipeCheckAndStandPromptPluginInjection(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer store.Close()

	pm := NewPluginManager(dir, store)
	if _, err := pm.Install("calendar", []string{"calendar.read", "calendar.write"}, ""); err != nil {
		t.Fatalf("Install calendar: %v", err)
	}
	if err := pm.EnsurePluginsGuide(); err != nil {
		t.Fatalf("EnsurePluginsGuide: %v", err)
	}
	// 安装官方插件应自动写入 RECIPE.md，使静态检查零 warning
	report := CheckPluginDir(filepath.Join(dir, "plugins", "calendar"))
	if !report.OK || len(report.Warnings) != 0 {
		t.Fatalf("expected clean official calendar plugin check without warnings, got ok=%v errs=%v warns=%v", report.OK, report.Errors, report.Warnings)
	}
	recipe, err := pm.ReadRecipe("calendar")
	if err != nil || !strings.Contains(recipe, "calendar:before_event") {
		t.Fatalf("ReadRecipe(calendar) unexpected: err=%v len=%d", err, len(recipe))
	}

	// 四层闸门：只允许 calendar:event_create 的 CC 不应暴露 event_delete
	binding := ccBinding{
		stand: tree.Stand{ID: "stand_ops", Name: "运营 Stand"},
		rule: CCRule{
			ID:      "cc-cal-1",
			StandID: "stand_ops",
			Boundary: &CCBoundary{
				AllowedActions: []string{"plugin:calendar:event_create"},
			},
		},
	}
	section := buildStandPluginPromptSection(pm, binding)
	if !strings.Contains(section, "calendar:event_create") || strings.Contains(section, "calendar:event_delete") {
		t.Fatalf("unexpected Stand plugin prompt section:\n%s", section)
	}
	// 仅整理信息（AllowedActions 为空数组）时不应注入任何动作
	bindingReadOnly := binding
	bindingReadOnly.rule.Boundary = &CCBoundary{AllowedActions: []string{}}
	if got := pm.AllowedActionsForCC("stand_ops", bindingReadOnly.rule.Boundary); len(got) != 0 {
		t.Fatalf("expected 0 allowed actions for empty-slice boundary, got %+v", got)
	}
}
