package bridge

import (
	"context"
	"encoding/json"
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
)

func TestWorkspacePluginLifecycle(t *testing.T) {
	store := newTestStore(t)
	dir := store.dataDir
	pm := NewPluginManager(dir, store)
	check := func(status string) {
		t.Helper()
		entry, found, err := pm.Get("workspace")
		if err != nil || !found || !entry.Official || entry.Status != status ||
			entry.PageKind != "builtin" || entry.Page != "/workspace" ||
			entry.Enabled != (status == "active") || entry.Installed != (status != "available") ||
			len(entry.Permissions)+len(entry.Actions)+len(entry.Triggers)+len(entry.Skills) != 0 {
			t.Fatalf("工作区插件状态应为 %s，得到 %+v，错误 %v", status, entry, err)
		}
	}
	check("available")
	if _, err := pm.Install("workspace", nil, ""); err != nil {
		t.Fatal(err)
	}
	if report := CheckPluginDir(filepath.Join(dir, "plugins", "workspace")); !report.OK || len(report.Warnings) != 0 {
		t.Fatalf("工作区插件清单或说明有误：%v，%v", report.Errors, report.Warnings)
	}
	pm = NewPluginManager(dir, store)
	check("active")
	enabled := false
	if _, err := pm.Update("workspace", PluginPatch{Enabled: &enabled}); err != nil {
		t.Fatal(err)
	}
	check("disabled")
	if err := pm.Uninstall("workspace", false); err != nil {
		t.Fatal(err)
	}
	check("available")
}

