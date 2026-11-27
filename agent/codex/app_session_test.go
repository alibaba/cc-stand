//go:build !windows

package codex

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCodexAppSessionInspectAndBusy(t *testing.T) {
	s := newFakeCodexAppOwner(t)
	a := s.agent()
	for _, tc := range []struct{ provider, want string }{
		{"idle", "idle"}, {"active", "busy"}, {"systemError", "blocked"}, {"notLoaded", "blocked"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			s.mu.Lock()
			s.status = tc.provider
			s.mu.Unlock()
			got, err := a.InspectAppSession(context.Background(), s.threadID)
			if err != nil || got.State != tc.want {
				t.Fatalf("InspectAppSession = %+v, %v; want %s", got, err, tc.want)
			}
			s.waitClosed(t)
		})
	}
	s.mu.Lock()
	s.status = "active"
	s.mu.Unlock()
	receipt, err := a.DeliverAppTurn(context.Background(), s.threadID, "event-busy", "合成任务")
	if err != nil || receipt.State != "busy" || receipt.TurnID != "" {
		t.Fatalf("busy delivery = %+v, %v", receipt, err)
	}
	s.waitClosed(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.starts != 0 || s.followsFalse != 5 {
		t.Fatalf("busy/inspect wrote a turn or leaked following: starts=%d unfollow=%d", s.starts, s.followsFalse)
	}
}

