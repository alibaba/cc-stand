package tui

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/bridge"
)

func TestClientCarriesOwnerControlAuthority(t *testing.T) {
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
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(StatusInfo{App: "cc-stand"})
		}
	}))
	defer server.Close()

	client := NewClient(server.URL)
	status, err := client.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if status.App != "cc-stand" {
		t.Fatalf("status = %#v", status)
	}
	if err := client.StartDaemon(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestClientDoesNotSendOwnerControlAuthorityToRemoteServer(t *testing.T) {
	t.Setenv(bridge.OwnerControlTokenEnv, strings.Repeat("o", 32))
	client := NewClient("https://example.invalid")
	client.http = &http.Client{Transport: ownerHeaderRoundTripper(func(r *http.Request) (*http.Response, error) {
		if got := r.Header.Get(bridge.OwnerControlTokenHeader); got != "" {
			t.Fatalf("remote request leaked owner control authority %q", got)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{}`)),
			Request:    r,
		}, nil
	})}

	if err := client.StartDaemon(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestClientContinueExecutionSessionUsesFullCatalogKey(t *testing.T) {
	key := "external:codex:/tmp/example:provider/one"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Fatalf("method = %s, want POST", r.Method)
		}
		if got := r.URL.Path; got != "/api/execution-sessions/"+key+"/command" {
			t.Fatalf("decoded path = %q", got)
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["subscription_id"] != "sub-b" || body["content"] != "继续修复测试" {
			t.Fatalf("body = %#v", body)
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	client := NewClient(server.URL)
	if err := client.ContinueExecutionSession(context.Background(), key, "sub-b", "继续修复测试"); err != nil {
		t.Fatal(err)
	}
}

type ownerHeaderRoundTripper func(*http.Request) (*http.Response, error)

func (f ownerHeaderRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}
