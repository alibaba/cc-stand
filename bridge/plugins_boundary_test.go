package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

const boundaryPluginManifest = `api_version: cc-stand.plugin/v1
id: my-plug
name: 示例插件
version: 0.1.0
runtime:
  kind: cli
permissions:
  - id: ext
    label: 写入外部系统
    risk: external_write
  - id: look
    label: 读取
    risk: read
actions:
  - id: push
    name: 推送
    requires_permission: ext
    command: ["./act.sh"]
`

// consoleRequest 是本人在这台电脑的控制台页面上发的请求。
func consoleRequest(method, path, body string) *http.Request {
	r := httptest.NewRequest(method, "http://127.0.0.1:8420"+path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:50000"
	r.Header.Set("Origin", "http://127.0.0.1:8420")
	return r
}

// 没有 Agent 在跑时也不信匿名请求：填了自动发送的 CC 也不能执行动作，别的网页和匿名的远程请求不能导入；
// 从其他设备打开的控制台可以。
func TestPluginEndpointsAlwaysVerifyTheOwner(t *testing.T) {
	f := newApprovalFixture(t)
	pluginDir := filepath.Join(f.dir, "plugins", "my-plug")
	writeTestPlugin(t, pluginDir, boundaryPluginManifest, "echo ran > \"$CC_STAND_PLUGIN_DATA_DIR/ran\"\necho '{}'\n")
	if _, err := f.store.PutCC(CCRule{
		ID: "cc-auto", StandID: "root", State: CCStateActive,
		Source:   CCSource{Kind: CCSourcePlugin, Ref: "my-plug:tick"},
		Boundary: &CCBoundary{AllowedActions: []string{"plugin:my-plug:push"}, SendPolicy: dingconfig.SendPolicyAuto},
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "other")
	writeTestPlugin(t, src, strings.Replace(boundaryPluginManifest, "id: my-plug", "id: other-plug", 1), "")
	importBody := fmt.Sprintf(`{"source":%q}`, filepath.ToSlash(src))
	const installBody, runBody = `{"granted_permissions":["ext","look"]}`, `{"cc_id":"cc-auto","params":{}}`

	send := func(step string, want int, method, path, body string, change func(*http.Request)) {
		t.Helper()
		r := consoleRequest(method, path, body)
		if change != nil {
			change(r)
		}
		rec := httptest.NewRecorder()
		f.server.Handler().ServeHTTP(rec, r)
		if rec.Code != want {
			t.Fatalf("%s = %d %s, want %d", step, rec.Code, rec.Body.String(), want)
		}
	}
	commandLine := func(r *http.Request) { r.Header.Del("Origin") }
	anotherPage := func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }
	anotherDevice := func(r *http.Request) {
		r.RemoteAddr, r.Host = "192.0.2.7:443", "192.0.2.1:8420"
		r.Header.Set("Origin", "http://192.0.2.1:8420")
	}
	remoteAnonymous := func(r *http.Request) {
		anotherDevice(r)
		r.Header.Del("Origin")
	}

	const install, run, importPath = "/api/plugins/my-plug/install", "/api/plugins/my-plug/actions/push", "/api/plugins/import"
	send("anonymous install", http.StatusForbidden, http.MethodPost, install, installBody, commandLine)
	send("cross-site install", http.StatusForbidden, http.MethodPost, install, installBody, anotherPage)
	send("console install", http.StatusOK, http.MethodPost, install, installBody, nil)

	send("anonymous run", http.StatusForbidden, http.MethodPost, run, runBody, commandLine)
	send("cross-site run", http.StatusForbidden, http.MethodPost, run, runBody, anotherPage)
	ran := filepath.Join(f.dir, "plugin-data", "my-plug", "ran")
	if _, err := os.Stat(ran); !os.IsNotExist(err) {
		t.Fatalf("a rejected request ran the plugin: %v", err)
	}
	send("console run", http.StatusOK, http.MethodPost, run, runBody, nil)
	if _, err := os.Stat(ran); err != nil {
		t.Fatalf("the owner's request did not run the plugin: %v", err)
	}

	send("cross-site import", http.StatusForbidden, http.MethodPost, importPath, importBody, anotherPage)
	send("anonymous import from another device", http.StatusForbidden, http.MethodPost, importPath, importBody, remoteAnonymous)
	send("console import from another device", http.StatusOK, http.MethodPost, importPath, importBody, anotherDevice)
	send("command line import", http.StatusOK, http.MethodPost, importPath, importBody, commandLine)
	send("cross-site gallery source", http.StatusForbidden, http.MethodPut, "/api/plugins/source", `{"url":"off"}`, anotherPage)
}

func writeTestPlugin(t *testing.T, dir, manifest, script string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "act.sh"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// 插件放在仓库根目录：归档的顶层目录是 owner-repo-sha，以清单里的 id 为准。
func TestImportPluginAtRepositoryRoot(t *testing.T) {
	pm := NewPluginManager(t.TempDir(), nil)
	manifest := boundaryPluginManifest
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(makeTestTarGz(t, map[string]string{
			"alice-Some_Repo-abc1234/plugin.yaml": manifest,
			"alice-Some_Repo-abc1234/act.sh":      "#!/bin/sh\n",
		}))
	}))
	defer gh.Close()
	pm.githubArchiveBaseURL = gh.URL

	entry, err := pm.ImportPluginFromSource(context.Background(), "github:alice/Some_Repo")
	if err != nil || entry.ID != "my-plug" || entry.Installed {
		t.Fatalf("import = %+v, %v", entry, err)
	}
	if _, err := pm.Install("my-plug", []string{"ext", "look"}, ""); err != nil {
		t.Fatal(err)
	}
	manifest = strings.Replace(boundaryPluginManifest, "0.1.0", "0.2.0", 1)
	if entry, err = pm.UpdateInstalledPluginFromSource(context.Background(), "my-plug", ""); err != nil || entry.Version != "0.2.0" {
		t.Fatalf("update from source = %+v, %v", entry, err)
	}

	for _, bad := range []string{"id: todos", "name: 没有 id"} {
		manifest = strings.Replace(boundaryPluginManifest, "id: my-plug", bad, 1)
		if bad == "name: 没有 id" {
			manifest = strings.Replace(boundaryPluginManifest, "id: my-plug\n", "", 1)
		}
		if _, err := pm.ImportPluginFromSource(context.Background(), "github:alice/Some_Repo"); err == nil {
			t.Fatalf("import with %q should be rejected", bad)
		}
	}
}

