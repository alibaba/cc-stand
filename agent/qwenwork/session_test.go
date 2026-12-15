//go:build !windows

package qwenwork

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/acptest"
)

// This is an independent stub of the original CLI protocol, not an adapter
// implementation echo. It verifies credentials and launch flags before reading
// initialize/user/control messages from stdin.
func TestNativeServer(t *testing.T) {
	if os.Getenv("CC_STAND_QWEN_NATIVE_TEST") != "1" {
		return
	}
	var auth map[string]any
	if json.Unmarshal([]byte(os.Getenv("QODERCN_JOB_TOKEN")), &auth) != nil || len(auth) != 1 || auth["token"] == "" || os.Getenv("QODERCN_SERVER_ENDPOINT") != gateway || os.Getenv("QODERCN_REFRESH_TOKEN") != "" || os.Getenv("QODER_SDK_AUTH_PAYLOAD_FILE") != "" {
		os.Exit(2)
	}
	arg := func(key string) string {
		for i, v := range os.Args {
			if v == key && i+1 < len(os.Args) {
				return os.Args[i+1]
			}
		}
		return ""
	}
	cwd, _ := os.Getwd()
	if cwd != arg("--cwd") || arg("--input-format") != "stream-json" || arg("--output-format") != "stream-json" || arg("--permission-prompt-tool") != "stdio" {
		os.Exit(3)
	}
	id := arg("--resume")
	if id == "" {
		id = "synthetic-native-session"
	}
	if os.Getenv("CC_STAND_NATIVE_FAULT") == "resume-missing" && arg("--resume") != "" {
		os.Exit(10)
	}
	record, err := os.OpenFile(os.Getenv("CC_STAND_NATIVE_RECORD"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		os.Exit(4)
	}
	defer record.Close()
	log := func(v any) { _ = json.NewEncoder(record).Encode(v) }
	emit := func(v any) { _ = json.NewEncoder(os.Stdout).Encode(v) }
	log(map[string]any{"type": "launch", "resume": arg("--resume"), "cwd": cwd, "name": arg("--name")})
	initCWD := cwd
	if os.Getenv("CC_STAND_NATIVE_FAULT") == "wrong-cwd" {
		initCWD = "/"
	}
	if os.Getenv("CC_STAND_NATIVE_FAULT") != "no-init" {
		emit(map[string]any{"type": "system", "subtype": "init", "cwd": initCWD, "session_id": id})
	}
	result := func(content string, failed bool) {
		emit(map[string]any{"type": "result", "subtype": "success", "session_id": id, "result": content, "is_error": failed, "usage": map[string]int{"input_tokens": 13, "output_tokens": 3}})
	}
	initialized := false
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var raw map[string]any
		if json.Unmarshal(scanner.Bytes(), &raw) != nil {
			os.Exit(5)
		}
		log(raw)
		switch stringValue(raw, "type") {
		case "control_request":
			req, _ := raw["request"].(map[string]any)
			if os.Getenv("CC_STAND_NATIVE_FAULT") == "no-init" {
				continue
			}
			if os.Getenv("CC_STAND_NATIVE_FAULT") == "broken-input" {
				_ = os.Stdin.Close()
			}
			emit(map[string]any{"type": "control_response", "response": map[string]any{"request_id": stringValue(raw, "request_id"), "subtype": "success", "response": map[string]any{}}})
			if os.Getenv("CC_STAND_NATIVE_FAULT") == "broken-input" {
				os.Exit(0)
			}
			switch stringValue(req, "subtype") {
			case "initialize":
				initialized = true
			case "interrupt":
				result("canceled", true)
			}
		case "user":
			if !initialized {
				os.Exit(6)
			}
			msg, _ := raw["message"].(map[string]any)
			prompt := stringValue(msg, "content")
			switch prompt {
			case "PERMISSION":
				emit(map[string]any{"type": "control_request", "request_id": "synthetic-permission", "request": map[string]any{"subtype": "can_use_tool", "tool_name": "Bash", "tool_use_id": "synthetic-tool", "input": map[string]any{"command": "printf synthetic"}}})
			case "WAIT":
				emit(map[string]any{"type": "assistant", "session_id": id, "message": map[string]any{"content": []any{map[string]any{"type": "thinking", "thinking": "synthetic waiting"}}}})
			case "DISCONNECT":
				os.Exit(7)
			case "LEAK":
				result(fmt.Sprint(auth["token"]), false)
			default:
				result("answer:"+prompt, false)
			}
		case "control_response":
			response, _ := raw["response"].(map[string]any)
			decision, _ := response["response"].(map[string]any)
			if stringValue(response, "request_id") != "synthetic-permission" || stringValue(decision, "toolUseID") != "synthetic-tool" {
				os.Exit(8)
			}
			if stringValue(decision, "behavior") == "allow" && decision["updatedInput"] == nil {
				os.Exit(9)
			}
			result("permission:"+stringValue(decision, "behavior"), false)
		}
	}
	if os.Getenv("CC_STAND_NATIVE_FAULT") == "hang-close" {
		time.Sleep(time.Minute)
	}
	os.Exit(0)
}

