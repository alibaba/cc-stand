package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/bridge"
)

func TestAPIRequestCarriesOwnerControlAuthorityOutsideProxyTurn(t *testing.T) {
	resetMissionTestCapability(t)
	t.Setenv(bridge.ProxySubscriptionEnv, "")
	ownerToken := strings.Repeat("o", 32)
	t.Setenv(bridge.OwnerControlTokenEnv, ownerToken)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get(bridge.OwnerControlTokenHeader)
		if r.Method == http.MethodPost && got != ownerToken {
			t.Fatalf("mutating owner control header = %q, want configured token", got)
		}
		if r.Method == http.MethodGet && got != "" {
			t.Fatalf("read-only request leaked owner control authority %q", got)
		}
		if got := r.Header.Get(bridge.ProxyTurnCapabilityHeader); got != "" {
			t.Fatalf("unexpected Proxy Turn capability header %q", got)
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	}))
	defer server.Close()

	configPath := writeExecuteTestConfig(t, server.URL)
	if err := apiPost(configPath, "/api/manual", map[string]bool{"apply": true}, nil); err != nil {
		t.Fatal(err)
	}
	if err := apiGet(configPath, "/api/status", nil); err != nil {
		t.Fatal(err)
	}
}

func TestAPIRequestDoesNotSendOwnerControlAuthorityToRemoteServer(t *testing.T) {
	resetMissionTestCapability(t)
	t.Setenv(bridge.OwnerControlTokenEnv, strings.Repeat("o", 32))
	previousClient := apiHTTPClient
	t.Cleanup(func() { apiHTTPClient = previousClient })
	apiHTTPClient = &http.Client{Transport: ownerHeaderRoundTripper(func(r *http.Request) (*http.Response, error) {
		if got := r.Header.Get(bridge.OwnerControlTokenHeader); got != "" {
			t.Fatalf("remote request leaked owner control authority %q", got)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
			Request:    r,
		}, nil
	})}

	configPath := writeExecuteTestConfig(t, "https://example.invalid")
	if err := apiPost(configPath, "/api/manual", struct{}{}, nil); err != nil {
		t.Fatal(err)
	}
	if err := apiPostOwner(configPath, "/api/internal/mission/list", struct{}{}, nil); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("remote owner-only request error = %v", err)
	}
}

func TestAPIRequestPrefersProxyTurnAuthorityOverOwnerControl(t *testing.T) {
	resetMissionTestCapability(t)
	ownerToken := strings.Repeat("o", 32)
	t.Setenv(bridge.OwnerControlTokenEnv, ownerToken)
	t.Setenv(bridge.ProxySubscriptionEnv, "sub-source")
	implicitTurnCapability.Lock()
	implicitTurnCapability.value = "cap-current"
	implicitTurnCapability.Unlock()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get(bridge.ProxyTurnCapabilityHeader); got != "cap-current" {
			t.Fatalf("Proxy Turn capability header = %q", got)
		}
		if got := r.Header.Get(bridge.ProxySubscriptionHeader); got != "sub-source" {
			t.Fatalf("Proxy subscription header = %q", got)
		}
		if got := r.Header.Get(bridge.OwnerControlTokenHeader); got != "" {
			t.Fatalf("Proxy request leaked owner control authority %q", got)
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	}))
	defer server.Close()

	if err := apiPost(writeExecuteTestConfig(t, server.URL), "/api/proxy", nil, nil); err != nil {
		t.Fatal(err)
	}
}

type ownerHeaderRoundTripper func(*http.Request) (*http.Response, error)

func (f ownerHeaderRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}