// 本人同意的是当时那份文件：之后任何文件变了插件就停下，重新确认后才继续运行。
func TestPluginStopsUntilReapprovedWhenItsFilesChange(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	pm := NewPluginManager(dir, store)
	expect := func(step, id, want string) {
		t.Helper()
		if entry, ok, err := pm.Get(id); err != nil || !ok || entry.Status != want {
			t.Fatalf("%s: status=%q (%s) ok=%v err=%v, want %s", step, entry.Status, entry.Error, ok, err, want)
		}
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	update := func(patch PluginPatch) {
		t.Helper()
		if _, err := pm.Update("my-plug", patch); err != nil {
			t.Fatal(err)
		}
	}
	updateFromSource := func() {
		t.Helper()
		if _, err := pm.UpdateInstalledPluginFromSource(context.Background(), "my-plug", ""); err != nil {
			t.Fatal(err)
		}
	}

	src := filepath.Join(t.TempDir(), "src")
	writeTestPlugin(t, src, boundaryPluginManifest, "echo one\n")
	if _, err := pm.ImportPluginFromSource(context.Background(), src); err != nil {
		t.Fatal(err)
	}
	if _, err := pm.Install("my-plug", []string{"ext", "look"}, ""); err != nil {
		t.Fatal(err)
	}
	updateFromSource()
	expect("update without changes", "my-plug", "active")

	// 权限没变、只换了脚本，也要重新确认；切换开关不算确认。
	writeTestPlugin(t, src, boundaryPluginManifest, "echo version two\n")
	updateFromSource()
	expect("new script", "my-plug", "pending_reapproval")
	if _, _, _, err := pm.AuthorizeAction("my-plug", "push", ""); !errors.Is(err, ErrPluginDisabled) || !strings.Contains(err.Error(), "文件和上次确认时不同") {
		t.Fatalf("action of a changed plugin = %v", err)
	}
	on := true
	update(PluginPatch{Enabled: &on})
	expect("enabled again", "my-plug", "pending_reapproval")
	update(PluginPatch{GrantedPermissions: &[]string{"ext", "look"}})
	expect("reapproved", "my-plug", "active")

	// 重启后仍按确认过的内容判断；解释器缓存和数据目录不算，新增文件算，改回去就恢复。
	pm = NewPluginManager(dir, store)
	plugin := filepath.Join(dir, "plugins", "my-plug")
	write(filepath.Join(plugin, "__pycache__", "act.pyc"), "cache")
	write(filepath.Join(pm.PluginDataDir("my-plug"), "state.json"), "{}")
	expect("runtime files", "my-plug", "active")
	write(filepath.Join(plugin, "lib", "extra.py"), "print(1)")
	expect("added file", "my-plug", "pending_reapproval")
	if err := os.RemoveAll(filepath.Join(plugin, "lib")); err != nil {
		t.Fatal(err)
	}
	expect("restored", "my-plug", "active")

	// 官方插件的实现编在程序里，改说明不用确认；清单改成运行外部命令就要确认。
	if _, err := pm.Install("todos", []string{"todo.read", "todo.write"}, ""); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(dir, "plugins", "todos", "RECIPE.md"), "我的备注")
	expect("official recipe", "todos", "active")
	write(filepath.Join(dir, "plugins", "todos", "plugin.yaml"), `id: todos
name: 待办
permissions:
  - id: todo.read
    label: 读取待办
    risk: read
triggers:
  - id: tick
    name: 定时
    requires_permission: todo.read
    command: [sh, -c, "echo '[]'"]
`)
	expect("official manifest running a command", "todos", "pending_reapproval")
}