func nativeRecords(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	return rows
}

func sessionFixture(t *testing.T) (*session, *AuthManager, string) {
	t.Helper()
	manager, _ := authFixture(t, 10*time.Minute)
	root := t.TempDir()
	record := filepath.Join(root, "requests.jsonl")
	wrapper := filepath.Join(root, "native-cli")
	quoted := "'" + strings.ReplaceAll(os.Args[0], "'", "'\"'\"'") + "'"
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec "+quoted+" -test.run=^TestNativeServer$ -- \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := nativeConfig{Command: wrapper, WorkDir: root, Mode: "default", ConfigDir: filepath.Join(manager.dir, "cli"), Env: agentruntime.MergeEnv(os.Environ(), []string{"CC_STAND_QWEN_NATIVE_TEST=1", agentruntime.OwnedProcessRegistryEnv + "=" + filepath.Join(root, "owned-processes"), "CC_STAND_NATIVE_RECORD=" + record, "QODERCN_JOB_TOKEN=synthetic-wrong-inherited", "QODERCN_REFRESH_TOKEN=synthetic-must-drop", "QODER_SDK_AUTH_PAYLOAD_FILE=synthetic-must-drop", "QODER_WORK_INTEGRATION_MODE=0"})}
	s := newSession(t.Context(), cfg, manager, cfg.ConfigDir, "")
	t.Cleanup(func() { _ = s.Close() })
	return s, manager, record
}

func TestTurnsReuseNativeSessionAfterCredentialRotation(t *testing.T) {
	s, m, record := sessionFixture(t)
	if err := s.SetSessionName("synthetic task"); err != nil {
		t.Fatal(err)
	}
	if err := s.Send("first", nil, nil); err != nil {
		t.Fatal(err)
	}
	events := acptest.Turn(t, s)
	if result := events[len(events)-1]; result.Content != "answer:first" || result.Type != agentruntime.EventResult {
		t.Fatalf("first=%+v", result)
	}
	id := s.CurrentSessionID()
	if id == "" {
		t.Fatal("no native session ID")
	}
	var refreshes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "refresh") {
			refreshes.Add(1)
			writeJSON(w, map[string]any{"device_token": testToken("next", m.now().Add(7*24*time.Hour).Unix()), "refresh_token": "synthetic-rotated", "expires_in": 604800})
		} else {
			writeJSON(w, accountJSON(testIdentity))
		}
	}))
	defer server.Close()
	m.baseURL = server.URL
	c, err := m.read()
	if err != nil {
		t.Fatal(err)
	}
	c.Expires = m.now().Add(time.Minute).Unix()
	if err := m.save(c); err != nil {
		t.Fatal(err)
	}
	if err := s.Send("second", nil, nil); err != nil {
		t.Fatal(err)
	}
	events = acptest.Turn(t, s)
	if result := events[len(events)-1]; result.Content != "answer:second" || result.SessionID != id {
		t.Fatalf("resumed=%+v", result)
	}
	if s.CurrentSessionID() != id || refreshes.Load() != 1 {
		t.Fatal("refresh lost session continuity")
	}
	counts := map[string]int{}
	for _, message := range nativeRecords(t, record) {
		counts[stringValue(message, "type")]++
		if stringValue(message, "type") == "launch" && stringValue(message, "resume") != "" {
			counts["resume"]++
		}
	}
	if counts["launch"] != 2 || counts["resume"] != 1 || counts["control_request"] != 2 || counts["user"] != 2 {
		t.Fatalf("native protocol counts=%v", counts)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if s.Alive() {
		t.Fatal("closed session alive")
	}
}

