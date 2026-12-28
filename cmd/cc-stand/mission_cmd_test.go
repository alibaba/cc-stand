package main

import (
	"bytes"
	"github.com/alibaba/cc-stand/bridge"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func resetMissionTestCapability(t testing.TB) {
	t.Helper()
	implicitTurnCapability.Lock()
	previous := implicitTurnCapability.value
	implicitTurnCapability.value = ""
	implicitTurnCapability.Unlock()
	t.Cleanup(func() {
		implicitTurnCapability.Lock()
		implicitTurnCapability.value = previous
		implicitTurnCapability.Unlock()
	})
}

func TestConversationControlCLIRequiresOwner(t *testing.T) {
	for _, source := range []string{"", "standard-source", "global-source"} {
		t.Run(source, func(t *testing.T) {
			t.Setenv(bridge.ProxySubscriptionEnv, source)
			for _, action := range []string{"proactive", "send"} {
				err := authorizeImplicitProxySubscriptionControl(action)
				if source == "" {
					if err != nil {
						t.Fatal(err)
					}
				} else if err == nil || !strings.Contains(err.Error(), "subs message") {
					t.Fatalf("Agent %s retained %s control: %v", source, action, err)
				}
			}
		})
	}
}

func TestMissionRecordCLIAndSubscriptionMessageUseCurrentTurn(t *testing.T) {
	resetMissionTestCapability(t)
	t.Setenv(bridge.ProxySubscriptionEnv, "sub-source")
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "")
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/internal/proxy/context" {
			json.NewEncoder(w).Encode(map[string]any{"item_id": "private-round", "revision": 1, "turn_capability": "current-cap"})
			return
		}
		if r.Header.Get(bridge.ProxyTurnCapabilityHeader) != "current-cap" || r.Header.Get(bridge.ProxySubscriptionHeader) != "sub-source" {
			t.Error("CLI dropped Turn authority headers")
		}
		raw, _ := io.ReadAll(r.Body)
		if bytes.Contains(raw, []byte("private-round")) || bytes.Contains(raw, []byte("current-cap")) {
			t.Error("private authority leaked in body")
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Error(err)
		}
		if body["proxy_subscription_id"] != "sub-source" {
			t.Error("body source mismatch")
		}
		if r.URL.Path == "/api/internal/mission/archive" && (body["id"] != "record" || body["reason"] != "done") {
			t.Errorf("wrong archive: %#v", body)
		}
		if r.URL.Path == "/api/internal/subscription-message" && (body["to"] != "target" || body["mission_id"] != "record" || body["content"] != "内部正文") {
			t.Errorf("wrong message: %#v", body)
		}
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"record"}`))
	}))
	defer srv.Close()
	config := writeExecuteTestConfig(t, srv.URL)
	for _, args := range [][]string{{"start", "--stdin"}, {"list", "--scope", "received"}, {"show", "record"}, {"update", "record", "--stdin"}, {"archive", "record", "--reason", "done"}, {"reopen", "record"}} {
		args = append(args, "--config", config)
		var output bytes.Buffer
		if err := runMissionCommand(args, strings.NewReader(`{"goal":"目标","progress":"进展"}`), &output); err != nil {
			t.Fatal(args, err)
		}
	}
	if err := runSubsMessage([]string{"--config", config, "--to", "target", "--mission", "record", "--stdin"}, strings.NewReader("内部正文"), io.Discard); err != nil {
		t.Fatal(err)
	}
	if len(paths) != 7 {
		t.Fatal(paths)
	}
	if err := runMissionCommand([]string{"report"}, strings.NewReader("{}"), io.Discard); err == nil {
		t.Fatal("legacy report accepted")
	}
	if err := runMissionCommand([]string{"reopen", "record", "--reason", "done"}, strings.NewReader("{}"), io.Discard); err == nil {
		t.Fatal("reopen accepted a reason")
	}
	for _, code := range []string{"mission_cc_required", "mission_stand_unconfirmed"} {
		if err := sanitizeMissionCommandError(errors.New("403: " + code)); err.Error() != code {
			t.Fatalf("%s reached the Agent as %v", code, err)
		}
	}
	if err := runSubsMessage([]string{"--to", "target", "--subscription", "spoof", "--stdin"}, strings.NewReader("正文"), io.Discard); err == nil {
		t.Fatal("Agent spoofed subscription")
	}
}

func TestSubsMessageHelpExitsZero(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"-h"}} {
		got, err := collectHelp(t, func(stdout, _ io.Writer) error {
			return runSubsMessage(args, strings.NewReader(""), stdout)
		})
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, got)
		}
		if strings.Contains(got, "help requested") {
			t.Fatalf("%v treated help as an error:\n%s", args, got)
		}
		for _, part := range []string{"usage:", "-to", "-mission", "-in-reply-to", "-subscription", "-request-id", "-stdin", "-config"} {
			if !strings.Contains(got, part) {
				t.Fatalf("%v missing %q:\n%s", args, part, got)
			}
		}
	}
	err := runSubsMessage(nil, strings.NewReader(""), io.Discard)
	if err == nil || err.Error() != subsMessageUsage {
		t.Fatalf("missing args: %v", err)
	}
}
