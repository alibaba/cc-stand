package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/bridge"
)

func TestHandoffIDCLIUsesProxyContextAndPreservesTask(t *testing.T) {
	resetContextFileEnv(t)
	t.Setenv(bridge.ProxySubscriptionEnv, "sub-test")
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "test-capability")
	title, description := "修复 '白屏'", "两行\n$(不要执行) `也不要执行`"
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodPost || r.URL.Path != "/api/internal/proxy/handoff-id" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get(bridge.ProxyTurnCapabilityHeader) != "test-capability" {
			t.Error("missing Proxy capability")
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body["title"] != title || body["description"] != description || body["proxy_subscription_id"] != "sub-test" || body["stable_key"] != "" {
			t.Errorf("changed task: %#v", body)
		}
		_ = json.NewEncoder(w).Encode(bridge.HandoffIdentity{SubscriptionID: "sub-test", RequestID: "hid-stable"})
	}))
	defer server.Close()
	t.Setenv(serverAddrEnv, server.URL)
	var out, diagnostics bytes.Buffer
	code := runHandoffIDCommand([]string{"--title", title, "--description", description, "--json"}, &out, &diagnostics)
	if code != 0 || calls != 1 || diagnostics.Len() != 0 {
		t.Fatalf("exit %d calls %d: %s", code, calls, diagnostics.String())
	}
	var got bridge.HandoffIdentity
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.RequestID != "hid-stable" || got.SubscriptionID != "sub-test" {
		t.Fatalf("invalid JSON: %s", out.String())
	}
	for _, name := range []string{"missing-context", "execution", "missing-title"} {
		t.Run(name, func(t *testing.T) {
			args := []string{"--title", title, "--description", description}
			switch name {
			case "missing-context":
				t.Setenv(bridge.ProxySubscriptionEnv, "")
			case "execution":
				t.Setenv("CC_STAND_EXEC_ID", "exec-123")
			case "missing-title":
				args = []string{"--description", description}
			}
			out.Reset()
			diagnostics.Reset()
			if code := runHandoffIDCommand(args, &out, &diagnostics); code == 0 || out.Len() != 0 || calls != 1 {
				t.Fatalf("invalid context reached server: code %d calls %d", code, calls)
			}
		})
	}
	t.Run("stable-key", func(t *testing.T) {
		var seen string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			seen = body["stable_key"]
			_ = json.NewEncoder(w).Encode(bridge.HandoffIdentity{SubscriptionID: "sub-test", RequestID: "hid-stable"})
		}))
		defer server.Close()
		t.Setenv(serverAddrEnv, server.URL)
		out.Reset()
		diagnostics.Reset()
		if code := runHandoffIDCommand([]string{"--title", title, "--description", description, "--stable-key", " mr-30272985 ", "--json"}, &out, &diagnostics); code != 0 || seen != " mr-30272985 " {
			t.Fatalf("stable key not forwarded: exit %d key %q: %s", code, seen, diagnostics.String())
		}
		if !bytes.Contains(out.Bytes(), []byte(`"subscription_id"`)) || bytes.Index(out.Bytes(), []byte(`"subscription_id"`)) > bytes.Index(out.Bytes(), []byte(`"request_id"`)) {
			t.Fatalf("receipt key order: %s", out.String())
		}
		out.Reset()
		diagnostics.Reset()
		before := calls
		if code := runHandoffIDCommand([]string{"--title", title, "--description", description, "--stable-key", "   "}, &out, &diagnostics); code == 0 || out.Len() != 0 || calls != before {
			t.Fatalf("blank stable key reached server: code %d calls %d", code, calls)
		}
		t.Setenv("CC_STAND_EXEC_ID", "exec-123")
		out.Reset()
		diagnostics.Reset()
		before = calls
		if code := runHandoffIDCommand([]string{"--stable-key", "mr-1", "--title", title, "--description", description}, &out, &diagnostics); code == 0 || out.Len() != 0 || calls != before {
			t.Fatalf("execution with stable key reached server: code %d calls %d", code, calls)
		}
	})
	t.Run("context-file", func(t *testing.T) {
		t.Setenv(bridge.ProxySubscriptionEnv, "")
		t.Setenv(bridge.ProxyTurnCapabilityEnv, "")
		path := filepath.Join(t.TempDir(), "context.json")
		data, err := json.Marshal(bridge.ProxyContextFile{
			Version: 1, SubscriptionID: "sub-test", Capability: "test-capability",
			ConfigPath: filepath.Join(t.TempDir(), "config.yaml"), ServerAddr: server.URL,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		args, err := prepareContextFile([]string{"--context-file", path, "handoff-id", "--title", title, "--description", description, "--json"})
		if err != nil {
			t.Fatal(err)
		}
		out.Reset()
		diagnostics.Reset()
		before := calls
		if code := runHandoffIDCommand(args[1:], &out, &diagnostics); code != 0 || calls != before+1 {
			t.Fatalf("context-file failed: exit %d calls %d: %s", code, calls, diagnostics.String())
		}
	})
}

// The CLI judges the business key locally, before stdin and before any network
// call, and the message has to name the rule the key actually broke: `-mr-1`
// only violates the first-character rule (review 248312473).
func TestHandoffIDCLIExplainsFirstCharacterRule(t *testing.T) {
	resetContextFileEnv(t)
	t.Setenv(bridge.ProxySubscriptionEnv, "sub-test")
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "test-capability")
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer server.Close()
	t.Setenv(serverAddrEnv, server.URL)

	var out, diagnostics bytes.Buffer
	code := runHandoffIDCommand([]string{"--title", "任务", "--description", "内容", "--stable-key=-mr-1"}, &out, &diagnostics)
	if code != 1 || out.Len() != 0 || calls != 0 {
		t.Fatalf("exit %d stdout %d bytes server calls %d", code, out.Len(), calls)
	}
	if !strings.Contains(diagnostics.String(), "以字母或数字开头") {
		t.Fatalf("stderr does not name the first-character rule: %q", diagnostics.String())
	}
}

func TestHandoffIDHelpExitsZero(t *testing.T) {
	var out, diagnostics bytes.Buffer
	code := runHandoffIDCommand([]string{"--help"}, &out, &diagnostics)
	if code != 0 || out.Len() != 0 {
		t.Fatalf("exit %d stdout %q stderr %q", code, out.String(), diagnostics.String())
	}
	if !strings.Contains(diagnostics.String(), "Usage") || !strings.Contains(diagnostics.String(), "stable-key") {
		t.Fatalf("stderr = %q", diagnostics.String())
	}
	out.Reset()
	diagnostics.Reset()
	if code := runHandoffIDCommand([]string{"--not-a-flag"}, &out, &diagnostics); code == 0 || out.Len() != 0 {
		t.Fatalf("unknown flag exit %d stdout %q", code, out.String())
	}
}