func TestPermissionAndCapturedCancelCannotReachNextTurn(t *testing.T) {
	s, _, record := sessionFixture(t)
	if err := s.Send("PERMISSION", nil, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-s.Events():
		if event.Type != agentruntime.EventPermissionRequest {
			t.Fatalf("event=%+v", event)
		}
		if err := s.RespondPermission(event.RequestID, agentruntime.PermissionResult{Behavior: "allow"}); err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("missing permission request")
	}
	acptest.Turn(t, s)
	if err := s.Send("WAIT", nil, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.Events():
	case <-time.After(5 * time.Second):
		t.Fatal("turn not started")
	}
	interrupt, ok := s.CaptureTurnInterrupt()
	if !ok {
		t.Fatal("missing exact-turn interrupt")
	}
	if err := s.Send("overlap", nil, nil); err == nil {
		t.Fatal("overlap accepted")
	}
	if err := interrupt(); err != nil {
		t.Fatal(err)
	}
	events := acptest.Turn(t, s)
	if events[len(events)-1].Type != agentruntime.EventError {
		t.Fatal("cancel did not produce terminal error")
	}
	if err := s.Send("next", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := interrupt(); err != nil {
		t.Fatal(err)
	}
	events = acptest.Turn(t, s)
	if events[len(events)-1].Content != "answer:next" {
		t.Fatal("stale cancel reached next child")
	}
	cancels := 0
	for _, message := range nativeRecords(t, record) {
		r, _ := message["request"].(map[string]any)
		if stringValue(r, "subtype") == "interrupt" {
			cancels++
		}
	}
	if cancels != 1 {
		t.Fatalf("cancel count=%d", cancels)
	}
}

func TestDisconnectDoesNotResubmitAndConcurrentCloseIsBounded(t *testing.T) {
	s, _, record := sessionFixture(t)
	if err := s.Send("DISCONNECT", nil, nil); err != nil {
		t.Fatal(err)
	}
	events := acptest.Turn(t, s)
	if events[len(events)-1].Type != agentruntime.EventError {
		t.Fatal("disconnect accepted as success")
	}
	prompts := 0
	for _, message := range nativeRecords(t, record) {
		if stringValue(message, "type") == "user" {
			prompts++
		}
	}
	if prompts != 1 {
		t.Fatal("uncertain prompt was replayed")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); _ = s.Close() }()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("concurrent Close blocked")
	}
}

