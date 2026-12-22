package bridge

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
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

	// 默认卸载（purgeData=false）：清理代码目录与授权，但保留 plugin-data/todos/
	if err := pm.Uninstall("todos", false); err != nil {
		t.Fatalf("Uninstall todos: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "plugins", "todos")); !os.IsNotExist(err) {
		t.Fatalf("expected plugins/todos removed")
	}
	if _, err := os.Stat(pluginDataFile); err != nil {
		t.Fatalf("expected plugin-data preserved on default uninstall: %v", err)
	}
	if st, ok, err := store.GetPluginState("todos"); err != nil || !ok || st.Installed || st.Enabled || len(st.GrantedPermissions) != 0 || st.StandIDs != nil {
		t.Fatalf("uninstalling an official plugin should leave only an installed=0 row, got %+v ok=%v err=%v", st, ok, err)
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

// matchAndRecordPluginTriggers 检查全部生效中的 Watch，并像派发成功之后那样记下已触发。
func matchAndRecordPluginTriggers(ctx context.Context, store *Store, pm *PluginManager, deps PluginTriggerDependencies, now time.Time) ([]PluginTriggerMatch, error) {
	watches, err := ResolveActivePluginWatches(store, pm)
	if err != nil {
		return nil, err
	}
	matches, err := matchPluginWatches(ctx, store, pm, deps, watches, now)
	if err != nil {
		return nil, err
	}
	for _, m := range matches {
		if _, err := store.MarkPluginTriggerFired(m.DedupKey, m.CC.ID, m.PluginID, m.TriggerID, m.EntityID, m.OccurrenceTime, now); err != nil {
			return nil, err
		}
	}
	return matches, nil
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
	matches, err := matchAndRecordPluginTriggers(context.Background(), store, pm, deps, now)
	if err != nil {
		t.Fatalf("ReconcilePluginTriggers 1: %v", err)
	}
	if len(matches) != 1 || matches[0].EntityID != "ev-1" {
		t.Fatalf("expected 1 match for ev-1, got %+v", matches)
	}

	// 同一时间点重复对账：去重不重复触发
	matches, err = matchAndRecordPluginTriggers(context.Background(), store, pm, deps, now.Add(2*time.Minute))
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
	matches, err = matchAndRecordPluginTriggers(context.Background(), store, pm, deps, later)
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

func TestCalendarAfterEventAndTodosOverdueTriggers(t *testing.T) {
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
	if _, err := pm.Install("todos", []string{"todo.read", "todo.write"}, ""); err != nil {
		t.Fatalf("Install todos: %v", err)
	}

	if _, err := store.PutCC(CCRule{
		ID:      "cc-cal-after",
		StandID: "stand_notes",
		State:   CCStateActive,
		Source:  CCSource{Kind: CCSourcePlugin, Ref: "calendar:after_event"},
		When:    CCWhen{PluginParams: map[string]any{"delay_minutes": 5, "title_keywords": []string{"评审"}}},
		Prompt:  "整理会议纪要沉淀进知识库",
	}, time.Now()); err != nil {
		t.Fatalf("PutCC cal after: %v", err)
	}
	if _, err := store.PutCC(CCRule{
		ID:      "cc-todo-overdue",
		StandID: "stand_notes",
		State:   CCStateActive,
		Source:  CCSource{Kind: CCSourcePlugin, Ref: "todos:overdue"},
		When:    CCWhen{PluginParams: map[string]any{"grace_minutes": 10}},
	}, time.Date(2026, 12, 19, 9, 0, 0, 0, time.FixedZone("CST", 8*3600))); err != nil {
		t.Fatalf("PutCC todo overdue: %v", err)
	}

	events := []platformapi.CalendarEvent{{
		ID:    "ev-after-1",
		Title: "架构评审会",
		Start: "2026-12-19T14:00:00+08:00",
		End:   "2026-12-19T15:00:00+08:00",
	}}
	todos := []platformapi.TodoTask{
		{ID: "t-overdue", Title: "提交设计终稿", DueAt: "2026-12-19T14:30:00+08:00", Done: false},
		{ID: "t-done", Title: "已完成的事项", DueAt: "2026-12-19T13:00:00+08:00", Done: true},
	}
	deps := PluginTriggerDependencies{
		ListCalendarEvents: func(ctx context.Context, start, end string) ([]platformapi.CalendarEvent, error) {
			return events, nil
		},
		ListTodos: func(ctx context.Context) ([]platformapi.TodoTask, error) {
			return todos, nil
		},
	}

	// 15:02：会议刚结束 2 分钟（未满 delay=5 分钟），但 t-overdue 已逾期 32 分钟应命中
	t1 := time.Date(2026, 12, 19, 15, 2, 0, 0, time.FixedZone("CST", 8*3600))
	m1, err := matchAndRecordPluginTriggers(context.Background(), store, pm, deps, t1)
	if err != nil {
		t.Fatalf("Reconcile 1: %v", err)
	}
	if len(m1) != 1 || m1[0].TriggerID != "overdue" || m1[0].EntityID != "t-overdue" {
		t.Fatalf("expected only todos:overdue at 15:02, got %+v", m1)
	}

	// 15:06：会议结束已满 6 分钟，应命中 calendar:after_event，且 t-overdue 已被去重不重复触发
	t2 := time.Date(2026, 12, 19, 15, 6, 0, 0, time.FixedZone("CST", 8*3600))
	m2, err := matchAndRecordPluginTriggers(context.Background(), store, pm, deps, t2)
	if err != nil {
		t.Fatalf("Reconcile 2: %v", err)
	}
	if len(m2) != 1 || m2[0].TriggerID != "after_event" || m2[0].EntityID != "ev-after-1" {
		t.Fatalf("expected calendar:after_event at 15:06, got %+v", m2)
	}

	// 会议改期延长到 16:00 结束：16:06 按新结束时间重新触发
	events[0].End = "2026-12-19T16:00:00+08:00"
	t3 := time.Date(2026, 12, 19, 16, 6, 0, 0, time.FixedZone("CST", 8*3600))
	m3, err := matchAndRecordPluginTriggers(context.Background(), store, pm, deps, t3)
	if err != nil {
		t.Fatalf("Reconcile 3: %v", err)
	}
	if len(m3) != 1 || m3[0].TriggerID != "after_event" {
		t.Fatalf("expected rescheduled after_event at 16:06, got %+v", m3)
	}
}

func TestCLIPluginActionExecutorProbeTriggerAndSendPolicyGate(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer store.Close()

	// 构造一个真实可运行的 CLI 插件（模拟人际图谱写入 plugin-data/<id>/ 与脚本探测触发）
	pluginDir := filepath.Join(dir, "plugins", "people-graph")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("mkdir pluginDir: %v", err)
	}
	actionScript := `#!/bin/sh
cat > "$CC_STAND_PLUGIN_DATA_DIR/last_req.json"
printf '{"saved":true,"data_dir":"%s","leaked_secret":"%s"}\n' "$CC_STAND_PLUGIN_DATA_DIR" "$CC_STAND_TEST_SECRET"
`
	probeScript := `#!/bin/sh
printf '{"events":[{"entity_id":"contact-42","title":"新增关键联系人","occurrence_time":"2026-12-19T12:00:00Z","context":"检测到新合作关系"}]}\n'
`
	if err := os.WriteFile(filepath.Join(pluginDir, "act.sh"), []byte(actionScript), 0o755); err != nil {
		t.Fatalf("write act.sh: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "probe.sh"), []byte(probeScript), 0o755); err != nil {
		t.Fatalf("write probe.sh: %v", err)
	}
	manifestYAML := `api_version: cc-stand.plugin/v1
id: people-graph
name: 人际图谱
version: 0.1.0
summary: 记录联系人关系到独立数据目录
runtime:
  kind: cli
  timeout_sec: 10
permissions:
  - id: graph.local
    label: 读写独立数据目录
    risk: local_write
  - id: graph.ext
    label: 同步到外部 CRM
    risk: external_write
triggers:
  - id: new_contact
    name: 发现新联系人
    requires_permission: graph.local
    command: ["./probe.sh"]
actions:
  - id: record_local
    name: 记录关系
    requires_permission: graph.local
    side_effect: local_write
    command: ["./act.sh"]
  - id: push_external
    name: 推送外部
    requires_permission: graph.ext
    side_effect: external_write
    command: ["./act.sh"]
`
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), []byte(manifestYAML), 0o644); err != nil {
		t.Fatalf("write plugin.yaml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "RECIPE.md"), []byte("# 人际图谱\n"), 0o644); err != nil {
		t.Fatalf("write RECIPE.md: %v", err)
	}

	if rep := CheckPluginDir(pluginDir); !rep.OK {
		t.Fatalf("CheckPluginDir failed: %+v", rep)
	}

	t.Setenv("CC_STAND_TEST_SECRET", "super-secret-must-not-leak")
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	engine := NewEngine(cfg, store)
	srv := mustNewServer(t, "", cfg, engine)
	if _, err := srv.pluginManager().Install("people-graph", []string{"graph.local", "graph.ext"}, ""); err != nil {
		t.Fatalf("Install people-graph: %v", err)
	}

	// 1. 准备两条 CC：approval（默认需批准）与 auto（自动）
	if _, err := store.PutCC(CCRule{
		ID:       "cc-graph-approval",
		StandID:  "root",
		State:    CCStateActive,
		Source:   CCSource{Kind: CCSourcePlugin, Ref: "people-graph:new_contact"},
		Boundary: &CCBoundary{AllowedActions: []string{"plugin:people-graph:record_local", "plugin:people-graph:push_external"}, SendPolicy: dingconfig.SendPolicyApproval},
	}, time.Now()); err != nil {
		t.Fatalf("PutCC approval: %v", err)
	}
	if _, err := store.PutCC(CCRule{
		ID:       "cc-graph-auto",
		StandID:  "root",
		State:    CCStateActive,
		Source:   CCSource{Kind: CCSourcePlugin, Ref: "people-graph:new_contact"},
		Boundary: &CCBoundary{AllowedActions: []string{"plugin:people-graph:push_external"}, SendPolicy: dingconfig.SendPolicyAuto},
	}, time.Now()); err != nil {
		t.Fatalf("PutCC auto: %v", err)
	}

	// 2. local_write 在 approval 策略下允许直接执行，写入 plugin-data/people-graph/ 且不泄露宿主环境变量
	reqBody := `{"stand_id":"root","cc_id":"cc-graph-approval","params":{"name":"张三"}}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/people-graph/actions/record_local", bytes.NewBufferString(reqBody))
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("local_write expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode local_write resp: %v", err)
	}
	resultMap, _ := resp["result"].(map[string]any)
	if resultMap["leaked_secret"] != "" {
		t.Fatalf("secret env var leaked into CLI plugin subprocess: %+v", resultMap)
	}
	if _, err := os.Stat(filepath.Join(dir, "plugin-data", "people-graph", "last_req.json")); err != nil {
		t.Fatalf("expected plugin-data/people-graph/last_req.json written: %v", err)
	}

	// 3. external_write 在 approval 策略下进入「待你处理」审批单（不直接执行）
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/plugins/people-graph/actions/push_external", bytes.NewBufferString(reqBody))
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("external_write under approval policy expected 200 pending_approval, got %d: %s", rec.Code, rec.Body.String())
	}
	var approvalResp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &approvalResp); err != nil {
		t.Fatalf("decode approval resp: %v", err)
	}
	if approvalResp["status"] != "pending_approval" {
		t.Fatalf("expected status=pending_approval, got %+v", approvalResp)
	}
	approvalID, _ := approvalResp["approval_id"].(string)
	if approvalID == "" {
		t.Fatalf("expected non-empty approval_id, got %+v", approvalResp)
	}

	// 3a. 列表接口应返回待审批卡片，且 Agent 轮次不能自己批准
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/approvals?status=pending", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), approvalID) {
		t.Fatalf("GET /api/plugins/approvals missing %s: code=%d body=%s", approvalID, rec.Code, rec.Body.String())
	}
	agentApproveReq := httptest.NewRequest(http.MethodPost, "/api/plugins/approvals/"+approvalID+"/approve", nil)
	agentApproveReq.Header.Set(ProxyTurnCapabilityHeader, "agent-cap")
	agentApproveReq.Header.Set(ProxySubscriptionHeader, "sub-agent")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, agentApproveReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("agent approving plugin action expected 403, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3b. 本人批准后真正执行 CLI 动作；重复批准返回 409 防重入
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/approvals/"+approvalID+"/approve", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"executed"`) {
		t.Fatalf("owner approve expected 200 executed, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/approvals/"+approvalID+"/approve", nil))
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate approve expected 409, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3c. 再提一条并由本人拒绝：状态变为 rejected
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/people-graph/actions/push_external", bytes.NewBufferString(reqBody)))
	var secondResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &secondResp)
	secondID, _ := secondResp["approval_id"].(string)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/approvals/"+secondID+"/reject", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"rejected"`) {
		t.Fatalf("owner reject expected 200 rejected, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3d. 未绑定 CC 时，Agent 省略 cc_id 调 external_write 必须被检查点 403 拦住
	noCCReq := httptest.NewRequest(http.MethodPost, "/api/plugins/people-graph/actions/push_external", bytes.NewBufferString(`{"params":{"name":"张三"}}`))
	noCCReq.Header.Set(ProxyTurnCapabilityHeader, "agent-cap")
	noCCReq.Header.Set(ProxySubscriptionHeader, "sub-agent")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, noCCReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("agent calling external_write without cc_id expected 403, got %d: %s", rec.Code, rec.Body.String())
	}

	// 4. external_write 在 auto 策略下允许直接执行
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/plugins/people-graph/actions/push_external", bytes.NewBufferString(`{"stand_id":"root","cc_id":"cc-graph-auto","params":{"name":"张三"}}`))
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("external_write under auto policy expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 5. CLI 脚本探测型触发器应命中一次，并在二次对账时被 SQLite 去重
	now := time.Date(2026, 12, 19, 12, 1, 0, 0, time.UTC)
	matches, err := matchAndRecordPluginTriggers(context.Background(), store, srv.pluginManager(), PluginTriggerDependencies{}, now)
	if err != nil {
		t.Fatalf("ReconcilePluginTriggers cli probe 1: %v", err)
	}
	if len(matches) != 2 { // cc-graph-approval 和 cc-graph-auto 各命中一次
		t.Fatalf("expected 2 cli probe matches (one per CC), got %d: %+v", len(matches), matches)
	}
	matches2, err := matchAndRecordPluginTriggers(context.Background(), store, srv.pluginManager(), PluginTriggerDependencies{}, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("ReconcilePluginTriggers cli probe 2: %v", err)
	}
	if len(matches2) != 0 {
		t.Fatalf("expected cli probe dedup to suppress repeat fire, got %+v", matches2)
	}

	// 6. 存量 ActionTypeTodoCreate 的插件授权见 TestLegacyTodoActionsFollowPluginOnceInstalled
}

func TestPluginSandboxPageAssetServingAndV12Migration(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	// 验证从 v12（消息归档已完成，plugins 还没有文件摘要、缺少 plugin_action_approvals）平滑升到 v13
	if err := store.PutPluginState(PluginStateRecord{ID: "crm-helper", Installed: true, Enabled: true, GrantedPermissions: []string{"crm.read"}, SourceURL: "https://example.com/crm"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.db.Exec("DROP TABLE plugin_action_approvals; ALTER TABLE plugins DROP COLUMN approved_digest; UPDATE meta SET value='12' WHERE key='schema_version'"); err != nil {
		t.Fatalf("downgrade to v12 for test: %v", err)
	}
	_ = store.Close()

	store, err = NewStore(dir)
	if err != nil {
		t.Fatalf("reopen v12 store: %v", err)
	}
	defer store.Close()
	if v, _, err := store.db.metaGet(metaSchemaVersion); err != nil || v != sqliteSchemaVersion {
		t.Fatalf("schema version after v12->v13 = %q, %v", v, err)
	}
	if _, err := store.ListPluginActionApprovals("all", 1); err != nil {
		t.Fatalf("plugin approvals after v12->v13: %v", err)
	}
	if st, ok, err := store.GetPluginState("crm-helper"); err != nil || !ok || !st.Enabled || st.ApprovedDigest != "" || st.SourceURL != "https://example.com/crm" {
		t.Fatalf("plugin state after v12->v13 = %+v ok=%v err=%v", st, ok, err)
	}

	pluginDir := filepath.Join(dir, "plugins", "graph-ui")
	if err := os.MkdirAll(filepath.Join(pluginDir, "ui"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "ui", "index.html"), []byte("<!doctype html><h1>Graph UI</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, ".secret"), []byte("hidden"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := `api_version: cc-stand.plugin/v1
id: graph-ui
name: 图谱视图
version: 0.1.0
runtime:
  kind: cli
page:
  kind: html
  route: /settings
  entry: ui/index.html
permissions:
  - id: graph.read
    label: 读取图谱
    risk: read
`
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	srv := mustNewServer(t, "", cfg, engine)
	defer srv.Close()

	// 未安装时拒绝访问沙箱静态页
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugin-pages/graph-ui", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("inactive html plugin page expected 403, got %d", rec.Code)
	}

	entry, err := srv.pluginManager().Install("graph-ui", []string{"graph.read"}, "")
	if err != nil {
		t.Fatalf("Install graph-ui: %v", err)
	}
	// 清单试图把 route 写成 /settings，必须被强制收口到 /plugins/app/graph-ui
	if entry.Page != "/plugins/app/graph-ui" || entry.PageKind != "html" {
		t.Fatalf("expected sandbox route /plugins/app/graph-ui (html), got page=%q kind=%q", entry.Page, entry.PageKind)
	}

	// 激活后入口地址跳到入口文件自己的路径（相对引用才能解析），再下发 HTML 并带严格沙箱安全响应头
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugin-pages/graph-ui?v=1", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/api/plugin-pages/graph-ui/ui/index.html?v=1" {
		t.Fatalf("entry = %d to %q, want a redirect to the entry file", rec.Code, rec.Header().Get("Location"))
	}
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugin-pages/graph-ui/ui/index.html?v=1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("active html plugin page expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "connect-src 'none'") ||
		!strings.Contains(rec.Header().Get("Content-Security-Policy"), "sandbox allow-scripts;") ||
		rec.Header().Get("Cross-Origin-Resource-Policy") != "cross-origin" ||
		rec.Header().Get("X-Content-Type-Options") != "nosniff" ||
		rec.Header().Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Fatalf("missing strict sandbox headers: %+v", rec.Header())
	}
	if !strings.Contains(rec.Body.String(), "Graph UI") {
		t.Fatalf("unexpected html body: %s", rec.Body.String())
	}

	// 禁止读取 plugin.yaml、隐藏文件或目录逃逸
	for _, badPath := range []string{
		"/api/plugin-pages/graph-ui/plugin.yaml",
		"/api/plugin-pages/graph-ui/.secret",
		"/api/plugin-pages/graph-ui/%2e%2e/state.db",
	} {
		rec = httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, badPath, nil))
		if rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
			t.Fatalf("unsafe plugin asset %s expected 403/404, got %d", badPath, rec.Code)
		}
	}
	// 直接调用 handler 验证 raw ".." 路径逃逸同样返回 403
	rec = httptest.NewRecorder()
	srv.handlePluginPageAsset(rec, httptest.NewRequest(http.MethodGet, "/api/plugin-pages/graph-ui/../state.db", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("direct handler traversal expected 403, got %d", rec.Code)
	}

	// 停用插件后立即拒绝页面资源
	disabled := false
	if _, err := srv.pluginManager().Update("graph-ui", PluginPatch{Enabled: &disabled}); err != nil {
		t.Fatalf("disable graph-ui: %v", err)
	}
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugin-pages/graph-ui", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("disabled html plugin page expected 403, got %d", rec.Code)
	}
}

func TestResolvePluginGalleryURLAndBackoff(t *testing.T) {
	if got := resolvePluginGalleryURL("", false); got != DefaultPluginGalleryURL {
		t.Fatalf("prod default gallery URL = %q, want %q", got, DefaultPluginGalleryURL)
	}
	if got := resolvePluginGalleryURL("", true); got != "" {
		t.Fatalf("test default gallery URL = %q, want empty", got)
	}
	for _, off := range []string{"off", "NONE", "disabled", "false", "0"} {
		if got := resolvePluginGalleryURL(off, false); got != "" {
			t.Fatalf("resolvePluginGalleryURL(%q) = %q, want empty", off, got)
		}
	}
	if got := resolvePluginGalleryURL(" https://example.com/index.json ", true); got != "https://example.com/index.json" {
		t.Fatalf("explicit override = %q", got)
	}

	// 1. 远端失败时进入短退避，不反复请求
	var failHits atomic.Int32
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		failHits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer failSrv.Close()

	refreshed := func(pm *PluginManager) {
		t.Helper()
		if _, err := pm.List("stars"); err != nil {
			t.Fatalf("List: %v", err)
		}
		waitFor(t, 5*time.Second, func() bool {
			pm.mu.Lock()
			defer pm.mu.Unlock()
			return !pm.galleryRefreshing
		}, "gallery refresh")
	}

	dir := t.TempDir()
	pm := NewPluginManager(dir, nil)
	pm.galleryURL = failSrv.URL
	refreshed(pm)
	refreshed(pm)
	if got := failHits.Load(); got != 1 {
		t.Fatalf("expected 1 remote attempt under failure backoff, got %d", got)
	}

	// 2. 远端成功时写磁盘缓存；后续远端失败时自动回退磁盘缓存
	var serveErr atomic.Bool
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveErr.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(GalleryIndexPayload{
			GeneratedAt: "2026-12-21T00:00:00Z",
			Topic:       "cc-stand-plugin",
			Plugins: []GalleryEntry{
				{ID: "alpha-plug", Name: "Alpha", Stars: 12, UpdatedAt: "2026-12-18T00:00:00Z"},
				{ID: "beta-plug", Name: "Beta", Stars: 99, UpdatedAt: "2026-12-19T00:00:00Z"},
			},
		})
	}))
	defer okSrv.Close()

	pm2 := NewPluginManager(t.TempDir(), nil)
	pm2.galleryURL = okSrv.URL
	refreshed(pm2)
	list, err := pm2.List("stars")
	if err != nil {
		t.Fatalf("List with live gallery: %v", err)
	}
	var communityOrder []string
	for _, item := range list {
		if !item.Official {
			communityOrder = append(communityOrder, item.ID)
		}
	}
	if strings.Join(communityOrder, ",") != "beta-plug,alpha-plug" {
		t.Fatalf("expected star-sorted community order [beta-plug,alpha-plug], got %v", communityOrder)
	}

	// 重启后远端宕机，应回退到落盘的 .gallery-index.json
	serveErr.Store(true)
	pm2 = NewPluginManager(pm2.dataDir, nil)
	pm2.galleryURL = okSrv.URL
	refreshed(pm2)
	fallbackList, err := pm2.List("stars")
	if err != nil {
		t.Fatalf("List with disk cache fallback: %v", err)
	}
	foundBeta := false
	for _, item := range fallbackList {
		if item.ID == "beta-plug" {
			foundBeta = true
		}
	}
	if !foundBeta {
		t.Fatalf("expected beta-plug from disk cache fallback, got %+v", fallbackList)
	}
}

func TestBuildCLIPluginEnvCrossPlatformAndSecretStripping(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-secret-do-not-leak")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-secret")
	t.Setenv("DINGTALK_APP_SECRET", "dt-secret")
	t.Setenv("APPDATA", "/fake/win/appdata")
	t.Setenv("USERPROFILE", "/fake/win/profile")

	env := buildCLIPluginEnv("demo-cli", "/tmp/plugins/demo-cli", "/tmp/plugin-data/demo-cli", "root", "cc_1", "sub_1")
	joined := strings.Join(env, "\n")

	for _, forbidden := range []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "DINGTALK_APP_SECRET", "sk-secret"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("plugin env leaked secret %q:\n%s", forbidden, joined)
		}
	}
	for _, expected := range []string{
		"CC_STAND_PLUGIN_ID=demo-cli",
		"CC_STAND_PLUGIN_DIR=/tmp/plugins/demo-cli",
		"CC_STAND_PLUGIN_DATA_DIR=/tmp/plugin-data/demo-cli",
		"CC_STAND_STAND_ID=root",
		"CC_STAND_CC_ID=cc_1",
		"CC_STAND_PLUGIN_SUB_ID=sub_1",
		"APPDATA=/fake/win/appdata",
		"USERPROFILE=/fake/win/profile",
	} {
		if !strings.Contains(joined, expected) {
			t.Fatalf("plugin env missing %q:\n%s", expected, joined)
		}
	}
}

func makeTestTarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %s: %v", name, err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatalf("tar write %s: %v", name, err)
		}
	}
	// 夹带一个符号链接，验证解压时自动跳过而非逃逸
	_ = tw.WriteHeader(&tar.Header{
		Name:     "repo-main/my-plug/evil-link",
		Typeflag: tar.TypeSymlink,
		Linkname: "/etc/passwd",
	})
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func TestPluginImportFromLocalDirAndGitHubArchiveAndGallerySource(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer store.Close()

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dataDir
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	srv := mustNewServer(t, "", cfg, engine)
	defer srv.Close()

	// 1. 准备本机插件目录并经 HTTP POST /api/plugins/import 导入（未安装待确认态）
	localSrc := filepath.Join(t.TempDir(), "local-notes")
	if err := os.MkdirAll(localSrc, 0o755); err != nil {
		t.Fatalf("mkdir localSrc: %v", err)
	}
	localManifest := `api_version: cc-stand.plugin/v1
id: local-notes
name: 本地便签
version: 0.1.0
summary: 本地文件夹导入测试
runtime:
  kind: cli
permissions:
  - id: notes.read
    label: 读取便签
    risk: read
actions:
  - id: list
    name: 读取列表
    requires_permission: notes.read
    side_effect: read
    command: [echo, "{}"]
`
	if err := os.WriteFile(filepath.Join(localSrc, "plugin.yaml"), []byte(localManifest), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(localSrc, "README.md"), []byte("# 本地便签\n来自本地文件夹。"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}

	// Agent 轮次尝试调用 /api/plugins/import 必须被 OwnerOnly 检查点拒绝（403）
	agentReq := httptest.NewRequest(http.MethodPost, "/api/plugins/import", strings.NewReader(`{"source":"`+filepath.ToSlash(localSrc)+`"}`))
	agentReq.Header.Set(ProxyTurnCapabilityHeader, "agent-cap")
	agentReq.Header.Set(ProxySubscriptionHeader, "sub_agent")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, agentReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("agent import expected 403, got %d: %s", rec.Code, rec.Body.String())
	}

	// 本人调用导入成功，且处于未安装状态（必须再由本人确认安装）
	ownerReq := httptest.NewRequest(http.MethodPost, "/api/plugins/import", strings.NewReader(`{"source":"`+filepath.ToSlash(localSrc)+`"}`))
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, ownerReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner local import expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var importResp struct {
		Plugin PluginEntry `json:"plugin"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &importResp); err != nil {
		t.Fatalf("decode import resp: %v", err)
	}
	if importResp.Plugin.ID != "local-notes" || importResp.Plugin.Installed {
		t.Fatalf("expected staged uninstalled local-notes, got %+v", importResp.Plugin)
	}
	if doc, err := srv.pluginManager().ReadRecipe("local-notes"); err != nil || !strings.Contains(doc, "来自本地文件夹") {
		t.Fatalf("expected README.md fallback recipe, got %q err=%v", doc, err)
	}

	// 2. 通过模拟 GitHub tarball 导入 github:alice/demo-plugins/my-plug
	archiveBytes := makeTestTarGz(t, map[string]string{
		"repo-main/my-plug/plugin.yaml": `api_version: cc-stand.plugin/v1
id: my-plug
name: 社区示例插件
version: 0.2.0
summary: 从 GitHub tarball 导入
runtime:
  kind: cli
permissions:
  - id: demo.read
    label: 读取示例
    risk: read
actions:
  - id: ping
    name: Ping
    requires_permission: demo.read
    side_effect: read
    command: [echo, "{}"]
`,
		"repo-main/my-plug/RECIPE.md": "# 社区示例插件\n验证 GitHub 归档导入。",
	})
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/alice/demo-plugins/tarball" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(archiveBytes)
	}))
	defer ghSrv.Close()
	srv.pluginManager().githubArchiveBaseURL = ghSrv.URL

	ghReq := httptest.NewRequest(http.MethodPost, "/api/plugins/import", strings.NewReader(`{"source":"github:alice/demo-plugins/my-plug"}`))
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, ghReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("github import expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Lstat(filepath.Join(dataDir, "plugins", "my-plug", "evil-link")); err == nil {
		t.Fatalf("symlink inside tarball should have been skipped")
	}

	// 3. GET/PUT /api/plugins/source：支持自定义索引源、关闭、恢复默认，并拦截 Agent 写入
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/plugins/source", strings.NewReader(`{"url":"https://internal.example/plugins/index.json"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/plugins/source expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var srcInfo GallerySourceInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &srcInfo); err != nil {
		t.Fatalf("decode source info: %v", err)
	}
	if srcInfo.Source != "custom" || srcInfo.URL != "https://internal.example/plugins/index.json" {
		t.Fatalf("unexpected custom source info: %+v", srcInfo)
	}

	// 非法 URL 拒绝 400
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/plugins/source", strings.NewReader(`{"url":"not-a-url"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid source URL expected 400, got %d", rec.Code)
	}

	// Agent 尝试修改索引源拒绝 403
	agentSrcReq := httptest.NewRequest(http.MethodPut, "/api/plugins/source", strings.NewReader(`{"url":"off"}`))
	agentSrcReq.Header.Set(ProxyTurnCapabilityHeader, "agent-cap")
	agentSrcReq.Header.Set(ProxySubscriptionHeader, "sub_agent")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, agentSrcReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("agent PUT /api/plugins/source expected 403, got %d", rec.Code)
	}
}

