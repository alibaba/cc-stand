package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// 双组织 fake dws：主组织 corp-primary，次组织 corp-external。
// 与 TestCreateSubscriptionCanonicalizesProfileAliasBeforeID 同源，
// 保证候选、物化与标签断言跑在确定性脚本上而不是宿主 dws。
func writeTwoOrgFakeDWS(t *testing.T, dir string) string {
	t.Helper()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","corpName":"淘宝闪购","status":"active"},{"corpId":"corp-external","corpName":"外部公司","status":"active"}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func missingDWSBin(dir string) string {
	return filepath.Join(dir, "no-such-dws-binary")
}

func newDirectSubscriptionBody() []byte {
	return []byte(`{
		"name": "同事",
		"platform": "dingtalkdws",
		"source": {"type": "user", "target": "user-new", "target_open_id": "open-new"},
		"send_policy": "approval"
	}`)
}

// 新建空 profile 单聊必须物化为当前主组织的显式 selector，落库不再留空。
func TestCreateDirectSubscriptionBlankProfileMaterializesPrimary(t *testing.T) {
	dir := t.TempDir()
	bin := writeTwoOrgFakeDWS(t, dir)
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))

	req := httptest.NewRequest(http.MethodPost, "/api/subscriptions", bytes.NewReader(newDirectSubscriptionBody()))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var created dingconfig.SubscriptionConfig
	if err := json.NewDecoder(rec.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if created.Source.Profile != "corp-primary" {
		t.Fatalf("profile = %q, want explicit primary selector corp-primary", created.Source.Profile)
	}
	if len(cfg.Subscriptions) != 1 || cfg.Subscriptions[0].Source.Profile != "corp-primary" {
		t.Fatalf("persisted subscriptions = %#v, want one sub with explicit primary profile", cfg.Subscriptions)
	}
	wantID := deriveSubscriptionID(dingconfig.SourceConfig{Type: "user", Target: "user-new", TargetOpenID: "open-new", Profile: "corp-primary"})
	if created.ID != wantID {
		t.Fatalf("subscription ID = %q, want %q derived from materialized profile", created.ID, wantID)
	}
}

// 无法确认主组织（DWS 不可用）时，新建空 profile 单聊必须 400 拒绝，
// 文案提示从候选列表选择或显式填写 profile。
func TestCreateDirectSubscriptionBlankProfileRejectedWithoutDWS(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": missingDWSBin(dir)}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))

	req := httptest.NewRequest(http.MethodPost, "/api/subscriptions", bytes.NewReader(newDirectSubscriptionBody()))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "显式") {
		t.Fatalf("error body should explain explicit-org requirement, got %s", rec.Body.String())
	}
	if len(cfg.Subscriptions) != 0 {
		t.Fatalf("rejected creation must not mutate config, got %#v", cfg.Subscriptions)
	}
}

// 群订阅本期不受影响：空 profile 群仍按既有约定创建，不要求显式组织。
func TestCreateGroupSubscriptionBlankProfileStillAllowed(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": missingDWSBin(dir)}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))

	body := []byte(`{
		"name": "群",
		"platform": "dingtalkdws",
		"source": {"type": "group", "target": "cid-group"},
		"send_policy": "approval"
	}`)
	req := httptest.NewRequest(http.MethodPost, "/api/subscriptions", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var created dingconfig.SubscriptionConfig
	if err := json.NewDecoder(rec.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if created.Source.Profile != "" {
		t.Fatalf("group profile = %q, want blank legacy convention preserved", created.Source.Profile)
	}
}

// 整份配置保存里新增的空 profile 单聊走同一门禁：400 且整份配置不落盘。
func TestUpdateConfigRejectsNewBlankDirectSubscription(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": missingDWSBin(dir)}}
	configPath := filepath.Join(dir, "config.yaml")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, configPath, cfg, engine)

	next := cfg.Clone()
	next.Subscriptions = append(next.Subscriptions, dingconfig.SubscriptionConfig{
		ID:       "sub-new-blank-direct",
		Name:     "新同事",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "user", Target: "user-new", TargetOpenID: "open-new"},
	})
	body, err := json.Marshal(next)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewReader(body))
	req.Header.Set("If-Match", currentConfigETag(t, server))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body = %s", rec.Code, rec.Body.String())
	}
	if len(cfg.Subscriptions) != 0 {
		t.Fatalf("rejected config save must not mutate runtime config, got %#v", cfg.Subscriptions)
	}
}

// 存量空 profile 单聊（ID 在 baseline）保存时原样保留，属于 D1 修复引擎领地。
func TestUpdateConfigKeepsExistingBlankDirectSubscription(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": missingDWSBin(dir)}}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:       "sub-existing-blank",
		Name:     "老同事",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "user", Target: "user-old", TargetOpenID: "open-old"},
	}}
	configPath := filepath.Join(dir, "config.yaml")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, configPath, cfg, engine)

	next := cfg.Clone()
	next.Subscriptions[0].Name = "老同事（改名）"
	body, err := json.Marshal(next)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewReader(body))
	req.Header.Set("If-Match", currentConfigETag(t, server))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(cfg.Subscriptions) != 1 || cfg.Subscriptions[0].Source.Profile != "" {
		t.Fatalf("existing blank sub should stay blank, got %#v", cfg.Subscriptions)
	}
	if cfg.Subscriptions[0].Name != "老同事（改名）" {
		t.Fatalf("name update lost: %q", cfg.Subscriptions[0].Name)
	}
}