// 要不要批准取动作和权限中较高的一档：漏填跟着权限走，写低了清单不合法。
func TestActionSideEffectFollowsPermissionRisk(t *testing.T) {
	report := CheckPluginYAML("my-plug", boundaryPluginManifest)
	if !report.OK || report.Manifest.Actions[0].SideEffect != "external_write" {
		t.Fatalf("omitted side_effect = %+v", report)
	}
	understated := strings.Replace(boundaryPluginManifest, "requires_permission: ext", "requires_permission: ext\n    side_effect: read", 1)
	if report := CheckPluginYAML("my-plug", understated); report.OK {
		t.Fatal("side_effect below the permission risk must be rejected")
	}
	overstated := strings.Replace(boundaryPluginManifest, "requires_permission: ext", "requires_permission: look\n    side_effect: external_write", 1)
	if report := CheckPluginYAML("my-plug", overstated); !report.OK || len(report.Warnings) == 0 {
		t.Fatalf("side_effect above the permission risk should only warn: %+v", report)
	}
}

func TestCLIPluginSubprocessDoesNotWaitForLeftoverChildren(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	pm := NewPluginManager(t.TempDir(), nil)
	dir := filepath.Join(pm.rootDir, "my-plug")
	marker := filepath.Join(t.TempDir(), "child-survived")
	run := func(script string, timeout time.Duration) ([]byte, time.Duration, error) {
		writeTestPlugin(t, dir, boundaryPluginManifest, script)
		start := time.Now()
		out, err := runCLIPluginSubprocess(context.Background(), pm, "my-plug", []string{"./act.sh"}, timeout, "", "", "push", nil)
		return out, time.Since(start), err
	}

	// 超时：连同后台子进程一起结束，按时返回。
	_, took, err := run(fmt.Sprintf("(sleep 6; touch %q) &\nsleep 30\n", marker), time.Second)
	if err == nil || !isPluginActionOutcomeUnknown(err) || took > 5*time.Second {
		t.Fatalf("timeout: err=%v after %s", err, took)
	}
	// 正常退出、留下占着管道的子进程：结果有效，不等子进程。
	out, took, err := run(fmt.Sprintf("(sleep 6; touch %q) &\necho '{\"ok\":1}'\n", marker), 20*time.Second)
	if err != nil || string(out) != `{"ok":1}` || took > 5*time.Second {
		t.Fatalf("leftover child: out=%q err=%v after %s", out, err, took)
	}
	// 脚本自己报错：明确失败，不算结果不明。
	if _, _, err := run("exit 3\n", 5*time.Second); err == nil || isPluginActionOutcomeUnknown(err) {
		t.Fatalf("non-zero exit = %v, want a definite failure", err)
	}
	time.Sleep(7 * time.Second)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("a leftover child outlived the plugin command: %v", err)
	}
}

// 一个检查卡住不返回：心跳继续，其他插件照常检查，卡住的那个不重复启动；停用后不再检查。
func TestPluginTriggerRunnerIsolatesAStuckCheck(t *testing.T) {
	stuck := PluginWatch{PluginID: "slow", TriggerID: "t", CCID: "cc1", trigger: PluginTrigger{Command: []string{"x"}}}
	healthy := PluginWatch{PluginID: "calendar", TriggerID: "before_event", CCID: "cc2"}
	var healthyOn atomic.Bool
	healthyOn.Store(true)
	var stuckRuns, healthyRuns, ticks atomic.Int32
	runner := newPluginTriggerRunner(func() ([]PluginWatch, error) {
		ticks.Add(1)
		if healthyOn.Load() {
			return []PluginWatch{stuck, healthy}, nil
		}
		return []PluginWatch{stuck}, nil
	}, func(ctx context.Context, watches []PluginWatch, _ time.Time) {
		if watches[0].PluginID == "slow" {
			stuckRuns.Add(1)
			<-ctx.Done()
			return
		}
		healthyRuns.Add(1)
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); runner.run(ctx, 5*time.Millisecond) }()

	waitFor(t, 5*time.Second, func() bool { return healthyRuns.Load() >= 5 }, "other plugins to keep running")
	if got := stuckRuns.Load(); got != 1 {
		t.Fatalf("stuck check started %d times, want 1", got)
	}
	healthyOn.Store(false)
	seen := ticks.Load()
	waitFor(t, 5*time.Second, func() bool { return ticks.Load() >= seen+2 }, "heartbeat to continue")
	runs := healthyRuns.Load()
	seen = ticks.Load()
	waitFor(t, 5*time.Second, func() bool { return ticks.Load() >= seen+5 }, "heartbeat to continue")
	if healthyRuns.Load() != runs {
		t.Fatal("a plugin that is no longer watched was still checked")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runner did not stop")
	}
}