func TestCodexAppSessionDeliverOriginalThreadAndReconcile(t *testing.T) {
	s := newFakeCodexAppOwner(t)
	a := s.agent()
	prompt := "  合成新回复\n保留原文空白。\n"
	receipt, err := a.DeliverAppTurn(context.Background(), s.threadID, "event-1", prompt)
	if err != nil || receipt.State != "accepted" || receipt.TurnID != "app-turn-1" {
		t.Fatalf("delivery = %+v, %v", receipt, err)
	}
	s.waitClosed(t)
	s.mu.Lock()
	if s.starts != 1 || s.snapshots != 1 || s.status != "active" || !s.validStart {
		t.Fatalf("start must use exact owner/thread/settings and return before terminal: starts=%d snapshots=%d status=%s valid=%v", s.starts, s.snapshots, s.status, s.validStart)
	}
	input := s.lastInput
	s.mu.Unlock()
	if !strings.HasPrefix(input, "<cc-stand-app-event>{\"version\":1,\"event_id\":\"event-1\",\"prompt_sha256\":\"") || !strings.HasSuffix(input, "</cc-stand-app-event>\n"+prompt) {
		t.Fatalf("missing canonical versioned event marker or changed original prompt: %q", input)
	}
	// Reconciliation is read-only and works while the original App turn is active.
	found, err := a.FindAppTurn(context.Background(), s.threadID, "event-1", prompt)
	if err != nil || found != receipt {
		t.Fatalf("reconciliation = %+v, %v; want %+v", found, err, receipt)
	}
	s.waitClosed(t)
	for _, tc := range []struct{ eventID, prompt string }{
		{"event-other", prompt}, {"event-1", strings.TrimSpace(prompt)}, {"event-1", "合成不同正文"},
	} {
		got, err := a.FindAppTurn(context.Background(), s.threadID, tc.eventID, tc.prompt)
		if err != nil || got.State != "unknown" || got.TurnID != "" {
			t.Fatalf("mismatched event/prompt must be unknown: %+v, %v", got, err)
		}
		s.waitClosed(t)
	}
	s.mu.Lock()
	s.status = "idle"
	s.mu.Unlock()
	duplicate, err := a.DeliverAppTurn(context.Background(), s.threadID, "event-1", prompt)
	if err != nil || duplicate != receipt {
		t.Fatalf("already recorded event = %+v, %v; want original receipt %+v", duplicate, err, receipt)
	}
	s.waitClosed(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.starts != 1 || s.followsFalse != 6 {
		t.Fatalf("Find must not start or retain following: starts=%d unfollow=%d", s.starts, s.followsFalse)
	}
}

func TestCodexAppSessionStartResponseLostReconcilesExactInput(t *testing.T) {
	s := newFakeCodexAppOwner(t)
	s.loseStartResponse = true
	a := s.agent()
	got, err := a.DeliverAppTurn(context.Background(), s.threadID, "event-lost", "合成回复")
	if err == nil || got.State != "unknown" || got.TurnID != "" {
		t.Fatalf("lost start response = %+v, %v", got, err)
	}
	s.waitClosed(t)
	got, err = a.FindAppTurn(context.Background(), s.threadID, "event-lost", "合成回复")
	if err != nil || got.State != "accepted" || got.TurnID != "app-turn-1" {
		t.Fatalf("reconcile lost response = %+v, %v", got, err)
	}
	s.waitClosed(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.starts != 1 {
		t.Fatalf("unexpected duplicate start: %d", s.starts)
	}
}

func TestCodexAppSessionRejectsWrongIdentityAndCWD(t *testing.T) {
	for _, tc := range []struct{ name, stateID, cwd string }{
		{"thread", "other-thread", ""}, {"cwd", "", "/synthetic/wrong-cwd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newFakeCodexAppOwner(t)
			if tc.stateID != "" {
				s.snapshotID = tc.stateID
			}
			if tc.cwd != "" {
				s.cwd = tc.cwd
			}
			a := s.agent()
			status, err := a.InspectAppSession(context.Background(), s.threadID)
			if err == nil || status.State != "blocked" {
				t.Fatalf("wrong identity inspect = %+v, %v", status, err)
			}
			s.waitClosed(t)
			receipt, err := a.DeliverAppTurn(context.Background(), s.threadID, "event", "合成正文")
			if err == nil || receipt.State != "unknown" {
				t.Fatalf("wrong identity delivery = %+v, %v", receipt, err)
			}
			s.waitClosed(t)
			if s.starts != 0 {
				t.Fatalf("wrong identity started %d turns", s.starts)
			}
		})
	}
}

func TestCodexAppSessionSocketFailureNeverResumes(t *testing.T) {
	dir := t.TempDir()
	cli := filepath.Join(dir, "forbidden-resume")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\ntouch fallback-called\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	a := &Agent{workDir: dir, codexHome: dir, cliBin: cli}
	status, err := a.InspectAppSession(context.Background(), "synthetic-thread")
	if err == nil || status.State != "blocked" {
		t.Fatalf("missing socket inspect = %+v, %v", status, err)
	}
	receipt, err := a.DeliverAppTurn(context.Background(), "synthetic-thread", "event", "合成任务")
	if err == nil || receipt.State != "unknown" {
		t.Fatalf("missing socket delivery = %+v, %v", receipt, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "fallback-called")); !os.IsNotExist(err) {
		t.Fatalf("App delivery attempted a forbidden background resume: %v", err)
	}
}

func TestCodexAppSessionFindRequiresUniqueCompleteOriginalInput(t *testing.T) {
	s := newFakeCodexAppOwner(t)
	input, err := codexAppEventInput("event", "合成正文")
	if err != nil {
		t.Fatal(err)
	}
	a := s.agent()
	turn := func(id string, inputs []map[string]any) map[string]any {
		return map[string]any{"turnId": id, "params": map[string]any{"input": inputs}}
	}
	for _, tc := range []struct {
		name      string
		kind      string
		turns     map[string]any
		want      string
		wantError bool
	}{
		{"absent", "canonical", nil, "unknown", false},
		{"final text only", "canonical", map[string]any{"one": map[string]any{"turnId": "one", "items": []any{map[string]any{"type": "agentMessage", "text": input}}}}, "unknown", false},
		{"truncated input", "canonical", map[string]any{"one": turn("one", []map[string]any{{"type": "text", "text": input[:len(input)-1]}})}, "unknown", false},
		{"extra input", "canonical", map[string]any{"one": turn("one", []map[string]any{{"type": "text", "text": input}, {"type": "text", "text": "another input"}})}, "unknown", false},
		{"noncanonical history", "partial", map[string]any{"one": turn("one", []map[string]any{{"type": "text", "text": input}})}, "unknown", false},
		{"duplicate turns", "canonical", map[string]any{
			"one": turn("one", []map[string]any{{"type": "text", "text": input}}),
			"two": turn("two", []map[string]any{{"type": "text", "text": input}}),
		}, "unknown", true},
		{"exact original", "canonical", map[string]any{"one": turn("one", []map[string]any{{"type": "text", "text": input}})}, "accepted", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.mu.Lock()
			s.historyKind, s.turns = tc.kind, tc.turns
			s.mu.Unlock()
			receipt, err := a.FindAppTurn(context.Background(), s.threadID, "event", "合成正文")
			if (err != nil) != tc.wantError || receipt.State != tc.want {
				t.Fatalf("FindAppTurn = %+v, %v; want state=%s error=%v", receipt, err, tc.want, tc.wantError)
			}
			s.waitClosed(t)
		})
	}
	if s.starts != 0 {
		t.Fatalf("Find started %d turns", s.starts)
	}
}

func TestCodexAppSessionCancellationDoesNotCancelApp(t *testing.T) {
	s := newFakeCodexAppOwner(t)
	s.holdStartResponse = true
	a := s.agent()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		receipt, err := a.DeliverAppTurn(ctx, s.threadID, "event-cancel", "合成任务")
		if err == nil || receipt.State != "unknown" {
			t.Errorf("cancelled delivery = %+v, %v", receipt, err)
		}
	}()
	select {
	case <-s.started:
	case <-time.After(3 * time.Second):
		t.Fatal("start was not received")
	}
	cancel()
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("cancelled call did not release connection")
	}
	s.waitClosed(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status != "active" || s.starts != 1 || s.unexpectedMethod != "" {
		t.Fatalf("cancellation changed App turn: status=%s starts=%d method=%s", s.status, s.starts, s.unexpectedMethod)
	}
}

