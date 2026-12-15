package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/bridge"
)

func resetContextFileEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{bridge.ProxySubscriptionEnv, bridge.ProxyTurnCapabilityEnv, "CC_STAND_CONFIG", serverAddrEnv, "CC_STAND_EXEC_ID"} {
		t.Setenv(key, "")
	}
}

func TestContextFileHTTPFailureCannotAcquireNextTurn(t *testing.T) {
	resetContextFileEnv(t)
	path := filepath.Join(t.TempDir(), "context.json")
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if got := r.Header.Get(bridge.ProxyTurnCapabilityHeader); got != "old-capability" {
			t.Errorf("request acquired authority %q", got)
		}
		writeContextFileTest(t, path, "next-capability")
		http.Error(w, "stale_turn", http.StatusConflict)
	}))
	defer srv.Close()
	writeContextFileTest(t, path, "old-capability")
	if _, err := prepareContextFile([]string{"--context-file", path, "reply"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(serverAddrEnv, srv.URL)
	for i := 0; i < 2; i++ {
		if _, err := resolveImplicitProxyTurn("/unused/config"); err == nil {
			t.Fatal("stale HTTP request succeeded")
		}
	}
	if calls != 2 || currentTurnCapability() != "old-capability" {
		t.Fatalf("requests = %d or invocation authority changed", calls)
	}
}

func writeContextFileTest(t *testing.T, path, capability string) {
	t.Helper()
	data, err := json.Marshal(bridge.ProxyContextFile{Version: 1, ConfigPath: "/test/config.yaml", ServerAddr: "127.0.0.1:18420", SubscriptionID: "sub-test", Capability: capability})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestContextFileCapturesOneInvocation(t *testing.T) {
	resetContextFileEnv(t)
	path := filepath.Join(t.TempDir(), "context with spaces.json")
	writeContextFileTest(t, path, "old-capability")
	args, err := prepareContextFile([]string{"--context-file", path, "reply", "-stdin"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(args, []string{"reply", "-stdin"}) {
		t.Fatalf("args = %q", args)
	}
	if !hasImplicitProxyContext() || currentTurnCapability() != "old-capability" || os.Getenv("CC_STAND_CONFIG") != "/test/config.yaml" || serverBaseAddr("") != "127.0.0.1:18420" {
		t.Fatal("context file was not applied")
	}
	writeContextFileTest(t, path, "new-capability")
	if currentTurnCapability() != "old-capability" {
		t.Fatal("in-flight invocation acquired a newer capability")
	}
}

func TestContextFileCompleteEnvironmentWins(t *testing.T) {
	resetContextFileEnv(t)
	t.Setenv(bridge.ProxySubscriptionEnv, "env-sub")
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "expired-env-capability")
	t.Setenv(serverAddrEnv, "127.0.0.1:18421")
	_, err := prepareContextFile([]string{"--context-file", "/missing/file", "ignore", "done"})
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv(bridge.ProxySubscriptionEnv) != "env-sub" || currentTurnCapability() != "expired-env-capability" || serverBaseAddr("") != "127.0.0.1:18421" {
		t.Fatal("environment was replaced by the file")
	}
}

func TestContextFileRejectsPartialEnvironmentIdleAndExecution(t *testing.T) {
	for _, test := range []struct{ name, sub, cap, exec, fileCap string }{
		{"subscription only", "env-sub", "", "", "file-cap"},
		{"capability only", "", "env-cap", "", "file-cap"},
		{"idle", "", "", "", ""},
		{"execution", "", "", "exec-1", "file-cap"},
	} {
		t.Run(test.name, func(t *testing.T) {
			resetContextFileEnv(t)
			t.Setenv(bridge.ProxySubscriptionEnv, test.sub)
			t.Setenv(bridge.ProxyTurnCapabilityEnv, test.cap)
			t.Setenv("CC_STAND_EXEC_ID", test.exec)
			path := filepath.Join(t.TempDir(), "context.json")
			writeContextFileTest(t, path, test.fileCap)
			if _, err := prepareContextFile([]string{"--context-file=" + path, "reply"}); err == nil {
				t.Fatal("invalid context was accepted")
			}
			if got := os.Getenv(bridge.ProxyTurnCapabilityEnv); got != test.cap {
				t.Fatal("failure changed the invocation authority")
			}
		})
	}
}

func TestContextFileIsOptionalAndStrictlyParsed(t *testing.T) {
	resetContextFileEnv(t)
	want := []string{"history", "sub-test"}
	args, err := prepareContextFile(want)
	if err != nil || !reflect.DeepEqual(args, want) {
		t.Fatalf("legacy args = %q, %v", args, err)
	}
	for _, args := range [][]string{{"--context-file"}, {"--context-file", ""}, {"--context-file=", "reply"}} {
		if _, err := prepareContextFile(args); err == nil {
			t.Fatalf("malformed flag accepted: %q", args)
		}
	}
	path := filepath.Join(t.TempDir(), "context.json")
	for _, data := range []string{`{}`, `{"version":2}`, `not-json`, `{} {}`} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := prepareContextFile([]string{"--context-file", path, "reply"}); err == nil {
			t.Fatalf("malformed context accepted: %q", data)
		}
	}
}

func TestContextFileRejectsInvalidEnvironmentWithoutPartialBinding(t *testing.T) {
	for _, field := range []string{"config_path", "server_addr", "proxy_subscription_id", "turn_capability"} {
		t.Run(field, func(t *testing.T) {
			resetContextFileEnv(t)
			snapshot := map[string]any{"version": 1, "config_path": "/synthetic/config", "server_addr": "127.0.0.1:18420", "proxy_subscription_id": "synthetic-sub", "turn_capability": "synthetic-capability"}
			snapshot[field] = "synthetic-secret\x00invalid"
			data, err := json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "context.json")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			_, err = prepareContextFile([]string{"--context-file", path, "ignore"})
			if err == nil || !strings.Contains(err.Error(), "CC_STAND_") || strings.Contains(err.Error(), "synthetic-secret") {
				t.Fatalf("unsafe or uninformative error = %v", err)
			}
			for _, key := range []string{"CC_STAND_CONFIG", serverAddrEnv, bridge.ProxySubscriptionEnv, bridge.ProxyTurnCapabilityEnv} {
				if os.Getenv(key) != "" {
					t.Fatalf("invalid snapshot partially bound %s", key)
				}
			}
		})
	}
}
