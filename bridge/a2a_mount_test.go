package bridge

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestA2AMountDecision pins the rule that replaces "empty token means no auth":
// a token-less A2A endpoint is acceptable only while the server binds loopback.
// `a2aBearerGuard` returns the handler untouched when the token is empty, so
// without this decision an `a2a: {}` config on a server bound to 0.0.0.0 exposes
// JSON-RPC that can drive an agent turn — and a turn on a `send_policy: auto`
// subscription sends real messages.
func TestA2AMountDecision(t *testing.T) {
	cases := []struct {
		name       string
		serverAddr string
		token      string
		wantMount  bool
	}{
		{"token present, loopback", "127.0.0.1:8420", "secret", true},
		{"token present, public bind", "0.0.0.0:8420", "secret", true},
		{"no token, loopback v4", "127.0.0.1:8420", "", true},
		{"no token, loopback v6", "[::1]:8420", "", true},
		{"no token, localhost", "localhost:8420", "", true},
		{"no token, all interfaces", "0.0.0.0:8420", "", false},
		{"no token, empty host binds all", ":8420", "", false},
		{"no token, LAN address", "192.168.1.5:8420", "", false},
		{"no token, empty addr", "", "", false},
		{"whitespace-only token counts as absent", "0.0.0.0:8420", "   ", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mount, reason := a2aMountDecision(tc.serverAddr, tc.token)
			if mount != tc.wantMount {
				t.Fatalf("a2aMountDecision(%q, %q) = %v (%q), want mount=%v",
					tc.serverAddr, tc.token, mount, reason, tc.wantMount)
			}
			if reason == "" {
				t.Fatal("every verdict must carry a reason for the log line")
			}
			if tc.wantMount && tc.token == "" && !strings.Contains(reason, "local process") {
				t.Fatalf("reason = %q, a token-less mount must say who can reach it", reason)
			}
			if !tc.wantMount && !strings.Contains(reason, "auth_token") {
				t.Fatalf("reason = %q, a refusal must name the missing auth_token", reason)
			}
		})
	}
}

func TestIsLoopbackBindAddr(t *testing.T) {
	cases := map[string]bool{
		"127.0.0.1:8420":   true,
		"127.0.0.2:8420":   true, // the whole 127/8 block is loopback
		"[::1]:8420":       true,
		"localhost:8420":   true,
		"LOCALHOST:8420":   true,
		"127.0.0.1":        true, // bare host, no port
		":8420":            false,
		"":                 false,
		"0.0.0.0:8420":     false,
		"[::]:8420":        false,
		"192.168.1.5:8420": false,
		"example.com:8420": false,
	}
	for addr, want := range cases {
		if got := isLoopbackBindAddr(addr); got != want {
			t.Errorf("isLoopbackBindAddr(%q) = %v, want %v", addr, got, want)
		}
	}
}

// TestA2ABearerGuardEnforcesTokenWhenSet keeps the documented behaviour intact:
// with a token configured, the endpoint requires the exact Bearer value.
func TestA2ABearerGuardEnforcesTokenWhenSet(t *testing.T) {
	called := false
	h := a2aBearerGuard("secret", func(w http.ResponseWriter, r *http.Request) { called = true })

	call := func(authorization string) int {
		req := httptest.NewRequest(http.MethodGet, "/a2a", nil)
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		rec := httptest.NewRecorder()
		h(rec, req)
		return rec.Code
	}

	if code := call(""); code != http.StatusUnauthorized || called {
		t.Fatalf("missing Authorization: code = %d called = %v, want 401 and no pass-through", code, called)
	}
	if code := call("Bearer wrong"); code != http.StatusUnauthorized || called {
		t.Fatalf("wrong token: code = %d called = %v, want 401 and no pass-through", code, called)
	}
	if code := call("secret"); code != http.StatusUnauthorized || called {
		t.Fatalf("token without the Bearer scheme: code = %d called = %v, want 401", code, called)
	}
	if code := call("Bearer secret"); code != http.StatusOK || !called {
		t.Fatalf("correct token: code = %d called = %v, want 200 and pass-through", code, called)
	}
}

// TestA2ABearerGuardEmptyTokenPassesThrough documents the behaviour that makes
// a2aMountDecision necessary: with no token the guard is a no-op, so the mount
// decision is the only thing standing between `a2a: {}` and an open endpoint.
func TestA2ABearerGuardEmptyTokenPassesThrough(t *testing.T) {
	called := false
	h := a2aBearerGuard("", func(w http.ResponseWriter, r *http.Request) { called = true })
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/a2a", nil))
	if !called {
		t.Fatal("an empty token makes the guard a no-op; if that ever changes, revisit a2aMountDecision")
	}
}