func TestInitPluginScaffoldAndPublishCheck(t *testing.T) {
	parent := t.TempDir()
	res, err := InitPluginScaffold(PluginScaffoldOptions{
		ParentDir: parent,
		ID:        "my-notes",
		Name:      "我的笔记",
		Author:    "alice",
		Category:  "效率工具",
		WithPage:  true,
	})
	if err != nil {
		t.Fatalf("InitPluginScaffold failed: %v", err)
	}
	if !res.Check.OK || !res.Publish.OK {
		t.Fatalf("expected scaffold to pass check & publish check, got check=%+v publish=%+v", res.Check, res.Publish)
	}

	// 官方保留 ID 必须被拒绝
	if _, err := InitPluginScaffold(PluginScaffoldOptions{ParentDir: parent, ID: "todos"}); err == nil {
		t.Fatalf("expected reserved ID todos to be rejected")
	}

	// 目录内出现 .env 敏感文件时发布检查必须失败
	if err := os.WriteFile(filepath.Join(res.Dir, ".env"), []byte("SECRET=123\n"), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	pub := CheckPluginDirForPublish(res.Dir)
	if pub.OK {
		t.Fatalf("expected publish check to fail when .env exists")
	}
}

func TestHTTPPluginExecutorAndSSRFGuard(t *testing.T) {
	// 1. 生产默认模式下必须静态拒绝回环与云元数据地址
	for _, bad := range []string{
		"http://127.0.0.1:8420/api/plugins/foo/install",
		"http://localhost:8420/api/status",
		"http://169.254.169.254/latest/meta-data/",
		"http://100.100.100.200/latest/meta-data/",
		"http://0.0.0.0:8080/hook",
	} {
		if _, _, err := validatePluginHTTPTarget(bad, "", "POST"); err == nil {
			t.Fatalf("expected SSRF target %q to be blocked", bad)
		}
	}

	// 2. 启动本地测试 HTTP 端点验证正常 POST / GET 与重定向拦截
	var receivedMethod string
	var receivedAction string
	var receivedQuery string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/ok", http.StatusFound)
			return
		}
		receivedMethod = r.Method
		receivedAction = r.Header.Get("X-CC-Stand-Action-ID")
		receivedQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"synced":true,"count":3}`))
	}))
	defer ts.Close()

	prev := pluginHTTPAllowLoopbackForTest
	pluginHTTPAllowLoopbackForTest = true
	defer func() { pluginHTTPAllowLoopbackForTest = prev }()

	manifest := PluginManifest{
		APIVersion: pluginAPIVersion,
		ID:         "webhook-demo",
		Name:       "Webhook Demo",
		Runtime:    PluginRuntime{Kind: "http", Endpoint: ts.URL, TimeoutSec: 5},
	}

	out, err := executeHTTPPluginAction(context.Background(), manifest, PluginAction{
		ID:       "push",
		Endpoint: "/push",
		Method:   "POST",
	}, "stand-1", "cc-1", map[string]any{"msg": "hello"})
	if err != nil {
		t.Fatalf("executeHTTPPluginAction POST failed: %v", err)
	}
	if receivedMethod != http.MethodPost || receivedAction != "push" {
		t.Fatalf("unexpected POST headers/method: %s %s", receivedMethod, receivedAction)
	}
	outMap, ok := out.(map[string]any)
	if !ok || outMap["ok"] != true {
		t.Fatalf("unexpected POST result: %+v", out)
	}

	if _, err := executeHTTPPluginAction(context.Background(), manifest, PluginAction{
		ID:       "fetch",
		Endpoint: "/items",
		Method:   "GET",
	}, "stand-1", "", map[string]any{"limit": 10}); err != nil {
		t.Fatalf("executeHTTPPluginAction GET failed: %v", err)
	}
	if receivedMethod != http.MethodGet || !strings.Contains(receivedQuery, "limit=10") {
		t.Fatalf("unexpected GET method/query: %s %s", receivedMethod, receivedQuery)
	}

	// 禁止自动跟随重定向
	if _, err := executeHTTPPluginAction(context.Background(), manifest, PluginAction{
		ID:       "redir",
		Endpoint: "/redirect",
		Method:   "POST",
	}, "stand-1", "", nil); err == nil {
		t.Fatalf("expected 302 redirect to be rejected")
	}
}

func TestPluginApprovalTimeoutUnknownAndManualResolve(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer store.Close()

	// 起一个延迟超过 1s 超时阈值的测试端点
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
			w.WriteHeader(http.StatusOK)
		case <-r.Context().Done():
		}
	}))
	defer ts.Close()

	prev := pluginHTTPAllowLoopbackForTest
	pluginHTTPAllowLoopbackForTest = true
	defer func() { pluginHTTPAllowLoopbackForTest = prev }()

	pluginDir := filepath.Join(dataDir, "plugins", "slow-hook")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("mkdir plugin: %v", err)
	}
	manifest := fmt.Sprintf(`api_version: cc-stand.plugin/v1
