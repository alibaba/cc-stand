package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

const fakeRouterKey = "synthetic-test-router-key"

func testAPIProfile(url string) dingconfig.AgentConfig {
	return dingconfig.AgentConfig{Type: dingconfig.APIOnly, Model: "classifier", BaseURL: url, APIKey: fakeRouterKey}
}

func TestRouterAPIProtocols(t *testing.T) {
	for protocol, path := range map[string]string{"openai": "/v1/chat/completions", "anthropic": "/v1/messages", "jev": "/v1/systemone"} {
		t.Run(path, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "POST" || r.URL.Path != path {
					t.Error("incorrect request")
				}
				if protocol == "anthropic" {
					if r.Header.Get("X-API-Key") != fakeRouterKey || r.Header.Get("Anthropic-Version") != "2023-06-01" || r.Header.Get("Authorization") != "" {
						t.Error("incorrect Anthropic headers")
					}
				} else if r.Header.Get("Authorization") != "Bearer "+fakeRouterKey || r.Header.Get("X-API-Key") != "" {
					t.Error("incorrect bearer headers")
				}
				var body struct {
					System    string
					MaxTokens int `json:"max_tokens"`
					Model     string
					State     string
					Questions map[string]struct{ Type string }
					Messages  []struct{ Role, Content string }
					Tools     []any
				}
				if json.NewDecoder(r.Body).Decode(&body) != nil || body.Model != "classifier" || len(body.Tools) > 0 {
					t.Error("invalid body")
				}
				if protocol == "anthropic" {
					if body.System != matchInstructions || body.MaxTokens <= 0 || len(body.Messages) != 1 || body.Messages[0].Role != "user" || !strings.Contains(body.Messages[0].Content, "synthetic") {
						t.Error("incorrect Messages payload")
					}
					_, _ = w.Write([]byte(`{"stop_reason":"end_turn","content":[{"type":"thinking","thinking":"ignored"},{"type":"text","text":"{\"matches\":"},{"type":"text","text":"[{\"ref\":\"r1\",\"context_refs\":[\"h1\"]}]}"}]}`))
					return
				}
				if path == "/v1/systemone" {
					if len(body.Questions) != 6 || body.Questions["c0_h0"].Type != "choice" || body.Questions["r2"].Type != "choice" || !strings.Contains(body.State, "synthetic") {
						t.Error("bad questions")
					}
					_, _ = w.Write([]byte(`{"answers":{"r1":{"type":"choice","choice":"yes"},"r2":{"type":"choice","choice":"no"},"c0_h0":{"type":"choice","choice":"yes"},"c0_h1":{"type":"choice","choice":"no"},"c1_h0":{"type":"choice","choice":"no"},"c1_h1":{"type":"choice","choice":"yes"}}}`))
					return
				}
				if len(body.Messages) != 2 || body.Messages[0].Content != matchInstructions || !strings.Contains(body.Messages[1].Content, "synthetic") {
					t.Error("bad prompt")
				}
				_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"matches\":[{\"ref\":\"r1\",\"context_refs\":[\"h1\"]}]}"}}]}`))
			}))
			defer srv.Close()
			url := srv.URL + "/v1/"
			s, _, configPath := newConfigRouterFixture(t, url, protocol)
			saved, err := dingconfig.Load(configPath)
			if err != nil || saved.Agents["fast"].APIProtocol != protocol {
				t.Fatal("protocol not saved")
			}
			event := MatchEvent{Kind: "conversation.message", Text: "synthetic", Mentioned: true, Context: []ContextItem{{Ref: "h1", Text: "background"}, {Ref: "h2", Text: "unrelated"}}}
			candidates := []MatchCondition{{Ref: "r1", Description: "incident", ActiveRefs: []string{"h1"}}, {Ref: "r2", Description: "notice"}}
			got, kind := s.engine.matchBatch(context.Background(), event, candidates, nil, saved.Agents[saved.DefaultAgentName("router")])
			want := []MatchHit{{Ref: "r1", ContextRefs: []string{"h1"}}}
			if calls.Load() != 1 || kind != "" || !reflect.DeepEqual(got.Matches, want) {
				t.Fatalf("calls=%d, kind=%s, matches=%v", calls.Load(), kind, got)
			}
		})
	}
}

func newConfigRouterFixture(t *testing.T, url, protocol string) (*Server, *Engine, string) {
	t.Helper()
	s, e, path, _ := newConfigTransactionFixture(t)
	etag, raw := configETagViaGet(t, s)
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["agents"].(map[string]any)["fast"] = map[string]any{"type": "api_only", "api_protocol": protocol, "base_url": url, "model": "classifier", "api_key": fakeRouterKey}
	cfg["default_router_agent"] = "fast"
	input, _ := json.Marshal(cfg)
	res := putFullConfig(t, s, etag, input)
	if res.Code != 200 || strings.Contains(res.Body.String(), fakeRouterKey) {
		t.Fatalf("save status %d or key exposed", res.Code)
	}
	return s, e, path
}

func TestRouterAPIKeyRoundTrip(t *testing.T) {
	s, e, path := newConfigRouterFixture(t, "https://example.invalid/v1", "")
	etag, raw := configETagViaGet(t, s)
	if bytes.Contains(raw, []byte(fakeRouterKey)) {
		t.Fatal("key returned in config")
	}
	if r := putFullConfig(t, s, etag, raw); r.Code != 200 {
		t.Fatal(r.Code)
	}
	cfg, err := dingconfig.Load(path)
	if err != nil || cfg.Agents["fast"].APIKey != fakeRouterKey {
		t.Fatal("key lost during config update")
	}
	etag, raw = configETagViaGet(t, s)
	changed := bytes.ReplaceAll(raw, []byte("example.invalid"), []byte("another.invalid"))
	if r := putFullConfig(t, s, etag, changed); r.Code != 400 {
		t.Fatalf("address change without key returned HTTP %d, want 400", r.Code)
	}
	if e.Config().Agents["fast"].BaseURL != "https://example.invalid/v1" {
		t.Fatal("changed destination without a new key")
	}
	for _, field := range []string{"proxy_agent", "execution_agent"} {
		r := standAPIRequest(s.Handler(), http.MethodPatch, "/api/stands/root", `{"`+field+`":"fast"}`, nil)
		if r.Code != http.StatusBadRequest {
			t.Fatalf("Stand assigned API profile for %s: HTTP %d", field, r.Code)
		}
	}
	changed = bytes.Replace(changed, []byte(`"api_key":""`), []byte(`"api_key":"synthetic-rotated"`), 1)
	if r := putFullConfig(t, s, etag, changed); r.Code != 200 || strings.Contains(r.Body.String(), "synthetic-rotated") {
		t.Fatalf("key rotation failed or exposed key: HTTP %d", r.Code)
	}
	if a := e.Config().Agents["fast"]; a.BaseURL != "https://another.invalid/v1" || a.APIKey != "synthetic-rotated" {
		t.Fatal("rotated profile not applied")
	}
	if _, err := e.selectExecutionAgentConfig(dingconfig.SubscriptionConfig{}, "fast", "", "", ""); err == nil {
		t.Fatal("executed API profile")
	}
	if _, err := agentConfigFrom(cfg, dingconfig.SubscriptionConfig{ProxyAgent: "fast"}, "proxy"); err == nil {
		t.Fatal("used API profile for proxy")
	}
	if r := putFullConfig(t, s, `"stale"`, changed); r.Code != 409 || strings.Contains(r.Body.String(), "synthetic-rotated") {
		t.Fatal("conflict response")
	}
}

func TestRouterAPIFailClosed(t *testing.T) {
	var redirected atomic.Bool
	for _, tc := range []struct{ path, response string }{
		{"/v1", `{"choices":[{"finish_reason":"stop","message":{"content":"{\"matches\":[{\"ref\":\"unknown\",\"context_refs\":[]}]}"}}]}`},
		{"/v1", `{"choices":[{"finish_reason":"length","message":{"content":"{\"matches\":[{\"ref\":\"r1\",\"context_refs\":[\"h1\"]}]}"}}]}`},
		{"/v1/messages", `{"stop_reason":"max_tokens","content":[{"type":"text","text":"{\"matches\":[{\"ref\":\"r1\",\"context_refs\":[\"h1\"]}]}"}]}`},
		{"/v1/messages", `{"stop_reason":"end_turn","content":[{"type":"text","text":"{\"matches\":[{\"ref\":\"r1\",\"context_refs\":[\"h1\"]}]}"},{"type":"tool_use"}]}`},
		{"/v1/messages", `{"stop_reason":"end_turn","content":[{"type":"text","text":"{\"matches\":[\"r2\"]}"}]}`},
		{"/v1/systemone", `{"answers":{"wrong":{"type":"choice","choice":"yes"}}}`},
		{"/v1/systemone", `{"answers":{"r1":{"type":"choice","choice":"no"},"r1":{"type":"choice","choice":"yes"},"c0_h0":{"type":"choice","choice":"no"}}}`},
		{"/v1", "redirect"}, {"/v1", "denied"}, {"/v1", strings.Repeat("a", 300000)},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/other" {
				redirected.Store(true)
				return
			}
			switch tc.response {
			case "redirect":
				http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
			case "denied":
				http.Error(w, fakeRouterKey, http.StatusUnauthorized)
			default:
				_, _ = w.Write([]byte(tc.response))
			}
		}))
		m := apiMatcher{testAPIProfile(srv.URL + tc.path)}
		m.profile.APIProtocol = map[string]string{"/v1/messages": "anthropic", "/v1/systemone": "jev"}[tc.path]
		ids, err := m.Match(context.Background(), MatchEvent{Context: []ContextItem{{Ref: "h1", Text: "background"}}}, []MatchCondition{{Ref: "r1", Description: "check"}})
		srv.Close()
		if len(ids.Matches) > 0 || err == nil || strings.Contains(err.Error(), fakeRouterKey) || redirected.Load() {
			t.Fatal("unsafe API failure")
		}
	}
}

func TestRouterAPIErrorClassification(t *testing.T) {
	for _, tc := range []struct {
		status int
		kind   string
	}{
		{400, "bad_request"}, {401, "auth"}, {403, "auth"}, {422, "bad_request"}, {429, "rate_limit"}, {500, "service"}, {503, "service"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "60")
			http.Error(w, fakeRouterKey, tc.status)
		}))
		m := apiMatcher{testAPIProfile(srv.URL)}
		before := time.Now()
		_, err := m.Match(context.Background(), MatchEvent{}, []MatchCondition{{Ref: "r1", Description: "test"}})
		srv.Close()
		if err == nil || strings.Contains(err.Error(), fakeRouterKey) {
			t.Fatal("missing error or leaked key")
		}
		got := classifyMatchFailure(err)
		if got.status != tc.status || got.kind != tc.kind {
			t.Fatalf("HTTP %d: got %s/%d", tc.status, got.kind, got.status)
		}
		if tc.status == 429 && got.retryAfter.Before(before.Add(time.Minute)) {
			t.Fatal("ignored Retry-After")
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	if got := routerRetryAfter(now.Add(time.Minute).Format(http.TimeFormat), now); !got.Equal(now.Add(time.Minute)) {
		t.Fatal("invalid handling of absolute Retry-After")
	}
}
