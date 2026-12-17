package bridge

import (
	"bytes"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func TestHealthRoutesMatch(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	server := mustNewServer(t, "", cfg, NewEngine(cfg, store))

	responses := make(map[string]map[string]any, 2)
	contentTypes := make(map[string]string, 2)
	for _, route := range []string{"/healthz", "/api/health"} {
		req := httptest.NewRequest(http.MethodGet, route, nil)
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", route, rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
			t.Fatalf("decode %s: %v", route, err)
		}
		delete(body, "pid")
		delete(body, "goroutines")
		// Startup recovery may scan the Store between the two HTTP requests.
		// The endpoints share a schema; live read counters are not constant.
		if residency, ok := body["inbox_residency"].(map[string]any); ok {
			delete(residency, "reads_by_purpose")
		}
		responses[route] = body
		contentTypes[route] = rec.Header().Get("Content-Type")
	}
	if !reflect.DeepEqual(responses["/healthz"], responses["/api/health"]) {
		t.Fatalf("health response mismatch: /healthz=%#v /api/health=%#v", responses["/healthz"], responses["/api/health"])
	}
	if contentTypes["/healthz"] != "application/json" || contentTypes["/api/health"] != contentTypes["/healthz"] {
		t.Fatalf("health content types = %#v, want matching application/json", contentTypes)
	}
}

func TestInboxAPIAndSSEDoNotExposeAttachmentLocalIdentity(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID: "sub-attachment-redaction", Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{Type: "group", Target: "cid-1"},
	}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	rawPath := "/Users/private-user/secret-project/build/bundle.zip"
	rawSHA := strings.Repeat("a", 64)
	item := &InboxItem{
		ID:             "item-attachment-redaction",
		SubscriptionID: "sub-attachment-redaction",
		Status:         StatusDraft,
		Revision:       1,
		ActionPlan: &ActionPlan{Actions: []Action{{
			ActionRequest: ActionRequest{
				Type: ActionTypeAttachment, MediaType: "file", FilePath: rawPath, SHA256: rawSHA,
			},
		}}},
		ActionPlanHistory: []ActionPlanRecord{{
			Plan: &ActionPlan{Actions: []Action{{
				ActionRequest: ActionRequest{
					Type: ActionTypeAttachment, MediaType: "file", FilePath: rawPath, SHA256: rawSHA,
				},
			}}},
		}},
	}
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, "", cfg, engine)

	req := httptest.NewRequest(http.MethodGet, "/api/inbox", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	for _, secret := range []string{rawPath, rawSHA, "private-user", "secret-project"} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("inbox API exposed %q: %s", secret, rec.Body.String())
		}
	}
	if !strings.Contains(rec.Body.String(), "bundle.zip") || !strings.Contains(rec.Body.String(), strings.Repeat("a", 12)+"…") {
		t.Fatalf("inbox API lost bounded attachment preview: %s", rec.Body.String())
	}

	eventCh := make(chan sseMessage, 1)
	server.clients[eventCh] = true
	server.Broadcast("inbox_updated", item)
	event := <-eventCh
	encoded, err := json.Marshal(event.Data)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{rawPath, rawSHA, "private-user", "secret-project"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("SSE exposed %q: %s", secret, encoded)
		}
	}

	stored := store.Item(item.ID)
	if stored.ActionPlan.Actions[0].FilePath != rawPath || stored.ActionPlan.Actions[0].SHA256 != rawSHA ||
		stored.ActionPlanHistory[0].Plan.Actions[0].FilePath != rawPath {
		t.Fatalf("control-plane redaction mutated durable attachment identity: %#v", stored)
	}
}