type fakeCodexAppOwner struct {
	home, workDir, threadID, ownerID string
	listener                         net.Listener
	closed                           chan struct{}
	started                          chan struct{}

	mu                                               sync.Mutex
	status, cwd, snapshotID, historyKind, lastInput  string
	turns                                            map[string]any
	starts, snapshots, followsFalse                  int
	validStart, loseStartResponse, holdStartResponse bool
	unexpectedMethod                                 string
}

func newFakeCodexAppOwner(t *testing.T) *fakeCodexAppOwner {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "cc-app-")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, "ipc"), 0o700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", filepath.Join(home, "ipc", "ipc.sock"))
	if err != nil {
		t.Fatal(err)
	}
	workDir := t.TempDir()
	s := &fakeCodexAppOwner{
		home: home, workDir: workDir, cwd: workDir, threadID: "synthetic-app-thread", ownerID: "synthetic-app-owner",
		snapshotID: "synthetic-app-thread", status: "idle", historyKind: "canonical", turns: map[string]any{},
		listener: listener, closed: make(chan struct{}, 32), started: make(chan struct{}, 1),
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go s.handle(conn)
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		_ = os.RemoveAll(home)
	})
	return s
}

func (s *fakeCodexAppOwner) agent() *Agent {
	return &Agent{workDir: s.workDir, codexHome: s.home, cliBin: "/forbidden-background-resume"}
}

func (s *fakeCodexAppOwner) waitClosed(t *testing.T) {
	t.Helper()
	select {
	case <-s.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("short-lived App follower connection was not closed")
	}
}

func (s *fakeCodexAppOwner) handle(conn net.Conn) {
	defer func() { _ = conn.Close(); s.closed <- struct{}{} }()
	for {
		message, err := readFakeCodexDesktopIPCMessage(conn)
		if err != nil {
			return
		}
		response := func(result any, owner string) {
			writeFakeCodexDesktopIPCMessage(conn, map[string]any{
				"type": "response", "requestId": message.RequestID, "resultType": "success",
				"method": message.Method, "handledByClientId": owner, "result": result,
			})
		}
		switch message.Method {
		case "initialize":
			response(map[string]any{"clientId": "synthetic-follower"}, "synthetic-follower")
		case "thread-owner-discovery":
			response(map[string]any{}, s.ownerID)
		case "thread-stream-following-changed":
			var params struct {
				ConversationID string `json:"conversationId"`
				Following      bool   `json:"following"`
			}
			_ = json.Unmarshal(message.Params, &params)
			s.mu.Lock()
			if !params.Following {
				s.followsFalse++
				s.mu.Unlock()
				continue
			}
			s.snapshots++
			state := map[string]any{
				"id": s.snapshotID, "cwd": s.cwd, "threadRuntimeStatus": map[string]any{"type": s.status}, "turns": []any{},
				"turnHistory": map[string]any{"kind": s.historyKind, "history": map[string]any{"entitiesByKey": s.turns}},
			}
			// Encode under the fixture mutex because turns may be changed by the
			// next test operation immediately after the snapshot is received.
			payload, _ := json.Marshal(state)
			s.mu.Unlock()
			writeFakeCodexDesktopIPCMessage(conn, map[string]any{
				"type": "broadcast", "method": "thread-stream-state-changed", "sourceClientId": s.ownerID,
				"params": map[string]any{"conversationId": params.ConversationID, "hostId": "local",
					"change": map[string]any{"type": "snapshot", "revision": 1, "conversationState": json.RawMessage(payload)}},
			})
		case "thread-follower-start-turn":
			var params struct {
				ConversationID string `json:"conversationId"`
				TurnStart      struct {
					Request struct {
						ThreadID string           `json:"threadId"`
						Input    []map[string]any `json:"input"`
					} `json:"request"`
					Context struct {
						Inherit bool `json:"inheritThreadSettings"`
					} `json:"context"`
				} `json:"turnStart"`
			}
			_ = json.Unmarshal(message.Params, &params)
			s.mu.Lock()
			s.starts++
			s.status = "active"
			s.validStart = params.ConversationID == s.threadID && params.TurnStart.Request.ThreadID == s.threadID &&
				message.TargetClientID == s.ownerID && params.TurnStart.Context.Inherit && message.Version == codexDesktopIPCStartTurnVersion
			if len(params.TurnStart.Request.Input) == 1 {
				s.lastInput, _ = params.TurnStart.Request.Input[0]["text"].(string)
			}
			s.turns["app-turn-1"] = map[string]any{"turnId": "app-turn-1", "params": map[string]any{"input": params.TurnStart.Request.Input}}
			lose, hold := s.loseStartResponse, s.holdStartResponse
			s.mu.Unlock()
			select {
			case s.started <- struct{}{}:
			default:
			}
			if lose {
				return
			}
			if !hold {
				response(map[string]any{"result": map[string]any{"turn": map[string]any{"id": "app-turn-1"}}}, s.ownerID)
			}
		default:
			if message.Type != "client-discovery-response" {
				s.mu.Lock()
				s.unexpectedMethod = message.Method
				s.mu.Unlock()
			}
		}
	}
}
