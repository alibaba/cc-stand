package bridge

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
)

// writeBlankProfileFakeDWS 构造双组织 fake dws：profile list 固定返回
// corp-primary（primary）和 corp-secondary 两个 active 组织；每个组织的
// list-direct 按 evidence 决定返回一条会话证据还是空结果（错组织读空且
// 无错误，与 #692955 现场一致）。所有调用追加到 calls 日志。
func writeBlankProfileFakeDWS(t *testing.T, dir string, evidence map[string]bool) (bin, calls string) {
	t.Helper()
	bin = filepath.Join(dir, "dws")
	calls = filepath.Join(dir, "calls")
	var cases strings.Builder
	for _, profile := range []string{"corp-primary", "corp-secondary"} {
		response := `{"result":{"messages":[]}}`
		if evidence[profile] {
			response = `{"result":{"messages":[{"msgId":"m-1","openConversationId":"cid-direct","text":"hello"}]}}`
		}
		cases.WriteString(fmt.Sprintf(`  *"chat message list-direct"*"--profile %s"*)
    echo '%s'
    ;;
`, profile, response))
	}
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","corpName":"Primary Org","status":"active"},{"corpId":"corp-secondary","corpName":"Secondary Org","status":"active"}]}'
    ;;
%s  "auth status --format json")
    echo '{"authenticated":false}'
    ;;
  *)
    echo "unexpected args: $*" >&2
    exit 1
    ;;
