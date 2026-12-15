package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
)

// TestStatusJSONDistinguishesUnavailableFromNegative is the JSON-face twin of
// TestDWSStatusLineDistinguishesUnavailableFromNegative. The text face was fixed
// first, but the callers named in that commit message — scripts and other agents —
// read `status --json`, and that branch kept emitting the zero-valued structs:
// `installed:false`/`authenticated:false`/`schedule_enabled:false`/`total:0` and
// `inbox_count:0`, i.e. "the server did not answer" rendered as four negative
// facts. Each block now carries its fetch error as a sibling field, and `null`
// means the payload is trustworthy.
func TestStatusJSONDistinguishesUnavailableFromNegative(t *testing.T) {
	t.Run("failed fetches are reported, not rendered as negatives", func(t *testing.T) {
		// /api/status must succeed: it is the command's fatal precondition. Every
		// other block 500s, which is the shape the text face already handled.
		mux := http.NewServeMux()
		mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"version": "v2.6.3", "pid": 4242})
		})
		for _, path := range []string{"/api/daemon/status", "/api/dws/status", "/api/schedules/status", "/api/inbox"} {
			mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, `{"error":"backend unavailable"}`, http.StatusInternalServerError)
			})
		}
		out := runStatusJSON(t, mux)

		for _, key := range []string{"daemon_error", "dws_error", "schedule_error", "inbox_error"} {
			value, present := out[key]
			if !present {
				t.Fatalf("%s is absent; a failed fetch must be visible in the JSON face", key)
			}
			if value == nil {
				t.Fatalf("%s = null, want the fetch failure", key)
			}
			text, ok := value.(string)
			if !ok || !strings.Contains(text, "500") {
				t.Fatalf("%s = %#v, want a string naming the HTTP failure", key, value)
			}
		}
		// The negative-looking zero values are still there (the shape is additive,
		// so existing consumers keep working); the point is they are no longer the
		// only thing a caller can read.
		dws, ok := out["dws"].(map[string]any)
		if !ok {
			t.Fatalf("dws = %#v, want the response object", out["dws"])
		}
		if dws["installed"] != false || dws["authenticated"] != false {
			t.Fatalf("dws = %#v, want the zero-valued block alongside dws_error", dws)
		}
		if out["inbox_count"] != float64(0) {
			t.Fatalf("inbox_count = %#v, want 0 alongside inbox_error", out["inbox_count"])
		}
	})

	t.Run("healthy fetches report null errors", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"version": "v2.6.3", "pid": 4242})
		})
		mux.HandleFunc("/api/daemon/status", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"running": true, "pid": 4242})
		})
		mux.HandleFunc("/api/dws/status", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(bridge.DWSStatusResponse{
				Installed: true, Authenticated: true, VersionOK: true, SelfOK: true,
			})
		})
		mux.HandleFunc("/api/schedules/status", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(bridge.ScheduleStatus{ScheduleEnabled: true, ActiveJobs: 1, Total: 2})
		})
		mux.HandleFunc("/api/inbox", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode([]bridge.InboxItem{{ID: "item-1", Status: bridge.StatusProcessing}})
		})
		out := runStatusJSON(t, mux)

		for _, key := range []string{"daemon_error", "dws_error", "schedule_error", "inbox_error"} {
			if value, present := out[key]; !present || value != nil {
				t.Fatalf("%s = %#v (present %v), want null when the data is trustworthy", key, value, present)
			}
		}
		if out["inbox_count"] != float64(1) {
			t.Fatalf("inbox_count = %#v, want 1", out["inbox_count"])
		}
		dws := out["dws"].(map[string]any)
		if dws["installed"] != true || dws["authenticated"] != true {
			t.Fatalf("dws = %#v, want the fetched block", dws)
		}
	})
}

// TestStatusTextFaceMarksUnreachableInbox keeps the text face symmetric: a failed
// inbox fetch used to print a bare `inbox: 0 item(s)`, which reads as "nothing
// pending" — the same defect class the dws/schedule lines were fixed for.
func TestStatusTextFaceMarksUnreachableInbox(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"version": "v2.6.3", "pid": 4242})
	})
	mux.HandleFunc("/api/daemon/status", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"running": true, "pid": 4242})
	})
	mux.HandleFunc("/api/dws/status", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(bridge.DWSStatusResponse{Installed: true, Authenticated: true, VersionOK: true, SelfOK: true})
	})
	mux.HandleFunc("/api/schedules/status", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(bridge.ScheduleStatus{ScheduleEnabled: true})
	})
	mux.HandleFunc("/api/inbox", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"store busy"}`, http.StatusInternalServerError)
	})

	text := runStatusText(t, mux)
	inboxLine := ""
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "inbox:") {
			inboxLine = line
		}
	}
	if inboxLine == "" {
		t.Fatalf("no inbox line in output:\n%s", text)
	}
	if !strings.Contains(inboxLine, "unknown") || !strings.Contains(inboxLine, "无法读取 inbox") {
		t.Fatalf("inbox line = %q, want it to say the count is unknown and why", inboxLine)
	}
}

// runStatusJSON runs `cc-stand status --json` against a fake server and decodes
// stdout. The command is exercised as a whole on purpose: a pure-function test of
// the payload builder cannot catch the branch that forgets to pass the error in,
// which is the defect this pins.
func runStatusJSON(t *testing.T, handler http.Handler) map[string]any {
	t.Helper()
	stdout := runStatusAgainst(t, handler, "--json")
	var out map[string]any
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("status --json did not emit JSON: %v\noutput: %.400s", err, stdout)
	}
	return out
}

func runStatusText(t *testing.T, handler http.Handler) string {
	t.Helper()
	return runStatusAgainst(t, handler)
}

func runStatusAgainst(t *testing.T, handler http.Handler, extraArgs ...string) string {
	t.Helper()
	srv := httptest.NewServer(handler)
	defer srv.Close()

	dir := t.TempDir()
	cfg := dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{
			DataDir:        dir,
			ServerAddr:     srv.URL,
			ListenInterval: time.Second,
		},
		Agents: map[string]dingconfig.AgentConfig{},
	}
	cfg.ApplyDefaults()
	cfg.Runtime.ServerAddr = srv.URL
	configPath := dir + "/config.yaml"
	if err := dingconfig.Save(configPath, &cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
	// serverBaseAddr prefers CC_STAND_ADDR over the config; pin both so the test
	// never dials a developer's real server.
	t.Setenv(serverAddrEnv, srv.URL)
	if _, ok := os.LookupEnv(serverAddrEnv); !ok {
		t.Fatal("test harness must control CC_STAND_ADDR")
	}

	args := append([]string{"--config", configPath}, extraArgs...)
	return captureStdout(t, func() { runStatusCmd(args) })
}
