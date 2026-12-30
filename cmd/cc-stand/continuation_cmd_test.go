package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/bridge"
)

func TestContinuationCLIUsesOnlyCurrentTurn(t *testing.T) {
	resetMissionTestCapability(t)
	t.Setenv(bridge.ExecIDEnv, "")
	t.Setenv(bridge.ProxySubscriptionEnv, "group~cc:review")
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "")
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/internal/proxy/context" {
			_, _ = io.WriteString(w, `{"item_id":"private-round","revision":1,"turn_capability":"synthetic-capability"}`)
			return
		}
		calls++
		if r.Header.Get(bridge.ProxyTurnCapabilityHeader) != "synthetic-capability" || r.Header.Get(bridge.ProxySubscriptionHeader) != "group~cc:review" {
			t.Error("missing binding")
		}
		body, _ := io.ReadAll(r.Body)
		var req bridge.ContinuationRequest
		if json.Unmarshal(body, &req) != nil || req.ProxySubscriptionID != "group~cc:review" ||
			bytes.Contains(body, []byte("private-round")) || bytes.Contains(body, []byte("synthetic-capability")) {
			t.Error("invalid command envelope")
		}
		switch r.URL.Path {
		case "/api/internal/continuation/send":
			if req.StandID != "reviewer" || req.MissionID != "release" || req.Content != "核实进度" {
				t.Error("delegate changed")
			}
		case "/api/internal/continuation/reply":
			if req.InReplyTo != "request" || req.Content == "" {
				t.Error("lost correlation")
			}
		case "/api/internal/continuation/wake":
			if req.After != "10m" || req.RequestID != "ci" {
				t.Error("lost timing")
			}
		case "/api/internal/continuation/cancel":
			if req.ID != "scheduled" {
				t.Error("lost cancellation id")
			}
		case "/api/internal/continuation/targets", "/api/internal/continuation/pending":
		default:
			t.Error("unexpected path")
		}
		_, _ = io.WriteString(w, `{"id":"accepted"}`)
	}))
	defer srv.Close()
	t.Setenv(serverAddrEnv, srv.URL)
	for _, args := range [][]string{
		{"send", "--stand", "reviewer", "--mission", "release", "--stdin"},
		{"reply", "--in-reply-to", "request", "--stdin"},
		{"wake", "--after", "10m", "--request-id", "ci", "--stdin"},
		{"cancel", "--id", "scheduled"}, {"targets"}, {"pending"},
	} {
		var out bytes.Buffer
		if err := runContinuationCommand(args, strings.NewReader("核实进度"), &out); err != nil || !strings.Contains(out.String(), "accepted") {
			t.Fatalf("%s: %v", args[0], err)
		}
	}
	if calls != 6 {
		t.Fatalf("got %d commands", calls)
	}
}

func TestContinuationCLIRejectsAmbiguityAndExecution(t *testing.T) {
	t.Setenv(serverAddrEnv, "127.0.0.1:0")
	t.Setenv(bridge.ProxySubscriptionEnv, "group~cc:review")
	t.Setenv(bridge.ExecIDEnv, "")
	for _, args := range [][]string{
		{"send", "--stand", "S", "--cc", "C", "--stdin"},
		{"send", "--cc", "C", "--from-cc", "A", "--stdin"},
		{"reply", "--stand", "S", "--in-reply-to", "A", "--stdin"},
		{"wake", "--after", "1m", "--at", "later", "--stdin"},
		{"send", "--cc", "C"},
		{"cancel"}, {"pending", "extra"},
	} {
		err := runContinuationCommand(args, strings.NewReader("text"), io.Discard)
		if err == nil || strings.Contains(err.Error(), "request failed") {
			t.Fatalf("invalid flags accepted for %v", args)
		}
	}
	t.Setenv(bridge.ExecIDEnv, "synthetic")
	if err := runContinuationCommand([]string{"targets"}, strings.NewReader(""), io.Discard); err == nil || !strings.Contains(err.Error(), "Execution") {
		t.Fatalf("execution caller error=%v", err)
	}
}
