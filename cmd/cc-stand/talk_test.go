package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/bridge"
)

func setupTalkCLI(t *testing.T, addr string) {
	t.Helper()
	for _, key := range []string{"CODEX_THREAD_ID", "CC_STAND_EXEC_ID", bridge.ProxySubscriptionEnv, bridge.ProxyTurnCapabilityEnv} {
		t.Setenv(key, "")
	}
	t.Setenv(serverAddrEnv, addr)
}

func TestTalkCLIStartBindsExactOriginAndPreservesBody(t *testing.T) {
	const body = "  第一行\n第二行\r\n\n"
	var got bridge.TalkStartRequest
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodPost || r.URL.Path != "/api/talk/start" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"talk_id":"talk-1","listen_status":"opening","send_status":"pending_approval"}`)
	}))
	defer server.Close()
	setupTalkCLI(t, server.URL)
	args := []string{"start", "--to", "peer-1", "--profile", "org-1", "--agent", "codex", "--session", "original-thread", "--cwd", "/synthetic/project", "--request-id", "start-1", "--ttl", "2h", "--stdin", "--json"}
	var out, diagnostics bytes.Buffer
	if code := runTalkCommand(args, strings.NewReader(body), &out, &diagnostics); code != 0 {
		t.Fatalf("exit %d: %s", code, diagnostics.String())
	}
	if calls != 1 || got.TargetOpenID != "peer-1" || got.Profile != "org-1" || got.RequestID != "start-1" || got.Body != body || got.TTLSeconds != 7200 {
		t.Fatalf("request = %#v, calls = %d", got, calls)
	}
	if got.Origin != (bridge.TalkOrigin{AgentType: "codex", SessionID: "original-thread", WorkDir: "/synthetic/project"}) {
		t.Fatalf("origin = %#v", got.Origin)
	}
	if !strings.Contains(out.String(), `"send_status":"pending_approval"`) || strings.Contains(out.String(), "sent") || diagnostics.Len() != 0 {
		t.Fatalf("stdout = %q; stderr = %q", out.String(), diagnostics.String())
	}
}

func TestTalkCLIRoutesTrailingFlagsAndCurrentAppOrigin(t *testing.T) {
	for _, tc := range []struct {
		name, method, path string
		args               []string
	}{
		{"send", http.MethodPost, "/api/talk/talk-1/send", []string{"send", "talk-1", "--request-id", "send-1", "--stdin", "--json"}},
		{"close", http.MethodPost, "/api/talk/talk-1/close", []string{"close", "talk-1", "--after", "event-2", "--request-id", "close-1", "--reason", "completed", "--json"}},
		{"status", http.MethodGet, "/api/talk/talk-1", []string{"status", "talk-1", "--json"}},
		{"list", http.MethodGet, "/api/talk", []string{"list", "--json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != tc.method || r.URL.Path != tc.path {
					t.Errorf("request = %s %s", r.Method, r.URL.Path)
				}
				if r.Method == http.MethodPost {
					var request struct {
						RequestID string            `json:"request_id"`
						Body      string            `json:"body"`
						After     string            `json:"after"`
						Origin    bridge.TalkOrigin `json:"origin"`
					}
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
						t.Error(err)
					}
					cwd, err := os.Getwd()
					if err != nil {
						t.Error(err)
					}
					if request.Origin != (bridge.TalkOrigin{AgentType: "codex", SessionID: "app-thread", WorkDir: cwd}) || request.RequestID == "" {
						t.Errorf("origin = %#v, request ID = %q", request.Origin, request.RequestID)
					}
					if tc.name == "send" && request.Body != "正文\n" || tc.name == "close" && request.After != "event-2" {
						t.Errorf("request = %#v", request)
					}
				}
				if tc.name == "list" {
					io.WriteString(w, `[]`)
				} else {
					io.WriteString(w, `{"talk_id":"talk-1"}`)
				}
			}))
			defer server.Close()
			setupTalkCLI(t, server.URL)
			t.Setenv("CODEX_THREAD_ID", "app-thread")
			var out, diagnostics bytes.Buffer
			if code := runTalkCommand(tc.args, strings.NewReader("正文\n"), &out, &diagnostics); code != 0 || calls != 1 || !json.Valid(out.Bytes()) {
				t.Fatalf("exit = %d, calls = %d, stdout = %q, stderr = %q", code, calls, out.String(), diagnostics.String())
			}
		})
	}
}

func TestTalkCLIMutationsRejectBridgeContexts(t *testing.T) {
	for _, key := range []string{"CC_STAND_EXEC_ID", bridge.ProxySubscriptionEnv, bridge.ProxyTurnCapabilityEnv} {
		for _, op := range []string{"start", "send", "close"} {
			t.Run(key+"/"+op, func(t *testing.T) {
				setupTalkCLI(t, "http://127.0.0.1:1")
				t.Setenv(key, "bridge-context")
				t.Setenv("CODEX_THREAD_ID", "original-thread")
				args := []string{op}
				if op != "start" {
					args = append(args, "talk-1")
				}
				args = append(args, "--request-id", "request-1")
				var out, diagnostics bytes.Buffer
				if code := runTalkCommand(args, strings.NewReader("body"), &out, &diagnostics); code == 0 || out.Len() != 0 || !strings.Contains(diagnostics.String(), "Proxy 和 Execution") {
					t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), diagnostics.String())
				}
			})
		}
	}
}

func TestTalkCLIRejectsInvalidRequestsBeforeServer(t *testing.T) {
	base := []string{"start", "--to", "peer", "--profile", "org", "--session", "thread", "--request-id", "request", "--stdin"}
	for _, tc := range []struct {
		name, body, contains string
		args                 []string
	}{
		{"no-origin", "message", "--session", []string{"send", "talk-1", "--request-id", "send", "--stdin"}},
		{"no-request-id", "message", "--request-id", []string{"send", "talk-1", "--session", "thread", "--stdin"}},
		{"extra-position", "message", "用法", append(append([]string{}, base...), "extra")},
		{"extra-status", "", "用法", []string{"status", "talk-1", "extra", "--json"}},
		{"body-position", "message", "用法", []string{"send", "talk-1", "message", "--session", "thread", "--request-id", "send"}},
		{"no-stdin", "message", "--stdin", []string{"send", "talk-1", "--session", "thread", "--request-id", "send"}},
		{"empty-body", " \r\n", "消息正文", base},
		{"large-body", strings.Repeat("x", talkCLITextLimit+1), "消息正文", base},
		{"ttl-zero", "message", "--ttl", append(append([]string{}, base...), "--ttl", "0s")},
		{"ttl-fraction", "message", "--ttl", append(append([]string{}, base...), "--ttl", "1ms")},
		{"missing-profile", "message", "--profile", []string{"start", "--to", "peer", "--session", "thread", "--request-id", "start", "--stdin"}},
		{"missing-close-watermark", "", "--after", []string{"close", "talk-1", "--session", "thread", "--request-id", "close"}},
		{"unknown-flag", "", "flag provided", []string{"status", "talk-1", "--jsonn"}},
		{"id-with-slash", "", "talk-id", []string{"status", "talk/bad"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupTalkCLI(t, "http://127.0.0.1:1")
			var out, diagnostics bytes.Buffer
			if code := runTalkCommand(tc.args, strings.NewReader(tc.body), &out, &diagnostics); code == 0 || out.Len() != 0 || !strings.Contains(diagnostics.String(), tc.contains) {
				t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), diagnostics.String())
			}
		})
	}
}

func TestTalkCLIErrorsDoNotPrintSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"error":"stale_close"}`)
	}))
	defer server.Close()
	setupTalkCLI(t, server.URL)
	t.Setenv("CODEX_THREAD_ID", "original-thread")
	var out, diagnostics bytes.Buffer
	args := []string{"close", "talk-1", "--after", "event-1", "--request-id", "close-1"}
	if code := runTalkCommand(args, nil, &out, &diagnostics); code == 0 || out.Len() != 0 || !strings.Contains(diagnostics.String(), "stale_close") {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), diagnostics.String())
	}
}

