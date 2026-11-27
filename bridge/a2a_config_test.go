package bridge

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"cc-stand/dingconfig"
)

func boolPtr(b bool) *bool { return &b }

func cfgWith(a dingconfig.A2AConfig, agents map[string]dingconfig.AgentConfig) *dingconfig.Config {
	return &dingconfig.Config{Agents: agents, A2A: a}
}

func TestResolveA2ABackend_ExplicitAgent(t *testing.T) {
	cfg := cfgWith(
		dingconfig.A2AConfig{BackendAgent: "myloop"},
		map[string]dingconfig.AgentConfig{
			"myloop": {Type: "loopat", Options: map[string]any{"base_url": "http://x"}},
			"other":  {Type: "qoder"},
		},
	)
	typ, opts, ok := resolveA2ABackend(cfg)
	if !ok || typ != "loopat" {
		t.Fatalf("resolveA2ABackend = (%q,%v,%v), want loopat", typ, opts, ok)
	}
	if opts["base_url"] != "http://x" {
		t.Errorf("opts not carried through: %v", opts)
	}
}

func TestResolveA2ABackend_AutoLoopat(t *testing.T) {
	cfg := cfgWith(
		dingconfig.A2AConfig{},
		map[string]dingconfig.AgentConfig{
			"a": {Type: "qoder"},
			"b": {Type: "loopat", Options: map[string]any{"api_key": "k"}},
		},
	)
	typ, _, ok := resolveA2ABackend(cfg)
	if !ok || typ != "loopat" {
		t.Fatalf("auto-resolve want loopat, got (%q,%v)", typ, ok)
	}
}

func TestResolveA2ABackend_QwenWorkSharesRuntimeAuth(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "server-data")
	for _, custom := range []string{"", "/synthetic/explicit-identity"} {
		cfg := cfgWith(dingconfig.A2AConfig{BackendAgent: "qwen"}, map[string]dingconfig.AgentConfig{
			"qwen": {Type: "qwenwork", WorkDir: "/synthetic/task", Options: map[string]any{"auth_dir": custom}},
		})
		cfg.Runtime.DataDir = dataDir
		typ, opts, ok := resolveA2ABackend(cfg)
		want := custom
		if want == "" {
			want = filepath.Join(dataDir, "qwenwork")
		}
		if !ok || typ != "qwenwork" || opts["auth_dir"] != want || opts["work_dir"] != "/synthetic/task" {
			t.Fatalf("A2A does not reuse the configured identity: type=%q options=%v", typ, opts)
		}
	}
}

func TestResolveA2ABackend_NoBackend(t *testing.T) {
	cfg := cfgWith(dingconfig.A2AConfig{}, map[string]dingconfig.AgentConfig{
		"a": {Type: "qoder"},
	})
	if _, _, ok := resolveA2ABackend(cfg); ok {
		t.Fatal("expected no backend when no loopat configured")
	}
}

func TestNewA2AExecutor_Disabled(t *testing.T) {
	cfg := cfgWith(
		dingconfig.A2AConfig{Enabled: boolPtr(false)},
		map[string]dingconfig.AgentConfig{"b": {Type: "loopat"}},
	)
	if ex := newA2AExecutor(cfg); ex != nil {
		t.Fatal("expected nil executor when a2a disabled")
	}
}

func TestNewA2AExecutor_EnabledByDefault(t *testing.T) {
	cfg := cfgWith(
		dingconfig.A2AConfig{}, // Enabled nil → default on
		map[string]dingconfig.AgentConfig{"b": {Type: "loopat"}},
	)
	if ex := newA2AExecutor(cfg); ex == nil {
		t.Fatal("expected executor when loopat present and a2a not disabled")
	}
}

func TestA2ABearerGuard(t *testing.T) {
	called := false
	h := a2aBearerGuard("secret", func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})

	// no token → 401
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/a2a", nil))
	if rec.Code != http.StatusUnauthorized || called {
		t.Fatalf("missing token should 401; code=%d called=%v", rec.Code, called)
	}

	// correct token → pass
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/a2a", nil)
	req.Header.Set("Authorization", "Bearer secret")
	h(rec, req)
	if rec.Code != http.StatusOK || !called {
		t.Fatalf("valid token should pass; code=%d called=%v", rec.Code, called)
	}
}

func TestA2ABearerGuard_NoTokenConfigured(t *testing.T) {
	called := false
	h := a2aBearerGuard("", func(w http.ResponseWriter, r *http.Request) { called = true })
	h(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/a2a", nil))
	if !called {
		t.Fatal("empty token should disable auth and pass through")
	}
}

func TestA2AConfigTargetLookup(t *testing.T) {
	a := dingconfig.A2AConfig{Targets: []dingconfig.A2ATarget{
		{Name: "ext", URL: "http://ext/a2a", AuthToken: "t"},
	}}
	got, ok := a.Target("ext")
	if !ok || got.URL != "http://ext/a2a" || got.AuthToken != "t" {
		t.Fatalf("Target(ext) = %+v,%v", got, ok)
	}
	if _, ok := a.Target("nope"); ok {
		t.Fatal("unknown target should not resolve")
	}
}