// 索引访问不了时，插件列表和动作鉴权不跟着等。
func TestSlowGalleryDoesNotBlockThePluginManager(t *testing.T) {
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release
		_ = json.NewEncoder(w).Encode(GalleryIndexPayload{Plugins: []GalleryEntry{{ID: "alpha", Name: "Alpha"}}})
	}))
	defer slow.Close()
	pm := NewPluginManager(t.TempDir(), nil)
	pm.galleryURL = slow.URL
	changed := make(chan struct{}, 1)
	pm.onGalleryChanged = func() { changed <- struct{}{} }

	start := time.Now()
	if _, err := pm.List("stars"); err != nil {
		t.Fatal(err)
	}
	_, _, _, _ = pm.AuthorizeAction("todos", "todo_list", "")
	if took := time.Since(start); took > time.Second {
		t.Fatalf("list and authorize waited %s for the gallery", took)
	}
	close(release)
	select {
	case <-changed:
	case <-time.After(5 * time.Second):
		t.Fatal("no notification after the gallery was refreshed")
	}
	if entry, ok, err := pm.Get("alpha"); err != nil || !ok || entry.Name != "Alpha" {
		t.Fatalf("refreshed entry = %+v ok=%v err=%v", entry, ok, err)
	}
}

// 逾期触发只管 CC 建立之后、一天之内到点的待办；脚本没给时间时同一对象只触发一次。
func TestPluginTriggersDoNotFloodOnHistoryOrMissingTime(t *testing.T) {
	now := time.Now()
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	overdue := PluginWatch{PluginID: "todos", TriggerID: "overdue", cc: CCRule{
		ID: "cc-overdue", StandID: "root", CreatedAt: now.Add(-48 * time.Hour).UnixMilli(),
		Source: CCSource{Kind: CCSourcePlugin, Ref: "todos:overdue"},
	}}
	deps := PluginTriggerDependencies{ListTodos: func(context.Context) ([]platformapi.TodoTask, error) {
		return []platformapi.TodoTask{
			{ID: "before-cc", Title: "a", DueAt: at(-72 * time.Hour)},
			{ID: "too-old", Title: "b", DueAt: at(-30 * time.Hour)},
			{ID: "recent", Title: "c", DueAt: at(-time.Hour)},
		}, nil
	}}
	matches, err := matchPluginWatches(context.Background(), store, nil, deps, []PluginWatch{overdue}, now)
	if err != nil || len(matches) != 1 || matches[0].EntityID != "recent" {
		t.Fatalf("overdue matches = %+v, %v", matches, err)
	}
	overdue.cc.CreatedAt = now.Add(-30 * time.Minute).UnixMilli()
	if matches, _ := matchPluginWatches(context.Background(), store, nil, deps, []PluginWatch{overdue}, now); len(matches) != 0 {
		t.Fatalf("todos overdue before the CC existed still fired: %+v", matches)
	}

	if runtime.GOOS == "windows" {
		return
	}
	pm := NewPluginManager(t.TempDir(), store)
	writeTestPlugin(t, filepath.Join(pm.rootDir, "my-plug"), boundaryPluginManifest, `echo '{"events":[{"entity_id":"e1","title":"x"}]}'`+"\n")
	probe := PluginWatch{PluginID: "my-plug", TriggerID: "t", trigger: PluginTrigger{ID: "t", Command: []string{"./act.sh"}},
		manifest: PluginManifest{ID: "my-plug"}, cc: CCRule{ID: "cc-probe", Source: CCSource{Kind: CCSourcePlugin, Ref: "my-plug:t"}}}
	keys := map[string]bool{}
	for i := range 2 {
		matches, err := matchPluginWatches(context.Background(), store, pm, PluginTriggerDependencies{}, []PluginWatch{probe}, now.Add(time.Duration(i)*time.Minute))
		if err != nil || len(matches) != 1 {
			t.Fatalf("probe = %+v, %v", matches, err)
		}
		keys[matches[0].DedupKey] = true
	}
	if len(keys) != 1 {
		t.Fatalf("a probe without occurrence_time produced %d dedup keys", len(keys))
	}
}

// 「结束后 N 分钟」取最大值时，查询窗口也要盖得住。
func TestAfterEventLookbackCoversTheLongestDelay(t *testing.T) {
	watch := func(minutes int) PluginWatch {
		return PluginWatch{cc: CCRule{Source: CCSource{Kind: CCSourcePlugin, Ref: "calendar:after_event"},
			When: dingconfig.CCWhen{PluginParams: map[string]any{"delay_minutes": minutes}}}}
	}
	if got := calendarLookback([]PluginWatch{watch(5), watch(240)}); got < 8*time.Hour {
		t.Fatalf("lookback = %s, a 4-hour meeting with a 240-minute delay would be missed", got)
	}
	if got := calendarLookback(nil); got != calendarEventSpan {
		t.Fatalf("lookback without after_event = %s", got)
	}
}