func TestTalkCLIHelpAndReadOnlyCommandsDoNotRequireOrigin(t *testing.T) {
	setupTalkCLI(t, "http://127.0.0.1:1")
	for _, args := range [][]string{{"--help"}, {"start", "--help"}, {"status", "talk-1", "--help"}} {
		var out, diagnostics bytes.Buffer
		if code := runTalkCommand(args, nil, &out, &diagnostics); code != 0 || out.Len() != 0 || !strings.Contains(diagnostics.String(), "用法") {
			t.Fatalf("args %v: exit = %d, stdout = %q, stderr = %q", args, code, out.String(), diagnostics.String())
		}
	}
}

func TestTalkCLIRejectsRemoteServer(t *testing.T) {
	setupTalkCLI(t, "https://example.invalid")
	var out, diagnostics bytes.Buffer
	if code := runTalkCommand([]string{"list"}, nil, &out, &diagnostics); code == 0 || out.Len() != 0 || !strings.Contains(diagnostics.String(), "本机") {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), diagnostics.String())
	}
}

type talkCLIErrorReader struct{}

func (talkCLIErrorReader) Read([]byte) (int, error) { return 0, errors.New("fixture read failure") }

func TestTalkCLIInputReadFailure(t *testing.T) {
	setupTalkCLI(t, "http://127.0.0.1:1")
	t.Setenv("CODEX_THREAD_ID", "original-thread")
	var out, diagnostics bytes.Buffer
	args := []string{"send", "talk-1", "--request-id", "send-1", "--stdin"}
	if code := runTalkCommand(args, talkCLIErrorReader{}, &out, &diagnostics); code == 0 || out.Len() != 0 || !strings.Contains(diagnostics.String(), "读取消息正文失败") {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), diagnostics.String())
	}
}