id: slow-hook
name: 慢接口插件
version: 1.0.0
runtime:
  kind: http
  endpoint: %s
  timeout_sec: 1
permissions:
  - id: slow.write
    label: 触发外部写入
    risk: external_write
actions:
  - id: send
    name: 发送
    requires_permission: slow.write
    side_effect: external_write
    timeout_sec: 1
`, ts.URL)
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	cfg := dingconfig.Config{Runtime: dingconfig.RuntimeConfig{DataDir: dataDir}}
	cfg.ApplyDefaults()
	engine := NewEngine(&cfg, store)
	srv, err := NewServer(filepath.Join(dataDir, "config.yaml"), &cfg, engine)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()

	if _, err := srv.pluginManager().Install("slow-hook", []string{"slow.write"}, ""); err != nil {
		t.Fatalf("Install slow-hook: %v", err)
	}
	// 创建一条绑定 approval 策略的 CC
	cc := CCRule{
		ID:      "cc-slow",
		StandID: "root",
		Source:  CCSource{Kind: CCSourcePlugin, Ref: "slow-hook:tick"},
		Boundary: &CCBoundary{
			AllowedActions: []string{"plugin:slow-hook:send"},
			SendPolicy:     dingconfig.SendPolicyApproval,
		},
	}
	if _, err := store.PutCC(cc, time.Now()); err != nil {
		t.Fatalf("PutCC: %v", err)
	}

	// 1. 触发动作进入 pending 审批单
	rec := httptest.NewRecorder()
	actReq := httptest.NewRequest(http.MethodPost, "/api/plugins/slow-hook/actions/send", strings.NewReader(`{"stand_id":"root","cc_id":"cc-slow","params":{"x":"1"}}`))
	srv.Handler().ServeHTTP(rec, actReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("action expected 200 pending_approval, got %d: %s", rec.Code, rec.Body.String())
	}
	var actResp struct {
		Status   string               `json:"status"`
		Approval PluginActionApproval `json:"approval"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &actResp); err != nil {
		t.Fatalf("decode actResp: %v", err)
	}
	if actResp.Status != "pending_approval" || actResp.Approval.ID == "" {
		t.Fatalf("unexpected actResp: %+v", actResp)
	}

	// 2. 本人批准执行，由于端点超时应进入 unknown 人工核对状态
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/approvals/"+actResp.Approval.ID+"/approve", nil))
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("timed-out approve expected 504, got %d: %s", rec.Code, rec.Body.String())
	}
	got, ok, err := store.GetPluginActionApproval(actResp.Approval.ID)
	if err != nil || !ok || got.Status != "unknown" {
		t.Fatalf("expected approval status=unknown after timeout, got %+v err=%v", got, err)
	}

	// 3. 本人核对目标平台后手动标记为 executed
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(
		http.MethodPost,
		"/api/plugins/approvals/"+actResp.Approval.ID+"/resolve",
		strings.NewReader(`{"outcome":"executed","note":"已在目标系统确认生效"}`),
	))
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	got, _, _ = store.GetPluginActionApproval(actResp.Approval.ID)
	if got.Status != "executed" {
		t.Fatalf("expected resolved status=executed, got %s", got.Status)
	}
}

