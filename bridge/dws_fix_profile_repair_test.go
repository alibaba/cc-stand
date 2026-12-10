package bridge

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

// newProfileRepairFixTestServer 构造带空 profile 订阅的 server：fake dws 满足
// /api/dws/fix 的连接检查（auth/version/get-self/cache refresh）与双组织
// profile 发现，probeCases 注入每个组织的会话探测行为。
func newProfileRepairFixTestServer(t *testing.T, probeCases string, subs ...dingconfig.SubscriptionConfig) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  "auth status --format json") echo '{"authenticated":true}' ;;
  "version --format json") echo '{"version":"1.2.3"}' ;;
  "contact user get-self --format json") echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Tester","nick":"Tester","userId":"u1","openId":"o1"}}]}' ;;
  "cache refresh") echo '{"success":true}' ;;
  "profile list --format json") echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","corpName":"Primary Org","status":"active"},{"corpId":"corp-secondary","corpName":"Secondary Org","status":"active"}]}' ;;
%s  *) echo "unexpected args: $*" >&2; exit 1 ;;
esac
`, probeCases)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: map[string]any{"dws_bin": bin},
	}
	cfg.Subscriptions = subs
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	configPath := filepath.Join(dir, "config.yaml")
	return mustNewServer(t, configPath, cfg, NewEngine(cfg, store)), configPath
}

func decodeFixResponse(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode fix response: %v", err)
	}
	return got
}

func repairPayload(t *testing.T, response map[string]any) map[string]any {
	t.Helper()
	payload, ok := response["profile_repair"].(map[string]any)
	if !ok {
		t.Fatalf("profile_repair missing or malformed: %#v", response["profile_repair"])
	}
	return payload
}

// TestDWSFixRepairsBlankGroupSubscriptionManually：启动期不探测群订阅，
// /api/dws/fix 的 manual 触发补上；唯一二级组织证据 → 改绑并响应统计。
func TestDWSFixRepairsBlankGroupSubscriptionManually(t *testing.T) {
	source := dingconfig.SourceConfig{Type: "group", Target: "cid-group"}
	legacyID := deriveSubscriptionID(source)
	probeCases := `  *"chat message list --group cid-group"*"--profile corp-secondary"*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":"m-g1","openConversationId":"cid-group","content":"hello","timestamp":1785830400000}]}}'
    ;;
  *"chat message list --group cid-group"*"--profile corp-primary"*)
    echo 'CrossOrgPermissionDenied' >&2
    exit 1
    ;;
`
	server, configPath := newProfileRepairFixTestServer(t, probeCases, dingconfig.SubscriptionConfig{
		ID:       legacyID,
		Name:     "群订阅",
		Platform: "dingtalkdws",
		Source:   source,
	})
	if got := server.engine.Config().Subscriptions[0].Source.Profile; got != "" {
		t.Fatalf("startup profile = %q, want blank kept (startup skips group probes)", got)
	}

	rec := postDWSFix(t, server)
	response := decodeFixResponse(t, rec)
	payload := repairPayload(t, response)
	if payload["status"] != "completed" {
		t.Fatalf("profile_repair = %#v, want completed", payload)
	}
	if payload["repaired"] != float64(1) || payload["unresolved"] != float64(0) {
		t.Fatalf("profile_repair stats = %#v, want 1 repaired / 0 unresolved", payload)
	}

	saved, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatalf("load saved config: %v", err)
	}
	if len(saved.Subscriptions) != 1 || saved.Subscriptions[0].Source.Profile != "corp-secondary" {
		t.Fatalf("saved subscriptions = %#v, want corp-secondary bound", saved.Subscriptions)
	}
	if saved.Subscriptions[0].ID != legacyID {
		t.Fatalf("saved ID = %q, want legacy ID %q preserved", saved.Subscriptions[0].ID, legacyID)
	}
}

// TestDWSFixReportsUnresolvedProfileRepairIssue：多组织都有证据时 fail-closed，
// 响应带 unresolved 统计，/api/dws/status 暴露带 subscription_id 的 issue。
func TestDWSFixReportsUnresolvedProfileRepairIssue(t *testing.T) {
	source := dingconfig.SourceConfig{Type: "user", Target: "88001"}
	subID := deriveSubscriptionID(source)
	evidence := `{"result":{"messages":[{"msgId":"m-1","openConversationId":"cid-direct","text":"hello"}]}}`
	probeCases := fmt.Sprintf(`  *"chat message list-direct"*"--profile corp-primary"*)
    echo '%s'
    ;;
  *"chat message list-direct"*"--profile corp-secondary"*)
    echo '%s'
    ;;