// 没了结的审批单不受条数限制，较早的待批准单不会被历史记录挤掉。
func TestOpenApprovalsAreNeverTruncated(t *testing.T) {
	f := newApprovalFixture(t)
	base := time.Now().Add(-time.Hour)
	add := func(status string, n int, offset time.Duration) {
		for i := range n {
			if _, err := f.store.CreatePluginActionApproval(PluginActionApproval{
				PluginID: "p", ActionID: "a", Status: status, CreatedAt: base.Add(offset + time.Duration(i)*time.Millisecond),
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	add("pending", 60, 0)
	add("unknown", 1, 0)
	add("executed", 70, time.Minute)
	count := func(status string) map[string]int {
		list, err := f.store.ListPluginActionApprovals(status, 50)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]int{}
		for _, rec := range list {
			got[rec.Status]++
		}
		return got
	}
	if got := count("all"); got["pending"] != 60 || got["unknown"] != 1 || got["executed"] != 50 {
		t.Fatalf("all = %v", got)
	}
	if got := count("pending"); got["pending"] != 60 || len(got) != 1 {
		t.Fatalf("pending = %v", got)
	}
}

// 来源地址：没指定分支时跟随默认分支；安装请求里的展示链接不覆盖导入来源；授权前能看到命令和地址。
func TestPluginSourceAndExternalCallsAreRecorded(t *testing.T) {
	url := formatGitHubSourceURL(githubRepoRef{Owner: "alice", Repo: "plugs", Subdir: "my-plug"})
	ref, ok, err := parseGitHubPluginSource(url)
	if err != nil || !ok || ref.Branch != "HEAD" || ref.Subdir != "my-plug" {
		t.Fatalf("round trip of %q = %+v ok=%v err=%v", url, ref, ok, err)
	}

	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	pm := NewPluginManager(t.TempDir(), store)
	src := filepath.Join(t.TempDir(), "anywhere")
	writeTestPlugin(t, src, boundaryPluginManifest, "")
	entry, err := pm.ImportPluginFromSource(context.Background(), src)
	if err != nil || len(entry.RunCommands) != 1 || entry.RunCommands[0] != "./act.sh" || len(entry.RequestURLs) != 0 {
		t.Fatalf("import = %+v, %v", entry, err)
	}
	if _, err := pm.Install("my-plug", []string{"ext", "look"}, "https://example.com/homepage"); err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(src)
	if st, _, _ := store.GetPluginState("my-plug"); st.SourceURL != real {
		t.Fatalf("source = %q, want the import path %q", st.SourceURL, real)
	}
	_, urls := pluginExternalCalls(PluginManifest{Runtime: PluginRuntime{Kind: "http", Endpoint: "https://api.example.com/hook"}, Actions: []PluginAction{{ID: "send"}}})
	if len(urls) != 1 || urls[0] != "https://api.example.com/hook" {
		t.Fatalf("request urls = %v", urls)
	}
}

type approvalFixture struct {
	dir    string
	store  *Store
	engine *Engine
	server *Server
}

func newApprovalFixture(t *testing.T) *approvalFixture {
	t.Helper()
	f := &approvalFixture{dir: t.TempDir()}
	store, err := NewStore(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = f.dir
	cfg.ApplyDefaults()
	f.store, f.engine = store, NewEngine(cfg, store)
	f.server = mustNewServer(t, "", cfg, f.engine)
	t.Cleanup(f.server.Close)
	return f
}

func (f *approvalFixture) pending(t *testing.T, pluginID, actionID string, params map[string]any) string {
	t.Helper()
	rec, err := f.store.CreatePluginActionApproval(PluginActionApproval{PluginID: pluginID, ActionID: actionID, Params: params})
	if err != nil {
		t.Fatal(err)
	}
	return rec.ID
}

func (f *approvalFixture) approve(t *testing.T, ctx context.Context, id string) PluginActionApproval {
	t.Helper()
	req := consoleRequest(http.MethodPost, "/api/plugins/approvals/"+id+"/approve", "").WithContext(ctx)
	f.server.Handler().ServeHTTP(httptest.NewRecorder(), req)
	rec, ok, err := f.store.GetPluginActionApproval(id)
	if err != nil || !ok {
		t.Fatalf("approval %s: ok=%v err=%v", id, ok, err)
	}
	return rec
}

// 批准之后刷新或关掉页面，动作照样做完，不记成失败。
func TestApprovedPluginActionSurvivesClientDisconnect(t *testing.T) {
	f := newApprovalFixture(t)
	writeTestPlugin(t, filepath.Join(f.dir, "plugins", "my-plug"), boundaryPluginManifest, "sleep 1\necho '{}'\n")
	if _, err := f.server.pluginManager().Install("my-plug", []string{"ext", "look"}, ""); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	if rec := f.approve(t, ctx, f.pending(t, "my-plug", "push", nil)); rec.Status != "executed" {
		t.Fatalf("approval after disconnect = %s (%s)", rec.Status, rec.Error)
	}
}

// 官方待办和日历走 DWS：超时归 unknown，被明确拒绝、确认没有生效的归 failed。
func TestApprovedBuiltinActionClassifiesTheOutcome(t *testing.T) {
	for _, tc := range []struct{ name, script, want string }{
		{"timeout", "echo 'request timeout' >&2; exit 1", "unknown"},
		{"rejected", "echo 'permission denied' >&2; exit 1", "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newApprovalFixture(t)
			dws := filepath.Join(t.TempDir(), "dws")
			if err := os.WriteFile(dws, []byte("#!/bin/sh\n"+tc.script+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			f.engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"dws_bin": dws})
			for pluginID, perms := range map[string][]string{
				"calendar": {"calendar.read", "calendar.write"},
				"todos":    {"todo.read", "todo.write"},
			} {
				if _, err := f.server.pluginManager().Install(pluginID, perms, ""); err != nil {
					t.Fatal(err)
				}
			}
			for _, action := range []struct {
				pluginID, actionID string
				params             map[string]any
			}{
				{"calendar", "event_create", map[string]any{"title": "评审", "start": "2026-12-23T10:00:00+08:00", "end": "2026-12-23T11:00:00+08:00"}},
				{"calendar", "event_delete", map[string]any{"id": "evt-1"}},
				{"todos", "todo_update", map[string]any{"id": "t1", "title": "改名"}},
				{"todos", "todo_done", map[string]any{"id": "t1"}},
			} {
				rec := f.approve(t, context.Background(), f.pending(t, action.pluginID, action.actionID, action.params))
				if rec.Status != tc.want {
					t.Fatalf("%s status = %s (%s), want %s", action.actionID, rec.Status, rec.Error, tc.want)
				}
			}
		})
	}
}

func TestHTTPPluginActionClassifiesTheOutcome(t *testing.T) {
	prev := pluginHTTPAllowLoopbackForTest
	pluginHTTPAllowLoopbackForTest = true
	defer func() { pluginHTTPAllowLoopbackForTest = prev }()
	status := http.StatusBadGateway
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	manifest := PluginManifest{ID: "hook", Runtime: PluginRuntime{Kind: "http", Endpoint: srv.URL}}
	call := func() error {
		_, err := executeHTTPPluginAction(context.Background(), manifest, PluginAction{ID: "send"}, "", "", nil)
		return err
	}
	if err := call(); err == nil || !isPluginActionOutcomeUnknown(err) {
		t.Fatalf("502 = %v, want unknown", err)
	}
	status = http.StatusBadRequest
	if err := call(); err == nil || isPluginActionOutcomeUnknown(err) {
		t.Fatalf("400 = %v, want a definite failure", err)
	}
	srv.Close()
	if err := call(); err == nil || isPluginActionOutcomeUnknown(err) {
		t.Fatalf("connection refused = %v, want a definite failure", err)
	}
}

// 执行期间服务退出：重启后转为 unknown，本人可以核对归档。
func TestExecutingApprovalBecomesUnknownAfterRestart(t *testing.T) {
	f := newApprovalFixture(t)
	id := f.pending(t, "my-plug", "push", nil)
	if _, ok, err := f.store.ClaimPluginActionApproval(id, time.Now()); err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	restarted := mustNewServer(t, "", f.engine.cfg, f.engine)
	defer restarted.Close()
	if rec, _, _ := f.store.GetPluginActionApproval(id); rec.Status != "unknown" || rec.Error == "" {
		t.Fatalf("after restart = %+v", rec)
	}
	rec := httptest.NewRecorder()
	restarted.Handler().ServeHTTP(rec, consoleRequest(http.MethodPost, "/api/plugins/approvals/"+id+"/resolve", `{"outcome":"failed"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve = %d: %s", rec.Code, rec.Body.String())
	}
}

// 轮次只能以自己的 CC 调用插件动作：填另一条自动发送的 CC 不能绕过批准。
func TestPluginActionIsBoundToTheCurrentTurn(t *testing.T) {
	f := newStandChatFixture(t, true)
	writeTestPlugin(t, filepath.Join(f.dir, "plugins", "my-plug"), boundaryPluginManifest, "echo '{}'\n")
	if _, err := f.server.pluginManager().Install("my-plug", []string{"ext", "look"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.PutCC(CCRule{
		ID: "cc-auto", StandID: f.stand.ID, State: CCStateActive,
		Source:   CCSource{Kind: CCSourcePlugin, Ref: "my-plug:tick"},
		Boundary: &CCBoundary{AllowedActions: []string{"plugin:my-plug:push"}, SendPolicy: dingconfig.SendPolicyAuto},
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	scope := standChatScopeID(f.stand.ID)
	results := map[string]*httptest.ResponseRecorder{}
	f.agent.behaviors = []stubBehavior{{respond: func(string) string {
		turn, err := f.engine.ResolveProxyTurnContext(scope)
		if err != nil {
			t.Errorf("resolve turn: %v", err)
			return "失败"
		}
		call := func(name, capability, body string) {
			req := httptest.NewRequest(http.MethodPost, "/api/plugins/my-plug/actions/push", bytes.NewBufferString(body))
			req.Header.Set(ProxyTurnCapabilityHeader, capability)
			req.Header.Set(ProxySubscriptionHeader, scope)
			results[name] = httptest.NewRecorder()
			f.server.Handler().ServeHTTP(results[name], req)
		}
		call("other cc", turn.Capability, `{"cc_id":"cc-auto"}`)
		call("other stand", turn.Capability, `{"stand_id":"root"}`)
		call("stale", "not-the-capability", `{}`)
		call("own", turn.Capability, fmt.Sprintf(`{"cc_id":%q}`, standChatCCID(f.stand.ID)))
		call("omitted", turn.Capability, `{}`)
		return "好了"
	}}}
	f.say(t, "推送一下", StatusPendingReply)

	for _, name := range []string{"other cc", "other stand", "stale"} {
		if rec := results[name]; rec == nil || rec.Code != http.StatusForbidden {
			t.Fatalf("%s = %+v, want 403", name, rec)
		}
	}
	for _, name := range []string{"own", "omitted"} {
		var resp struct {
			Status   string               `json:"status"`
			Approval PluginActionApproval `json:"approval"`
		}
		if err := json.Unmarshal(results[name].Body.Bytes(), &resp); err != nil || resp.Status != "pending_approval" || resp.Approval.CCID != standChatCCID(f.stand.ID) || resp.Approval.ItemID == "" {
			t.Fatalf("%s = %d %s, want an approval bound to the turn", name, results[name].Code, results[name].Body.String())
		}
	}
}

// 只开放给页面的动作不给 Stand：提示词里没有，轮次调用也被拒；本人从控制台调用照常。
func TestPageOnlyActionIsClosedToTurns(t *testing.T) {
	f := newStandChatFixture(t, true)
	action := "  - id: %s\n    name: 查看\n    requires_permission: look\n%s    command: [\"./act.sh\"]\n"
	manifest := boundaryPluginManifest + fmt.Sprintf(action, "page_only", "    visibility: [app]\n") + fmt.Sprintf(action, "both", "")
	writeTestPlugin(t, filepath.Join(f.dir, "plugins", "my-plug"), manifest, "echo '{}'\n")
	pm := f.server.pluginManager()
	if _, err := pm.Install("my-plug", []string{"ext", "look"}, ""); err != nil {
		t.Fatal(err)
	}
	var offered []string
	for _, a := range pm.AllowedActionsForCC(f.stand.ID, nil) {
		offered = append(offered, a.CommandRef)
	}
	if got := strings.Join(offered, " "); got != "my-plug:push my-plug:both" {
		t.Fatalf("actions offered to the stand = %q", got)
	}

	scope := standChatScopeID(f.stand.ID)
	codes := map[string]int{}
	call := func(r *http.Request) int {
		rec := httptest.NewRecorder()
		f.server.Handler().ServeHTTP(rec, r)
		return rec.Code
	}
	f.agent.behaviors = []stubBehavior{{respond: func(string) string {
		turn, err := f.engine.ResolveProxyTurnContext(scope)
		if err != nil {
			t.Errorf("resolve turn: %v", err)
			return "失败"
		}
		for _, id := range []string{"page_only", "both"} {
			r := httptest.NewRequest(http.MethodPost, "/api/plugins/my-plug/actions/"+id, strings.NewReader(`{}`))
			r.Header.Set(ProxyTurnCapabilityHeader, turn.Capability)
			r.Header.Set(ProxySubscriptionHeader, scope)
			codes[id] = call(r)
		}
		return "好了"
	}}}
	f.say(t, "看一下", StatusPendingReply)
	if codes["page_only"] != http.StatusForbidden || codes["both"] != http.StatusOK {
		t.Fatalf("turn calls = %v, want page_only rejected and both allowed", codes)
	}
	if code := call(consoleRequest(http.MethodPost, "/api/plugins/my-plug/actions/page_only", `{}`)); code != http.StatusOK {
		t.Fatalf("console call of a page-only action = %d", code)
	}
	if report := CheckPluginYAML("my-plug", strings.Replace(manifest, "[app]", "[page]", 1)); report.OK {
		t.Fatal("an unknown visibility must be rejected")
	}
}

// 插件停用、待确认、卸载或不给这个 Stand 用时，开着的 CC 在列表里说明为什么不会触发。
func TestPluginCCListExplainsWhyItWillNotFire(t *testing.T) {
	f := newApprovalFixture(t)
	pluginDir := filepath.Join(f.dir, "plugins", "my-plug")
	manifest := boundaryPluginManifest + "triggers:\n  - id: tick\n    name: 定时\n    requires_permission: look\n"
	writeTestPlugin(t, pluginDir, manifest, "")
	pm := f.server.pluginManager()
	granted := []string{"ext", "look"}
	if _, err := pm.Install("my-plug", granted, ""); err != nil {
		t.Fatal(err)
	}
	for id, state := range map[string]string{"cc-tick": CCStateActive, "cc-paused": CCStatePaused} {
		if _, err := f.store.PutCC(CCRule{ID: id, StandID: "root", State: state, Source: CCSource{Kind: CCSourcePlugin, Ref: "my-plug:tick"}}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(want string) {
		t.Helper()
		rec := standAPIRequest(f.server.Handler(), http.MethodGet, "/api/cc?source_kind=plugin", "", nil)
		requireStandAPIStatus(t, rec, http.StatusOK)
		reasons := map[string]string{}
		for _, item := range decodeStandAPIResponse[struct {
			CC []ccListItem `json:"cc"`
		}](t, rec).CC {
			reasons[item.ID] = item.BlockedReason
		}
		if len(reasons) != 2 || reasons["cc-tick"] != want || reasons["cc-paused"] != "" {
			t.Fatalf("blocked reasons = %v, want cc-tick %q", reasons, want)
		}
	}
	update := func(patch PluginPatch) {
		t.Helper()
		if _, err := pm.Update("my-plug", patch); err != nil {
			t.Fatal(err)
		}
	}
	on, off := true, false
	expect("")
	update(PluginPatch{Enabled: &off})
	expect("插件已停用")
	update(PluginPatch{Enabled: &on, StandIDs: &[]string{"stand_other"}})
	expect("插件没有给这个 Stand 用")
	update(PluginPatch{ResetStandIDs: true})
	writeTestPlugin(t, pluginDir, boundaryPluginManifest, "")
	expect("插件待重新确认")
	update(PluginPatch{GrantedPermissions: &granted})
	expect("插件已没有这个触发器")
	writeTestPlugin(t, pluginDir, "id: other", "")
	expect("插件清单有误")
	if err := pm.Uninstall("my-plug", false); err != nil {
		t.Fatal(err)
	}
	expect("插件已卸载")
}

// 从没装过 todos：CC 建待办照旧；装过之后按插件授权，停用、卸载、撤权、移出白名单都拦。
func TestLegacyTodoActionsFollowPluginOnceInstalled(t *testing.T) {
	f := newApprovalFixture(t)
	pm := f.server.pluginManager()
	if _, err := f.store.PutCC(CCRule{ID: "cc-todo", StandID: "root", State: CCStateActive, Source: CCSource{Kind: CCSourceConversation, Ref: "sub-1"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	item := &InboxItem{ID: "item-1", CCID: "cc-todo"}
	expect := func(step string, allowed bool) {
		t.Helper()
		if err := f.engine.ccActionAllowed(item, ActionTypeTodoCreate); (err == nil) != allowed {
			t.Fatalf("%s: err=%v, want allowed=%v", step, err, allowed)
		}
	}
	update := func(patch PluginPatch) {
		t.Helper()
		if _, err := pm.Update("todos", patch); err != nil {
			t.Fatal(err)
		}
	}
	on, off := true, false
	expect("never installed", true)
	if _, err := pm.Install("todos", []string{"todo.read", "todo.write"}, ""); err != nil {
		t.Fatal(err)
	}
	expect("installed", true)
	update(PluginPatch{Enabled: &off})
	expect("disabled", false)
	update(PluginPatch{Enabled: &on, StandIDs: &[]string{"other"}})
	expect("stand not allowed", false)
	update(PluginPatch{ResetStandIDs: true, GrantedPermissions: &[]string{"todo.read"}})
	expect("permission revoked", false)
	update(PluginPatch{GrantedPermissions: &[]string{"todo.read", "todo.write"}})
	expect("granted again", true)
	if err := pm.Uninstall("todos", false); err != nil {
		t.Fatal(err)
	}
	expect("uninstalled", false)
	if entry, _, err := pm.Get("todos"); err != nil || entry.Status != "available" || entry.Installed {
		t.Fatalf("uninstalled plugin should be back in the catalog: %+v, %v", entry, err)
	}
	if _, err := pm.Install("todos", []string{"todo.read", "todo.write"}, ""); err != nil {
		t.Fatal(err)
	}
	expect("reinstalled", true)
}

// 「回复 + 建待办」里的待办被拦：整份计划退回并指出是哪一条，去掉待办后回复能发出去。
func TestDeniedTodoRejectsThePlanAndTheReplyCanBeResubmitted(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, filepath.Join(t.TempDir(), "calls"))})
	pm := NewPluginManager(t.TempDir(), engine.store)
	engine.plugins.Store(pm)
	if _, err := pm.Install("todos", []string{"todo.read", "todo.write"}, ""); err != nil {
		t.Fatal(err)
	}
	if err := pm.Uninstall("todos", false); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.store.PutCC(CCRule{ID: "cc-todo", StandID: "root", State: CCStateActive, Source: CCSource{Kind: CCSourceConversation, Ref: sub.ID}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	engine.updateItem(itemID, func(i *InboxItem) { i.CCID = "cc-todo" })
	reply := ActionRequest{Ref: "reply", Type: ActionTypeReply, Content: "好的"}
	todo := ActionRequest{Ref: "todo", Type: ActionTypeTodoCreate, Title: "跟进", Background: "对方要求", Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeSelf}}
	revision := engine.store.ItemSnapshot(itemID).CurrentRevision()

	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{Revision: revision, Actions: []ActionRequest{todo, reply}}, ActionPlanAuthorization{})
	if err != nil || result.Status != "plan_rejected" || len(result.Errors) != 1 ||
		result.Errors[0].Path != "actions[0].type" || !strings.Contains(result.Errors[0].Reason, "todo_create") {
		t.Fatalf("denied plan = %+v, %v", result, err)
	}
	if engine.store.ItemSnapshot(itemID).ActionPlan != nil {
		t.Fatal("a rejected plan must not be stored")
	}
	result, err = engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{Revision: revision, Actions: []ActionRequest{reply}}, ActionPlanAuthorization{})
	if err != nil || result.Status == "plan_rejected" || engine.store.ItemSnapshot(itemID).ActionPlan == nil {
		t.Fatalf("reply-only plan = %+v, %v", result, err)
	}
}