func TestUnknownAPIDoesNotServeSPA(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	server := mustNewServer(t, "", cfg, NewEngine(cfg, store))
	server.SetWebFS(fstest.MapFS{
		"index.html": &fstest.MapFile{Data: []byte("<!doctype html><title>cc-stand</title>"), Mode: fs.FileMode(0o644)},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/not-a-real-route", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(strings.ToLower(rec.Body.String()), "<!doctype html>") {
		t.Fatal("API miss fell back to SPA")
	}
}

func TestRetiredRespondEndpointReturnsNotFound(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	server := mustNewServer(t, "", cfg, NewEngine(cfg, store))

	req := httptest.NewRequest(http.MethodPost, "/api/internal/respond", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestCreateSubscriptionGeneratesMissingID(t *testing.T) {
	dir := t.TempDir()
	// 新建空 profile 单聊需要 DWS 发现主组织做物化，用 fake dws 保证确定性。
	bin := writeTwoOrgFakeDWS(t, dir)
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	configPath := dir + "/config.yaml"
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	server := mustNewServer(t, configPath, cfg, NewEngine(cfg, store))

	body := []byte(`{
		"name": "庄潮丰(墨陌)",
		"platform": "dingtalkdws",
		"source": {"type": "user", "target": "user-1", "target_open_id": "open-1"},
		"mode": "translate_with_source",
		"send_policy": "auto",
		"rules": "理解我的上下文"
	}`)
	req := httptest.NewRequest(http.MethodPost, "/api/subscriptions", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got dingconfig.SubscriptionConfig
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !strings.HasPrefix(got.ID, "sub_") {
		t.Fatalf("generated ID = %q, want sub_ prefix", got.ID)
	}
	if got.ProxyAgent != "subscription_proxy" {
		t.Fatalf("ProxyAgent = %q, want default", got.ProxyAgent)
	}
	if got.ExecutionPolicy != dingconfig.ExecutionPolicyAuto {
		t.Fatalf("ExecutionPolicy = %q, want %q for a new subscription", got.ExecutionPolicy, dingconfig.ExecutionPolicyAuto)
	}
	if len(cfg.Subscriptions) != 1 || cfg.Subscriptions[0].ID != got.ID {
		t.Fatalf("config subscriptions = %#v, want created subscription", cfg.Subscriptions)
	}
	loaded, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatalf("saved config should load: %v", err)
	}
	if got := loaded.Subscriptions[0].ExecutionPolicy; got != dingconfig.ExecutionPolicyAuto {
		t.Fatalf("saved ExecutionPolicy = %q, want %q", got, dingconfig.ExecutionPolicyAuto)
	}
	agentsPath := filepath.Join(ProxyWorkDir(dir, got.ID), "AGENTS.md")
	agents, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatalf("AGENTS.md should be initialized on subscription create: %v", err)
	}
	if !strings.Contains(string(agents), "memory/") {
		t.Fatalf("AGENTS.md should include memory index, got:\n%s", string(agents))
	}
}

func TestReactionEmojiOptions(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	defer store.Close()
	server := mustNewServer(t, "", cfg, NewEngine(cfg, store))
	req := httptest.NewRequest(http.MethodGet, "/api/reaction-emojis", nil)
	rec := httptest.NewRecorder()

	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got struct {
		RandomValue string   `json:"random_value"`
		Emojis      []string `json:"emojis"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.RandomValue != dingconfig.ReactionEmojiRandom {
		t.Fatalf("random_value = %q, want %q", got.RandomValue, dingconfig.ReactionEmojiRandom)
	}
	want := dingconfig.DefaultDingTalkEmojiNames()
	if len(got.Emojis) != len(want) {
		t.Fatalf("emoji count = %d, want %d", len(got.Emojis), len(want))
	}
	for i := range want {
		if got.Emojis[i] != want[i] {
			t.Fatalf("emoji[%d] = %q, want %q", i, got.Emojis[i], want[i])
		}
	}
}

func TestDeriveSubscriptionIDIsolatesDWSProfiles(t *testing.T) {
	legacy := dingconfig.SourceConfig{Type: "group", Target: "cid-shared"}
	currentID := deriveSubscriptionID(legacy)
	if got := deriveSubscriptionID(dingconfig.SourceConfig{Type: "group", Target: "cid-shared", Profile: ""}); got != currentID {
		t.Fatalf("blank profile changed legacy subscription ID: got %q want %q", got, currentID)
	}
	secondaryID := deriveSubscriptionID(dingconfig.SourceConfig{Type: "group", Target: "cid-shared", Profile: "corp-secondary"})
	if secondaryID == currentID {
		t.Fatalf("different profiles produced the same subscription ID: %q", currentID)
	}
}

func TestServerPreservesReboundLegacyGroupIDAndState(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-secondary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	legacySource := dingconfig.SourceConfig{Type: "group", Target: "cid-secondary"}
	legacyID := deriveSubscriptionID(legacySource)
	reboundSource := legacySource
	reboundSource.Profile = "corp-secondary"
	newID := deriveSubscriptionID(reboundSource)
	if legacyID == newID {
		t.Fatal("test setup requires distinct legacy and profile-derived IDs")
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID: legacyID, Name: "rebound legacy group", Platform: "dingtalkdws", Source: reboundSource,
		TriggerScope: "none", SendPolicy: dingconfig.SendPolicyApproval,
	}}
	cfg.ApplyDefaults()
	configPath := filepath.Join(dir, "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	message := platformapi.Message{ID: "msg-old", ConversationID: legacySource.Target, Content: "before rebind", CreateTimeUnixMilli: 1785830300000}
	if _, err := store.PersistMessages(legacyID, []platformapi.Message{message}, message.CreateTimeUnixMilli); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertItem(&InboxItem{
		ID: "item-old", SubscriptionID: legacyID, Subscription: "rebound legacy group", Status: StatusDraft,
		Source: legacySource, Message: message, Messages: []platformapi.Message{message},
		Events: []EventRecord{{At: time.Unix(1785830300, 0), Role: "proxy", Content: "existing event"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSession(sessionKey(legacyID, "proxy"), "session-before-restart"); err != nil {
		t.Fatal(err)
	}
	memoryPath := filepath.Join(ProxyWorkDir(dir, legacyID), "memory", "memory.md")
	if err := os.MkdirAll(filepath.Dir(memoryPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(memoryPath, []byte("memory-before-restart"), 0o600); err != nil {
		t.Fatal(err)
	}

	server, err := NewServer(configPath, cfg, NewEngine(cfg, store))
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if got := cfg.Subscriptions[0].ID; got != legacyID {
		t.Fatalf("in-memory subscription ID = %q, want legacy ID %q", got, legacyID)
	}
	persisted, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := persisted.Subscriptions[0].ID; got != legacyID {
		t.Fatalf("persisted subscription ID = %q, want legacy ID %q", got, legacyID)
	}
	if got := store.Session(sessionKey(legacyID, "proxy")); got != "session-before-restart" {
		t.Fatalf("legacy proxy session = %q", got)
	}
	if got := store.Session(sessionKey(newID, "proxy")); got != "" {
		t.Fatalf("unexpected migrated proxy session = %q", got)
	}
	if got := store.Item("item-old"); got == nil || got.SubscriptionID != legacyID || len(got.Events) != 1 {
		t.Fatalf("legacy inbox timeline = %#v", got)
	}
	if got := store.LoadMessages(legacyID, 0, 0, 10); len(got) != 1 || got[0].ID != "msg-old" {
		t.Fatalf("legacy messages = %#v", got)
	}
	if got := store.LoadMessages(newID, 0, 0, 10); len(got) != 0 {
		t.Fatalf("unexpected migrated messages = %#v", got)
	}
	if got, err := os.ReadFile(memoryPath); err != nil || string(got) != "memory-before-restart" {
		t.Fatalf("legacy memory = %q, %v", got, err)
	}
	if _, err := os.Stat(ProxyWorkDir(dir, newID)); !os.IsNotExist(err) {
		t.Fatalf("unexpected migrated memory directory: %v", err)
	}
}

func TestOpenCodexProject(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = t.TempDir()
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{ID: "sub-codex", Proxy: dingconfig.AgentConfig{WorkDir: dir}}}
	store, err := NewStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	if err := store.SetSessionWithHashAndAgent(sessionKey("sub-codex", "proxy"), "codex-session", "", "codex"); err != nil {
		t.Fatalf("SetSessionWithHashAndAgent() error = %v", err)
	}
	server := mustNewServer(t, "", cfg, NewEngine(cfg, store))
	var opened string
	server.openCodexProject = func(_ context.Context, path string) error {
		opened = path
		return nil
	}

	body, err := json.Marshal(map[string]string{"path": dir})
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/codex/projects/open", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if opened != dir {
		t.Fatalf("opened path = %q, want %q", opened, dir)
	}
}

func TestCodexProjectURL(t *testing.T) {
	projectPath := "/Users/test/My Project"
	got, err := url.Parse(codexProjectURL(projectPath))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if got.Scheme != "codex" || got.Host != "threads" || got.Path != "/new" {
		t.Fatalf("URL = %q, want codex://threads/new", got.String())
	}
	if path := got.Query().Get("path"); path != projectPath {
		t.Fatalf("path = %q, want %q", path, projectPath)
	}
}

func TestOpenCodexProjectValidatesPath(t *testing.T) {
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = t.TempDir()
	store, err := NewStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	server := mustNewServer(t, "", cfg, NewEngine(cfg, store))
	server.openCodexProject = func(_ context.Context, path string) error {
		t.Fatalf("openCodexProject called with invalid path %q", path)
		return nil
	}
	filePath := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(filePath, []byte("x"), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	for name, projectPath := range map[string]string{
		"empty":    "",
		"relative": "relative/project",
		"missing":  filepath.Join(t.TempDir(), "missing"),
		"file":     filePath,
	} {
		t.Run(name, func(t *testing.T) {
			body, err := json.Marshal(map[string]string{"path": projectPath})
			if err != nil {
				t.Fatalf("Marshal() error = %v", err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/codex/projects/open", bytes.NewReader(body))
			rec := httptest.NewRecorder()
			server.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d; body = %s", rec.Code, http.StatusBadRequest, rec.Body.String())
			}
		})
	}
}

func TestOpenCodexProjectRejectsUnassociatedDirectory(t *testing.T) {
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = t.TempDir()
	store, err := NewStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	server := mustNewServer(t, "", cfg, NewEngine(cfg, store))
	server.openCodexProject = func(_ context.Context, path string) error {
		t.Fatalf("openCodexProject called with unassociated path %q", path)
		return nil
	}
	body, err := json.Marshal(map[string]string{"path": t.TempDir()})
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/codex/projects/open", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d; body = %s", rec.Code, http.StatusForbidden, rec.Body.String())
	}
}

func TestCreateSubscriptionAcceptsAlwaysSendPolicy(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	configPath := filepath.Join(dir, "config.yaml")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	server := mustNewServer(t, configPath, cfg, NewEngine(cfg, store))

	body := []byte(`{
		"name": "完全自动群",
		"platform": "dingtalkdws",
		"source": {"type": "group", "target": "group-1"},
		"mode": "translate_private",
		"send_policy": "always",
		"rules": "日常问题完全自动回复"
	}`)
	req := httptest.NewRequest(http.MethodPost, "/api/subscriptions", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got dingconfig.SubscriptionConfig
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.SendPolicy != dingconfig.SendPolicyAlways {
		t.Fatalf("SendPolicy = %q, want %q", got.SendPolicy, dingconfig.SendPolicyAlways)
	}
	if !got.AllowExtendedSend {
		t.Fatal("new group subscription should default to extended send")
	}
	loaded, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatalf("saved config should load: %v", err)
	}
	if len(loaded.Subscriptions) != 1 || loaded.Subscriptions[0].SendPolicy != dingconfig.SendPolicyAlways || !loaded.Subscriptions[0].AllowExtendedSend {
		t.Fatalf("saved subscriptions = %#v, want always policy", loaded.Subscriptions)
	}
}

func TestApplyDreamConfigUpdatesOnlyTargetSubscription(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DreamEnabled = false
	source1 := dingconfig.SourceConfig{Type: "user", Target: "u1"}
	source2 := dingconfig.SourceConfig{Type: "user", Target: "u2"}
	sub1ID := deriveSubscriptionID(source1)
	sub2ID := deriveSubscriptionID(source2)
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{
		{ID: sub1ID, Platform: "dingtalkdws", Source: source1},
		{ID: sub2ID, Platform: "dingtalkdws", Source: source2},
	}
	configPath := filepath.Join(dir, "config.yaml")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	server := mustNewServer(t, configPath, cfg, NewEngine(cfg, store))

	if err := server.applyDreamConfig(sub2ID, true); err != nil {
		t.Fatalf("applyDreamConfig() error = %v", err)
	}
	if !cfg.Runtime.DreamEnabled {
		t.Fatal("runtime dream scheduler should be enabled")
	}
	if cfg.Subscriptions[0].DreamEnabled {
		t.Fatal("sub1 dream_enabled should remain false")
	}
	if !cfg.Subscriptions[1].DreamEnabled {
		t.Fatal("sub2 dream_enabled should be true")
	}

	loaded, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatalf("saved config should load: %v", err)
	}
	if loaded.Subscriptions[0].DreamEnabled {
		t.Fatal("saved sub1 dream_enabled should remain false")
	}
	if !loaded.Subscriptions[1].DreamEnabled {
		t.Fatal("saved sub2 dream_enabled should be true")
	}
}

func TestUpdateSubscriptionDreamEnabledTurnsOnScheduler(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DreamEnabled = false
	source := dingconfig.SourceConfig{Type: "user", Target: "u1"}
	subID := deriveSubscriptionID(source)
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:       subID,
		Platform: "dingtalkdws",
		Source:   source,
	}}
	configPath := filepath.Join(dir, "config.yaml")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	server := mustNewServer(t, configPath, cfg, NewEngine(cfg, store))

	sub := cfg.Subscriptions[0]
	sub.DreamEnabled = true
	body, err := json.Marshal(sub)
	if err != nil {
		t.Fatalf("marshal subscription: %v", err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/subscriptions/"+subID, bytes.NewReader(body))
	rec := httptest.NewRecorder()

	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if !cfg.Runtime.DreamEnabled {
		t.Fatal("runtime dream scheduler should be enabled")
	}
	if !cfg.Subscriptions[0].DreamEnabled {
		t.Fatal("subscription dream_enabled should be true")
	}
}

func TestUpdateConfigRefreshesBatchWindow(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.ListenInterval = 10 * time.Second
	configPath := filepath.Join(dir, "config.yaml")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, configPath, cfg, engine)

	next := *cfg
	next.Runtime.ListenInterval = time.Minute
	body, err := json.Marshal(&next)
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
	want := 150 * time.Second
	if engine.batchWindow != want {
		t.Fatalf("batchWindow = %s, want %s", engine.batchWindow, want)
	}
}

func TestUpdateSubscriptionRejectsProfileRebindForExistingID(t *testing.T) {
	dir := t.TempDir()
	callLog := filepath.Join(dir, "calls.log")
	bin := filepath.Join(dir, "dws")
	// 若错误地先做外部校验，该 stub 会被调用并留下日志。
	writeConfigFakeDWS(t, bin, callLog, `{"success":true,"primaryProfile":"corp-p","currentProfile":"corp-p","profiles":[{"corpId":"corp-p","corpName":"Primary","status":"active"},{"corpId":"corp-a","corpName":"CorpA","status":"active"},{"corpId":"corp-b","corpName":"CorpB","status":"active"}]}`)
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	platformCfg := cfg.Platforms["dingtalkdws"]
	platformCfg.Options = map[string]any{"dws_bin": bin, "discover_profiles": true}
	cfg.Platforms["dingtalkdws"] = platformCfg
	source := dingconfig.SourceConfig{Type: "group", Target: "cid-shared", Profile: "corp-a"}
	subID := deriveSubscriptionID(source)
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID: subID, Platform: "dingtalkdws", Source: source,
	}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))
	// 启动期规范化的 DWS 调用不计入保存窗口。
	_ = os.Remove(callLog)

	updated := cfg.Subscriptions[0]
	updated.Source.Profile = "corp-b"
	body, err := json.Marshal(updated)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/subscriptions/"+subID, bytes.NewReader(body))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body=%s", rec.Code, rec.Body.String())
	}
	if got := cfg.Subscriptions[0].Source.Profile; got != "corp-a" {
		t.Fatalf("profile changed to %q after rejected rebind", got)
	}
	if data, err := os.ReadFile(callLog); err == nil && len(bytes.TrimSpace(data)) > 0 {
		t.Fatalf("routing rebind rejection must not call DWS:\n%s", data)
	}
}

func TestUpdateConfigRejectsRoutingRebindForExistingSubscriptionID(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	source := dingconfig.SourceConfig{Type: "user", Target: "user-a", Profile: "corp-a"}
	subID := deriveSubscriptionID(source)
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID: subID, Platform: "dingtalkdws", Source: source,
	}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))

	next := *cfg
	next.Subscriptions = append([]dingconfig.SubscriptionConfig(nil), cfg.Subscriptions...)
	next.Subscriptions[0].Source.Target = "user-b"
	body, err := json.Marshal(next)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewReader(body))
	req.Header.Set("If-Match", currentConfigETag(t, server))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body=%s", rec.Code, rec.Body.String())
	}
	if got := cfg.Subscriptions[0].Source.Target; got != "user-a" {
		t.Fatalf("target changed to %q after rejected rebind", got)
	}
}

func TestUpdateSubscriptionRejectsConversationIDRebind(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	source := dingconfig.SourceConfig{Type: "user", TargetOpenID: "peer-open", ConversationID: "cid-a"}
	subID := deriveSubscriptionID(source)
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{ID: subID, Platform: "dingtalkdws", Source: source}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))
	updated := cfg.Subscriptions[0]
	updated.Source.ConversationID = "cid-b"
	body, err := json.Marshal(updated)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/subscriptions/"+subID, bytes.NewReader(body))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body=%s", rec.Code, rec.Body.String())
	}
	if got := cfg.Subscriptions[0].Source.ConversationID; got != "cid-a" {
		t.Fatalf("conversation_id changed to %q after rejected rebind", got)
	}
}

func TestCreateSubscriptionCanonicalizesProfileAliasBeforeID(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","corpName":"阿里巴巴集团","status":"active"},{"corpId":"corp-external","corpName":"A货公司","status":"active"}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))
	body := []byte(`{"name":"外部群","platform":"dingtalkdws","source":{"type":"group","target":"cid-shared","profile":"A货公司"},"send_policy":"approval"}`)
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
		t.Fatalf("profile = %q, want canonical corpId", created.Source.Profile)
	}
	wantID := deriveSubscriptionID(dingconfig.SourceConfig{Type: "group", Target: "cid-shared", Profile: "corp-external"})
	if created.ID != wantID {
		t.Fatalf("subscription ID = %q, want %q derived after canonicalization", created.ID, wantID)
	}
}

func TestConfigReadersUseDetachedSnapshots(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, engine)
	done := make(chan error, 2)
	go func() {
		for i := 0; i < 100; i++ {
			req := httptest.NewRequest(http.MethodGet, "/api/subscriptions", nil)
			rec := httptest.NewRecorder()
			server.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				done <- fmt.Errorf("GET subscriptions status %d", rec.Code)
				return
			}
			var subscriptions []dingconfig.SubscriptionConfig
			if err := json.NewDecoder(rec.Body).Decode(&subscriptions); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	go func() {
		for i := 0; i < 100; i++ {
			err := engine.withConfigMutation(func() error {
				next := cfg.Clone()
				next.GlobalReplyRules = fmt.Sprintf("rule-%d", i)
				if i%2 == 0 {
					next.Subscriptions = []dingconfig.SubscriptionConfig{{ID: "sub-snapshot", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "cid-snapshot"}}}
				} else {
					next.Subscriptions = nil
				}
				*cfg = *next
				return nil
			})
			if err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for i := 0; i < 2; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	snapshot := engine.Config()
	if len(snapshot.Subscriptions) > 0 {
		snapshot.Subscriptions[0].Name = "mutated snapshot"
		if engine.Config().Subscriptions[0].Name == "mutated snapshot" {
			t.Fatal("Config returned a live subscription slice")
		}
	}
}

func TestServerReadsUseAuthoritativeInMemoryStore(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	source := dingconfig.SourceConfig{Type: "group", Target: "cid-memory"}
	subID := deriveSubscriptionID(source)
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:       subID,
		Name:     "Memory",
		Platform: "dingtalkdws",
		Source:   source,
	}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.UpsertItem(&InboxItem{
		ID:             "item-memory",
		SubscriptionID: subID,
		Status:         StatusDraft,
		CreatedAt:      time.Now(),
		UpdatedAt:      time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSession("subscription:"+subID+":proxy", "session-memory"); err != nil {
		t.Fatal(err)
	}
	store.AppendMessages(subID, []platformapi.Message{{
		ID:                  "message-memory",
		CreateTimeUnixMilli: time.Now().UnixMilli(),
	}})

	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))
	// A running server is the only writer for data_dir. HTTP reads must use its
	// current in-memory state instead of repeatedly parsing the whole state file.
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{
		"/api/inbox",
		"/api/inbox/item-memory",
		"/api/subscriptions/" + subID,
		"/api/subscriptions/" + subID + "/messages?limit=80",
		"/api/sessions",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, body = %s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestUpdateSubscriptionSwitchesProxyRuntimeOnNextTurn(t *testing.T) {
	dir := t.TempDir()
	agentA := &stubAgent{behaviors: []stubBehavior{{
		respond: func(string) string { return `{"action":"ignore","reasoning":"a"}` },
	}}}
	agentB := &stubAgent{behaviors: []stubBehavior{{
		respond: func(string) string { return `{"action":"ignore","reasoning":"b"}` },
	}}}
	agentTypeA := fmt.Sprintf("stub-sub-update-a-%d", time.Now().UnixNano())
	agentTypeB := fmt.Sprintf("stub-sub-update-b-%d", time.Now().UnixNano())
	registerTestAgent(t, agentTypeA, func(map[string]any) (agentruntime.Agent, error) {
		return agentA, nil
	})
	registerTestAgent(t, agentTypeB, func(map[string]any) (agentruntime.Agent, error) {
		return agentB, nil
	})
	source := dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1"}
	subID := deriveSubscriptionID(source)
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {Type: agentTypeA},
			"execution":          {Type: agentTypeA},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{{
			ID:         subID,
			Name:       "更新 runtime",
			Platform:   "dingtalkdws",
			Source:     source,
			Mode:       dingconfig.ModeTranslatePrivate,
			SendPolicy: dingconfig.SendPolicyApproval,
			ProxyAgent: "subscription_proxy",
		}},
	}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, engine)
	sub := cfg.Subscriptions[0]

	first := newRoundItem(sub, []platformapi.Message{testMessage("m1", "第一轮")}, nil)
	if err := store.UpsertItem(first); err != nil {
		t.Fatal(err)
	}
	if err := engine.ProcessRound(context.Background(), sub, first.ID); err != nil {
		t.Fatalf("first ProcessRound failed: %v", err)
	}
	if got := agentA.promptCount(); got != 1 {
		t.Fatalf("agent A prompt count before update = %d, want 1", got)
	}

	nextSub := sub
	nextSub.ProxyAgent = agentTypeB
	body, err := json.Marshal(&nextSub)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/subscriptions/"+sub.ID, bytes.NewReader(body))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	second := newRoundItem(nextSub, []platformapi.Message{testMessage("m2", "第二轮")}, nil)
	if err := store.UpsertItem(second); err != nil {
		t.Fatal(err)
	}
	if err := engine.ProcessRound(context.Background(), nextSub, second.ID); err != nil {
		t.Fatalf("second ProcessRound failed: %v", err)
	}
	if got := agentB.promptCount(); got != 1 {
		t.Fatalf("agent B prompt count after update = %d, want 1", got)
	}
	if got := agentA.promptCount(); got != 1 {
		t.Fatalf("agent A prompt count after update = %d, want still 1", got)
	}
	agentA.mu.Lock()
	oldSessionClosed := len(agentA.sessions) == 1 && !agentA.sessions[0].Alive()
	agentA.mu.Unlock()
	if !oldSessionClosed {
		t.Fatal("old proxy session was not closed before the incompatible next turn")
	}
}

func TestUpdateSubscriptionFromActiveProxyTurnKeepsTurnAndAppliesPolicy(t *testing.T) {
	dir := t.TempDir()
	agent := &stubAgent{}
	agentType := fmt.Sprintf("stub-active-self-update-%d", time.Now().UnixNano())
	registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) {
		return agent, nil
	})
	source := dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1"}
	subID := deriveSubscriptionID(source)
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {Type: agentType},
			"execution":          {Type: agentType},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{{
			ID:         subID,
			Name:       "运行中自更新",
			Platform:   "dingtalkdws",
			Source:     source,
			Mode:       dingconfig.ModeTranslatePrivate,
			SendPolicy: dingconfig.SendPolicyAuto,
			ProxyAgent: "subscription_proxy",
		}},
	}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, engine)
	detachStandTree(t, server)
	server.ownerControlToken = strings.Repeat("o", 32)

	type updateResult struct {
		code        int
		replyStatus string
		err         error
	}
	updateStarted := make(chan struct{})
	updateFinished := make(chan updateResult, 1)
	abort := make(chan struct{})
	var abortOnce sync.Once
	handlerDone := make(chan struct{})
	agent.behaviors = []stubBehavior{
		{respond: func(prompt string) string {
			itemID := extractTestItemID(prompt, engine)
			next := cfg.Subscriptions[0]
			next.SendPolicy = dingconfig.SendPolicyApproval
			body, marshalErr := json.Marshal(&next)
			if marshalErr != nil {
				updateFinished <- updateResult{err: marshalErr}
				return ""
			}
			req := httptest.NewRequest(http.MethodPut, "/api/subscriptions/"+subID, bytes.NewReader(body))
			req.RemoteAddr = "127.0.0.1:1234"
			req.Header.Set(OwnerControlTokenHeader, server.ownerControlToken)
			rec := httptest.NewRecorder()
			close(updateStarted)
			go func() {
				server.Handler().ServeHTTP(rec, req)
				close(handlerDone)
			}()
			select {
			case <-handlerDone:
				if rec.Code != http.StatusOK {
					updateFinished <- updateResult{code: rec.Code, err: fmt.Errorf("subscription update failed: %s", rec.Body.String())}
					return ""
				}
				status, replyErr := engine.InternalReply(context.Background(), itemID, "新策略下的草稿", false, nil)
				updateFinished <- updateResult{code: rec.Code, replyStatus: status, err: replyErr}
				return ""
			case <-abort:
				return "aborted"
			}
		}},
		{respond: func(prompt string) string {
			_ = engine.InternalIgnore(extractTestItemID(prompt, engine), "第二轮完成")
			return ""
		}},
	}

	sub := cfg.Subscriptions[0]
	first := newRoundItem(sub, []platformapi.Message{testMessage("m-active-update", "请把订阅改为审批发送")}, nil)
	if err := store.UpsertItem(first); err != nil {
		t.Fatal(err)
	}
	processDone := make(chan error, 1)
	processExited := make(chan struct{})
	go func() {
		defer close(processExited)
		processDone <- engine.ProcessRound(context.Background(), sub, first.ID)
	}()
	const activeUpdateWait = 5 * time.Second
	t.Cleanup(func() {
		abortOnce.Do(func() { close(abort) })
		engine.ResetRuntimes()
		for name, done := range map[string]<-chan struct{}{
			"proxy round":          processExited,
			"subscription handler": handlerDone,
		} {
			select {
			case <-done:
			case <-time.After(activeUpdateWait):
				t.Errorf("%s did not stop during cleanup", name)
			}
		}
	})
	select {
	case <-updateStarted:
	case <-time.After(activeUpdateWait):
		t.Fatal("active proxy did not start its subscription update")
	}

	var result updateResult
	select {
	case result = <-updateFinished:
	case <-time.After(activeUpdateWait):
		abortOnce.Do(func() { close(abort) })
		select {
		case <-processExited:
		case <-time.After(activeUpdateWait):
		}
		t.Fatal("subscription PUT blocked on and interrupted the calling proxy turn")
	}
	if result.code != http.StatusOK || result.err != nil || result.replyStatus != "draft_created" {
		t.Fatalf("self update result = %+v, want successful PUT followed by approval draft", result)
	}
	select {
	case err := <-processDone:
		if err != nil {
			t.Fatalf("active ProcessRound returned error: %v", err)
		}
	case <-time.After(activeUpdateWait):
		t.Fatal("active ProcessRound did not finish after its self update")
	}
	item := store.Item(first.ID)
	if item == nil || item.Status != StatusDraft || item.ReplyDraft != "新策略下的草稿" {
		t.Fatalf("item after self update = %#v, want draft decided by the new policy", item)
	}
	if got := cfg.Subscriptions[0].SendPolicy; got != dingconfig.SendPolicyApproval {
		t.Fatalf("live send policy = %q, want approval", got)
	}
	agent.mu.Lock()
	if len(agent.sessions) != 1 || agent.sessions[0].interrupted.Load() || !agent.sessions[0].Alive() {
		agent.mu.Unlock()
		t.Fatal("send_policy update interrupted or closed the active proxy session")
	}
	agent.mu.Unlock()

	updatedSub := cfg.Subscriptions[0]
	second := newRoundItem(updatedSub, []platformapi.Message{testMessage("m-after-policy", "继续处理")}, nil)
	if err := store.UpsertItem(second); err != nil {
		t.Fatal(err)
	}
	if err := engine.ProcessRound(context.Background(), updatedSub, second.ID); err != nil {
		t.Fatalf("second ProcessRound failed: %v", err)
	}
	agent.mu.Lock()
	sessionCount := len(agent.sessions)
	firstSessionClosed := sessionCount >= 1 && !agent.sessions[0].Alive()
	secondPrompt := ""
	if len(agent.prompts) > 1 {
		secondPrompt = agent.prompts[1]
	}
	agent.mu.Unlock()
	if sessionCount != 1 || firstSessionClosed {
		t.Fatalf("unified policy update sessions = %d, first closed = %v; want one live session", sessionCount, firstSessionClosed)
	}
	secondTurn := mustParseProxyTurnInputForTest(t, secondPrompt)
	if secondTurn.BridgeState.SendPolicy != dingconfig.SendPolicyApproval || secondTurn.BridgeState.CommandMode != "turn_context" {
		t.Fatalf("next turn did not adopt the live approval/unified protocol snapshot: %#v", secondTurn.BridgeState)
	}
}

func TestUpdateActiveProxyWorkDirSwitchesAfterTurnBoundary(t *testing.T) {
	dir := t.TempDir()
	workspace := t.TempDir()
	turnStarted := make(chan struct{})
	turnRelease := make(chan struct{})
	var releaseOnce sync.Once
	releaseTurn := func() { releaseOnce.Do(func() { close(turnRelease) }) }
	var engine *Engine
	agent := &stubAgent{}
	agent.behaviors = []stubBehavior{
		{respond: func(prompt string) string {
			close(turnStarted)
			<-turnRelease
			_ = engine.InternalIgnore(extractTestItemID(prompt, engine), "旧轮安全结束")
			return ""
		}},
		{respond: func(prompt string) string {
			_ = engine.InternalIgnore(extractTestItemID(prompt, engine), "新工作目录已生效")
			return ""
		}},
	}
	agentType := fmt.Sprintf("stub-active-workdir-%d", time.Now().UnixNano())
	registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) { return agent, nil })
	source := dingconfig.SourceConfig{Type: "user", Target: "workdir-user", TargetOpenID: "open-workdir"}
	subID := deriveSubscriptionID(source)
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {Type: agentType},
			"execution":          {Type: agentType},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{{
			ID: subID, Name: "工作目录切换", Platform: "dingtalkdws", Source: source,
			Mode: dingconfig.ModeTranslatePrivate, SendPolicy: dingconfig.SendPolicyApproval,
			ProxyAgent: "subscription_proxy",
		}},
	}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	engine = NewEngine(cfg, store)
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, engine)
	detachStandTree(t, server)
	server.ownerControlToken = strings.Repeat("o", 32)

	oldSub := cfg.Subscriptions[0]
	first := newRoundItem(oldSub, []platformapi.Message{testMessage("m-old-workdir", "先处理当前轮次")}, nil)
	if err := store.UpsertItem(first); err != nil {
		t.Fatal(err)
	}
	processDone := make(chan error, 1)
	processExited := make(chan struct{})
	go func() {
		defer close(processExited)
		processDone <- engine.ProcessRound(context.Background(), oldSub, first.ID)
	}()
	const activeWorkDirUpdateWait = 5 * time.Second
	select {
	case <-turnStarted:
	case <-time.After(activeWorkDirUpdateWait):
		t.Fatal("old-workdir proxy turn did not start")
	}

	nextSub := oldSub
	nextSub.Proxy.WorkDir = workspace
	body, err := json.Marshal(&nextSub)
	if err != nil {
		t.Fatal(err)
	}
	updateDone := make(chan *httptest.ResponseRecorder, 1)
	updateExited := make(chan struct{})
	go func() {
		defer close(updateExited)
		req := httptest.NewRequest(http.MethodPut, "/api/subscriptions/"+subID, bytes.NewReader(body))
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set(OwnerControlTokenHeader, server.ownerControlToken)
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, req)
		updateDone <- rec
	}()
	t.Cleanup(func() {
		releaseTurn()
		engine.ResetRuntimes()
		for name, done := range map[string]<-chan struct{}{
			"proxy round":          processExited,
			"subscription handler": updateExited,
		} {
			select {
			case <-done:
			case <-time.After(activeWorkDirUpdateWait):
				t.Errorf("%s did not stop during cleanup", name)
			}
		}
	})
	select {
	case rec := <-updateDone:
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
	case <-time.After(activeWorkDirUpdateWait):
		releaseTurn()
		t.Fatal("proxy.work_dir PUT waited for or interrupted the active turn")
	}
	agent.mu.Lock()
	if len(agent.sessions) != 1 || agent.sessions[0].interrupted.Load() || !agent.sessions[0].Alive() {
		agent.mu.Unlock()
		t.Fatal("proxy.work_dir PUT stopped the old session before its turn completed")
	}
	oldSession := agent.sessions[0]
	agent.mu.Unlock()

	releaseTurn()
	select {
	case err := <-processDone:
		if err != nil {
			t.Fatalf("old-workdir ProcessRound failed: %v", err)
		}
	case <-time.After(activeWorkDirUpdateWait):
		t.Fatal("old-workdir ProcessRound did not finish")
	}
	updatedSub := cfg.Subscriptions[0]
	second := newRoundItem(updatedSub, []platformapi.Message{testMessage("m-new-workdir", "下一轮使用新目录")}, nil)
	if err := store.UpsertItem(second); err != nil {
		t.Fatal(err)
	}
	if err := engine.ProcessRound(context.Background(), updatedSub, second.ID); err != nil {
		t.Fatalf("new-workdir ProcessRound failed: %v", err)
	}
	agent.mu.Lock()
	sessionCount := len(agent.sessions)
	newSessionAlive := sessionCount == 2 && agent.sessions[1].Alive()
	agent.mu.Unlock()
	if sessionCount != 2 || oldSession.Alive() || !newSessionAlive {
		t.Fatalf("sessions after workdir switch = %d, old_alive=%v new_alive=%v", sessionCount, oldSession.Alive(), newSessionAlive)
	}
	key := sessionKey(subID, "proxy")
	engine.mu.Lock()
	newRuntime := engine.runtimes[key]
	engine.mu.Unlock()
	if newRuntime == nil || store.SessionWithHashAndAgent(key, newRuntime.promptHash, newRuntime.agentType) == "" {
		t.Fatal("new workdir turn did not persist a compatible fresh session")
	}
}

func TestUpdateSubscriptionKeepsActiveExecutionAndSwitchesNextTurn(t *testing.T) {
	dir := t.TempDir()
	executionStarted := make(chan struct{})
	executionRelease := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(executionRelease) }) }
	t.Cleanup(release)

	oldExecutionAgent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string {
		close(executionStarted)
		<-executionRelease
		return "old execution completed"
	}}}}
	newExecutionAgent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string {
		return "new execution completed"
	}}}}
	proxyAgent := &stubAgent{}
	proxyType := fmt.Sprintf("stub-active-exec-proxy-%d", time.Now().UnixNano())
	oldExecutionType := fmt.Sprintf("stub-active-exec-old-%d", time.Now().UnixNano())
	newExecutionType := fmt.Sprintf("stub-active-exec-new-%d", time.Now().UnixNano())
	registerTestAgent(t, proxyType, func(map[string]any) (agentruntime.Agent, error) { return proxyAgent, nil })
	registerTestAgent(t, oldExecutionType, func(map[string]any) (agentruntime.Agent, error) { return oldExecutionAgent, nil })
	registerTestAgent(t, newExecutionType, func(map[string]any) (agentruntime.Agent, error) { return newExecutionAgent, nil })

	sub := dingconfig.SubscriptionConfig{
		ID: "sub-active-execution", Name: "活跃 Execution", Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{Type: "user", Target: "exec-user", TargetOpenID: "open-exec"},
		Mode:   dingconfig.ModeTranslatePrivate, SendPolicy: dingconfig.SendPolicyApproval,
		ProxyAgent: "proxy", ExecutionAgent: "execution-old",
		Execution: dingconfig.AgentConfig{WorkDir: t.TempDir()},
	}
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"proxy":              {Type: proxyType},
			"execution-old":      {Type: oldExecutionType},
			"execution-new":      {Type: newExecutionType},
			"subscription_proxy": {Type: proxyType},
			"execution":          {Type: oldExecutionType},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{sub},
	}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, engine)
	detachStandTree(t, server)
	t.Cleanup(engine.ResetRuntimes)

	type executionResult struct {
		text string
		err  error
	}
	activeDone := make(chan executionResult, 1)
	seedTurnOutputItem(t, engine, "item-active-exec")
	go func() {
		text, runErr := engine.runAgentTurn(context.Background(), cfg.Subscriptions[0], "item-active-exec", "execution", "run old", nil)
		activeDone <- executionResult{text: text, err: runErr}
	}()
	select {
	case <-executionStarted:
	case <-time.After(time.Second):
		t.Fatal("execution turn did not start")
	}

	next := cfg.Subscriptions[0]
	next.ExecutionAgent = "execution-new"
	body, err := json.Marshal(&next)
	if err != nil {
		t.Fatal(err)
	}
	updateDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPut, "/api/subscriptions/"+next.ID, bytes.NewReader(body))
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, req)
		updateDone <- rec
	}()
	select {
	case rec := <-updateDone:
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
	case <-time.After(time.Second):
		release()
		<-activeDone
		<-updateDone
		t.Fatal("subscription PUT waited for or interrupted the active execution")
	}
	oldExecutionAgent.mu.Lock()
	if len(oldExecutionAgent.sessions) != 1 {
		sessionCount := len(oldExecutionAgent.sessions)
		oldExecutionAgent.mu.Unlock()
		t.Fatalf("old execution sessions = %d, want 1", sessionCount)
	}
	oldSession := oldExecutionAgent.sessions[0]
	oldSessionAlive := oldSession.Alive()
	oldSessionInterrupted := oldSession.interrupted.Load()
	oldExecutionAgent.mu.Unlock()
	if !oldSessionAlive || oldSessionInterrupted {
		t.Fatal("subscription edit interrupted the same subscription's active execution")
	}

	release()
	select {
	case result := <-activeDone:
		if result.err != nil || result.text != "old execution completed" {
			t.Fatalf("active execution result = %q, err = %v", result.text, result.err)
		}
	case <-time.After(time.Second):
		t.Fatal("active execution did not finish")
	}

	updated := cfg.Subscriptions[0]
	seedTurnOutputItem(t, engine, "item-next-exec")
	result, err := engine.runAgentTurn(context.Background(), updated, "item-next-exec", "execution", "run new", nil)
	if err != nil || result != "new execution completed" {
		t.Fatalf("next execution result = %q, err = %v", result, err)
	}
	if oldSession.Alive() {
		t.Fatal("old execution session remained alive after the next-turn config switch")
	}
	if got := newExecutionAgent.promptCount(); got != 1 {
		t.Fatalf("new execution agent prompt count = %d, want 1", got)
	}
}

func TestUpdateSubscriptionDoesNotInterruptUnrelatedActiveExecution(t *testing.T) {
	dir := t.TempDir()
	proxyAgent := &stubAgent{}
	executionStarted := make(chan struct{})
	executionRelease := make(chan struct{})
	executionAgent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string {
		close(executionStarted)
		<-executionRelease
		return "execution completed"
	}}}}
	proxyType := fmt.Sprintf("stub-unrelated-proxy-%d", time.Now().UnixNano())
	executionType := fmt.Sprintf("stub-unrelated-execution-%d", time.Now().UnixNano())
	registerTestAgent(t, proxyType, func(map[string]any) (agentruntime.Agent, error) { return proxyAgent, nil })
	registerTestAgent(t, executionType, func(map[string]any) (agentruntime.Agent, error) { return executionAgent, nil })
	executionDir := t.TempDir()
	subA := dingconfig.SubscriptionConfig{
		ID: "sub-update-a", Name: "A", Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{Type: "user", Target: "a", TargetOpenID: "open-a"},
		Mode:   dingconfig.ModeTranslatePrivate, SendPolicy: dingconfig.SendPolicyApproval,
		ProxyAgent: "proxy-a", ExecutionAgent: "execution-a",
	}
	subB := dingconfig.SubscriptionConfig{
		ID: "sub-running-b", Name: "B", Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{Type: "user", Target: "b", TargetOpenID: "open-b"},
		Mode:   dingconfig.ModeTranslatePrivate, SendPolicy: dingconfig.SendPolicyApproval,
		ProxyAgent: "proxy-a", ExecutionAgent: "execution-b",
		Execution: dingconfig.AgentConfig{WorkDir: executionDir},
	}
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"proxy-a":            {Type: proxyType},
			"execution-a":        {Type: proxyType},
			"execution-b":        {Type: executionType},
			"subscription_proxy": {Type: proxyType},
			"execution":          {Type: proxyType},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{subA, subB},
	}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, engine)
	detachStandTree(t, server)
	t.Cleanup(engine.ResetRuntimes)
	execItem := newRoundItem(cfg.Subscriptions[1], []platformapi.Message{testMessage("m-execution", "长任务")}, nil)
	if err := store.UpsertItem(execItem); err != nil {
		t.Fatal(err)
	}
	executionDone := make(chan struct {
		result string
		err    error
	}, 1)
	go func() {
		result, runErr := engine.runAgentTurn(context.Background(), cfg.Subscriptions[1], execItem.ID, "execution", "run", nil)
		executionDone <- struct {
			result string
			err    error
		}{result: result, err: runErr}
	}()
	select {
	case <-executionStarted:
	case <-time.After(time.Second):
		t.Fatal("unrelated execution turn did not start")
	}

	nextA := cfg.Subscriptions[0]
	nextA.SendPolicy = dingconfig.SendPolicyAuto
	body, err := json.Marshal(&nextA)
	if err != nil {
		t.Fatal(err)
	}
	updateDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPut, "/api/subscriptions/"+nextA.ID, bytes.NewReader(body))
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, req)
		updateDone <- rec
	}()
	select {
	case rec := <-updateDone:
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
	case <-time.After(time.Second):
		close(executionRelease)
		<-updateDone
		<-executionDone
		t.Fatal("updating subscription A waited for subscription B's active execution")
	}
	executionAgent.mu.Lock()
	if len(executionAgent.sessions) != 1 || executionAgent.sessions[0].interrupted.Load() || !executionAgent.sessions[0].Alive() {
		executionAgent.mu.Unlock()
		close(executionRelease)
		<-executionDone
		t.Fatal("subscription A update interrupted subscription B's execution runtime")
	}
	executionAgent.mu.Unlock()
	close(executionRelease)
	result := <-executionDone
	if result.err != nil || result.result != "execution completed" {
		t.Fatalf("unrelated execution result = %q, err = %v", result.result, result.err)
	}
}

func TestUpdateSubscriptionValidatesProxyWorkDir(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	source := dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1"}
	subID := deriveSubscriptionID(source)
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:         subID,
		Name:       "校验 proxy workdir",
		Platform:   "dingtalkdws",
		Source:     source,
		Mode:       dingconfig.ModeTranslatePrivate,
		SendPolicy: dingconfig.SendPolicyApproval,
		ProxyAgent: "subscription_proxy",
	}}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	defer store.Close()
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))

	putSub := func(t *testing.T, sub dingconfig.SubscriptionConfig) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(&sub)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPut, "/api/subscriptions/"+sub.ID, bytes.NewReader(body))
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, req)
		return rec
	}

	missing := cfg.Subscriptions[0]
	missing.Proxy.WorkDir = filepath.Join(dir, "missing")
	if rec := putSub(t, missing); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing workdir status = %d, body = %s", rec.Code, rec.Body.String())
	}

	filePath := filepath.Join(dir, "not-dir")
	if err := os.WriteFile(filePath, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	fileSub := cfg.Subscriptions[0]
	fileSub.Proxy.WorkDir = filePath
	if rec := putSub(t, fileSub); rec.Code != http.StatusBadRequest {
		t.Fatalf("file workdir status = %d, body = %s", rec.Code, rec.Body.String())
	}

	workspace := filepath.Join(dir, "workspace-no-agents")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	okSub := cfg.Subscriptions[0]
	okSub.Proxy.WorkDir = workspace
	if rec := putSub(t, okSub); rec.Code != http.StatusOK {
		t.Fatalf("directory without AGENTS.md status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := cfg.Subscriptions[0].Proxy.WorkDir; got != workspace {
		t.Fatalf("saved proxy work_dir = %q, want %q", got, workspace)
	}
}

func TestUpdateSubscriptionProxyWorkDirClearsProxySession(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	source := dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1"}
	subID := deriveSubscriptionID(source)
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:         subID,
		Name:       "重置 proxy session",
		Platform:   "dingtalkdws",
		Source:     source,
		Mode:       dingconfig.ModeTranslatePrivate,
		SendPolicy: dingconfig.SendPolicyApproval,
		ProxyAgent: "subscription_proxy",
	}}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	defer store.Close()
	key := "subscription:" + subID + ":proxy"
	if err := store.SetSessionWithRuntimeMetadata(key, "old-session", "old-hash", "claudecode", "old-config"); err != nil {
		t.Fatalf("SetSessionWithRuntimeMetadata() error = %v", err)
	}
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))

	workspace := filepath.Join(dir, "proxy-workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	nextSub := cfg.Subscriptions[0]
	nextSub.Proxy.WorkDir = workspace
	body, err := json.Marshal(&nextSub)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/subscriptions/"+subID, bytes.NewReader(body))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	snap := store.Snapshot()
	if got := snap.Sessions[key]; got != "" {
		t.Fatalf("session = %q, want cleared", got)
	}
	if got := snap.PromptHashes[key]; got != "" {
		t.Fatalf("prompt hash = %q, want cleared", got)
	}
	if got := snap.SessionAgents[key]; got != "" {
		t.Fatalf("session agent = %q, want cleared", got)
	}
	if got := snap.SessionConfigHashes[key]; got != "" {
		t.Fatalf("session config hash = %q, want cleared", got)
	}
}

func TestServerMigrationSaveFailureFailsFastWithoutConfigOrLaterMigration(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	oldID := "sub-legacy"
	source := dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1"}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{ID: oldID, Name: "legacy", Platform: "dingtalkdws", Source: source, Mode: dingconfig.ModeTranslatePrivate, SendPolicy: dingconfig.SendPolicyApproval, ProxyAgent: "subscription_proxy"}}
	cfg.ApplyDefaults()
	configPath := filepath.Join(dir, "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SetSessionWithRuntimeMetadata("subscription:"+oldID+":proxy", "sid", "prompt", "claudecode", "cfg"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSessionWithRuntimeMetadata("execution:"+oldID, "exec-sid", "exec-prompt", "codex", "exec-cfg"); err != nil {
		t.Fatal(err)
	}
	store.migrationSave = func(*State) error { return fmt.Errorf("injected persist failure") }
	if _, err := NewServer(configPath, cfg, NewEngine(cfg, store)); err == nil || !strings.Contains(err.Error(), "migrate subscription IDs") {
		t.Fatalf("NewServer error = %v, want migration root cause", err)
	}
	if cfg.Subscriptions[0].ID != oldID {
		t.Fatalf("in-memory config changed to %q", cfg.Subscriptions[0].ID)
	}
	persisted, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Subscriptions[0].ID != oldID {
		t.Fatalf("persisted config changed to %q", persisted.Subscriptions[0].ID)
	}
	if got := store.SessionWithRuntimeMetadata("execution:"+oldID, "exec-prompt", "codex", "exec-cfg"); got != "exec-sid" {
		t.Fatalf("later execution migration ran: %q", got)
	}
}

func TestServerConfigSaveAfterMigrationRollsBack(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	bin := writeFakeDWSProfileBin(t, dir)
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	source := dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1", Profile: "corp-primary"}
	oldID := "sub-old"
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{ID: oldID, Name: "old", Platform: "dingtalkdws", Source: source, Mode: dingconfig.ModeTranslatePrivate, SendPolicy: dingconfig.SendPolicyApproval, ProxyAgent: "subscription_proxy"}}
	cfg.ApplyDefaults()
	configPath := filepath.Join(dir, "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	oldBytes, _ := os.ReadFile(configPath)
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SetSessionWithRuntimeMetadata("subscription:"+oldID+":proxy", "seed", "p", "codex", "c"); err != nil {
		t.Fatal(err)
	}
	msgDir := filepath.Join(dir, "messages")
	_ = os.MkdirAll(msgDir, 0o755)
	_ = os.WriteFile(filepath.Join(msgDir, oldID+".json"), []byte("old"), 0o600)
	subDir := filepath.Join(dir, "subscriptions", oldID)
	_ = os.MkdirAll(subDir, 0o755)
	_ = os.WriteFile(filepath.Join(subDir, "marker"), []byte("x"), 0o600)
	sentinel := errors.New("sentinel config save")
	if _, err := newServer(configPath, cfg, NewEngine(cfg, store), func(string, *dingconfig.Config) error { return sentinel }); err == nil || !errors.Is(err, sentinel) {
		t.Fatalf("error=%v", err)
	}
	if got, _ := os.ReadFile(configPath); !bytes.Equal(got, oldBytes) {
		t.Fatal("config bytes changed")
	}
	if cfg.Subscriptions[0].ID != oldID {
		t.Fatalf("config id=%q", cfg.Subscriptions[0].ID)
	}
	_ = store.Close()
	reloaded, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reloaded.Close()
	newID := deriveSubscriptionID(source)
	if got := reloaded.SessionWithRuntimeMetadata("subscription:"+oldID+":proxy", "p", "codex", "c"); got != "seed" {
		t.Fatalf("old session=%q", got)
	}
	if got := reloaded.SessionWithRuntimeMetadata("subscription:"+newID+":proxy", "p", "codex", "c"); got != "" {
		t.Fatalf("new session=%q", got)
	}
	if _, err := os.Stat(filepath.Join(msgDir, oldID+".json")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(msgDir, newID+".json")); !os.IsNotExist(err) {
		t.Fatalf("new message exists: %v", err)
	}
	if _, err := os.Stat(subDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "subscriptions", newID)); !os.IsNotExist(err) {
		t.Fatalf("new dir exists: %v", err)
	}
}

func TestUpdateSubscriptionProxyWorkDirSaveFailurePreservesProxySession(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	bin := writeFakeDWSProfileBin(t, dir)
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	source := dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1", Profile: "corp-primary"}
	subID := deriveSubscriptionID(source)
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:         subID,
		Name:       "保留 proxy session",
		Platform:   "dingtalkdws",
		Source:     source,
		Mode:       dingconfig.ModeTranslatePrivate,
		SendPolicy: dingconfig.SendPolicyApproval,
		ProxyAgent: "subscription_proxy",
	}}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	defer store.Close()
	key := sessionKey(subID, "proxy")
	if err := store.SetSessionWithRuntimeMetadata(key, "old-session", "old-hash", "claudecode", "old-config"); err != nil {
		t.Fatalf("SetSessionWithRuntimeMetadata() error = %v", err)
	}
	engine := NewEngine(cfg, store)
	sentinel := &agentRuntime{}
	engine.runtimes[key] = sentinel

	configParent := filepath.Join(dir, "config-parent")
	if err := os.MkdirAll(configParent, 0o755); err != nil {
		t.Fatal(err)
	}
	server := mustNewServer(t, filepath.Join(configParent, "config.yaml"), cfg, engine)
	if err := os.Remove(configParent); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configParent, []byte("block config parent"), 0o644); err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(dir, "new-proxy-workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	nextSub := cfg.Subscriptions[0]
	nextSub.Proxy.WorkDir = workspace
	body, err := json.Marshal(&nextSub)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/subscriptions/"+subID, bytes.NewReader(body))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d; body = %s", rec.Code, http.StatusInternalServerError, rec.Body.String())
	}

	assertStoredSessionState(t, store, key, "old-session", "old-hash", "claudecode")
	if got := store.Snapshot().SessionConfigHashes[key]; got != "old-config" {
		t.Fatalf("session config hash after failed save = %q, want old-config", got)
	}
	engine.mu.Lock()
	gotRuntime := engine.runtimes[key]
	engine.mu.Unlock()
	if gotRuntime != sentinel {
		t.Fatal("failed config save replaced the live proxy runtime")
	}
	if got := cfg.Subscriptions[0].Proxy.WorkDir; got != "" {
		t.Fatalf("in-memory proxy work_dir = %q, want unchanged", got)
	}
}

func TestAttachmentEndpointServesOnlyAttachmentRoot(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))

	allowed := filepath.Join(dir, "attachments", "dingtalkdws", "sub", "msg", "image.jpg")
	if err := os.MkdirAll(filepath.Dir(allowed), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(allowed, []byte("image"), 0o644); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/attachments?path="+urlQueryEscape(allowed), nil)
	rec := httptest.NewRecorder()

	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != "image" {
		t.Fatalf("body = %q, want image", rec.Body.String())
	}

	outside := filepath.Join(dir, "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/attachments?path="+urlQueryEscape(outside), nil)
	rec = httptest.NewRecorder()

	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("outside status = %d, want 403", rec.Code)
	}
}

func urlQueryEscape(s string) string {
	r := strings.NewReplacer("%", "%25", " ", "%20", "#", "%23", "?", "%3F", "&", "%26", "+", "%2B")
	return r.Replace(s)
}

func TestCreateSubscriptionValidationFailureDoesNotMutateConfig(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, dir+"/config.yaml", cfg, engine)

	body := []byte(`{
		"name": "invalid",
		"source": {"type": "bad", "target": "user-1"}
	}`)
	req := httptest.NewRequest(http.MethodPost, "/api/subscriptions", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(cfg.Subscriptions) != 0 {
		t.Fatalf("config mutated after failed create: %#v", cfg.Subscriptions)
	}
}

func TestInboxReadsStateWrittenByInProcessDaemon(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	source := dingconfig.SourceConfig{Type: "user", Target: "u1"}
	subID := deriveSubscriptionID(source)
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:       subID,
		Name:     "测试订阅",
		Platform: "dingtalkdws",
		Source:   source,
	}}
	configPath := dir + "/config.yaml"
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	defer store.Close()
	server := mustNewServer(t, configPath, cfg, NewEngine(cfg, store))

	now := time.Now()
	if err := store.UpsertItem(&InboxItem{
		ID:             "item-1",
		SubscriptionID: subID,
		Subscription:   "测试订阅",
		Status:         StatusFailed,
		CreatedAt:      now,
		UpdatedAt:      now,
		Message:        platformapi.Message{ID: "msg-1", Content: "hello"},
		Events: []EventRecord{{
			At:        now,
			Role:      "proxy",
			Type:      "text",
			Content:   "event from daemon",
			SessionID: "agent-session",
		}},
	}); err != nil {
		t.Fatalf("write in-process daemon state: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/inbox", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got []InboxItem
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(got) != 1 || got[0].Status != StatusFailed || len(got[0].Events) != 1 {
		t.Fatalf("inbox = %#v, want in-process failed item with event", got)
	}
}

func TestSubscriptionSessionAgentTypePreservesLegacyClaudeAfterCodexSwitch(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{Type: "codex"}
	source := dingconfig.SourceConfig{Type: "user", Target: "u1"}
	subID := deriveSubscriptionID(source)
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:         subID,
		Name:       "测试订阅",
		Platform:   "dingtalkdws",
		Source:     source,
		ProxyAgent: "subscription_proxy",
	}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	defer store.Close()
	if err := store.SetSession("subscription:"+subID+":proxy", "legacy-claude-session"); err != nil {
		t.Fatalf("SetSession() error = %v", err)
	}
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))

	req := httptest.NewRequest(http.MethodGet, "/api/subscriptions/"+subID, nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got struct {
		SessionID        string `json:"session_id"`
		SessionAgentType string `json:"session_agent_type"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.SessionID != "legacy-claude-session" {
		t.Fatalf("SessionID = %q", got.SessionID)
	}
	if got.SessionAgentType != "claudecode" {
		t.Fatalf("SessionAgentType = %q, want claudecode", got.SessionAgentType)
	}
}

func TestExecutionSessionForSubscriptionIgnoresLegacyStoreSession(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Agents["execution"] = dingconfig.AgentConfig{Type: "codex", WorkDir: dir}
	source := dingconfig.SourceConfig{Type: "user", Target: "u1"}
	subID := deriveSubscriptionID(source)
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:             subID,
		Name:           "测试订阅",
		Platform:       "dingtalkdws",
		Source:         source,
		ExecutionAgent: "execution",
	}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	key := engine.executionKeyForSubscription(cfg.Subscriptions[0])
	if err := store.SetSessionWithHashAndAgent(key, "codex-session", "", "codex"); err != nil {
		t.Fatalf("SetSessionWithHashAndAgent() error = %v", err)
	}

	got := engine.ExecutionSessionForSubscription(subID)
	if got != nil {
		t.Fatalf("ExecutionSessionForSubscription() = %+v, want nil for legacy store session", got)
	}
}

func TestInternalExecuteResultPreservesAgentWorkDir(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	server := mustNewServer(t, filepath.Join(engine.cfg.Runtime.DataDir, "config.yaml"), engine.cfg, engine)
	start, err := engine.BeginExternalExecute(itemID, "跑 bridge 测试")
	if err != nil {
		t.Fatalf("BeginExternalExecute failed: %v", err)
	}
	agentWorkDir := filepath.Join(t.TempDir(), "repo")
	body, err := json.Marshal(map[string]any{
		"item_id":          itemID,
		"exec_id":          start.ExecID,
		"result":           "bridge 测试通过",
		"workspace":        start.Workspace,
		"session_id":       start.SessionID,
		"name":             start.Name,
		"agent_work_dir":   agentWorkDir,
		"ephemeral":        false,
		"agent_session_id": "agent-session-1",
	})
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/internal/execute/result", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	session, err := engine.ExecutionSessionStatus(start.SessionID)
	if err != nil {
		t.Fatalf("ExecutionSessionStatus failed: %v", err)
	}
	if session.AgentWorkDir != agentWorkDir {
		t.Fatalf("AgentWorkDir = %q, want callback value %q", session.AgentWorkDir, agentWorkDir)
	}
	if session.AgentSessionID != "agent-session-1" {
		t.Fatalf("AgentSessionID = %q, want agent-session-1", session.AgentSessionID)
	}
}

func TestInternalExecuteUsesProxySubscriptionWhenMultipleRoundsActive(t *testing.T) {
	engine, firstSub, firstItemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	secondSub := firstSub
	secondSub.ID = "sub_internal_second"
	secondSub.Name = "第二个内部API测试订阅"
	secondSub.Source = dingconfig.SourceConfig{Type: "user", Target: "u2", TargetOpenID: "open-u2"}
	engine.cfg.Subscriptions = append(engine.cfg.Subscriptions, secondSub)

	secondItem := newRoundItem(secondSub, []platformapi.Message{testMessage("m2", "第二个请求")}, nil)
	if err := engine.store.UpsertItem(secondItem); err != nil {
		t.Fatal(err)
	}
	firstWorker := engine.workerFor(firstSub)
	firstWorker.mu.Lock()
	firstWorker.activeProxy = firstItemID
	firstWorker.activeRevision = engine.store.ItemSnapshot(firstItemID).CurrentRevision()
	firstWorker.mu.Unlock()
	secondWorker := engine.workerFor(secondSub)
	secondWorker.mu.Lock()
	secondWorker.activeProxy = secondItem.ID
	secondWorker.activeRevision = secondItem.CurrentRevision()
	secondWorker.mu.Unlock()
	// server 启动时给对话补接管 CC；在途轮次的归属要在那之后摆
	server := mustNewServer(t, "", engine.cfg, engine)
	installTestProxyTurnCapability(t, engine, firstSub.ID, firstItemID)
	turn, err := engine.ResolveProxyTurnContext(firstSub.ID)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		path string
		body string
	}{
		{name: "resolve", path: "/api/internal/execute/resolve", body: `{"proxy_subscription_id":"sub_internal"}`},
		{name: "start", path: "/api/internal/execute/start", body: `{"proxy_subscription_id":"sub_internal","task":"跑 bridge 测试","new":true,"name":"proxy-binding"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewBufferString(tc.body))
			req.Header.Set(ProxyTurnCapabilityHeader, turn.Capability)
			rec := httptest.NewRecorder()
			server.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			var response struct {
				ItemID string `json:"item_id"`
			}
			if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
				t.Fatal(err)
			}
			if response.ItemID != firstItemID {
				t.Fatalf("resolved item = %q, want %q", response.ItemID, firstItemID)
			}
		})
	}
}

func TestSessionWithHashAndAgentClearsMismatchedAgent(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	defer store.Close()
	key := "subscription:sub-1:proxy"
	if err := store.SetSessionWithHashAndAgent(key, "claude-session", "hash-1", "claudecode"); err != nil {
		t.Fatalf("SetSessionWithHashAndAgent() error = %v", err)
	}

	if got := store.SessionWithHashAndAgent(key, "hash-1", "codex"); got != "" {
		t.Fatalf("SessionWithHashAndAgent mismatch = %q, want empty", got)
	}
	if got := store.Session(key); got != "" {
		t.Fatalf("Session after mismatch = %q, want cleared", got)
	}
	if got := store.SessionAgent(key); got != "" {
		t.Fatalf("SessionAgent after mismatch = %q, want cleared", got)
	}
}

func TestSubscriptionDismissAllOnlyMarksThatSubscriptionAtProcessingTime(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	source1 := dingconfig.SourceConfig{Type: "user", Target: "u1"}
	source2 := dingconfig.SourceConfig{Type: "user", Target: "u2"}
	sub1 := dingconfig.SubscriptionConfig{
		ID:       deriveSubscriptionID(source1),
		Name:     "订阅 1",
		Platform: "dingtalkdws",
		Source:   source1,
	}
	sub2 := dingconfig.SubscriptionConfig{
		ID:       deriveSubscriptionID(source2),
		Name:     "订阅 2",
		Platform: "dingtalkdws",
		Source:   source2,
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub1, sub2}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	oldTime := time.Now().Add(-time.Hour)
	items := []*InboxItem{
		{ID: "s1-draft", SubscriptionID: sub1.ID, Subscription: sub1.Name, Status: StatusDraft, CreatedAt: oldTime, UpdatedAt: oldTime, Message: platformapi.Message{ID: "m1", Content: "draft"}},
		{ID: "s1-failed", SubscriptionID: sub1.ID, Subscription: sub1.Name, Status: StatusFailed, CreatedAt: oldTime, UpdatedAt: oldTime, Message: platformapi.Message{ID: "m2", Content: "failed"}},
		{ID: "s1-sent", SubscriptionID: sub1.ID, Subscription: sub1.Name, Status: StatusSent, CreatedAt: oldTime, UpdatedAt: oldTime, Message: platformapi.Message{ID: "m3", Content: "sent"}},
		{ID: "s1-pending-reply", SubscriptionID: sub1.ID, Subscription: sub1.Name, Status: StatusPendingReply, CreatedAt: oldTime, UpdatedAt: oldTime, ReplyDraft: "仅对用户可见", Message: platformapi.Message{ID: "m5", Content: "pending"}},
		{ID: "s2-draft", SubscriptionID: sub2.ID, Subscription: sub2.Name, Status: StatusDraft, CreatedAt: oldTime, UpdatedAt: oldTime, Message: platformapi.Message{ID: "m4", Content: "other"}},
	}
	for _, item := range items {
		if err := store.UpsertItem(item); err != nil {
			t.Fatal(err)
		}
	}
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, dir+"/config.yaml", cfg, engine)
	for _, item := range []*InboxItem{
		{ID: "s1-queued", SubscriptionID: sub1.ID, Subscription: sub1.Name, Status: StatusQueued, CreatedAt: oldTime, UpdatedAt: oldTime, Message: platformapi.Message{ID: "m6", Content: "queued"}},
		{ID: "s1-processing", SubscriptionID: sub1.ID, Subscription: sub1.Name, Status: StatusProcessing, CreatedAt: oldTime, UpdatedAt: oldTime, Message: platformapi.Message{ID: "m7", Content: "processing"}},
	} {
		if err := store.UpsertItem(item); err != nil {
			t.Fatal(err)
		}
	}

	before := time.Now()
	req := httptest.NewRequest(http.MethodPost, "/api/subscriptions/"+sub1.ID+"/dismiss-all", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	after := time.Now()

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Dismissed int `json:"dismissed"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.Dismissed != 2 {
		t.Fatalf("dismissed = %d, want 2", got.Dismissed)
	}
	s1Draft := store.Item("s1-draft")
	s1Failed := store.Item("s1-failed")
	s1Sent := store.Item("s1-sent")
	s1PendingReply := store.Item("s1-pending-reply")
	s1Queued := store.Item("s1-queued")
	s1Processing := store.Item("s1-processing")
	s2Draft := store.Item("s2-draft")
	if s1Draft.Status != StatusIgnored || s1Failed.Status != StatusIgnored {
		t.Fatalf("sub1 open items statuses = %s/%s, want ignored", s1Draft.Status, s1Failed.Status)
	}
	if s1Sent.Status != StatusSent {
		t.Fatalf("sent item status = %s, want sent", s1Sent.Status)
	}
	if s1PendingReply.Status != StatusPendingReply {
		t.Fatalf("pending reply item status = %s, want pending_reply", s1PendingReply.Status)
	}
	if s1Queued.Status != StatusQueued {
		t.Fatalf("queued item status = %s, want queued", s1Queued.Status)
	}
	if s1Processing.Status != StatusProcessing {
		t.Fatalf("processing item status = %s, want processing", s1Processing.Status)
	}
	if s2Draft.Status != StatusDraft {
		t.Fatalf("sub2 item status = %s, want draft", s2Draft.Status)
	}
	if !s1Draft.UpdatedAt.Equal(s1Failed.UpdatedAt) {
		t.Fatalf("dismissed items should share one processing time: %s vs %s", s1Draft.UpdatedAt, s1Failed.UpdatedAt)
	}
	if s1Draft.UpdatedAt.Before(before) || s1Draft.UpdatedAt.After(after) {
		t.Fatalf("updated_at = %s, want request processing time between %s and %s", s1Draft.UpdatedAt, before, after)
	}
}

func TestStatusReportsDesktopServiceIdentity(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.ServerAddr = "127.0.0.1:8422"
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	server := mustNewServer(t, dir+"/config.yaml", cfg, NewEngine(cfg, store))

	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got struct {
		App        string   `json:"app"`
		PID        int      `json:"pid"`
		DataDir    string   `json:"data_dir"`
		ServerAddr string   `json:"server_addr"`
		Agents     []string `json:"registered_agents"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.App != "cc-stand" {
		t.Fatalf("app = %q, want cc-stand", got.App)
	}
	if got.PID <= 0 {
		t.Fatalf("pid = %d, want current process pid", got.PID)
	}
	if got.DataDir != dir {
		t.Fatalf("data_dir = %q, want %q", got.DataDir, dir)
	}
	if got.ServerAddr != "127.0.0.1:8422" {
		t.Fatalf("server_addr = %q, want configured addr", got.ServerAddr)
	}
	if got.Agents == nil {
		t.Fatalf("registered_agents should be an array, not null")
	}
}

func TestSubscriptionMessagesReportsDWSAvailabilityFailure(t *testing.T) {
	dir := t.TempDir()
	dwsBin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
cat >&2 <<'JSON'
{
  "error": {
    "friendly_hint": "该组织尚未开启 CLI 数据访问权限，请联系组织主管理员开启。",
    "server_error_code": "TOKEN_VERIFIED_FAILED",
    "message": "business error: success=false"
  }
}
JSON
exit 1
`
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: singleProfileTestOptions(dwsBin),
	}
	sub := dingconfig.SubscriptionConfig{
		ID:       deriveSubscriptionID(dingconfig.SourceConfig{Type: "user", TargetOpenID: "open-1"}),
		Name:     "DWS 失败订阅",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "user", TargetOpenID: "open-1"},
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	server := mustNewServer(t, dir+"/config.yaml", cfg, NewEngine(cfg, store))

	req := httptest.NewRequest(http.MethodGet, "/api/subscriptions/"+sub.ID+"/messages?limit=5", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Messages  []platformapi.Message `json:"messages"`
		SyncError *struct {
			Kind string `json:"kind"`
		} `json:"sync_error"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.SyncError == nil {
		t.Fatalf("sync_error missing in response: %s", rec.Body.String())
	}
	if got.SyncError.Kind != "permission_denied" {
		t.Fatalf("sync_error.kind = %q, want permission_denied", got.SyncError.Kind)
	}
	if got.Messages == nil {
		t.Fatalf("messages should be an empty array, not null")
	}
}

func TestSubscriptionMessagesBackfillsOlderRemoteHistory(t *testing.T) {
	dir := t.TempDir()
	dwsBin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"chat message list-direct"*"--time 2026-05-"*)
    cat <<'JSON'
{"success":true,"result":{"hasMore":false,"messages":[{"openMessageId":"msg-old","openConversationId":"cid-1","sender":"墨陌","senderOpenDingTalkId":"open-1","content":"older momo message","createTime":"2026-06-18 09:51:29"}],"nextCursor":0}}
JSON
    ;;
  *"chat message list-direct"*)
    echo '{"success":true,"result":{"hasMore":false,"messages":[],"nextCursor":0}}'
    ;;
  *)
    echo "unexpected args: $*" >&2
    exit 1
    ;;
esac
`
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: singleProfileTestOptions(dwsBin),
	}
	sub := dingconfig.SubscriptionConfig{
		ID:       deriveSubscriptionID(dingconfig.SourceConfig{Type: "user", TargetOpenID: "open-1"}),
		Name:     "庄潮丰(墨陌)",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "user", TargetOpenID: "open-1"},
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	server := mustNewServer(t, dir+"/config.yaml", cfg, NewEngine(cfg, store))

	req := httptest.NewRequest(http.MethodGet, "/api/subscriptions/"+sub.ID+"/messages?limit=5&before=2026-06-22T00:00:00Z", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Messages  []platformapi.Message `json:"messages"`
		SyncError *DWSAvailabilityIssue `json:"sync_error"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.SyncError != nil {
		t.Fatalf("sync_error = %#v, want nil", got.SyncError)
	}
	if len(got.Messages) != 1 || got.Messages[0].Content != "older momo message" {
		t.Fatalf("messages = %#v, want older remote history", got.Messages)
	}
}

func TestSubscriptionMessagesAcceptsLocalBeforeTime(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	source := dingconfig.SourceConfig{Type: "group", Target: "group-1"}
	sub := dingconfig.SubscriptionConfig{
		ID:       deriveSubscriptionID(source),
		Name:     "测试群",
		Platform: "dingtalkdws",
		Source:   source,
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	store.AppendMessages(sub.ID, []platformapi.Message{
		{
			ID:                  "msg-old",
			OpenMessageID:       "msg-old",
			Content:             "older local message",
			CreateTime:          "2026-06-07 00:57:22",
			CreateTimeUnixMilli: time.Date(2026, 6, 7, 0, 57, 22, 0, time.Local).UnixMilli(),
		},
		{
			ID:                  "msg-new",
			OpenMessageID:       "msg-new",
			Content:             "newer local message",
			CreateTime:          "2026-06-07 01:03:24",
			CreateTimeUnixMilli: time.Date(2026, 6, 7, 1, 3, 24, 0, time.Local).UnixMilli(),
		},
	})
	server := mustNewServer(t, dir+"/config.yaml", cfg, NewEngine(cfg, store))

	req := httptest.NewRequest(http.MethodGet, "/api/subscriptions/"+sub.ID+"/messages?limit=5&before=2026-06-07%2001:03:24", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Messages []platformapi.Message `json:"messages"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(got.Messages) != 1 || got.Messages[0].Content != "older local message" {
		t.Fatalf("messages = %#v, want older local message", got.Messages)
	}
}

func TestSubscriptionMessagesRejectsInvalidBefore(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	source := dingconfig.SourceConfig{Type: "group", Target: "group-1"}
	sub := dingconfig.SubscriptionConfig{
		ID:       deriveSubscriptionID(source),
		Name:     "测试群",
		Platform: "dingtalkdws",
		Source:   source,
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	server := mustNewServer(t, dir+"/config.yaml", cfg, NewEngine(cfg, store))

	req := httptest.NewRequest(http.MethodGet, "/api/subscriptions/"+sub.ID+"/messages?limit=5&before=bad", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d, body = %s", rec.Code, http.StatusBadRequest, rec.Body.String())
	}
}

func TestSubscriptionMessagesFullLocalPageDoesNotBackfill(t *testing.T) {
	dir := t.TempDir()
	dwsBin := filepath.Join(dir, "dws")
	if err := os.WriteFile(dwsBin, []byte("#!/bin/sh\necho should not call dws >&2\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: singleProfileTestOptions(dwsBin),
	}
	source := dingconfig.SourceConfig{Type: "group", Target: "group-1"}
	sub := dingconfig.SubscriptionConfig{
		ID:       deriveSubscriptionID(source),
		Name:     "测试群",
		Platform: "dingtalkdws",
		Source:   source,
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	store.AppendMessages(sub.ID, []platformapi.Message{
		{ID: "msg-1", OpenMessageID: "msg-1", Content: "one", CreateTimeUnixMilli: time.Date(2026, 6, 7, 0, 1, 0, 0, time.UTC).UnixMilli()},
		{ID: "msg-2", OpenMessageID: "msg-2", Content: "two", CreateTimeUnixMilli: time.Date(2026, 6, 7, 0, 2, 0, 0, time.UTC).UnixMilli()},
	})
	server := mustNewServer(t, dir+"/config.yaml", cfg, NewEngine(cfg, store))

	req := httptest.NewRequest(http.MethodGet, "/api/subscriptions/"+sub.ID+"/messages?limit=2&before=2026-06-07T00:03:00Z", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Messages []platformapi.Message `json:"messages"`
		HasMore  bool                  `json:"has_more"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(got.Messages) != 2 {
		t.Fatalf("messages = %#v, want 2 local messages", got.Messages)
	}
	if !got.HasMore {
		t.Fatal("has_more = false, want true for a full local page")
	}
}

func TestSubscriptionMessagesBackfillFailureKeepsHasMore(t *testing.T) {
	dir := t.TempDir()
	dwsBin := filepath.Join(dir, "dws")
	if err := os.WriteFile(dwsBin, []byte("#!/bin/sh\necho '未登录，请先执行 dws auth login' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: singleProfileTestOptions(dwsBin),
	}
	source := dingconfig.SourceConfig{Type: "group", Target: "group-1"}
	sub := dingconfig.SubscriptionConfig{
		ID:       deriveSubscriptionID(source),
		Name:     "测试群",
		Platform: "dingtalkdws",
		Source:   source,
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	store.AppendMessages(sub.ID, []platformapi.Message{
		{ID: "msg-1", OpenMessageID: "msg-1", Content: "one", CreateTimeUnixMilli: time.Date(2026, 6, 7, 0, 1, 0, 0, time.UTC).UnixMilli()},
	})
	server := mustNewServer(t, dir+"/config.yaml", cfg, NewEngine(cfg, store))

	req := httptest.NewRequest(http.MethodGet, "/api/subscriptions/"+sub.ID+"/messages?limit=5&before=2026-06-07T00:03:00Z", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Messages  []platformapi.Message `json:"messages"`
		HasMore   bool                  `json:"has_more"`
		SyncError *DWSAvailabilityIssue `json:"sync_error"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(got.Messages) != 1 {
		t.Fatalf("messages = %#v, want local message preserved", got.Messages)
	}
	if !got.HasMore {
		t.Fatal("has_more = false, want true when remote backfill fails")
	}
	if got.SyncError == nil || got.SyncError.Kind != "not_authenticated" {
		t.Fatalf("sync_error = %#v, want not_authenticated", got.SyncError)
	}
}

func TestSubscriptionMessagesRemoteEmptyMeansNoMore(t *testing.T) {
	dir := t.TempDir()
	dwsBin := filepath.Join(dir, "dws")
	if err := os.WriteFile(dwsBin, []byte("#!/bin/sh\necho '{\"success\":true,\"result\":{\"messages\":[]}}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: singleProfileTestOptions(dwsBin),
	}
	source := dingconfig.SourceConfig{Type: "group", Target: "group-1"}
	sub := dingconfig.SubscriptionConfig{
		ID:       deriveSubscriptionID(source),
		Name:     "测试群",
		Platform: "dingtalkdws",
		Source:   source,
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	store.AppendMessages(sub.ID, []platformapi.Message{
		{ID: "msg-1", OpenMessageID: "msg-1", Content: "one", CreateTimeUnixMilli: time.Date(2026, 6, 7, 0, 1, 0, 0, time.UTC).UnixMilli()},
	})
	server := mustNewServer(t, dir+"/config.yaml", cfg, NewEngine(cfg, store))

	req := httptest.NewRequest(http.MethodGet, "/api/subscriptions/"+sub.ID+"/messages?limit=5&before=2026-06-07T00:03:00Z", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got struct {
		HasMore bool `json:"has_more"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.HasMore {
		t.Fatal("has_more = true, want false when remote confirms no older messages")
	}
}

func TestSubscriptionMessagesMarksSelfMessages(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	source := dingconfig.SourceConfig{Type: "group", Target: "group-1"}
	sub := dingconfig.SubscriptionConfig{
		ID:       deriveSubscriptionID(source),
		Name:     "测试群",
		Platform: "dingtalkdws",
		Source:   source,
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	store.AppendMessages(sub.ID, []platformapi.Message{{
		ID:                  "msg-self",
		OpenMessageID:       "msg-self",
		Sender:              "有怀",
		SenderUserID:        "self-user",
		Content:             "我自己说的",
		CreateTimeUnixMilli: time.Now().UnixMilli(),
	}})
	item := newRoundItem(sub, []platformapi.Message{{
		ID:            "pending-self",
		OpenMessageID: "pending-self",
		Sender:        "有怀",
		SenderUserID:  "self-user",
		Content:       "待处理的自己消息",
	}}, nil)
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(cfg, store)
	engine.selfInfo = &platformapi.SelfInfo{UserID: "self-user", Name: "邓鑫怀", Nick: "有怀"}
	server := mustNewServer(t, dir+"/config.yaml", cfg, engine)

	req := httptest.NewRequest(http.MethodGet, "/api/subscriptions/"+sub.ID+"/messages?limit=5", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Messages []platformapi.Message `json:"messages"`
		Pending  []InboxItem           `json:"pending"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(got.Messages) != 1 || !got.Messages[0].IsSelf {
		t.Fatalf("messages = %#v, want self marker", got.Messages)
	}
	if len(got.Pending) != 1 || len(got.Pending[0].Messages) != 1 || !got.Pending[0].Messages[0].IsSelf {
		t.Fatalf("pending = %#v, want self marker", got.Pending)
	}
}

func TestDWSStatusReportsMissingCLI(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: map[string]any{"dws_bin": filepath.Join(dir, "missing-dws")},
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, dir+"/config.yaml", cfg, engine)

	req := httptest.NewRequest(http.MethodGet, "/api/dws/status", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Installed      bool   `json:"installed"`
		Bin            string `json:"bin"`
		InstallCommand string `json:"install_command"`
		LoginCommand   string `json:"login_command"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.Installed {
		t.Fatalf("installed = true, want false")
	}
	if got.Bin != filepath.Join(dir, "missing-dws") {
		t.Fatalf("bin = %q, want configured missing path", got.Bin)
	}
	if !strings.Contains(got.InstallCommand, "dingtalk-workspace-cli") {
		t.Fatalf("install_command = %q, want official installer command", got.InstallCommand)
	}
	if !strings.Contains(got.LoginCommand, "dws auth login") {
		t.Fatalf("login_command = %q, want auth login command", got.LoginCommand)
	}
}

func TestDWSStatusReportsAuthenticatedCLI(t *testing.T) {
	dir := t.TempDir()
	dwsBin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  "auth status --format json")
    echo '{"authenticated":true,"token_valid":true}'
    ;;
  "version --format json")
    echo '{"version":"1.2.3"}'
    ;;
  "contact user get-self --format json")
    echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Tester","nick":"墨陌","userId":"u1","openId":"o1"}}]}'
    ;;
  *)
    echo "unexpected args: $*" >&2
    exit 1
    ;;
esac
`
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: singleProfileTestOptions(dwsBin),
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, dir+"/config.yaml", cfg, engine)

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
	if !got.Installed || !got.Authenticated || !got.VersionOK || !got.SelfOK {
		t.Fatalf("status = %+v, want installed/authenticated/version/self ok", got)
	}
	if got.Self == nil || got.Self.Nick != "墨陌" {
		t.Fatalf("self = %#v, want nick 墨陌", got.Self)
	}
	if info := engine.SelfInfo(); info == nil || info.OpenID != "o1" {
		t.Fatalf("engine selfInfo = %#v, want status self cached", info)
	}
}

func TestDWSStatusCachesStablePrimaryIdentityWhenCurrentProfileIsSecondary(t *testing.T) {
	dir := t.TempDir()
	dwsBin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  "auth status --format json")
    echo '{"authenticated":true}'
    ;;
  "version --format json")
    echo '{"version":"1.2.3"}'
    ;;
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-secondary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}'
    ;;
  *"contact user get-self"*"--profile corp-primary"*)
    echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Primary User","nick":"primary","userId":"primary-user","openId":"primary-open"}}]}'
    ;;
  *"contact user get-self"*"--profile corp-secondary"*)
    echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Secondary User","nick":"secondary","userId":"secondary-user","openId":"secondary-open"}}]}'
    ;;
  "contact user get-self --format json")
    echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Secondary User","nick":"secondary","userId":"secondary-user","openId":"secondary-open"}}]}'
    ;;
  *)
    echo "unexpected args: $*" >&2
    exit 1
    ;;
esac
`
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": dwsBin}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, engine)

	status := server.resolvedDWSStatus(context.Background())
	if !status.SelfOK || status.Self == nil || status.Self.UserID != "primary-user" {
		t.Fatalf("status self = %#v, want stable primary identity", status.Self)
	}
	if info := engine.SelfInfo(); info == nil || info.UserID != "primary-user" {
		t.Fatalf("cached self = %#v, want stable primary identity", info)
	}
}

func TestDWSStatusRejectsVersionBelowMultiProfileMinimum(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	dwsBin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
echo "$*" >> ` + fmt.Sprintf("%q", calls) + `
case "$*" in
  "auth status --format json")
    echo '{"authenticated":true}'
    ;;
  "version --format json")
    echo '{"result":{"version":"1.0.50"}}'
    ;;
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-primary","profiles":[{"corpId":"corp-primary","status":"active"}]}'
    ;;
  "contact user get-self --format json")
    echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Tester","userId":"u1","openId":"o1"}}]}'
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": dwsBin}}
	status := dwsStatus(context.Background(), cfg)
	if !status.Installed || !status.Authenticated {
		t.Fatalf("status = %+v, want installed and authenticated", status)
	}
	if status.VersionOK {
		t.Fatalf("version_ok = true for DWS 1.0.50; minimum is %s", dingtalkdws.MinimumVersion)
	}
	if status.VersionError == nil || status.VersionError.Kind != "version_too_old" {
		t.Fatalf("version_error = %#v, want explicit version_too_old", status.VersionError)
	}
	if got := readCalls(t, calls); strings.Contains(got, "profile list") || strings.Contains(got, "get-self") {
		t.Fatalf("old DWS must not be probed for unsupported profile/self commands; calls=%s", got)
	}
}

func TestDWSVersionAtLeastAcceptsExactLocalCapabilityBuild(t *testing.T) {
	if !dingtalkdws.VersionAtLeast("v1.0.51-local", "1.0.51") {
		t.Fatal("exact -local capability build should satisfy the stable minimum")
	}
	if dingtalkdws.VersionAtLeast("v1.0.50-local", "1.0.51") {
		t.Fatal("older -local build should not satisfy the minimum")
	}
	if dingtalkdws.VersionAtLeast("v1.0.51-beta.1", "1.0.51") {
		t.Fatal("beta prerelease should not satisfy the stable minimum")
	}
}

func TestConfigPutSavesAgents(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	configPath := dir + "/config.yaml"
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	server := mustNewServer(t, configPath, cfg, NewEngine(cfg, store))

	next := server.engine.Config()
	previousPrompt := next.Agents["subscription_proxy"].SystemPrompt
	agent := next.Agents["subscription_proxy"]
	agent.SystemPrompt = "updated proxy prompt"
	next.Agents["subscription_proxy"] = agent
	if got := server.engine.Config().Agents["subscription_proxy"].SystemPrompt; got != previousPrompt {
		t.Fatalf("preparing PUT request mutated live config: got %q, want %q", got, previousPrompt)
	}
	body, err := json.Marshal(next)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewReader(body))
	req.Header.Set("If-Match", currentConfigETag(t, server))
	rec := httptest.NewRecorder()

	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := cfg.Agents["subscription_proxy"].SystemPrompt; got != "updated proxy prompt" {
		t.Fatalf("in-memory prompt = %q, want updated", got)
	}
	reloaded, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatalf("load saved config: %v", err)
	}
	if got := reloaded.Agents["subscription_proxy"].SystemPrompt; got != "updated proxy prompt" {
		t.Fatalf("saved prompt = %q, want updated", got)
	}
}

func TestGlobalRulesSettingsPersistClearAndPromptPreview(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	source := dingconfig.SourceConfig{Type: "user", Target: "user-1"}
	subID := deriveSubscriptionID(source)
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:             subID,
		Name:           "规则测试",
		Platform:       "dingtalkdws",
		Source:         source,
		Mode:           dingconfig.ModeTranslatePrivate,
		SendPolicy:     dingconfig.SendPolicyApproval,
		ExecutionRules: "订阅执行规则",
		ReplyRules:     "订阅回复规则",
		ProxyAgent:     "subscription_proxy",
		ExecutionAgent: "execution",
	}}
	configPath := filepath.Join(dir, "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	server := mustNewServer(t, configPath, cfg, NewEngine(cfg, store))
	handler := server.Handler()

	patch := func(body string) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/settings", strings.NewReader(body))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("PATCH settings status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var got map[string]any
		if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}

	got := patch(`{"global_execution_rules":"全局执行规则","global_reply_rules":"全局回复规则","prompt_profile":{"role":"engineering","risk":"permissive","source":"## 全局 Prompt\n\n先验证再结论"}}`)
	if got["global_execution_rules"] != "全局执行规则" || got["global_reply_rules"] != "全局回复规则" {
		t.Fatalf("settings response = %#v", got)
	}
	gotProfile, ok := got["prompt_profile"].(map[string]any)
	if !ok || gotProfile["role"] != dingconfig.PromptRoleEngineering || gotProfile["risk"] != dingconfig.PromptRiskPermissive {
		t.Fatalf("settings prompt profile = %#v", got["prompt_profile"])
	}
	loaded, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.GlobalExecutionRules != "全局执行规则" || loaded.GlobalReplyRules != "全局回复规则" {
		t.Fatalf("persisted rules = (%q, %q)", loaded.GlobalExecutionRules, loaded.GlobalReplyRules)
	}
	if loaded.PromptProfile.Role != dingconfig.PromptRoleEngineering || loaded.PromptProfile.Risk != dingconfig.PromptRiskPermissive || loaded.PromptProfile.Source != "## 全局 Prompt\n\n先验证再结论" {
		t.Fatalf("persisted prompt profile = %#v", loaded.PromptProfile)
	}

	catalogReq := httptest.NewRequest(http.MethodGet, "/api/prompt-profiles", nil)
	catalogRec := httptest.NewRecorder()
	handler.ServeHTTP(catalogRec, catalogReq)
	if catalogRec.Code != http.StatusOK || !strings.Contains(catalogRec.Body.String(), `"engineering"`) || !strings.Contains(catalogRec.Body.String(), `"conservative"`) {
		t.Fatalf("prompt profile catalog status = %d, body = %s", catalogRec.Code, catalogRec.Body.String())
	}

	draftReq := httptest.NewRequest(http.MethodPost, "/api/prompt-preview", strings.NewReader(`{
		"prompt_profile":{"role":"operations","risk":"conservative","source":"## 草稿 Prompt\n\n草稿角色规则"},
		"global_execution_rules":"草稿执行规则",
		"global_reply_rules":"草稿回复规则"
	}`))
	draftRec := httptest.NewRecorder()
	handler.ServeHTTP(draftRec, draftReq)
	if draftRec.Code != http.StatusOK {
		t.Fatalf("draft preview status = %d, body = %s", draftRec.Code, draftRec.Body.String())
	}
	var draftPreview subscriptionPromptPreview
	if err := json.NewDecoder(draftRec.Body).Decode(&draftPreview); err != nil {
		t.Fatal(err)
	}
	if draftPreview.SubscriptionID != "" || draftPreview.Profile.Role.ID != dingconfig.PromptRoleOperations ||
		draftPreview.Profile.Risk.ID != dingconfig.PromptRiskConservative {
		t.Fatalf("draft global preview scope/profile = %q / %#v", draftPreview.SubscriptionID, draftPreview.Profile)
	}
	if !strings.Contains(draftPreview.Reply.SystemPrompt, "草稿角色规则") ||
		!strings.Contains(draftPreview.Reply.UserPrompt, "草稿回复规则") ||
		!strings.Contains(draftPreview.Execution.SystemPrompt, "草稿执行规则") {
		t.Fatalf("draft values missing from compiled preview:\n%#v", draftPreview)
	}
	if cfg.PromptProfile.Role != dingconfig.PromptRoleEngineering || cfg.GlobalReplyRules != "全局回复规则" {
		t.Fatalf("draft preview mutated live config: profile=%#v reply_rules=%q", cfg.PromptProfile, cfg.GlobalReplyRules)
	}

	subPromptReq := httptest.NewRequest(http.MethodPatch, "/api/subscriptions/"+subID+"/prompt-profile", strings.NewReader(`{"source":"## 订阅 Prompt\n\n当前订阅优先"}`))
	subPromptRec := httptest.NewRecorder()
	handler.ServeHTTP(subPromptRec, subPromptReq)
	if subPromptRec.Code != http.StatusOK {
		t.Fatalf("subscription prompt patch status = %d, body = %s", subPromptRec.Code, subPromptRec.Body.String())
	}
	unsavedSubReq := httptest.NewRequest(http.MethodPost, "/api/prompt-preview", strings.NewReader(fmt.Sprintf(`{
		"subscription_id":%q,
		"subscription_prompt_profile":{"source":"## 未保存订阅 Prompt\n\n只进入预览"}
	}`, subID)))
	unsavedSubRec := httptest.NewRecorder()
	handler.ServeHTTP(unsavedSubRec, unsavedSubReq)
	if unsavedSubRec.Code != http.StatusOK || !strings.Contains(unsavedSubRec.Body.String(), "只进入预览") {
		t.Fatalf("unsaved subscription preview status = %d, body = %s", unsavedSubRec.Code, unsavedSubRec.Body.String())
	}
	if current, ok := server.engine.subscription(subID); !ok || current.PromptProfile.Source != "## 订阅 Prompt\n\n当前订阅优先" {
		t.Fatalf("unsaved subscription preview mutated durable profile: %#v", current.PromptProfile)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/subscriptions/"+subID+"/prompt-preview", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var preview struct {
		Profile   resolvedPromptProfile `json:"profile"`
		Modules   []promptModule        `json:"modules"`
		Execution struct {
			EffectiveRules string                          `json:"effective_rules"`
			SystemPrompt   string                          `json:"system_prompt"`
			UserPrompt     string                          `json:"user_prompt"`
			Sources        []struct{ Scope, Rules string } `json:"sources"`
		} `json:"execution"`
		Reply struct {
			EffectiveRules string                          `json:"effective_rules"`
			SystemPrompt   string                          `json:"system_prompt"`
			UserPrompt     string                          `json:"user_prompt"`
			Sources        []struct{ Scope, Rules string } `json:"sources"`
		} `json:"reply"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&preview); err != nil {
		t.Fatal(err)
	}
	if preview.Profile.Role.ID != dingconfig.PromptRoleEngineering || preview.Profile.Risk.ID != dingconfig.PromptRiskPermissive ||
		len(preview.Profile.Sources) != 2 || len(preview.Modules) < 7 {
		t.Fatalf("preview profile/modules = %#v / %#v", preview.Profile, preview.Modules)
	}
	if len(preview.Execution.Sources) != 2 || preview.Execution.Sources[0].Scope != "global" || preview.Execution.Sources[1].Scope != "subscription" {
		t.Fatalf("execution sources = %#v", preview.Execution.Sources)
	}
	if len(preview.Reply.Sources) != 2 || preview.Reply.Sources[0].Scope != "global" || preview.Reply.Sources[1].Scope != "subscription" {
		t.Fatalf("reply sources = %#v", preview.Reply.Sources)
	}
	if !strings.Contains(preview.Execution.SystemPrompt, "全局执行规则") || !strings.Contains(preview.Execution.SystemPrompt, "订阅执行规则") || strings.Contains(preview.Execution.SystemPrompt, "全局回复规则") {
		t.Fatalf("execution system preview is not isolated:\n%s", preview.Execution.SystemPrompt)
	}
	if !strings.HasSuffix(preview.Execution.UserPrompt, "检查并完成本轮任务。") ||
		strings.Contains(preview.Execution.UserPrompt, "[Proxy 本轮委派的实际执行任务]") ||
		strings.Contains(preview.Execution.UserPrompt, "全局执行规则") ||
		strings.Contains(preview.Execution.UserPrompt, "订阅执行规则") {
		t.Fatalf("execution user preview repeats stable rules:\n%s", preview.Execution.UserPrompt)
	}
	for _, rule := range []string{"全局执行规则", "订阅执行规则", "全局回复规则", "订阅回复规则"} {
		if !strings.Contains(preview.Reply.UserPrompt, rule) {
			t.Fatalf("proxy turn preview is missing %q:\n%s", rule, preview.Reply.UserPrompt)
		}
		if strings.Contains(preview.Reply.SystemPrompt, rule) {
			t.Fatalf("proxy system preview contains per-turn rule %q:\n%s", rule, preview.Reply.SystemPrompt)
		}
	}
	if strings.Contains(preview.Reply.SystemPrompt, "## 自定义规则") {
		t.Fatalf("proxy system preview still contains custom.rules:\n%s", preview.Reply.SystemPrompt)
	}
	if !strings.Contains(preview.Reply.SystemPrompt, "cc-stand:prompt-module:profile.source.global") ||
		!strings.Contains(preview.Reply.SystemPrompt, "cc-stand:prompt-module:profile.source.subscription") ||
		strings.Index(preview.Reply.SystemPrompt, "先验证再结论") >= strings.Index(preview.Reply.SystemPrompt, "当前订阅优先") ||
		!strings.Contains(preview.Reply.UserPrompt, `"protocol": "`+proxyTurnInputProtocol+`"`) {
		t.Fatalf("profile/JSON v2 missing from prompt preview:\nsystem:\n%s\nuser:\n%s", preview.Reply.SystemPrompt, preview.Reply.UserPrompt)
	}

	patch(`{"global_execution_rules":"","global_reply_rules":""}`)
	if cfg.GlobalExecutionRules != "" || cfg.GlobalReplyRules != "" {
		t.Fatalf("cleared in-memory rules = (%q, %q)", cfg.GlobalExecutionRules, cfg.GlobalReplyRules)
	}
	cleared, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cleared.GlobalExecutionRules != "" || cleared.GlobalReplyRules != "" {
		t.Fatalf("cleared persisted rules = (%q, %q)", cleared.GlobalExecutionRules, cleared.GlobalReplyRules)
	}
}

func TestGlobalRulesSettingsPatchUsesConfigMutationLock(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	configPath := filepath.Join(dir, "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, configPath, cfg, engine)

	engine.pollMu.Lock()
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/settings", strings.NewReader(`{"global_execution_rules":"serialized"}`))
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, req)
		result <- rec
	}()

	select {
	case rec := <-result:
		engine.pollMu.Unlock()
		t.Fatalf("PATCH bypassed config mutation lock: status=%d body=%s", rec.Code, rec.Body.String())
	case <-time.After(100 * time.Millisecond):
	}
	engine.pollMu.Unlock()

	select {
	case rec := <-result:
		if rec.Code != http.StatusOK {
			t.Fatalf("PATCH status = %d, body = %s", rec.Code, rec.Body.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("PATCH did not resume after config mutation lock was released")
	}
}

// handleSelfOverride 安全校验:user_id 正则 ^[A-Za-z0-9\-]{1,20}$,非法格式返回 400。
// 覆盖:空 / 含 shell 元字符 / 含空格 / 超长(>20) / 缺字段。
func TestHandleSelfOverrideRejectsInvalidUserID(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		wantCode int
	}{
		{"empty user_id", `{"user_id":""}`, http.StatusBadRequest},
		// 含 shell 元字符 / 空格的应拒绝(白名单只允许字母数字连字符)
		{"special chars user_id", `{"user_id":"abc;rm -rf"}`, http.StatusBadRequest},
		{"user_id with space", `{"user_id":"abc def"}`, http.StatusBadRequest},
		// 21 位超长应拒绝(上限 20)
		{"too long user_id", `{"user_id":"123456789012345678901"}`, http.StatusBadRequest},
		{"missing user_id field", `{}`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := dingconfig.DefaultConfig()
			cfg.Runtime.DataDir = dir
			store, err := NewStore(dir)
			if err != nil {
				t.Fatalf("NewStore() error = %v", err)
			}
			server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))

			req := httptest.NewRequest(http.MethodPost, "/api/self/override", bytes.NewReader([]byte(tc.body)))
			rec := httptest.NewRecorder()
			server.Handler().ServeHTTP(rec, req)

			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d, body = %s", rec.Code, tc.wantCode, rec.Body.String())
			}
		})
	}
}

