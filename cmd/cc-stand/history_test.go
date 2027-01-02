package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/alibaba/cc-stand/bridge"
)

// A real CLI invocation starts in a fresh process. The package tests share
// a cached Proxy capability, so restoring environment variables alone cannot
// isolate a manual/Execution caller from an earlier Proxy fixture.
func resetHistoryTestCaller(t *testing.T) {
	t.Helper()
	resetMissionTestCapability(t)
	for _, key := range []string{bridge.ProxySubscriptionEnv, bridge.ProxyTurnCapabilityEnv, bridge.OwnerControlTokenEnv, bridge.ExecSubscriptionEnv, bridge.ExecIDEnv, bridge.ExecItemEnv, bridge.ExecHistoryCapabilityEnv} {
		t.Setenv(key, "")
	}
}

func TestHistoryJSONLCLIStreamsPagesAndReportsGaps(t *testing.T) {
	for _, tc := range []struct {
		name                string
		args                []string
		partial             bool
		wantCode, wantPages int
	}{
		{"one page", nil, false, 3, 1},
		{"complete", []string{"--all-pages"}, false, 0, 2},
		{"gap", []string{"--all-pages"}, true, 3, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetHistoryTestCaller(t)
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Sub       string   `json:"subscription_id"`
					Format    string   `json:"format"`
					Also      []string `json:"also"`
					Cursor    string   `json:"cursor"`
					LocalOnly bool     `json:"local_only"`
				}
				n := calls.Add(1)
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || r.URL.Path != "/api/internal/history/query" || req.Sub != "a" || len(req.Also) != 1 || req.Also[0] != "b" || !req.LocalOnly || req.Format != "jsonl" || n > 2 || n == 2 && req.Cursor != "next" {
					t.Errorf("bad request for page %d", n)
					w.WriteHeader(400)
					return
				}
				page := bridge.HistoryPage{Format: "jsonl", Status: "complete", Records: []bridge.HistoryRecord{{MessageID: "row", Text: "synthetic\nsecond line"}}}
				if n == 1 {
					page.Truncated = true
					page.Next = "next"
				}
				if tc.partial {
					page.Status = "partial"
				}
				_ = json.NewEncoder(w).Encode(page)
			}))
			defer srv.Close()
			t.Setenv("CC_STAND_ADDR", srv.URL)
			var out, diag bytes.Buffer
			args := append([]string{"a", "--also", "b", "--format", "jsonl", "--limit", "1", "--local-only"}, tc.args...)
			exit := historyCommand(t.Context(), args, &out, &diag)
			if exit != tc.wantCode || int(calls.Load()) != tc.wantPages || bytes.Count(out.Bytes(), []byte{10}) != tc.wantPages {
				t.Fatalf("exit=%d calls=%d bytes=%d", exit, calls.Load(), out.Len())
			}
			for _, row := range strings.Split(strings.TrimSpace(out.String()), "\n") {
				var record bridge.HistoryRecord
				if json.Unmarshal([]byte(row), &record) != nil || record.Text != "synthetic\nsecond line" {
					t.Fatal("not one JSON object per line")
				}
			}
			var status bridge.HistoryPage
			if err := json.Unmarshal(diag.Bytes(), &status); err != nil || strings.Contains(diag.String(), "synthetic") || len(status.Records) != 0 || status.Truncated != (tc.wantPages == 1) {
				t.Fatal("invalid coverage summary", err)
			}
		})
	}
}

func TestHistoryJSONLCLIBindingAndCancellation(t *testing.T) {
	resetHistoryTestCaller(t)
	t.Setenv(bridge.ExecItemEnv, "item")
	t.Setenv(bridge.ExecIDEnv, "exec")
	t.Setenv(bridge.ExecSubscriptionEnv, "bound")
	t.Setenv(bridge.ExecHistoryCapabilityEnv, "synthetic-read-grant")
	t.Setenv(bridge.OwnerControlTokenEnv, strings.Repeat("z", 32))
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get(bridge.HistoryExecIDHeader) != "exec" || r.Header.Get(bridge.HistoryExecItemHeader) != "item" || r.Header.Get(bridge.HistoryExecCapabilityHeader) != "synthetic-read-grant" || r.Header.Get(bridge.OwnerControlTokenHeader) != "" {
			t.Error("execution authority mismatch")
		}
		w.WriteHeader(403)
	}))
	defer srv.Close()
	t.Setenv("CC_STAND_ADDR", srv.URL)
	for step, sub := range []string{"other", "bound"} {
		var out, diag bytes.Buffer
		if exit := historyCommand(t.Context(), []string{sub, "--format", "jsonl"}, &out, &diag); exit != 1 || out.Len() != 0 {
			t.Fatalf("unexpected status %d", exit)
		}
		if calls.Load() != int32(step) {
			t.Fatalf("after step %d got %d requests, want %d", step, calls.Load(), step)
		}
	}
	t.Setenv(bridge.ExecHistoryCapabilityEnv, "")
	if historyCommand(t.Context(), []string{"bound", "--format", "jsonl"}, &bytes.Buffer{}, &bytes.Buffer{}) != 1 {
		t.Fatal("execution without a grant did not fail closed")
	}
	if calls.Load() != 1 {
		t.Fatal("cross-scope or credential-free request reached server")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := doAPIRequestContext(ctx, apiHTTPClient, os.Getenv("CC_STAND_CONFIG"), http.MethodPost, "/api/internal/history", nil, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation lost", err)
	}
}

func TestHistoryExecutionGrantIsNeverRedirected(t *testing.T) {
	resetHistoryTestCaller(t)
	t.Setenv(bridge.ExecItemEnv, "test-item")
	t.Setenv(bridge.ExecIDEnv, "test-exec")
	t.Setenv(bridge.ExecSubscriptionEnv, "bound")
	t.Setenv(bridge.ExecHistoryCapabilityEnv, "synthetic-read-grant")
	var first, redirects atomic.Int32
	dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirects.Add(1)
		w.WriteHeader(403)
	}))
	defer dest.Close()
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		first.Add(1)
		http.Redirect(w, r, dest.URL, http.StatusTemporaryRedirect)
	}))
	defer src.Close()
	t.Setenv("CC_STAND_ADDR", src.URL)
	var out, diag bytes.Buffer
	if code := historyCommand(t.Context(), []string{"bound", "--format", "jsonl"}, &out, &diag); code != 1 || first.Load() != 1 || redirects.Load() != 0 || strings.Contains(diag.String(), "synthetic-read-grant") || out.Len() != 0 {
		t.Fatalf("redirect was followed or returned sensitive data: status %d requests %d", code, redirects.Load())
	}
}
