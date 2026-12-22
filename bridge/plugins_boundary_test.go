package bridge

import (
	"bytes"
	"context"
	"encoding/json"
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
	run := func(script string, timeout time.Duration) ([]byte, error, time.Duration) {
		writeTestPlugin(t, dir, boundaryPluginManifest, script)
		start := time.Now()
		out, err := runCLIPluginSubprocess(context.Background(), pm, "my-plug", []string{"./act.sh"}, timeout, "", "", "push", nil)
		return out, err, time.Since(start)
	}

	// 超时：连同后台子进程一起结束，按时返回。
	_, err, took := run(fmt.Sprintf("(sleep 6; touch %q) &\nsleep 30\n", marker), time.Second)
	if err == nil || !isPluginActionOutcomeUnknown(err) || took > 5*time.Second {
		t.Fatalf("timeout: err=%v after %s", err, took)
	}
	// 正常退出、留下占着管道的子进程：结果有效，不等子进程。
	out, err, took := run(fmt.Sprintf("(sleep 6; touch %q) &\necho '{\"ok\":1}'\n", marker), 20*time.Second)
	if err != nil || string(out) != `{"ok":1}` || took > 5*time.Second {
		t.Fatalf("leftover child: out=%q err=%v after %s", out, err, took)
	}
	// 脚本自己报错：明确失败，不算结果不明。
	if _, err, _ := run("exit 3\n", 5*time.Second); err == nil || isPluginActionOutcomeUnknown(err) {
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
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/approvals/"+id+"/approve", nil).WithContext(ctx)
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

// 官方日历走 DWS：超时归 unknown，被明确拒绝归 failed。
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
			if _, err := f.server.pluginManager().Install("calendar", []string{"calendar.read", "calendar.write"}, ""); err != nil {
				t.Fatal(err)
			}
			for actionID, params := range map[string]map[string]any{
				"event_create": {"title": "评审", "start": "2026-12-23T10:00:00+08:00", "end": "2026-12-23T11:00:00+08:00"},
				"event_delete": {"id": "evt-1"},
			} {
				rec := f.approve(t, context.Background(), f.pending(t, "calendar", actionID, params))
				if rec.Status != tc.want {
					t.Fatalf("%s status = %s (%s), want %s", actionID, rec.Status, rec.Error, tc.want)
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
	restarted.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/approvals/"+id+"/resolve", strings.NewReader(`{"outcome":"failed"}`)))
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