`, evidence, evidence)
	server, _ := newProfileRepairFixTestServer(t, probeCases, dingconfig.SubscriptionConfig{
		ID:       subID,
		Name:     "双组织可见",
		Platform: "dingtalkdws",
		Source:   source,
	})

	rec := postDWSFix(t, server)
	payload := repairPayload(t, decodeFixResponse(t, rec))
	if payload["status"] != "completed" || payload["unresolved"] != float64(1) || payload["repaired"] != float64(0) {
		t.Fatalf("profile_repair = %#v, want 1 unresolved / 0 repaired", payload)
	}

	statusReq := httptest.NewRequest(http.MethodGet, "/api/dws/status", nil)
	statusRec := httptest.NewRecorder()
	server.Handler().ServeHTTP(statusRec, statusReq)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", statusRec.Code, statusRec.Body.String())
	}
	var status DWSStatusResponse
	if err := json.NewDecoder(statusRec.Body).Decode(&status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if len(status.SubscriptionIssues) != 1 ||
		status.SubscriptionIssues[0].Kind != "blank_profile_unresolved" ||
		status.SubscriptionIssues[0].SubscriptionID != subID ||
		status.SubscriptionIssues[0].Action == "" {
		t.Fatalf("subscription_issues = %#v, one unresolved issue attributed to %s", status.SubscriptionIssues, subID)
	}

	if got := server.engine.Config().Subscriptions[0].Source.Profile; got != "" {
		t.Fatalf("live profile = %q, want blank kept on ambiguous evidence", got)
	}
}

// TestDWSFixDegradesProfileRepairToBackgroundOnTimeout：超 HTTP 预算时响应
// status=background，修复在后台续跑并最终落盘（spec R2）。
func TestDWSFixDegradesProfileRepairToBackgroundOnTimeout(t *testing.T) {
	previousTimeout := profileRepairHTTPTimeout
	profileRepairHTTPTimeout = 150 * time.Millisecond
	t.Cleanup(func() { profileRepairHTTPTimeout = previousTimeout })

	source := dingconfig.SourceConfig{Type: "group", Target: "cid-group"}
	legacyID := deriveSubscriptionID(source)
	// corp-primary 立即跨组织拒绝；corp-secondary 慢速成功（Poll 成功即可读）。
	// 慢探测超过 HTTP 预算 → 后台续跑最终改绑 corp-secondary。
	probeCases := `  *"chat message list --group cid-group"*"--profile corp-primary"*)
    echo 'CrossOrgPermissionDenied' >&2
    exit 1
    ;;
  *"chat message list --group cid-group"*"--profile corp-secondary"*)
    sleep 1
    echo '{"success":true,"result":{"messages":[]}}'
    ;;
`
	server, configPath := newProfileRepairFixTestServer(t, probeCases, dingconfig.SubscriptionConfig{
		ID:       legacyID,
		Name:     "慢探测群",
		Platform: "dingtalkdws",
		Source:   source,
	})

	rec := postDWSFix(t, server)
	payload := repairPayload(t, decodeFixResponse(t, rec))
	if payload["status"] != "background" {
		t.Fatalf("profile_repair = %#v, want background degradation", payload)
	}

	// 后台续跑：唯一可访问组织 corp-secondary → 改绑并落盘。
	deadline := time.Now().Add(15 * time.Second)
	for {
		server.repairMu.Lock()
		running := server.repairRunning
		valid := server.repairIssuesValid
		server.repairMu.Unlock()
		if !running && valid {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background profile repair did not finish")
		}
		time.Sleep(50 * time.Millisecond)
	}
	saved, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatalf("load saved config: %v", err)
	}
	if len(saved.Subscriptions) != 1 || saved.Subscriptions[0].Source.Profile != "corp-secondary" {
		t.Fatalf("saved subscriptions = %#v, want background run bound corp-secondary", saved.Subscriptions)
	}
}

// TestDWSFixProfileRepairAlreadyRunning：并发手动修复只跑第一个，后续请求
// 立即返回 already_running。
func TestDWSFixProfileRepairAlreadyRunning(t *testing.T) {
	server, _ := newProfileRepairFixTestServer(t, "")
	server.repairMu.Lock()
	server.repairRunning = true
	server.repairMu.Unlock()
	t.Cleanup(func() {
		server.repairMu.Lock()
		server.repairRunning = false
		server.repairMu.Unlock()
	})

	rec := postDWSFix(t, server)
	payload := repairPayload(t, decodeFixResponse(t, rec))
	if payload["status"] != "already_running" {
		t.Fatalf("profile_repair = %#v, want already_running guard", payload)
	}
}
