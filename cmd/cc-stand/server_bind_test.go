package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestSubscriptionCleanupRestartPreservesRuntimePathsAndDaemonState(t *testing.T) {
	for _, resume := range []bool{false, true} {
		args := subscriptionCleanupRestartArgs("/synthetic/config file.yaml", "/synthetic/data dir", "127.0.0.1:18420", "", "", resume)
		expected := []string{"server", "--config", "/synthetic/config file.yaml", "--data-dir", "/synthetic/data dir", "--addr", "127.0.0.1:18420"}
		if resume {
			expected = append(expected, "--start-daemon")
		}
		if !slices.Equal(args, expected) {
			t.Fatalf("resume=%v args=%q", resume, args)
		}
	}
}

func TestSubscriptionCleanupRestartPreservesShareListener(t *testing.T) {
	for _, publicURL := range []string{"", "https://forms.example.org"} {
		addr := "192.168.1.20:8431"
		if publicURL != "" {
			addr = "127.0.0.1:8431"
		}
		args := subscriptionCleanupRestartArgs("config", "data", "127.0.0.1:18420", addr, publicURL, false)
		want := []string{"--share-addr", addr}
		if publicURL != "" {
			want = append(want, "--share-url", publicURL)
		}
		if !slices.Equal(args[7:], want) {
			t.Fatalf("未保留分享配置：%q", args)
		}
	}
}

// TestProbeExistingServerReportsIncumbent covers the bind-failure recovery
// path from issue #692878: when the listen address is already held by a live
// cc-stand server, the probe must surface its version/pid so the operator (or
// supervisor log) explains the EADDRINUSE instead of crash-looping.
func TestProbeExistingServerReportsIncumbent(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/status" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"app":     "cc-stand",
			"version": "v2.3.3",
			"pid":     4242,
		})
	}))
	defer ts.Close()

	addr := ts.Listener.Addr().String()
	got := probeExistingServer(addr)
	if !strings.Contains(got, "cc-stand v2.3.3") || !strings.Contains(got, "4242") {
		t.Fatalf("probeExistingServer(%q) = %q, want cc-stand v2.3.3 banner with pid 4242", addr, got)
	}
}

func TestProbeExistingServerRejectsForeignApp(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"app": "something-else", "version": "v9", "pid": 1})
	}))
	defer ts.Close()

	if got := probeExistingServer(ts.Listener.Addr().String()); got != "" {
		t.Fatalf("probeExistingServer = %q, want empty for a non cc-stand incumbent", got)
	}
}

func TestProbeExistingServerUnreachable(t *testing.T) {
	// Reserve and immediately release a port so nothing listens on it.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	if got := probeExistingServer(addr); got != "" {
		t.Fatalf("probeExistingServer = %q, want empty for an unreachable address", got)
	}
}