func TestHandleSelfOverrideRejectsInvalidName(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{name: "name without identity", body: `{"name":"公共账号"}`},
		{name: "name with newline", body: `{"open_id":"OPENID_TEST","name":"公共\n账号"}`},
		{name: "name with null", body: `{"open_id":"OPENID_TEST","name":"公共\u0000账号"}`},
		{name: "name too long", body: `{"open_id":"OPENID_TEST","name":"` + strings.Repeat("名", 81) + `"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := dingconfig.DefaultConfig()
			cfg.Runtime.DataDir = dir
			store, err := NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))

			req := httptest.NewRequest(http.MethodPost, "/api/self/override", bytes.NewReader([]byte(tc.body)))
			rec := httptest.NewRecorder()
			server.Handler().ServeHTTP(rec, req)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
			}
		})
	}
}

// handleSelfOverride Origin 校验:浏览器请求 Origin 和 Host 不同源时返回 403。
func TestHandleSelfOverrideRejectsCrossOrigin(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))

	req := httptest.NewRequest(http.MethodPost, "/api/self/override", bytes.NewReader([]byte(`{"user_id":"12345"}`)))
	req.Host = "127.0.0.1:8420"
	req.Header.Set("Origin", "http://evil.example.com")
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (cross-origin), body = %s", rec.Code, rec.Body.String())
	}
}

// TestHostOf 覆盖 external_url / Origin 的 host 提取：scheme、尾斜杠、path 都要去掉。
func TestHostOf(t *testing.T) {
	cases := map[string]string{
		"https://public.example.com/":         "public.example.com",
		"https://public.example.com/cc-stand": "public.example.com",
		"https://public.example.com:8420/x/y": "public.example.com:8420",
		"public.example.com":                  "public.example.com",
		"public.example.com:8420":             "public.example.com:8420",
		"public.example.com/":                 "public.example.com",
		"http://localhost:8420":               "localhost:8420",
	}
	for in, want := range cases {
		if got := hostOf(in); got != want {
			t.Errorf("hostOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestHandleSelfOverrideExternalURLWithPath 覆盖 external_url 带尾斜杠/路径时反代场景放行。
func TestHandleSelfOverrideExternalURLWithPath(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.ExternalURL = "https://pub.example.com/cc-stand"
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))
	req := httptest.NewRequest(http.MethodPost, "/api/self/override", bytes.NewReader([]byte(`{"user_id":"12345"}`)))
	req.Host = "127.0.0.1:8420"
	req.Header.Set("Origin", "https://pub.example.com")
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code == http.StatusForbidden {
		t.Fatalf("external_url 带路径时应放行 origin，却 403: %s", rec.Body.String())
	}
}

// TestHandleSelfOverrideOpenIDSkipsLookup 覆盖 open_id 直填路径：跳过反推、直接设 self、不调 DWS。
func TestHandleSelfOverrideOpenIDSkipsLookup(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))

	// 无 Origin（curl 风格）绕过 origin 校验；带 open_id 应跳过反推直接返回 self
	req := httptest.NewRequest(http.MethodPost, "/api/self/override",
		bytes.NewReader([]byte(`{"user_id":"WB02081532","open_id":"OPENID_TEST_123"}`)))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body = %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "OPENID_TEST_123") {
		t.Fatalf("响应应含 openId, got: %s", body)
	}
	if strings.Contains(body, "manual, please verify") {
		t.Fatalf("响应不应把 manual 提示写成人名, got: %s", body)
	}
}

// TestHandleSelfOverrideOpenIDOnly 支持无工号的公共账号直接填写 openDingTalkId。
func TestHandleSelfOverrideOpenIDOnly(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, configPath, cfg, engine)

	req := httptest.NewRequest(http.MethodPost, "/api/self/override",
		bytes.NewReader([]byte(`{"open_id":"OPENID_PUBLIC_ACCOUNT"}`)))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body = %s", rec.Code, rec.Body.String())
	}
	info := engine.SelfInfo()
	if info == nil || info.OpenID != "OPENID_PUBLIC_ACCOUNT" || info.UserID != "" {
		t.Fatalf("engine selfInfo = %#v, want open-id-only identity", info)
	}
	if persisted := store.SelfInfo(); persisted == nil || persisted.OpenID != "OPENID_PUBLIC_ACCOUNT" {
		t.Fatalf("persisted selfInfo = %#v, want public account open id", persisted)
	}
	if len(cfg.Subscriptions) != 1 {
		t.Fatalf("subscriptions len = %d, want immediate self subscription", len(cfg.Subscriptions))
	}
	selfSub := cfg.Subscriptions[0]
	if selfSub.OwnerName != "我" || selfSub.Name != "我" || selfSub.Source.Type != "user" || selfSub.Source.TargetOpenID != "OPENID_PUBLIC_ACCOUNT" {
		t.Fatalf("self subscription = %#v, want owner-backed open-id-only subscription", selfSub)
	}
	if strings.Contains(selfSub.Name, "manual") || strings.Contains(selfSub.OwnerName, "manual") {
		t.Fatalf("manual verification hint leaked into self subscription display identity: %#v", selfSub)
	}
	reloaded, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatalf("load persisted config: %v", err)
	}
	if len(reloaded.Subscriptions) != 1 || reloaded.Subscriptions[0].Source.TargetOpenID != "OPENID_PUBLIC_ACCOUNT" {
		t.Fatalf("persisted subscriptions = %#v, want immediate self subscription", reloaded.Subscriptions)
	}
}

func TestHandleSelfOverrideOpenIDNameRefreshesPromptIdentityAndSelfMessageAPI(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	groupSource := dingconfig.SourceConfig{Type: "group", Target: "cid-test"}
	group := dingconfig.SubscriptionConfig{
		ID:         deriveSubscriptionID(groupSource),
		Name:       "测试群",
		Platform:   "dingtalkdws",
		Source:     groupSource,
		ProxyAgent: "subscription_proxy",
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{group}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	store.AppendMessages(group.ID, []platformapi.Message{{
		ID:            "self-message",
		OpenMessageID: "self-message",
		Sender:        "未核验姓名",
		SenderOpenID:  "OPENID_SELF",
		Content:       "我发出的消息",
	}})
	engine := NewEngine(cfg, store)
	key := sessionKey(group.ID, "proxy")
	if err := store.SetSessionWithHashAndAgent(key, "session-before-identity", "prompt-before-identity", "claudecode"); err != nil {
		t.Fatal(err)
	}
	engine.runtimes[key] = &agentRuntime{role: "proxy", subID: group.ID, promptHash: "prompt-before-identity"}
	server := mustNewServer(t, configPath, cfg, engine)

	req := httptest.NewRequest(http.MethodPost, "/api/self/override", bytes.NewReader([]byte(`{"open_id":"OPENID_SELF","name":"  公共账号  "}`)))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("override status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if _, ok := engine.runtimes[key]; ok {
		t.Fatal("live proxy runtime created before identity override was not invalidated")
	}
	preview, err := server.promptPreview(group.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(preview.Reply.SystemPrompt, "当前订阅者是「公共账号」") {
		t.Fatalf("prompt preview did not use supplied account name:\n%s", preview.Reply.SystemPrompt)
	}
	if strings.Contains(preview.Reply.SystemPrompt, "manual, please verify") {
		t.Fatalf("prompt preview leaked manual placeholder as identity:\n%s", preview.Reply.SystemPrompt)
	}
	normalizedPrompt := normalizeProxySystemPromptForHash(preview.Reply.SystemPrompt, pilotBinaryPath())
	sum := sha256.Sum256([]byte(normalizedPrompt))
	newPromptHash := hex.EncodeToString(sum[:8])
	if newPromptHash == "" || newPromptHash == "prompt-before-identity" {
		t.Fatalf("new proxy prompt hash = %q, want recomputed identity-aware hash", newPromptHash)
	}
	if resumed := store.SessionWithHashAndAgent(key, newPromptHash, "claudecode"); resumed != "" {
		t.Fatalf("stale pre-identity session resumed as %q", resumed)
	}
	if info := engine.SelfInfo(); info == nil || info.Name != "公共账号" {
		t.Fatalf("engine self info = %#v, want trimmed supplied name", info)
	}
	if info := store.SelfInfo(); info == nil || info.Name != "公共账号" {
		t.Fatalf("persisted self info = %#v, want trimmed supplied name", info)
	}
	selfSub := cfg.Subscriptions[0]
	if selfSub.Name != "我(公共账号)" || selfSub.OwnerName != "公共账号" {
		t.Fatalf("self subscription = %#v, want named self display", selfSub)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/subscriptions/"+group.ID+"/messages?limit=5", nil)
	rec = httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("messages status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Messages []platformapi.Message `json:"messages"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if len(got.Messages) != 1 || !got.Messages[0].IsSelf {
		t.Fatalf("messages = %#v, want open-id matched self message", got.Messages)
	}
}

// TestHandleSelfOverrideUserIDOnlyRollsBackOnLookupFailure 覆盖只传 user_id 时反推失败回滚 overrideUsed：
// 第一次（无 open_id）反推失败返回错误；第二次（带 open_id）仍能用，证明 overrideUsed 已回滚。
func TestHandleSelfOverrideUserIDOnlyRollsBackOnLookupFailure(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: map[string]any{"dws_bin": filepath.Join(dir, "missing-dws")},
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))

	// 第一次：只传 user_id，显式配置不存在的 dws → LookupSelfByUserID 失败
	req1 := httptest.NewRequest(http.MethodPost, "/api/self/override",
		bytes.NewReader([]byte(`{"user_id":"WB02081532"}`)))
	rec1 := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec1, req1)
	if rec1.Code == http.StatusOK {
		t.Fatalf("无 dws 时反推应失败，却 200: %s", rec1.Body.String())
	}

	// 第二次：带 open_id → 应成功（证明 overrideUsed 已回滚，未被打满）
	req2 := httptest.NewRequest(http.MethodPost, "/api/self/override",
		bytes.NewReader([]byte(`{"user_id":"WB02081532","open_id":"OPENID_TEST_456"}`)))
	rec2 := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("反推失败后带 open_id 应成功（overrideUsed 已回滚）, got %d: %s", rec2.Code, rec2.Body.String())
	}
	if !strings.Contains(rec2.Body.String(), "OPENID_TEST_456") {
		t.Fatalf("第二次响应应含 openId, got: %s", rec2.Body.String())
	}
}

