package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	ar "github.com/alibaba/cc-stand/agent/runtime"
)

type usageTransportAgent struct {
	executeTestAgent
	s *usageTransportSession
}

func (a *usageTransportAgent) StartSession(context.Context, string) (ar.AgentSession, error) {
	return a.s, nil
}

type usageTransportSession struct {
	executeTestSession
	usage *ar.TokenUsageSnapshot
	mode  string
}

func (s *usageTransportSession) LastTokenUsage() *ar.TokenUsageSnapshot { return s.usage }
func (s *usageTransportSession) Close() error                           { return nil }
func (s *usageTransportSession) Send(string, []ar.ImageAttachment, []ar.FileAttachment) error {
	if s.mode == "eof" {
		close(s.events)
		return nil
	}
	if s.mode == "cancel" {
		return nil
	}
	for i := 0; i < 1000; i++ {
		s.events <- ar.Event{Type: ar.EventUsage, Usage: s.usage}
	}
	s.events <- ar.Event{Type: ar.EventText, Content: "answer"}
	s.events <- ar.Event{Type: ar.EventResult, Done: true}
	return nil
}
func TestUsageExecutionUsesOnlyBusinessCallbacksAndTerminalFallback(t *testing.T) {
	for _, mode := range []string{"success", "eof", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			n := int64(42)
			u := &ar.TokenUsageSnapshot{Source: "codex_app_server", SessionID: "s", TurnID: "t", Status: "running", Total: &ar.TokenCounts{Input: &n}, Last: &ar.TokenCounts{Input: &n}}
			if mode == "success" {
				u.Status = "completed"
			}
			sess := &usageTransportSession{executeTestSession: executeTestSession{events: make(chan ar.Event, 1002)}, usage: u, mode: mode}
			agentType := "usage-transport-" + mode
			ar.RegisterAgent(agentType, func(map[string]any) (ar.Agent, error) { return &usageTransportAgent{s: sess}, nil })
			var mu sync.Mutex
			var events []ar.Event
			var terminals []*ar.TokenUsageSnapshot
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/internal/execute/start":
					_ = json.NewEncoder(w).Encode(map[string]any{"item_id": "item", "exec_id": "exec", "status": "started", "prompt": "synthetic", "agent": map[string]any{"type": agentType}})
					return
				case "/api/internal/execute/event":
					var body struct {
						Event ar.Event `json:"event"`
					}
					_ = json.NewDecoder(r.Body).Decode(&body)
					mu.Lock()
					events = append(events, body.Event)
					mu.Unlock()
					if body.Event.Type == ar.EventUsage {
						t.Error("pure usage caused extra synchronous HTTP callback")
					}
				case "/api/internal/execute/result":
					var body struct {
						Usage *ar.TokenUsageSnapshot `json:"token_usage"`
					}
					_ = json.NewDecoder(r.Body).Decode(&body)
					mu.Lock()
					terminals = append(terminals, body.Usage)
					attempt := len(terminals)
					mu.Unlock()
					if attempt == 1 {
						http.Error(w, "retry", http.StatusServiceUnavailable)
						return
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
			}))
			defer srv.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if mode == "cancel" {
				var c context.CancelFunc
				ctx, c = context.WithTimeout(ctx, 50*time.Millisecond)
				defer c()
			}
			err := executeForeground(ctx, writeExecuteTestConfig(t, srv.URL), "item", "run", io.Discard)
			if (mode == "success") != (err == nil) {
				t.Fatalf("business outcome: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			wantEvents := 0
			if mode == "success" {
				wantEvents = 2
			}
			if len(events) != wantEvents || len(terminals) != 2 {
				t.Fatalf("callbacks: events=%d terminal=%d", len(events), len(terminals))
			}
			for _, got := range terminals {
				if got == nil || got.Total.Input == nil || *got.Total.Input != 42 {
					t.Fatalf("terminal missing usage: %+v", got)
				}
				if mode != "success" && (got.Status != "interrupted" || !got.Partial) {
					t.Fatalf("unclosed usage: %+v", got)
				}
			}
			a, _ := json.Marshal(terminals[0])
			b, _ := json.Marshal(terminals[1])
			if string(a) != string(b) {
				t.Fatal("retry changed snapshot")
			}
		})
	}
}