// fork 继承同一规则：空 profile 单聊 fork 物化为当前主组织显式 selector。
func TestForkSubscriptionBlankDirectMaterializesPrimary(t *testing.T) {
	dataDir := t.TempDir()
	bin := writeTwoOrgFakeDWS(t, dataDir)
	source := dingconfig.SubscriptionConfig{
		ID:       "sub_source",
		Name:     "来源群",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "group", Target: "cid-source"},
	}
	cfg := &dingconfig.Config{
		Runtime:       dingconfig.RuntimeConfig{DataDir: dataDir},
		Platforms:     map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}},
		Subscriptions: []dingconfig.SubscriptionConfig{source},
	}
	cfg.ApplyDefaults()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	server := forkTestServer(cfg, NewEngine(cfg, store), func(saved *dingconfig.Config) error {
		return saved.Validate()
	})

	bootstrap, err := server.forkSubscription(context.Background(), source.ID, SubscriptionForkRequest{
		Type:         "user",
		Target:       "user-target",
		TargetOpenID: "open-target",
		Name:         "小鱼",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := bootstrap.subscription.Source.Profile; got != "corp-primary" {
		t.Fatalf("forked profile = %q, want explicit primary selector corp-primary", got)
	}
}

// fork 无法确认主组织时必须拒绝，不得落出空 profile 单聊。
func TestForkSubscriptionBlankDirectRejectedWithoutDWS(t *testing.T) {
	dataDir := t.TempDir()
	source := dingconfig.SubscriptionConfig{
		ID:       "sub_source",
		Name:     "来源群",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "group", Target: "cid-source"},
	}
	cfg := &dingconfig.Config{
		Runtime:       dingconfig.RuntimeConfig{DataDir: dataDir},
		Platforms:     map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws", Options: map[string]any{"dws_bin": missingDWSBin(dataDir)}}},
		Subscriptions: []dingconfig.SubscriptionConfig{source},
	}
	cfg.ApplyDefaults()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	server := forkTestServer(cfg, NewEngine(cfg, store), func(saved *dingconfig.Config) error {
		return saved.Validate()
	})

	_, err = server.forkSubscription(context.Background(), source.ID, SubscriptionForkRequest{
		Type:         "user",
		Target:       "user-target",
		TargetOpenID: "open-target",
		Name:         "小鱼",
	})
	if err == nil {
		t.Fatal("fork of blank direct subscription should fail without DWS discovery")
	}
	if httpErr, ok := err.(httpError); !ok || httpErr.status != http.StatusBadRequest {
		t.Fatalf("fork error = %v, want 400 httpError", err)
	}
	if len(cfg.Subscriptions) != 1 {
		t.Fatalf("rejected fork must not add a subscription, got %#v", cfg.Subscriptions)
	}
}

// 显式 profile 的新建单聊保留显式组织，不被门禁改写。
func TestCreateDirectSubscriptionKeepsExplicitProfile(t *testing.T) {
	dir := t.TempDir()
	bin := writeTwoOrgFakeDWS(t, dir)
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))

	body := []byte(`{
		"name": "外部同事",
		"platform": "dingtalkdws",
		"source": {"type": "user", "target": "user-ext", "target_open_id": "open-ext", "profile": "corp-external"},
		"send_policy": "approval"
	}`)
	req := httptest.NewRequest(http.MethodPost, "/api/subscriptions", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var created dingconfig.SubscriptionConfig
	if err := json.NewDecoder(rec.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if created.Source.Profile != "corp-external" {
		t.Fatalf("profile = %q, want explicit corp-external preserved", created.Source.Profile)
	}
}

// GET /api/dws/active-profiles 返回候选组织标签渲染所需的组织清单。
func TestHandleDWSActiveProfiles(t *testing.T) {
	dir := t.TempDir()
	bin := writeTwoOrgFakeDWS(t, dir)
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))

	req := httptest.NewRequest(http.MethodGet, "/api/dws/active-profiles", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var profiles []dingtalkdws.ActiveProfile
	if err := json.NewDecoder(rec.Body).Decode(&profiles); err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 2 {
		t.Fatalf("profiles = %#v, want two active organizations", profiles)
	}
	var primary *dingtalkdws.ActiveProfile
	for i := range profiles {
		if profiles[i].Primary {
			primary = &profiles[i]
		}
	}
	if primary == nil || primary.Organization != "淘宝闪购" {
		t.Fatalf("primary profile = %#v, want organization 淘宝闪购", primary)
	}
}
