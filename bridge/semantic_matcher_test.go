package bridge

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

func TestSemanticStrictResponse(t *testing.T) {
	event := MatchEvent{Context: []ContextItem{{Ref: "h1"}, {Ref: "h2"}}}
	candidates := []MatchCondition{{Ref: "r1"}, {Ref: "r2"}}
	for _, raw := range []string{
		`{"matches":null}`, `{"matches":["unknown"]}`, `{"matches":[],"matches":[]}`,
		`{"matches":[],"action":"send"}`, `{"matches":[]} {}`, `{"Matches":[]}`,
		`{"matches":[{"ref":"r1"}]}`,
		`{"matches":[{"ref":"r1","context_refs":null}]}`,
		`{"matches":[{"ref":"r1","context_refs":["h1","h1"]}]}`,
		`{"matches":[{"ref":"r1","context_refs":["unknown"]}]}`,
		`{"matches":[{"ref":"r1","ref":"r2","context_refs":[]}]}`,
		`{"matches":[{"ref":"r1","context_refs":[],"send":"yes"}]}`,
		`{"matches":[{"ref":"r1","context_refs":[]},{"ref":"r1","context_refs":[]}]}`,
		`{"matches":[{"ref":"r1","context_refs":[]},{"ref":"unknown","context_refs":[]}]}`,
	} {
		if _, err := parseMatches(raw, event, candidates); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	const valid = `{"matches":[{"ref":"r1","context_refs":["h1"]},{"context_refs":["h1","h2"],"ref":"r2"}]}`
	if got, err := parseMatches(valid, event, candidates); err != nil || len(got.Matches) != 2 {
		t.Fatalf("valid result rejected: %v", err)
	}
	if got, err := parseMatches(`{"matches":[]}`, event, candidates); err != nil || len(got.Matches) != 0 {
		t.Fatalf("empty result rejected: %v", err)
	}
}

func TestSemanticToollessAdapter(t *testing.T) {
	const name = "synthetic-cc-matcher"
	var dirs []string
	registerTestAgent(t, name, func(opts map[string]any) (agentruntime.Agent, error) {
		dir, _ := opts["work_dir"].(string)
		if opts["system_prompt"] != matchInstructions || dir == "" || dir == "real-workspace" {
			t.Error("unrestricted matcher")
		}
		dirs = append(dirs, dir)
		return &stubAgent{behaviors: []stubBehavior{{midTurnCheckpoint: true, respond: func(prompt string) string {
			var input struct {
				Event      struct{ Facts map[string]bool }
				Candidates []MatchCondition
			}
			if json.Unmarshal([]byte(prompt), &input) != nil || !input.Event.Facts["verified_mention"] || len(input.Candidates) != 1 || input.Candidates[0].Ref != "r1" {
				return "invalid"
			}
			return `{"matches":[{"ref":"r1","context_refs":[]}]}`
		}}}}, nil
	})
	s, _, _ := newCCEnsureServer(t, "", nil)
	m := agentMatcher{e: s.engine, profile: dingconfig.AgentConfig{Type: name, WorkDir: "real-workspace"}}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for range 2 {
		got, err := m.Match(ctx, MatchEvent{Kind: "conversation.message", Text: "synthetic", Mentioned: true}, []MatchCondition{{Ref: "r1", Description: "synthetic"}})
		if err != nil || !reflect.DeepEqual(got.Matches, []MatchHit{{Ref: "r1", ContextRefs: []string{}}}) {
			t.Fatalf("unexpected classification: %v %v", got, err)
		}
	}
	if len(dirs) != 2 || dirs[0] == dirs[1] {
		t.Fatal("matcher reused a workspace")
	}
	for _, dir := range dirs {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatal("temporary workspace not removed")
		}
	}
	raw, err := matchPayload(MatchEvent{Kind: "other", Text: "synthetic"}, nil)
	if err != nil || strings.Contains(string(raw), "verified_mention") {
		t.Fatal("non-conversation event leaked platform fields")
	}
}