esac
`, calls, cases.String())
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, calls
}

func blankProfileResolutionConfig(dir, bin string, subs ...dingconfig.SubscriptionConfig) *dingconfig.Config {
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: map[string]any{"dws_bin": bin},
	}
	cfg.Subscriptions = subs
	return cfg
}

func TestStartupResolvesBlankProfileDirectSubscriptionToUniqueCandidate(t *testing.T) {
	dir := t.TempDir()
	bin, _ := writeBlankProfileFakeDWS(t, dir, map[string]bool{"corp-secondary": true})
	source := dingconfig.SourceConfig{Type: "user", Target: "88001"}
	legacyID := deriveSubscriptionID(source)
	cfg := blankProfileResolutionConfig(dir, bin, dingconfig.SubscriptionConfig{
		ID:       legacyID,
		Name:     "单聊对端",
		Platform: "dingtalkdws",
		Source:   source,
	})
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	engine := NewEngine(cfg, store)
	configPath := filepath.Join(dir, "config.yaml")
	server := mustNewServer(t, configPath, cfg, engine)

	sub := cfg.Subscriptions[0]
	if sub.Source.Profile != "corp-secondary" {
		t.Fatalf("profile = %q, want unique candidate corp-secondary bound", sub.Source.Profile)
	}
	if sub.ID != legacyID {
		t.Fatalf("subscription ID = %q, want legacy blank-profile ID %q preserved", sub.ID, legacyID)
	}
	if len(server.blankProfileIssues) != 0 {
		t.Fatalf("issues = %#v, want none", server.blankProfileIssues)
	}

	saved, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatalf("load saved config: %v", err)
	}
	if len(saved.Subscriptions) != 1 || saved.Subscriptions[0].Source.Profile != "corp-secondary" {
		t.Fatalf("saved subscriptions = %#v, want bound profile persisted", saved.Subscriptions)
	}
	if saved.Subscriptions[0].ID != legacyID {
		t.Fatalf("saved subscription ID = %q, want legacy ID persisted", saved.Subscriptions[0].ID)
	}
}

func TestStartupBlankProfileResolutionAmbiguousCandidatesKeepsBlank(t *testing.T) {
	dir := t.TempDir()
	bin, _ := writeBlankProfileFakeDWS(t, dir, map[string]bool{"corp-primary": true, "corp-secondary": true})
	source := dingconfig.SourceConfig{Type: "user", Target: "88001"}
	cfg := blankProfileResolutionConfig(dir, bin, dingconfig.SubscriptionConfig{
		ID:       deriveSubscriptionID(source),
		Name:     "双组织可见",
		Platform: "dingtalkdws",
		Source:   source,
	})
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, engine)

	if got := cfg.Subscriptions[0].Source.Profile; got != "" {
		t.Fatalf("profile = %q, want blank kept when multiple candidates", got)
	}
	assertBlankProfileIssueExposed(t, server)
}

func TestStartupBlankProfileResolutionNoCandidatePinsPrimary(t *testing.T) {
	dir := t.TempDir()
	bin, _ := writeBlankProfileFakeDWS(t, dir, map[string]bool{})
	source := dingconfig.SourceConfig{Type: "user", Target: "88001"}
	legacyID := deriveSubscriptionID(source)
	cfg := blankProfileResolutionConfig(dir, bin, dingconfig.SubscriptionConfig{
		ID:       legacyID,
		Name:     "无证据",
		Platform: "dingtalkdws",
		Source:   source,
	})
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	engine := NewEngine(cfg, store)
	configPath := filepath.Join(dir, "config.yaml")
	server := mustNewServer(t, configPath, cfg, engine)

	// 无反向证据：把 legacy"跟随 primary"语义显式固化到当前 primary。
	sub := cfg.Subscriptions[0]
	if sub.Source.Profile != "corp-primary" {
		t.Fatalf("profile = %q, want no-evidence subscription pinned to current primary", sub.Source.Profile)
	}
	if sub.ID != legacyID {
		t.Fatalf("subscription ID = %q, want legacy blank-profile ID preserved", sub.ID)
	}
	if len(server.blankProfileIssues) != 0 {
		t.Fatalf("issues = %#v, want none when pinned to primary", server.blankProfileIssues)
	}
	saved, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatalf("load saved config: %v", err)
	}
	if len(saved.Subscriptions) != 1 || saved.Subscriptions[0].Source.Profile != "corp-primary" || saved.Subscriptions[0].ID != legacyID {
		t.Fatalf("saved subscriptions = %#v, want primary pin persisted with legacy ID", saved.Subscriptions)
	}
}

func assertBlankProfileIssueExposed(t *testing.T, server *Server) {
	t.Helper()
	if len(server.blankProfileIssues) != 1 || server.blankProfileIssues[0].Kind != "blank_profile_unresolved" {
		t.Fatalf("issues = %#v, want one blank_profile_unresolved issue", server.blankProfileIssues)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/dws/status", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got DWSStatusResponse
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(got.SubscriptionIssues) != 1 || got.SubscriptionIssues[0].Kind != "blank_profile_unresolved" {
		t.Fatalf("subscription_issues = %#v, want unresolved hint exposed", got.SubscriptionIssues)
	}
}

func TestStartupBlankProfileResolutionKeepsNamedProfileAndSurfacesGroup(t *testing.T) {
	dir := t.TempDir()
	bin, calls := writeBlankProfileFakeDWS(t, dir, map[string]bool{"corp-primary": true, "corp-secondary": true})
	namedSource := dingconfig.SourceConfig{Type: "user", Target: "88001", Profile: "corp-secondary"}
	groupSource := dingconfig.SourceConfig{Type: "group", Target: "cid-group"}
	cfg := blankProfileResolutionConfig(dir, bin,
		dingconfig.SubscriptionConfig{
			ID:       deriveSubscriptionID(namedSource),
			Name:     "已带 profile",
			Platform: "dingtalkdws",
			Source:   namedSource,
		},
		dingconfig.SubscriptionConfig{
			ID:       deriveSubscriptionID(groupSource),
			Name:     "群订阅",
			Platform: "dingtalkdws",
			Source:   groupSource,
		},
	)
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, engine)

	if got := cfg.Subscriptions[0].Source.Profile; got != "corp-secondary" {
		t.Fatalf("named profile = %q, want unchanged", got)
	}
	// v2.5.3 不变量：启动期不探测群订阅，但空 profile 群订阅不再静默 skip，
	// 必须显性上报 issue（终局由采集证据触发器或顶部「刷新连接」给出）。
	if got := cfg.Subscriptions[1].Source.Profile; got != "" {
		t.Fatalf("group profile = %q, want unchanged at startup", got)
	}
	assertBlankProfileIssueExposed(t, server)
	if data, err := os.ReadFile(calls); err == nil && strings.Contains(string(data), "list-direct") {
		t.Fatalf("unexpected list-direct probes at startup:\n%s", data)
	}
}

func TestStartupBlankProfileResolutionSingleProfileMaterializes(t *testing.T) {
	dir := t.TempDir()
	bin, calls := writeBlankProfileFakeDWS(t, dir, map[string]bool{})
	script := `#!/bin/sh
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","status":"active"}]}'
    ;;
  "auth status --format json")
    echo '{"authenticated":false}'
    ;;
  *)
    echo "unexpected args: $*" >&2
    exit 1
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	source := dingconfig.SourceConfig{Type: "user", Target: "88001"}
	cfg := blankProfileResolutionConfig(dir, bin, dingconfig.SubscriptionConfig{
		ID:       deriveSubscriptionID(source),
		Name:     "单组织",
		Platform: "dingtalkdws",
		Source:   source,
	})
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, engine)

	// v2.5.3 不变量：单组织也物化——唯一可用组织即无歧义终局，启动解析
	// 直接绑定，不再保持 legacy 空 profile；无歧义所以不探测、不上报。
	if got := cfg.Subscriptions[0].Source.Profile; got != "corp-primary" {
		t.Fatalf("profile = %q, want single-org materialized to corp-primary", got)
	}
	if len(server.blankProfileIssues) != 0 {
		t.Fatalf("issues = %#v, want none after materialization", server.blankProfileIssues)
	}
	if data, err := os.ReadFile(calls); err == nil && strings.Contains(string(data), "list-direct") {
		t.Fatalf("unexpected list-direct probe in single-profile mode:\n%s", data)
	}
}