func TestOldDaemonGenerationCannotClearNewDaemonState(t *testing.T) {
	dataDir := t.TempDir()
	pidFile := filepath.Join(dataDir, "daemon.pid")
	if err := os.WriteFile(pidFile, []byte("123"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := &Server{
		daemonCancel:  cancel,
		daemonRunning: true,
		daemonGen:     2,
	}

	server.finishDaemonGeneration(1, dataDir)
	server.daemonMu.Lock()
	if !server.daemonRunning || server.daemonCancel == nil || server.daemonGen != 2 {
		gotRunning, gotCancel, gotGen := server.daemonRunning, server.daemonCancel != nil, server.daemonGen
		server.daemonMu.Unlock()
		t.Fatalf("old generation changed current daemon: running=%v cancel=%v generation=%d", gotRunning, gotCancel, gotGen)
	}
	server.daemonMu.Unlock()
	if _, err := os.Stat(pidFile); err != nil {
		t.Fatalf("old generation removed current pid file: %v", err)
	}

	server.finishDaemonGeneration(2, dataDir)
	server.daemonMu.Lock()
	defer server.daemonMu.Unlock()
	if server.daemonRunning || server.daemonCancel != nil {
		t.Fatalf("current generation was not cleared: running=%v cancel=%v", server.daemonRunning, server.daemonCancel != nil)
	}
	if _, err := os.Stat(pidFile); !os.IsNotExist(err) {
		t.Fatalf("current generation pid file still exists: %v", err)
	}
}

func TestDaemonStopHoldsStateLockThroughScheduleCleanup(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	server := mustNewServer(t, "", cfg, NewEngine(cfg, store))
	ctx, cancel := context.WithCancel(context.Background())
	server.daemonMu.Lock()
	server.daemonCancel = cancel
	server.daemonRunning = true
	server.daemonGen = 1
	server.daemonMu.Unlock()
	server.schedules.mu.Lock()
	server.schedules.running = true

	response := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/api/daemon/stop", nil)
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, req)
		response <- rec
	}()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		server.schedules.mu.Unlock()
		t.Fatal("daemon stop did not reach schedule cleanup")
	}
	if server.daemonMu.TryLock() {
		server.daemonMu.Unlock()
		server.schedules.mu.Unlock()
		t.Fatal("daemon state lock released before schedule cleanup completed")
	}
	server.schedules.mu.Unlock()
	rec := <-response
	if rec.Code != http.StatusOK {
		t.Fatalf("stop status = %d, body=%s", rec.Code, rec.Body.String())
	}
}

// handleSelfOverride 速率限制:每 daemon session 只允许一次成功 override(反推失败回滚,允许重试)。
// 速率限制的"成功后拒绝"分支需要 mock dws 反推成功,这里不测;靠集成验证。
// 本测试文件只覆盖正则校验 + Origin 同源校验。
