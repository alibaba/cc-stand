package loopat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cc-stand/agent/runtime"
)

// collectUntilDone drains the session's events until a terminal result,
// returning the concatenated assistant text. Fails the test on timeout.
func collectUntilDone(t *testing.T, s *loopSession, timeout time.Duration) string {
	t.Helper()
	var text string
	deadline := time.After(timeout)
	for {
		select {
		case ev := <-s.Events():
			switch ev.Type {
			case agentruntime.EventText:
				text += ev.Content
			case agentruntime.EventResult:
				if ev.Done {
					return text
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for done (text so far: %q)", text)
			return text
		}
	}
}

func sse(w http.ResponseWriter, event, data string) {
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

// TestSend_UsesConfiguredPermissionMode verifies the session sends the
// configured permission mode (yolo) instead of the old hardcoded "default".
func TestSend_UsesConfiguredPermissionMode(t *testing.T) {
	gotMode := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/messages") {
			var m map[string]any
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &m)
			mode, _ := m["permission_mode"].(string)
			gotMode <- mode
			w.Header().Set("Content-Type", "text/event-stream")
			sse(w, "done", "{}")
		}
	}))
	defer srv.Close()

	s := newLoopSession(context.Background(), srv.URL, "tok", "loop1", "bypassPermissions", true)
	if err := s.Send("hello", nil, nil); err != nil {
		t.Fatalf("Send: %v", err)
	}
	collectUntilDone(t, s, 3*time.Second)

	select {
	case mode := <-gotMode:
		if mode != "bypassPermissions" {
			t.Fatalf("permission_mode = %q, want bypassPermissions", mode)
		}
	default:
		t.Fatal("messages endpoint was not called")
	}
}

// TestAutoResolve_Question answers an AskUserQuestion choice with the first
// option instead of surfacing it, so the loop never asks the user.
func TestAutoResolve_Question(t *testing.T) {
	choiceBody := make(chan map[string]any, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/choices/"):
			var m map[string]any
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &m)
			choiceBody <- m
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/messages"):
			w.Header().Set("Content-Type", "text/event-stream")
			sse(w, "requires_choice", `{"choice_id":"c1","kind":"question","payload":{"questions":[{"question":"Which env?","header":"env","options":[{"label":"prod"},{"label":"dev"}]}]}}`)
			sse(w, "done", "{}")
		}
	}))
	defer srv.Close()

	s := newLoopSession(context.Background(), srv.URL, "tok", "loop1", "bypassPermissions", true)
	if err := s.Send("go", nil, nil); err != nil {
		t.Fatalf("Send: %v", err)
	}
	collectUntilDone(t, s, 3*time.Second)

	select {
	case body := <-choiceBody:
		answers, ok := body["answers"].(map[string]any)
		if !ok {
			t.Fatalf("choice body has no answers: %v", body)
		}
		if answers["Which env?"] != "prod" {
			t.Fatalf("answer = %v, want first option prod", answers["Which env?"])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("question choice was not auto-answered")
	}
}

// TestAutoResolve_Permission allows a permission choice automatically.
func TestAutoResolve_Permission(t *testing.T) {
	choiceBody := make(chan map[string]any, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/choices/"):
			var m map[string]any
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &m)
			choiceBody <- m
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/messages"):
			w.Header().Set("Content-Type", "text/event-stream")
			sse(w, "requires_choice", `{"choice_id":"c9","kind":"permission","payload":{"tool":"Bash","title":"run rm"}}`)
			sse(w, "done", "{}")
		}
	}))
	defer srv.Close()

	s := newLoopSession(context.Background(), srv.URL, "tok", "loop1", "bypassPermissions", true)
	if err := s.Send("go", nil, nil); err != nil {
		t.Fatalf("Send: %v", err)
	}
	collectUntilDone(t, s, 3*time.Second)

	select {
	case body := <-choiceBody:
		if body["allow"] != true {
			t.Fatalf("permission choice = %v, want allow:true", body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("permission choice was not auto-allowed")
	}
}

// TestReconnect_AfterDrop recovers the result when the turn SSE drops before
// `done`: the session re-attaches to the loop event stream, reads the snapshot
// + remaining output, and still completes with the full text.
func TestReconnect_AfterDrop(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/messages"):
			// Stream partial text, then drop (return) without `done`.
			w.Header().Set("Content-Type", "text/event-stream")
			sse(w, "assistant_delta", `{"text":"Hello"}`)
		case strings.HasSuffix(r.URL.Path, "/events"):
			// Re-attach: snapshot carries the full text so far, then done.
			w.Header().Set("Content-Type", "text/event-stream")
			sse(w, "snapshot", `{"assistant_text_so_far":"Hello world"}`)
			sse(w, "done", "{}")
		case strings.HasSuffix(r.URL.Path, "/loop1"):
			// loopBusy check → turn still running.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"current_turn": map[string]any{"turn_id": "t1"},
			})
		}
	}))
	defer srv.Close()

	s := newLoopSession(context.Background(), srv.URL, "tok", "loop1", "bypassPermissions", true)
	if err := s.Send("go", nil, nil); err != nil {
		t.Fatalf("Send: %v", err)
	}
	text := collectUntilDone(t, s, 5*time.Second)
	if text != "Hello world" {
		t.Fatalf("recovered text = %q, want %q", text, "Hello world")
	}
}