func TestUpdateInstalledPluginFromSourcePreservesDataAndReapproves(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer store.Close()

	pm := NewPluginManager(dataDir, store)

	// 源目录 v1（仅 read 权限）
	srcDir := filepath.Join(t.TempDir(), "crm-sync")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	v1YAML := `api_version: cc-stand.plugin/v1
id: crm-sync
name: CRM 同步
version: 1.0.0
summary: v1
author: alice
runtime:
  kind: cli
permissions:
  - id: crm.read
    label: 读取 CRM
    risk: read
actions:
  - id: list
    name: 列表
    requires_permission: crm.read
    side_effect: read
    command: [sh, -c, "echo ok"]
`
	if err := os.WriteFile(filepath.Join(srcDir, "plugin.yaml"), []byte(v1YAML), 0o644); err != nil {
		t.Fatalf("write v1: %v", err)
	}

	if _, err := pm.ImportPluginFromSource(context.Background(), srcDir); err != nil {
		t.Fatalf("import v1: %v", err)
	}
	if _, err := pm.Install("crm-sync", []string{"crm.read"}, ""); err != nil {
		t.Fatalf("install v1: %v", err)
	}
	// 在 plugin-data/crm-sync/ 写入用户持久化数据，验证更新不会清掉
	userDataFile := filepath.Join(pm.PluginDataDir("crm-sync"), "graph.db")
	if err := os.MkdirAll(filepath.Dir(userDataFile), 0o700); err != nil {
		t.Fatalf("mkdir data dir: %v", err)
	}
	if err := os.WriteFile(userDataFile, []byte("precious-user-data"), 0o600); err != nil {
		t.Fatalf("write user data: %v", err)
	}

	// 源目录升级到 v2，新增 external_write 权限
	v2YAML := v1YAML + `  - id: crm.write
    label: 写入外部 CRM
    risk: external_write
`
	// 把 crm.write 放到 permissions 段（直接写完整 v2 清单）
	v2YAML = `api_version: cc-stand.plugin/v1
id: crm-sync
name: CRM 同步
version: 2.0.0
summary: v2
author: alice
runtime:
  kind: cli
permissions:
  - id: crm.read
    label: 读取 CRM
    risk: read
  - id: crm.write
    label: 写入外部 CRM
    risk: external_write
actions:
  - id: list
    name: 列表
    requires_permission: crm.read
    side_effect: read
    command: [sh, -c, "echo ok"]
`
	if err := os.WriteFile(filepath.Join(srcDir, "plugin.yaml"), []byte(v2YAML), 0o644); err != nil {
		t.Fatalf("write v2: %v", err)
	}

	updated, err := pm.UpdateInstalledPluginFromSource(context.Background(), "crm-sync", "")
	if err != nil {
		t.Fatalf("UpdateInstalledPluginFromSource: %v", err)
	}
	if updated.Version != "2.0.0" {
		t.Fatalf("expected version 2.0.0, got %s", updated.Version)
	}
	if updated.Status != "pending_reapproval" {
		t.Fatalf("expected pending_reapproval after permission expansion, got %s", updated.Status)
	}
	// 验证 plugin-data/crm-sync/graph.db 原封不动保留
	raw, err := os.ReadFile(userDataFile)
	if err != nil || string(raw) != "precious-user-data" {
		t.Fatalf("plugin-data must survive plugin update: %q err=%v", string(raw), err)
	}
}

func TestPluginDirFingerprintDetectsChanges(t *testing.T) {
	root := t.TempDir()
	fp0 := pluginDirFingerprint(root)
	dir := filepath.Join(root, "alpha")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte("id: alpha\nname: Alpha\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	fp1 := pluginDirFingerprint(root)
	if fp1 == fp0 || fp1 == "" {
		t.Fatalf("expected fingerprint change after adding plugin: fp0=%q fp1=%q", fp0, fp1)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte("id: alpha\nname: Alpha v2\n"), 0o644); err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	fp2 := pluginDirFingerprint(root)
	if fp2 == fp1 {
		t.Fatalf("expected fingerprint change after editing plugin.yaml: fp1=%q fp2=%q", fp1, fp2)
	}
	if err := os.WriteFile(filepath.Join(dir, "run.py"), []byte("print(1)\n"), 0o644); err != nil {
		t.Fatalf("write script: %v", err)
	}
	if fp3 := pluginDirFingerprint(root); fp3 == fp2 {
		t.Fatalf("expected fingerprint change after adding a script: %q", fp3)
	}
}