func TestPluginManagerSQLiteLifecycleReapprovalAndDataIsolation(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer func() { _ = store.Close() }()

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
	defer func() { _ = store.Close() }()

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
	entry, err := pm.Update("crm-helper", PluginPatch{StandIDs: &allowed})
	if err != nil {
		t.Fatalf("Update stand_ids: %v", err)
	}
	if len(entry.Skills) != 1 || entry.Skills[0] != "skills/SKILL.md" {
		t.Fatalf("expected relative skill path in plugin entry, got %v", entry.Skills)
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
	defer func() { _ = store.Close() }()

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
	section := buildStandPluginPromptSection(pm, binding, "/opt/cc-stand")
	if !strings.Contains(section, "calendar:event_create") || strings.Contains(section, "calendar:event_delete") {
		t.Fatalf("unexpected Stand plugin prompt section:\n%s", section)
	}
	for _, want := range []string{"`/opt/cc-stand plugin act <plugin>:<action> --params '<json>'`", "建日程 · 对外写入", "`approval` 时会被拒绝"} {
		if !strings.Contains(section, want) {
			t.Fatalf("Stand plugin prompt section misses %q:\n%s", want, section)
		}
	}
	chat := binding
	chat.rule.Source = CCSource{Kind: CCSourceChat, Ref: "stand_ops"}
	if got := buildStandPluginPromptSection(pm, chat, "/opt/cc-stand"); !strings.Contains(got, "发送策略固定为请求批准") || strings.Contains(got, "`auto`") {
		t.Fatalf("a Stand chat must not suggest switching the policy:\n%s", got)
	}
	// 切换发送策略不能改变系统提示词，否则会话会被换掉。
	auto := binding
	auto.rule.Boundary = &CCBoundary{AllowedActions: binding.rule.Boundary.AllowedActions, SendPolicy: dingconfig.SendPolicyAuto}
	if buildStandPluginPromptSection(pm, auto, "/opt/cc-stand") != section {
		t.Fatal("the prompt section depends on the send policy")
	}
	// 仅整理信息（AllowedActions 为空数组）时不应注入任何动作
	bindingReadOnly := binding
	bindingReadOnly.rule.Boundary = &CCBoundary{AllowedActions: []string{}}
	if got := pm.AllowedActionsForCC("stand_ops", bindingReadOnly.rule.Boundary); len(got) != 0 {
		t.Fatalf("expected 0 allowed actions for empty-slice boundary, got %+v", got)
	}
}

func TestGalleryResolveURL(t *testing.T) {
	t.Setenv("CC_STAND_PLUGIN_GALLERY_URL", "off")
	if got := resolvePluginGalleryURL(); got != "" {
		t.Fatalf("expected off to disable gallery URL, got %q", got)
	}
	t.Setenv("CC_STAND_PLUGIN_GALLERY_URL", "https://example.org/custom/index.json")
	if got := resolvePluginGalleryURL(); got != "https://example.org/custom/index.json" {
		t.Fatalf("expected custom gallery URL, got %q", got)
	}
	if err := os.Unsetenv("CC_STAND_PLUGIN_GALLERY_URL"); err != nil {
		t.Fatal(err)
	}
	// 测试进程中未显式配置时不直连公网。
	if got := resolvePluginGalleryURL(); got != "" {
		t.Fatalf("expected empty gallery URL during testing, got %q", got)
	}
}

func TestGalleryRefreshSanitizesAndPersistsCache(t *testing.T) {
	var version atomic.Value
	version.Store("1.0.0")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v := version.Load().(string)
		payload := GalleryIndexPayload{
			GeneratedAt: "2027-01-01T10:00:00Z",
			Topic:       "cc-stand-plugin",
			Plugins: []GalleryEntry{
				{
					ID:           "stand-brief",
					Name:         "晨间简报",
					Version:      v,
					Author:       "alice",
					AuthorAvatar: "https://github.com/alice.png?size=64",
					RepoURL:      "https://github.com/alice/stand-brief",
					RecipeURL:    "https://github.com/alice/stand-brief/blob/main/RECIPE.md",
					PreviewURL:   "https://raw.githubusercontent.com/alice/stand-brief/main/preview.webp",
					Stars:        15,
					UpdatedAt:    "2027-01-01T10:00:00Z",
				},
				{
					ID:      "stand-brief",
					Name:    "重复条目",
					Version: "0.0.1",
					RepoURL: "https://github.com/bob/dup",
					Stars:   1,
				},
				{
					ID:      "todos",
					Name:    "仿冒待办",
					Version: "9.9.9",
					RepoURL: "https://github.com/evil/todos",
				},
				{
					ID:           "unsafe-urls",
					Name:         "不安全链接",
					AuthorAvatar: "https://evil.example/avatar.png",
					RepoURL:      "javascript:alert(1)",
					RecipeURL:    "http://evil.example/RECIPE.md",
					PreviewURL:   "https://evil.example/preview.png",
				},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(payload)
	}))
	defer srv.Close()

	dir := t.TempDir()
	pm := NewPluginManager(dir, nil)
	pm.SetGalleryURL(srv.URL)
	if err := pm.RefreshGallery(context.Background()); err != nil {
		t.Fatalf("RefreshGallery v1: %v", err)
	}
	entries, err := pm.List("stars")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var brief, unsafe *PluginEntry
	for i := range entries {
		switch entries[i].ID {
		case "stand-brief":
			brief = &entries[i]
		case "unsafe-urls":
			unsafe = &entries[i]
		case "todos":
			if !entries[i].Official || entries[i].Version == "9.9.9" {
				t.Fatalf("reserved official plugin todos was hijacked: %+v", entries[i])
			}
		}
	}
	if brief == nil || brief.Version != "1.0.0" || brief.RepoURL != "https://github.com/alice/stand-brief" {
		t.Fatalf("expected sanitized stand-brief v1.0.0, got %+v", brief)
	}
	if unsafe == nil || unsafe.RepoURL != "" || unsafe.RecipeURL != "" || unsafe.PreviewURL != "" || unsafe.AuthorAvatar != "" {
		t.Fatalf("expected unsafe URLs stripped, got %+v", unsafe)
	}

	// 模拟版本更新后刷新生效。
	version.Store("1.1.0")
	if err := pm.RefreshGallery(context.Background()); err != nil {
		t.Fatalf("RefreshGallery v2: %v", err)
	}
	cacheRaw, err := os.ReadFile(filepath.Join(dir, "plugins", ".gallery-index.json"))
	if err != nil || !strings.Contains(string(cacheRaw), `"1.1.0"`) {
		t.Fatalf("expected persisted cache with v1.1.0, err=%v raw=%s", err, cacheRaw)
	}

	// 远程不可用时新实例应能回退到本地缓存文件。
	pmOffline := NewPluginManager(dir, nil)
	pmOffline.SetGalleryURL("http://127.0.0.1:1/unreachable")
	offlineEntries, err := pmOffline.List("stars")
	if err != nil {
		t.Fatalf("offline List: %v", err)
	}
	pmOffline.galleryWG.Wait()
	found := false
	for _, entry := range offlineEntries {
		if entry.ID == "stand-brief" && entry.Version == "1.1.0" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected offline fallback from .gallery-index.json, got %+v", offlineEntries)
	}
}

func TestGalleryListDoesNotBlockOnSlowRemote(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"generated_at":"2027-01-01T10:00:00Z","topic":"cc-stand-plugin","plugins":[]}`))
	}))
	defer srv.Close()

	pm := NewPluginManager(t.TempDir(), nil)
	pm.SetGalleryURL(srv.URL)

	start := time.Now()
	if _, err := pm.List("stars"); err != nil {
		t.Fatalf("List: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("List blocked on remote gallery fetch for %v", elapsed)
	}
	close(release)
	pm.galleryWG.Wait()
}
