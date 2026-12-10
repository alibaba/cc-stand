package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// mockIncumbentServer is a fake incumbent cc-stand server: /api/health answers
// the liveness probe and /api/status supplies the version banner.
func mockIncumbentServer(t *testing.T, app, version string, pid int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/health":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"pid": pid})
		case "/api/status":
			_ = json.NewEncoder(w).Encode(map[string]any{"app": app, "version": version, "pid": pid})
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestProbeHandoffIncumbentHealthy(t *testing.T) {
	ts := mockIncumbentServer(t, "cc-stand", "v2.4.0", 4242)
	defer ts.Close()

	got := probeHandoffIncumbent(ts.Listener.Addr().String(), 2*time.Second)
	if !got.Healthy {
		t.Fatalf("probe = %+v, want Healthy=true for a live cc-stand incumbent", got)
	}
	if !strings.Contains(got.Banner, "cc-stand v2.4.0") || !strings.Contains(got.Banner, "4242") {
		t.Fatalf("probe banner = %q, want cc-stand v2.4.0 with pid 4242", got.Banner)
	}
}

func TestProbeHandoffIncumbentUnhealthy(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "wedged", http.StatusInternalServerError)
	}))
	defer ts.Close()

	if got := probeHandoffIncumbent(ts.Listener.Addr().String(), 2*time.Second); got.Healthy {
		t.Fatalf("probe = %+v, want Healthy=false when /api/health returns 500", got)
	}
}

func TestProbeHandoffIncumbentUnreachable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	if got := probeHandoffIncumbent(addr, 200*time.Millisecond); got.Healthy {
		t.Fatalf("probe = %+v, want Healthy=false for an unreachable address", got)
	}
}

func TestWaitForPortHandoffTakesOverRealPort(t *testing.T) {
	// A real listener plays the incumbent: binds stay EADDRINUSE until it
	// closes (the "old instance finally exits" moment), then the wait must
	// take the same address over.
	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := blocker.Addr().String()

	go func() {
		time.Sleep(20 * time.Millisecond)
		_ = blocker.Close()
	}()

	opts := defaultHandoffOptions(5 * time.Second)
	opts.InitialBackoff = 5 * time.Millisecond
	opts.MaxBackoff = 10 * time.Millisecond
	opts.Probe = func(string, time.Duration) incumbentProbe { return incumbentProbe{} }

	ln, err := waitForPortHandoff(context.Background(), addr, opts)
	if err != nil {
		t.Fatalf("waitForPortHandoff: %v, want takeover after the incumbent released %s", err, addr)
	}
	defer ln.Close()
	if got := ln.Addr().String(); got != addr {
		t.Fatalf("takeover listener bound %s, want the incumbent address %s", got, addr)
	}
}

func TestWaitForPortHandoffReprobesBeforeEachRetry(t *testing.T) {
	var probes int
	opts := handoffOptions{
		InitialBackoff: time.Millisecond,
		MaxBackoff:     time.Millisecond,
		TotalWait:      time.Second,
		ProbeTimeout:   time.Millisecond,
		Probe: func(string, time.Duration) incumbentProbe {
			probes++
			return incumbentProbe{Healthy: probes == 1, Banner: "cc-stand v2.4.0 (pid 1)"}
		},
	}
	var listens int
	opts.Listen = func(string) (net.Listener, error) {
		listens++
		if listens < 3 {
			return nil, errors.New("address already in use")
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		return ln, err
	}

	ln, err := waitForPortHandoff(context.Background(), "127.0.0.1:0", opts)
	if err != nil {
		t.Fatalf("waitForPortHandoff: %v", err)
	}
	defer ln.Close()
	if probes < 3 {
		t.Fatalf("probes = %d, want the incumbent re-probed before every bind retry", probes)
	}
}

func TestWaitForPortHandoffTimesOutWhenAddressStaysHeld(t *testing.T) {
	opts := handoffOptions{
		InitialBackoff: 5 * time.Millisecond,
		MaxBackoff:     5 * time.Millisecond,
		TotalWait:      20 * time.Millisecond,
		ProbeTimeout:   time.Millisecond,
		Probe:          func(string, time.Duration) incumbentProbe { return incumbentProbe{Healthy: true} },
		Listen:         func(string) (net.Listener, error) { return nil, errors.New("address already in use") },
	}

	_, err := waitForPortHandoff(context.Background(), "127.0.0.1:0", opts)
	if !errors.Is(err, errHandoffTimeout) {
		t.Fatalf("waitForPortHandoff error = %v, want errHandoffTimeout (rc=3 path)", err)
	}
}

func TestWaitForPortHandoffHonoursCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	opts := handoffOptions{
		InitialBackoff: time.Second,
		MaxBackoff:     time.Second,
		TotalWait:      time.Minute,
		ProbeTimeout:   time.Millisecond,
		Probe:          func(string, time.Duration) incumbentProbe { return incumbentProbe{} },
		Listen:         func(string) (net.Listener, error) { return nil, errors.New("address already in use") },
	}

	start := time.Now()
	_, err := waitForPortHandoff(ctx, "127.0.0.1:0", opts)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("waitForPortHandoff error = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("cancelled wait took %s, want immediate return", elapsed)
	}
}
