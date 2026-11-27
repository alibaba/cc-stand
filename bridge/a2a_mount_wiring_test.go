package bridge

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"cc-stand/a2a"
	"cc-stand/dingconfig"
)

// TestA2AMountGateJudgesEffectiveListenAddr pins the wiring, not the rule: the
// gate must be fed the address this process actually listens on.
//
// `a2aMountDecision` itself is a pure function of a single address (covered by
// TestA2AMountDecision), so every case there stays green even when the caller
// hands it the wrong value — which is exactly what used to happen: the decision
// read `config.Runtime.ServerAddr` while `cc-stand server --addr` overrides that
// value before net.Listen. A config saying `127.0.0.1:8420` plus
// `--addr 0.0.0.0:8420` therefore mounted a token-less JSON-RPC surface on every
// interface, the very combination the gate exists to refuse.
func TestA2AMountGateJudgesEffectiveListenAddr(t *testing.T) {
	cases := []struct {
		name        string
		configAddr  string
		listenAddr  string
		token       string
		wantMounted bool
	}{
		{
			name:        "config loopback but --addr binds every interface",
			configAddr:  "127.0.0.1:8420",
			listenAddr:  "0.0.0.0:8420",
			wantMounted: false,
		},
		{
			name:        "config loopback but --addr binds a LAN address",
			configAddr:  "127.0.0.1:8420",
			listenAddr:  "192.168.1.5:8420",
			wantMounted: false,
		},
		{
			name:        "config public but --addr binds loopback",
			configAddr:  "0.0.0.0:8420",
			listenAddr:  "127.0.0.1:8420",
			wantMounted: true,
		},
		{
			name:        "token present keeps a public bind mountable",
			configAddr:  "127.0.0.1:8420",
			listenAddr:  "0.0.0.0:8420",
			token:       "secret",
			wantMounted: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := newA2AWiringTestServer(t, tc.configAddr, tc.listenAddr, tc.token)
			defer server.Close()

			code := server.get(a2a.AgentCardPath, "")
			if tc.wantMounted {
				if code == http.StatusNotFound {
					t.Fatalf("GET %s = 404, want the endpoint mounted (config %q, effective %q, token set: %v)",
						a2a.AgentCardPath, tc.configAddr, tc.listenAddr, tc.token != "")
				}
				if !server.a2aExecPublished() {
					t.Fatal("a mounted endpoint must publish a2aExec so shutdown can close it")
				}
				return
			}
			if code != http.StatusNotFound {
				t.Fatalf("GET %s = %d, want 404: config says %q but the process listens on %q, "+
					"so a token-less A2A surface must not be mounted",
					a2a.AgentCardPath, code, tc.configAddr, tc.listenAddr)
			}
			if server.a2aExecPublished() {
				t.Fatal("a refused mount must not publish a2aExec (shutdown closes only what was mounted)")
			}
			for _, path := range []string{"/a2a", "/a2a/agent-card.json"} {
				if got := server.get(path, ""); got != http.StatusNotFound {
					t.Fatalf("GET %s = %d, want 404 after a refused mount", path, got)
				}
			}
		})
	}
}

// TestA2AAgentCardEndpointFollowsEffectiveAddr keeps the published card honest:
// the URL a delegating client is told to call is the address the listener
// actually has, not the configured one.
func TestA2AAgentCardEndpointFollowsEffectiveAddr(t *testing.T) {
	server := newA2AWiringTestServer(t, "127.0.0.1:8420", "127.0.0.1:18420", "")
	defer server.Close()

	card := server.agentCard(t, "")
	if want := a2aEndpointURL("127.0.0.1:18420"); card.URL != want {
		t.Fatalf("published endpoint = %q, want %q (the effective listen address)", card.URL, want)
	}
	if stale := a2aEndpointURL("127.0.0.1:8420"); card.URL == stale {
		t.Fatalf("published endpoint = %q is still derived from the configured address", card.URL)
	}
}

// TestA2AMountedEndpointStillEnforcesToken guards the other half of the wiring:
// judging the effective address must not weaken the token path — with a token set
// and a public bind, the endpoint is mounted but unauthenticated calls are refused.
func TestA2AMountedEndpointStillEnforcesToken(t *testing.T) {
	server := newA2AWiringTestServer(t, "127.0.0.1:8420", "0.0.0.0:8420", "secret")
	defer server.Close()

	if code := server.get(a2a.AgentCardPath, ""); code != http.StatusUnauthorized {
		t.Fatalf("GET %s without Authorization = %d, want 401", a2a.AgentCardPath, code)
	}
	if code := server.get(a2a.AgentCardPath, "Bearer secret"); code != http.StatusOK {
		t.Fatalf("GET %s with the token = %d, want 200", a2a.AgentCardPath, code)
	}
}

// a2aWiringServer is a real Server whose configured address and effective listen
// address deliberately differ, plus an A2A backend agent so newA2AExecutor
// resolves and the mount decision is reached at all.
type a2aWiringServer struct {
	*Server
	handler http.Handler
}

func newA2AWiringTestServer(t testing.TB, configAddr, listenAddr, token string) *a2aWiringServer {
	t.Helper()
	dir := t.TempDir()
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{
			DataDir:    filepath.Join(dir, "data"),
			ServerAddr: configAddr,
		},
		Agents: map[string]dingconfig.AgentConfig{
			// resolveA2ABackend falls back to the first loopat agent, so an A2A
			// block without backend_agent still yields an executor.
			"loopat": {Type: "loopat"},
		},
		A2A: dingconfig.A2AConfig{AuthToken: token},
	}
	cfg.ApplyDefaults()
	configPath := filepath.Join(dir, "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// ApplyDefaults may normalise the address; restore the case's intent so the
	// configured value and the effective one really do differ.
	loaded, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	loaded.Runtime.ServerAddr = configAddr
	loaded.A2A.AuthToken = token

	server := mustNewServer(t, configPath, loaded, NewEngine(loaded, store))
	// cmd/cc-stand/main.go calls SetListenAddr(listen) before srv.Handler();
	// mirror that order so the test exercises the same sequence the binary does.
	server.SetListenAddr(listenAddr)
	return &a2aWiringServer{Server: server, handler: server.Handler()}
}

func (s *a2aWiringServer) get(path, authorization string) int {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	return rec.Code
}

func (s *a2aWiringServer) agentCard(t testing.TB, authorization string) a2a.AgentCard {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, a2a.AgentCardPath, nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200", a2a.AgentCardPath, rec.Code)
	}
	var card a2a.AgentCard
	if err := json.Unmarshal(rec.Body.Bytes(), &card); err != nil {
		t.Fatalf("decode agent card: %v", err)
	}
	return card
}

func (s *a2aWiringServer) a2aExecPublished() bool {
	return s.Server.a2aExec != nil
}