func TestSemanticMatcherUsesIndependentRouter(t *testing.T) {
	const typ = "synthetic-default-matcher"
	registerTestAgent(t, typ, func(opts map[string]any) (agentruntime.Agent, error) {
		model, _ := opts["model"].(string)
		return &stubAgent{behaviors: []stubBehavior{{respond: func(string) string {
			return `{"matches":[{"ref":"` + model + `","context_refs":[]}]}`
		}}}}, nil
	})
	s, _, _ := newCCEnsureServer(t, "", nil)
	for _, tc := range []struct{ proxy, router, want string }{
		{"subscription_proxy", "", "r1"},
		{"custom", "", "r1"},
		{"custom", "custom", "r2"},
	} {
		_, _, err := s.engine.UpdateConfig(func(cfg *dingconfig.Config) error {
			cfg.Agents[dingconfig.SemanticMatcherProfile] = dingconfig.AgentConfig{Type: typ, Model: "r1"}
			cfg.Agents["custom"] = dingconfig.AgentConfig{Type: typ, Model: "r2"}
			cfg.DefaultProxyAgent = tc.proxy
			cfg.DefaultRouterAgent = tc.router
			return nil
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		profile, _ := s.engine.routeProfile()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		got, kind := s.engine.matchBatch(ctx, MatchEvent{Text: "synthetic"}, []MatchCondition{{Ref: "r1"}, {Ref: "r2"}}, nil, profile)
		cancel()
		if kind != "" || len(got.Matches) != 1 || got.Matches[0].Ref != tc.want {
			t.Fatalf("proxy=%q router=%q got=%v kind=%s", tc.proxy, tc.router, got, kind)
		}
	}
}

type semanticTestMatcher func(context.Context) (MatchResult, error)

func (f semanticTestMatcher) Match(ctx context.Context, _ MatchEvent, _ []MatchCondition) (MatchResult, error) {
	return f(ctx)
}

func TestSemanticBatchRetryBudget(t *testing.T) {
	for _, tc := range []struct {
		kind    string
		backoff time.Duration
		calls   int
		want    string
	}{
		{"network", 0, 2, ""},
		{"service", 0, 2, ""},
		{"rate_limit", 5 * time.Second, 2, ""},
		{"rate_limit", 31 * time.Second, 1, "rate_limit"},
		{"invalid_output", 0, 2, ""},
		{"auth", 0, 1, "auth"},
		{"rejected", 0, 1, "rejected"},
		{"bad_request", 0, 1, "bad_request"},
		{"timeout", 0, 1, "timeout"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := &Engine{}
				begin := time.Now()
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				calls, retries := 0, 0
				e.semantic.matcher = semanticTestMatcher(func(context.Context) (MatchResult, error) {
					calls++
					if calls == 1 {
						return MatchResult{}, &matchFailure{kind: tc.kind, retryAfter: begin.Add(tc.backoff)}
					}
					return MatchResult{Matches: []MatchHit{}}, nil
				})
				beforeRetry := func(next time.Time) bool {
					retries++
					if len(e.semantic.slots) != 0 || next.Before(begin.Add(tc.backoff)) {
						t.Fatal("held permit during backoff or ignored retry-after")
					}
					return true
				}
				got, kind := e.matchBatch(ctx, MatchEvent{}, []MatchCondition{{Ref: "r1"}}, beforeRetry, dingconfig.AgentConfig{})
				if kind != tc.want || calls != tc.calls || retries != calls-1 {
					t.Fatalf("kind=%s calls=%d retries=%d", kind, calls, retries)
				}
				if kind == "rate_limit" && got.RetryAfter.Before(begin.Add(tc.backoff)) {
					t.Fatal("lost limit on manual retry")
				}
				if retries > 0 && time.Since(begin) < max(tc.backoff, time.Second) {
					t.Fatal("did not back off")
				}
			})
		})
	}
}

func TestSemanticBatchNeverRetriesTwice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := &Engine{}
		calls := 0
		e.semantic.matcher = semanticTestMatcher(func(context.Context) (MatchResult, error) {
			calls++
			if calls == 1 {
				return MatchResult{}, errMatchFormat
			}
			return MatchResult{}, &matchFailure{kind: "service"}
		})
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, kind := e.matchBatch(ctx, MatchEvent{}, []MatchCondition{{Ref: "r1"}}, func(time.Time) bool { return true }, dingconfig.AgentConfig{}); kind != "service" || calls != 2 {
			t.Fatalf("kind=%s calls=%d", kind, calls)
		}
		for _, reserve := range []func(time.Time) bool{nil, func(time.Time) bool { return false }} {
			calls = 0
			if _, kind := e.matchBatch(ctx, MatchEvent{}, []MatchCondition{{Ref: "r1"}}, reserve, dingconfig.AgentConfig{}); kind != "invalid_output" || calls != 1 {
				t.Fatal("retried despite no reservation")
			}
		}
	})
}

func TestSemanticBatchRechecksBeforeEachRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := &Engine{}
		calls := 0
		e.semantic.matcher = semanticTestMatcher(func(context.Context) (MatchResult, error) {
			calls++
			return MatchResult{}, &matchFailure{kind: "network"}
		})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		valid := true
		beforeRetry := func(time.Time) bool { valid = false; return true }
		for range 2 {
			_, kind := e.matchBatch(ctx, MatchEvent{}, []MatchCondition{{Ref: "r1"}}, beforeRetry, dingconfig.AgentConfig{}, func(cs []MatchCondition) []MatchCondition {
				if !valid {
					return nil
				}
				return cs
			})
			if kind != "stale" || calls != 1 || len(e.semantic.slots) != 0 {
				t.Fatalf("guard failure: kind=%s calls=%d", kind, calls)
			}
		}
	})
}

func TestSemanticBatchDeadlineKeepsConcurrencyPermit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := &Engine{}
		release := make(chan struct{})
		defer close(release)
		e.semantic.matcher = semanticTestMatcher(func(context.Context) (MatchResult, error) {
			<-release
			return MatchResult{Matches: []MatchHit{{Ref: "r1"}}}, nil
		})
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		got, kind := e.matchBatch(ctx, MatchEvent{}, []MatchCondition{{Ref: "r1"}}, nil, dingconfig.AgentConfig{})
		if kind != "timeout" || len(got.Matches) != 0 || len(e.semantic.slots) != 1 {
			t.Fatalf("kind=%s result=%v slots=%d", kind, got, len(e.semantic.slots))
		}
	})
}