func TestFactoryRemainsLocalAndConfigIsSnapshot(t *testing.T) {
	manager, _ := authFixture(t, time.Hour)
	opts := map[string]any{"qoderclicn_bin": os.Args[0], "auth_dir": manager.dir, "work_dir": t.TempDir(), "model": "synthetic-model", "system_prompt": "synthetic contract", "mode": "yolo"}
	raw, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	a := raw.(*Agent)
	defer a.Stop()
	a.SetSessionEnv([]string{"CC_STAND_TEST=synthetic"})
	a.mu.Lock()
	cfg := a.config()
	a.mu.Unlock()
	a.SetModel("changed")
	args := strings.Join(cfg.args("/synthetic/cwd", "", "synthetic title"), " ")
	if !strings.Contains(args, "synthetic-model") || strings.Contains(args, "changed") || !strings.Contains(args, "--cwd /synthetic/cwd") || !strings.Contains(args, "--input-format stream-json") || strings.Contains(args, "--acp") {
		t.Fatalf("snapshot args=%s", args)
	}
	if _, ok := raw.(agentruntime.ExternalSessionDiscoverer); ok {
		t.Fatal("external session takeover enabled without verification")
	}
	if _, ok := raw.(agentruntime.StartBoundSessionEnv); !ok {
		t.Fatal("missing start-bound marker")
	}
	for _, key := range []string{"token", "refresh_token", "endpoint"} {
		clone := map[string]any{"qoderclicn_bin": os.Args[0], key: "synthetic-private"}
		if _, err := New(clone); err == nil || strings.Contains(err.Error(), "synthetic-private") {
			t.Fatalf("unsafe %s option: %v", key, err)
		}
	}
	cfg, err = authenticatedConfig(context.Background(), manager, cfg, a.configDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range cfg.Env {
		if strings.HasPrefix(value, "QODERCN_JOB_TOKEN=") && strings.Contains(value, "refresh") {
			t.Fatal("refresh token passed to child")
		}
	}
}

func TestNativeStartupFailureNeverSubmitsPrompt(t *testing.T) {
	for _, fault := range []string{"wrong-cwd", "no-init", "resume-missing"} {
		t.Run(fault, func(t *testing.T) {
			s, _, record := sessionFixture(t)
			s.cfg.Env = agentruntime.MergeEnv(s.cfg.Env, []string{"CC_STAND_NATIVE_FAULT=" + fault})
			if fault == "resume-missing" {
				s.id = "synthetic-known-session"
			}
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			if err := s.SendWithProgress(ctx, "must-not-submit", nil, nil, nil); err == nil {
				t.Fatal("startup failure accepted")
			}
			if fault != "resume-missing" {
				for _, row := range nativeRecords(t, record) {
					if stringValue(row, "type") == "user" {
						t.Fatal("prompt delivered after failed initialization")
					}
				}
			}
			if !s.Alive() {
				t.Fatal("startup failure unnecessarily closed the logical session")
			}
		})
	}
}

func TestNativeGuardianIsRequiredBeforeProviderStartup(t *testing.T) {
	s, _, record := sessionFixture(t)
	blocked := filepath.Join(t.TempDir(), "registry-file")
	if err := os.WriteFile(blocked, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	s.cfg.Env = agentruntime.MergeEnv(s.cfg.Env, []string{agentruntime.OwnedProcessRegistryEnv + "=" + blocked})
	if err := s.Send("must-not-start", nil, nil); err == nil {
		t.Fatal("unmanaged provider started")
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatal("CLI started before process ownership was established")
	}
}

func TestNativeOutputRedactsAccessCredential(t *testing.T) {
	s, manager, _ := sessionFixture(t)
	c, err := manager.read()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send("LEAK", nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, e := range acptest.Turn(t, s) {
		if strings.Contains(e.Content, c.Access) || strings.Contains(fmt.Sprint(e.Error), c.Access) {
			t.Fatal("credential escaped native output")
		}
	}
}

func TestNativeUncertainWriteIsTerminalInsteadOfRetryableSendFailure(t *testing.T) {
	s, _, record := sessionFixture(t)
	s.cfg.Env = agentruntime.MergeEnv(s.cfg.Env, []string{"CC_STAND_NATIVE_FAULT=broken-input"})
	if err := s.Send("uncertain-wire-write", nil, nil); err != nil {
		t.Fatal("uncertain write was classified as undelivered/retryable")
	}
	events := acptest.Turn(t, s)
	if events[len(events)-1].Type != agentruntime.EventError {
		t.Fatal("wire failure reported as success")
	}
	launches := 0
	for _, row := range nativeRecords(t, record) {
		if stringValue(row, "type") == "launch" {
			launches++
		}
	}
	if launches != 1 {
		t.Fatal("uncertain turn relaunched")
	}
}

func TestNativeStalePermissionCannotApproveReplacementTurn(t *testing.T) {
	s, _, _ := sessionFixture(t)
	request := func() string {
		if err := s.Send("PERMISSION", nil, nil); err != nil {
			t.Fatal(err)
		}
		select {
		case e := <-s.Events():
			if e.Type != agentruntime.EventPermissionRequest {
				t.Fatal("missing permission")
			}
			return e.RequestID
		case <-time.After(5 * time.Second):
			t.Fatal("missing permission")
		}
		return ""
	}
	first := request()
	if err := s.RespondPermission(first, agentruntime.PermissionResult{Behavior: "deny"}); err != nil {
		t.Fatal(err)
	}
	acptest.Turn(t, s)
	second := request()
	if first == second {
		t.Fatal("permission identity reused across CLI children")
	}
	if err := s.RespondPermission(first, agentruntime.PermissionResult{Behavior: "allow"}); err == nil {
		t.Fatal("stale permission accepted")
	}
	if err := s.RespondPermission(second, agentruntime.PermissionResult{Behavior: "allow"}); err != nil {
		t.Fatal(err)
	}
	events := acptest.Turn(t, s)
	if events[len(events)-1].Content != "permission:allow" {
		t.Fatal("current permission did not complete")
	}
}

func TestNativeCleanupFailurePreservesCommittedResultAndBlocksNextTurn(t *testing.T) {
	s := newSession(t.Context(), nativeConfig{}, nil, "", "")
	defer s.Close()
	inner := &nativeTurn{events: make(chan agentruntime.Event, 1), closeErr: errors.New("synthetic cleanup failure")}
	inner.id.Store("synthetic-session")
	inner.closeOnce.Do(func() {}) // a teardown that exhausted its bounded budget
	inner.events <- agentruntime.Event{Type: agentruntime.EventResult, Done: true, Content: "COMMITTED"}
	s.inner = inner
	s.busy = true
	s.wg.Add(1)
	var blocked atomic.Bool
	s.onCleanupFailure = func() { blocked.Store(true) }
	go s.pump(inner)
	events := acptest.Turn(t, s)
	result := events[len(events)-1]
	if result.Type != agentruntime.EventResult || result.Content != "COMMITTED" || result.Metadata["native_cleanup_failed"] != true || !blocked.Load() {
		t.Fatal("cleanup error lost the completed business result")
	}
	if s.Alive() || s.Send("must-not-replay", nil, nil) == nil {
		t.Fatal("failed cleanup allowed another turn")
	}
	if s.Close() == nil {
		t.Fatal("cleanup failure disappeared from Close diagnostics")
	}
}

func TestNativeDisconnectCleanupFailureBlocksNextTurn(t *testing.T) {
	s := newSession(t.Context(), nativeConfig{}, nil, "", "")
	defer s.Close()
	inner := &nativeTurn{events: make(chan agentruntime.Event), closeErr: errors.New("synthetic disconnect cleanup failure")}
	inner.id.Store("synthetic-session")
	inner.closeOnce.Do(func() {})
	close(inner.events) // disconnected before a business terminal event
	s.inner, s.busy = inner, true
	s.wg.Add(1)
	go s.pump(inner)
	events := acptest.Turn(t, s)
	result := events[len(events)-1]
	if result.Type != agentruntime.EventError || result.Metadata["native_cleanup_failed"] != true {
		t.Fatal("disconnect lost cleanup diagnostics")
	}
	if s.Alive() || s.Send("must-not-replay", nil, nil) == nil || s.Close() == nil {
		t.Fatal("disconnect cleanup failure allowed a replacement turn")
	}
}

func TestNativeCloseReclaimsUnresponsiveProcess(t *testing.T) {
	s, _, _ := sessionFixture(t)
	s.cfg.Env = agentruntime.MergeEnv(s.cfg.Env, []string{"CC_STAND_NATIVE_FAULT=hang-close"})
	if err := s.Send("WAIT", nil, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.Events():
	case <-time.After(5 * time.Second):
		t.Fatal("turn not started")
	}
	started := time.Now()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if time.Since(started) > 7*time.Second {
		t.Fatal("unbounded process close")
	}
	if _, ok := <-s.Events(); ok {
		t.Fatal("events were not closed")
	}
}

func TestNativeAttachmentsAndCorrelatedToolEvents(t *testing.T) {
	root := t.TempDir()
	content, err := nativeContent(root, "synthetic", []agentruntime.ImageAttachment{{MimeType: "image/png", Data: []byte("synthetic image")}}, []agentruntime.FileAttachment{{FileName: "../../outside.txt", Data: []byte("synthetic file")}})
	if err != nil {
		t.Fatal(err)
	}
	parts, ok := content.([]map[string]any)
	if !ok || len(parts) != 2 {
		t.Fatal("image/text content missing")
	}
	if _, err := os.Stat(filepath.Join(root, "outside.txt")); !os.IsNotExist(err) {
		t.Fatal("attachment escaped safe store")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	turn := &nativeTurn{ctx: ctx, events: make(chan agentruntime.Event, 8)}
	turn.id.Store("synthetic")
	turn.message(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "tool_use", "id": "tool-1", "name": "Bash", "input": map[string]any{"command": "pwd"}}}}})
	turn.message(map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "tool-1", "content": "/synthetic/cwd", "is_error": false}}}})
	use, result := <-turn.events, <-turn.events
	if use.ToolCallID != "tool-1" || result.ToolCallID != use.ToolCallID || result.ToolResult != "/synthetic/cwd" || result.ToolSuccess == nil || !*result.ToolSuccess {
		t.Fatal("uncorrelated tool events")
	}
}
