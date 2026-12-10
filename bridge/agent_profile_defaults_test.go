package bridge

import (
	"bytes"
	"github.com/alibaba/cc-stand/dingconfig"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestAgentProfileDefaultResolution(t *testing.T) {
	cfg := dingconfig.DefaultConfig()
	cfg.Agents["custom"] = dingconfig.AgentConfig{Type: "codex", Model: "custom-model"}
	cfg.DefaultProxyAgent = "custom"
	cfg.DefaultExecutionAgent = "custom"
	sub, err := promptPreviewSubscription(cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	if sub.ProxyAgent != "custom" || sub.ExecutionAgent != "custom" {
		t.Fatal("global preview ignored defaults")
	}
	for _, role := range []string{"proxy", "execution"} {
		resolved, err := agentConfigFrom(cfg, dingconfig.SubscriptionConfig{}, role)
		if err != nil || resolved.Model != "custom-model" {
			t.Fatalf("%s: got %+v, %v", role, resolved, err)
		}
	}
	resolved, err := agentConfigFrom(cfg, dingconfig.SubscriptionConfig{ProxyAgent: "subscription_proxy"}, "proxy")
	if err != nil || resolved.Model == "custom-model" {
		t.Fatalf("explicit choice changed: %+v %v", resolved, err)
	}
}

func TestAgentProfileDefaultsConfigAPI(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	path := filepath.Join(dir, "config.yaml")
	if err := dingconfig.Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	server := mustNewServer(t, path, cfg, NewEngine(cfg, store))
	next := cfg.Clone()
	next.Agents["custom"] = dingconfig.AgentConfig{Type: "codex", Model: "custom-model"}
	next.DefaultProxyAgent = "custom"
	next.DefaultExecutionAgent = "custom"
	put := func(candidate *dingconfig.Config) *httptest.ResponseRecorder {
		body, err := json.Marshal(candidate)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewReader(body))
		req.Header.Set("If-Match", currentConfigETag(t, server))
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, req)
		return rec
	}
	if rec := put(next); rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body.String())
	}
	loaded, err := dingconfig.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultProxyAgent != "custom" || loaded.DefaultExecutionAgent != "custom" {
		t.Fatal("defaults not published and persisted")
	}
	delete(next.Agents, "custom")
	if rec := put(next); rec.Code == http.StatusOK {
		t.Fatal("accepted deletion of referenced default")
	}
	loaded, err = dingconfig.Load(path)
	if err != nil || loaded.DefaultProxyAgent != "custom" || cfg.Agents["custom"].Model != "custom-model" {
		t.Fatal("rejected update changed configuration")
	}
}

func TestAgentProfileDefaultsAutomaticCreationUsesLiveDefault(t *testing.T) {
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = t.TempDir()
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = true
	cfg.Agents["custom"] = dingconfig.AgentConfig{Type: "codex"}
	cfg.DefaultProxyAgent = "custom"
	store, err := NewStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	candidates := []dingconfig.SubscriptionConfig{{
		ID: "synthetic-default", Platform: "dingtalkdws",
		Source:     dingconfig.SourceConfig{Type: "user", Target: "synthetic-user", Profile: "synthetic-org"},
		ProxyAgent: "subscription_proxy", ExecutionAgent: "execution",
	}}
	created, err := engine.commitAddedDefaultSubscriptions(candidates)
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 1 || created[0].ProxyAgent != "custom" || created[0].ExecutionAgent != "execution" {
		t.Fatalf("wrong defaults: %+v", created)
	}
}
