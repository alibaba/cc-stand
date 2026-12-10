package a2a

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// stubExecutor returns a canned reply or error.
type stubExecutor struct {
	reply string
	err   error
	gotIn string
}

func (s *stubExecutor) Execute(_ context.Context, userText string) (string, error) {
	s.gotIn = userText
	return s.reply, s.err
}

// newTestServer mounts an a2a.Server on an httptest server and returns the
// JSON-RPC endpoint URL plus the card URL.
func newTestServer(t *testing.T, ex Executor) (endpoint, cardURL string, close func()) {
	t.Helper()
	mux := http.NewServeMux()
	srv := NewServer(AgentCard{Name: "test", Description: "d", Version: "1.0.0"}, ex)
	ts := httptest.NewServer(mux)
	srv.card.URL = ts.URL + "/a2a"
	mux.HandleFunc("/a2a", srv.HandleRPC)
	mux.HandleFunc("/a2a/agent-card.json", srv.HandleAgentCard)
	mux.HandleFunc(AgentCardPath, srv.HandleAgentCard)
	return ts.URL + "/a2a", ts.URL + "/a2a/agent-card.json", ts.Close
}

func TestSendMessageRoundTrip(t *testing.T) {
	ex := &stubExecutor{reply: "你好，我是后端 Agent 的回复"}
	endpoint, _, done := newTestServer(t, ex)
	defer done()

	client := NewClient(endpoint, "")
	got, err := client.SendMessage(context.Background(), "帮我做个测试")
	if err != nil {
		t.Fatalf("SendMessage error: %v", err)
	}
	if got != ex.reply {
		t.Errorf("reply = %q, want %q", got, ex.reply)
	}
	if ex.gotIn != "帮我做个测试" {
		t.Errorf("executor got %q, want %q", ex.gotIn, "帮我做个测试")
	}
}

func TestExecutorErrorBecomesFailedTask(t *testing.T) {
	ex := &stubExecutor{err: errors.New("backend unavailable")}
	endpoint, _, done := newTestServer(t, ex)
	defer done()

	client := NewClient(endpoint, "")
	_, err := client.SendMessage(context.Background(), "x")
	if err == nil {
		t.Fatal("expected error from failed task")
	}
	if !strings.Contains(err.Error(), "backend unavailable") {
		t.Errorf("error %q should mention underlying failure", err)
	}
}

func TestAgentCardDiscovery(t *testing.T) {
	ex := &stubExecutor{reply: "ok"}
	endpoint, cardURL, done := newTestServer(t, ex)
	defer done()

	client := NewClient(endpoint, "")
	card, err := client.GetAgentCard(context.Background(), cardURL)
	if err != nil {
		t.Fatalf("GetAgentCard error: %v", err)
	}
	if card.Name != "test" {
		t.Errorf("card.Name = %q, want test", card.Name)
	}
	if card.ProtocolVersion == "" {
		t.Error("card.ProtocolVersion should be defaulted")
	}
	if len(card.DefaultInputModes) == 0 || len(card.DefaultOutputModes) == 0 {
		t.Error("card input/output modes should be defaulted")
	}
}

func TestMethodNotFound(t *testing.T) {
	ex := &stubExecutor{}
	srv := NewServer(AgentCard{Name: "t", Version: "1"}, ex)
	rec := httptest.NewRecorder()
	body := strings.NewReader(`{"jsonrpc":"2.0","id":"1","method":"tasks/cancel","params":{}}`)
	req := httptest.NewRequest(http.MethodPost, "/a2a", body)
	srv.HandleRPC(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d, want 200 (JSON-RPC errors ride in the body)", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "method not found") {
		t.Errorf("body %q should contain method-not-found error", rec.Body.String())
	}
}

func TestEmptyMessageRejected(t *testing.T) {
	ex := &stubExecutor{}
	srv := NewServer(AgentCard{Name: "t", Version: "1"}, ex)
	rec := httptest.NewRecorder()
	body := strings.NewReader(`{"jsonrpc":"2.0","id":"1","method":"message/send","params":{"message":{"role":"user","parts":[]}}}`)
	req := httptest.NewRequest(http.MethodPost, "/a2a", body)
	srv.HandleRPC(rec, req)

	if !strings.Contains(rec.Body.String(), "no text part") {
		t.Errorf("body %q should reject empty message", rec.Body.String())
	}
	if ex.gotIn != "" {
		t.Error("executor should not run for empty message")
	}
}

func TestMessageTextConcatenation(t *testing.T) {
	m := Message{Parts: []Part{TextPart("a"), {Kind: "data"}, TextPart("b")}}
	if got := m.Text(); got != "ab" {
		t.Errorf("Text() = %q, want ab", got)
	}
}
