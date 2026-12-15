package pi

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
)

func TestPiRPCFake(t *testing.T) {
	if os.Getenv("CC_STAND_PI_FAKE") != "1" {
		return
	}
	runFakeRPC()
}

type fakeWire struct {
	Type      string         `json:"type"`
	ID        string         `json:"id,omitempty"`
	Command   string         `json:"command,omitempty"`
	Success   bool           `json:"success"`
	Message   string         `json:"message,omitempty"`
	Provider  string         `json:"provider,omitempty"`
	ModelID   string         `json:"modelId,omitempty"`
	Images    []fakeImage    `json:"images,omitempty"`
	Data      map[string]any `json:"data,omitempty"`
	Error     string         `json:"error,omitempty"`
	Cancelled bool           `json:"cancelled,omitempty"`
}

type fakeImage struct {
	Type     string `json:"type"`
	Data     string `json:"data"`
	MimeType string `json:"mimeType"`
}

func runFakeRPC() {
	scenario := os.Getenv("CC_STAND_PI_FAKE_SCENARIO")
	recordPath := os.Getenv("CC_STAND_PI_FAKE_RECORD")
	record, err := os.OpenFile(recordPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		os.Exit(90)
	}
	defer record.Close()
	writeRecord := func(v any) { _ = json.NewEncoder(record).Encode(v) }
	emit := func(v any) { _ = json.NewEncoder(os.Stdout).Encode(v) }
	arg := func(name string) string {
		for i, value := range os.Args {
			if value == name && i+1 < len(os.Args) {
				return os.Args[i+1]
			}
		}
		return ""
	}
	hasArg := func(name string) bool {
		for _, value := range os.Args {
			if value == name {
				return true
			}
		}
		return false
	}
	cwd, _ := os.Getwd()
	sessionID := arg("--session-id")
	if sessionID == "" && hasArg("--no-session") {
		sessionID = "native-toolless-session"
	}
	sessionFile := arg("--session")
	if sessionFile == "" && sessionID != "" && !hasArg("--no-session") {
		sessionFile = filepath.Join(arg("--session-dir"), sessionID+".jsonl")
	}
	if sessionID == "" && sessionFile != "" {
		data, err := os.ReadFile(sessionFile)
		if err != nil {
			os.Exit(91)
		}
		var header struct {
			ID string `json:"id"`
		}
		line, _, _ := strings.Cut(string(data), "\n")
		if json.Unmarshal([]byte(line), &header) != nil {
			os.Exit(92)
		}
		sessionID = header.ID
	}
	writeRecord(map[string]any{"type": "launch", "args": os.Args, "cwd": cwd, "env": os.Environ(), "sessionId": sessionID, "sessionFile": sessionFile})
	if marker := os.Getenv("CC_STAND_PI_FAKE_CHILD_MARKER"); marker != "" {
		child := exec.Command("sleep", "60")
		if err := child.Start(); err != nil {
			os.Exit(94)
		}
		if err := os.WriteFile(marker, []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
			os.Exit(95)
		}
	}
	if scenario == "exit-before-handshake" {
		os.Exit(0)
	}
	response := func(req fakeWire, success bool, data map[string]any) {
		emit(fakeWire{Type: "response", ID: req.ID, Command: req.Type, Success: success, Data: data})
	}
	persist := func() {
		if sessionFile == "" {
			return
		}
		header := map[string]any{"type": "session", "version": 3, "id": sessionID, "timestamp": "2026-01-01T00:00:00Z", "cwd": cwd}
		data, _ := json.Marshal(header)
		_ = os.WriteFile(sessionFile, append(data, '\n'), 0o600)
	}
	assistantEnd := func(text, stop string) {
		emit(map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": text}}, "stopReason": stop}})
	}
	settle := func(aborted bool) { emit(map[string]any{"type": "agent_settled", "aborted": aborted}) }
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 1024), 4*1024*1024)
	promptCount := 0
	var delayedAck fakeWire
	for scanner.Scan() {
		var req fakeWire
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			os.Exit(93)
		}
		writeRecord(req)
		switch req.Type {
		case "get_state":
			switch scenario {
			case "slow-handshake":
				time.Sleep(21 * time.Second)
			case "extension-ui":
				emit(map[string]any{"type": "extension_ui_request", "id": "synthetic-ui", "method": "select", "title": "private synthetic choice"})
			case "missing-handshake-id":
				emit(map[string]any{"type": "response", "command": "get_state", "success": true, "data": map[string]any{"sessionId": sessionID, "sessionFile": sessionFile}})
				continue
			case "wrong-identity":
				response(req, true, map[string]any{"sessionId": "wrong-native-id", "sessionFile": sessionFile})
				continue
			case "outside-session-file":
				response(req, true, map[string]any{"sessionId": sessionID, "sessionFile": filepath.Join(cwd, "outside.jsonl")})
				continue
			case "symlink-session-file":
				target := filepath.Join(cwd, "outside.jsonl")
				_ = os.WriteFile(target, []byte("synthetic"), 0o600)
				_ = os.Symlink(target, sessionFile)
				response(req, true, map[string]any{"sessionId": sessionID, "sessionFile": sessionFile})
				continue
			}
			inputs := []string{"text", "image"}
			if scenario == "text-only-model" {
				inputs = []string{"text"}
			}
			response(req, true, map[string]any{"sessionId": sessionID, "sessionFile": sessionFile, "isStreaming": false, "model": map[string]any{"input": inputs}})
		case "set_model":
			response(req, true, map[string]any{"provider": req.Provider, "id": req.ModelID, "input": []string{"text", "image"}})
		case "clear_queue", "abort":
			if scenario != "control-hang" {
				response(req, true, nil)
			}
		case "fake_release":
			assistantEnd("released", "stop")
			settle(false)
		case "extension_ui_response":
			// No reply is expected to a host response.
		case "prompt":
			promptCount++
			if delayedAck.ID != "" {
				response(delayedAck, true, map[string]any{"disposition": "started"})
				delayedAck = fakeWire{}
			}
			switch scenario {
			case "reject":
				emit(fakeWire{Type: "response", ID: req.ID, Command: "prompt", Success: false, Error: "private provider detail"})
			case "handled", "queued":
				response(req, true, map[string]any{"disposition": scenario})
			case "event-before-reject":
				emit(map[string]any{"type": "tool_execution_start", "toolCallId": "before-ack", "toolName": "bash", "args": map[string]any{"command": "synthetic"}})
				emit(fakeWire{Type: "response", ID: req.ID, Command: "prompt", Success: false, Error: "private provider detail"})
			case "ack-loss":
				persist()
				os.Exit(0)
			case "leader-exit":
				response(req, true, map[string]any{"disposition": "started"})
				os.Exit(0)
			case "missing-id":
				emit(map[string]any{"type": "response", "command": "prompt", "success": false})
			case "malformed-ack":
				emit(map[string]any{"type": "response", "id": req.ID, "command": "prompt", "success": "not-a-boolean"})
			case "missing-success":
				emit(map[string]any{"type": "response", "id": req.ID, "command": "prompt", "data": map[string]any{"disposition": "started"}})
			case "settle-before-ack":
				if promptCount == 1 {
					delayedAck = req
					assistantEnd("first", "stop")
					settle(false)
				} else {
					response(req, true, map[string]any{"disposition": "started"})
					assistantEnd("second", "stop")
					settle(false)
				}
			case "post-start-failure":
				response(req, true, map[string]any{"disposition": "started"})
				emit(fakeWire{Type: "response", ID: req.ID, Command: "prompt", Success: false, Error: "private persistence detail"})
			case "wait", "close-hang", "stale-interrupt", "capture", "control-hang":
				response(req, true, map[string]any{"disposition": "started"})
				emit(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "text_delta", "contentIndex": 0, "delta": "waiting"}})
			case "text-lifecycle":
				response(req, true, map[string]any{"disposition": "started"})
				emit(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "text_start", "contentIndex": 0}})
				emit(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "text_delta", "contentIndex": 0, "delta": "par"}})
				emit(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "text_delta", "contentIndex": 0, "delta": "tial"}})
				emit(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "text_end", "contentIndex": 0, "content": "partial"}})
				assistantEnd("partial", "stop")
				settle(false)
			case "large-frame":
				emit(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "text_delta", "contentIndex": 0, "delta": strings.Repeat("x", 300*1024)}})
				response(req, true, map[string]any{"disposition": "started"})
				assistantEnd("large complete", "stop")
				settle(false)
			case "toolless-success":
				response(req, true, map[string]any{"disposition": "started"})
				assistantEnd("dream:"+req.Message, "stop")
				settle(false)
			case "backpressure":
				for i := 0; i < 2000; i++ {
					emit(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "text_delta", "contentIndex": 0, "delta": "x"}})
				}
				emit(map[string]any{"type": "tool_execution_start", "toolCallId": "tool-backpressure", "toolName": "read", "args": map[string]any{"path": "synthetic"}})
				emit(map[string]any{"type": "tool_execution_end", "toolCallId": "tool-backpressure", "toolName": "read", "result": map[string]any{"content": []any{map[string]any{"type": "text", "text": "tool output"}}}, "isError": false})
				response(req, true, map[string]any{"disposition": "started"})
				assistantEnd("done", "stop")
				settle(false)
			case "missing-final":
				response(req, true, map[string]any{"disposition": "started"})
				emit(map[string]any{"type": "agent_end", "willRetry": false})
				settle(false)
			case "aborted-after-old-success":
				response(req, true, map[string]any{"disposition": "started"})
				assistantEnd("old success", "stop")
				settle(true)
			case "length-final":
				response(req, true, map[string]any{"disposition": "started"})
				assistantEnd("truncated", "length")
				settle(false)
			case "retry-final":
				response(req, true, map[string]any{"disposition": "started"})
				assistantEnd("retry fragment", "error")
				assistantEnd("authoritative", "stop")
				settle(false)
			default:
				response(req, true, map[string]any{"disposition": "started"})
				persist()
				if len(req.Images) > 0 {
					decoded, _ := base64.StdEncoding.DecodeString(req.Images[0].Data)
					assistantEnd("image:"+string(decoded), "stop")
				} else {
					emit(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "text_delta", "contentIndex": 0, "delta": "partial"}})
					emit(map[string]any{"type": "tool_execution_start", "toolCallId": "call-1", "toolName": "read", "args": map[string]any{"path": "safe.txt"}})
					emit(map[string]any{"type": "tool_execution_end", "toolCallId": "call-1", "toolName": "read", "result": map[string]any{"content": []any{map[string]any{"type": "text", "text": "tool done"}}}, "isError": false})
					assistantEnd("answer:"+req.Message, "stop")
				}
				emit(map[string]any{"type": "agent_end", "willRetry": false})
				settle(false)
			}
		}
	}
	if scenario == "close-hang" {
		time.Sleep(time.Minute)
	}
	os.Exit(0)
}

type piFixture struct {
	agent  *Agent
	work   string
	data   string
	record string
}

func newPiFixture(t *testing.T, scenario string) piFixture {
	t.Helper()
	root := t.TempDir()
	work := filepath.Join(root, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	return newPiFixtureWithDirs(t, scenario, work, filepath.Join(root, "data"), filepath.Join(root, "rpc.jsonl"))
}

func newPiFixtureWithDirs(t *testing.T, scenario, work, data, record string) piFixture {
	t.Helper()
	root := filepath.Dir(record)
	raw, err := New(map[string]any{
		"work_dir": work, "cc_data_dir": data, "cli_path": os.Args[0],
		"cli_args": []string{"-test.run=^TestPiRPCFake$", "--"}, "mode": "auto",
		"system_prompt": "synthetic stable contract", "env": map[string]string{
			"CC_STAND_PI_FAKE": "1", "CC_STAND_PI_FAKE_SCENARIO": scenario,
			"CC_STAND_PI_FAKE_RECORD": record, agentruntime.OwnedProcessRegistryEnv: filepath.Join(root, "owned"),
			"PI_TEST_START_BOUND": "before",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	agent := raw.(*Agent)
	agent.runtimeChecked = true
	return piFixture{agent: agent, work: work, data: data, record: record}
}

func (f piFixture) start(t *testing.T, id string) agentruntime.AgentSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := f.agent.StartSession(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func collectTurn(t *testing.T, s agentruntime.AgentSession) []agentruntime.Event {
	t.Helper()
	var events []agentruntime.Event
	deadline := time.After(8 * time.Second)
	for {
		select {
		case event, ok := <-s.Events():
			if !ok {
				t.Fatalf("event stream closed before terminal: %+v", events)
			}
			events = append(events, event)
			if event.Type == agentruntime.EventResult || event.Type == agentruntime.EventError {
				return events
			}
		case <-deadline:
			t.Fatalf("missing terminal event: %+v", events)
		}
	}
}

func readOneEvent(t *testing.T, s agentruntime.AgentSession) agentruntime.Event {
	t.Helper()
	select {
	case event, ok := <-s.Events():
		if !ok {
			t.Fatal("event stream closed unexpectedly")
		}
		return event
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for protocol event")
		return agentruntime.Event{}
	}
}

func readFakeRecords(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	return rows
}

func TestSessionRootOptionOverridesDerivedStorage(t *testing.T) {
	f := newPiFixture(t, "success")
	customRoot := filepath.Join(t.TempDir(), "custom sessions")
	raw, err := New(map[string]any{
		"work_dir": f.work, "cc_data_dir": f.data, "session_root": customRoot, "cli_path": os.Args[0],
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := raw.(*Agent).sessionRoot; got != customRoot {
		t.Fatalf("session root = %q, want %q", got, customRoot)
	}
}

func TestClosePublishesTerminalForActiveTurn(t *testing.T) {
	f := newPiFixture(t, "wait")
	s := f.start(t, "")
	if err := s.Send("wait", nil, nil); err != nil {
		t.Fatal(err)
	}
	events := make(chan []agentruntime.Event, 1)
	go func() {
		var got []agentruntime.Event
		for event := range s.Events() {
			got = append(got, event)
			if event.Type == agentruntime.EventResult || event.Type == agentruntime.EventError {
				events <- got
				return
			}
		}
	}()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-events:
		if last := got[len(got)-1]; last.Type != agentruntime.EventError || !last.Done {
			t.Fatalf("close terminal = %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("active turn closed without an error terminal")
	}
}

func TestDefinitionAndPermissionModes(t *testing.T) {
	definition := Definition()
	if definition.Type != "pi" || definition.DisplayName != "Pi" || definition.New == nil {
		t.Fatalf("definition = %+v", definition)
	}
	for _, mode := range []string{"", "auto", "yolo"} {
		if _, err := New(map[string]any{"mode": mode, "cli_path": os.Args[0]}); err != nil {
			t.Fatalf("mode %q rejected: %v", mode, err)
		}
	}
	for _, mode := range []string{"suggest", "default", "full-auto", "bypassPermissions"} {
		if _, err := New(map[string]any{"mode": mode, "cli_path": os.Args[0]}); err == nil {
			t.Fatalf("unsupported mode %q accepted", mode)
		}
	}
}

func TestSuccessfulTurnUsesNativeProtocolAndLazyTranscript(t *testing.T) {
	f := newPiFixture(t, "success")
	s := f.start(t, "")
	if s.CurrentSessionID() == "" {
		t.Fatal("missing expected native session ID")
	}
	partition := filepath.Join(f.data, "pi", "sessions")
	entries, err := os.ReadDir(partition)
	if err != nil || len(entries) != 1 {
		t.Fatalf("session partition = %v, %v", entries, err)
	}
	transcript := filepath.Join(partition, entries[0].Name(), s.CurrentSessionID()+".jsonl")
	if _, err := os.Stat(transcript); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("new transcript was not lazy: %v", err)
	}
	if err := s.Send("hello", nil, nil); err != nil {
		t.Fatal(err)
	}
	events := collectTurn(t, s)
	last := events[len(events)-1]
	if last.Type != agentruntime.EventResult || !last.Done || last.Content != "answer:hello" {
		t.Fatalf("terminal = %+v", last)
	}
	var toolUse, toolResult bool
	for _, event := range events {
		if event.Type == agentruntime.EventToolUse && event.ToolCallID == "call-1" {
			toolUse = true
		}
		if event.Type == agentruntime.EventToolResult && event.ToolCallID == "call-1" && event.ToolResult == "tool done" {
			toolResult = true
		}
	}
	if !toolUse || !toolResult {
		t.Fatalf("tool events = %+v", events)
	}
	if _, err := os.Stat(transcript); err != nil {
		t.Fatalf("transcript not persisted: %v", err)
	}
	rows := readFakeRecords(t, f.record)
	var prompt map[string]any
	for _, row := range rows {
		if row["type"] == "prompt" {
			prompt = row
		}
	}
	if prompt == nil || prompt["id"] == "" || prompt["message"] != "hello" {
		t.Fatalf("prompt = %+v", prompt)
	}
	launch := rows[0]
	args := fmt.Sprint(launch["args"])
	for _, want := range []string{"--mode rpc", "--session-id", "--append-system-prompt", "--no-approve"} {
		if !strings.Contains(args, want) {
			t.Fatalf("launch args missing %q: %s", want, args)
		}
	}
}

func TestTextEndDoesNotDuplicateStreamedDeltas(t *testing.T) {
	f := newPiFixture(t, "text-lifecycle")
	s := f.start(t, "")
	if err := s.Send("hello", nil, nil); err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	for _, event := range collectTurn(t, s) {
		if event.Type == agentruntime.EventText {
			text.WriteString(event.Content)
		}
	}
	if got := text.String(); got != "partial" {
		t.Fatalf("streamed text = %q, want %q", got, "partial")
	}
}

func TestLatePromptAckDoesNotDamageSuccessorTurn(t *testing.T) {
	f := newPiFixture(t, "settle-before-ack")
	s := f.start(t, "")
	if err := s.Send("first", nil, nil); err != nil {
		t.Fatal(err)
	}
	first := collectTurn(t, s)
	if last := first[len(first)-1]; last.Type != agentruntime.EventResult || last.Content != "first" {
		t.Fatalf("first terminal = %+v", last)
	}
	if err := s.Send("second", nil, nil); err != nil {
		t.Fatal(err)
	}
	second := collectTurn(t, s)
	if last := second[len(second)-1]; last.Type != agentruntime.EventResult || last.Content != "second" {
		t.Fatalf("late acknowledgement damaged successor: %+v", second)
	}
}

func TestPostStartFailureResponseIsDeliveredErrorWithoutReplay(t *testing.T) {
	f := newPiFixture(t, "post-start-failure")
	s := f.start(t, "")
	if err := s.Send("once", nil, nil); err != nil {
		t.Fatalf("post-start failure was returned as retryable Send error: %v", err)
	}
	events := collectTurn(t, s)
	last := events[len(events)-1]
	if last.Type != agentruntime.EventError || last.Error == nil || strings.Contains(last.Error.Error(), "private persistence detail") {
		t.Fatalf("terminal = %+v", last)
	}
	prompts := 0
	for _, row := range readFakeRecords(t, f.record) {
		if row["type"] == "prompt" {
			prompts++
		}
		if row["type"] == "get_state" && prompts > 0 {
			t.Fatal("adapter inferred failure from get_state")
		}
	}
	if prompts != 1 {
		t.Fatalf("prompt replayed %d times", prompts)
	}
}

func TestHandledAndQueuedAreTerminalFailures(t *testing.T) {
	for _, scenario := range []string{"handled", "queued"} {
		t.Run(scenario, func(t *testing.T) {
			f := newPiFixture(t, scenario)
			s := f.start(t, "")
			if err := s.Send("once", nil, nil); err != nil {
				t.Fatalf("accepted input returned Send error: %v", err)
			}
			events := collectTurn(t, s)
			if last := events[len(events)-1]; last.Type != agentruntime.EventError {
				t.Fatalf("accepted non-started input terminal = %+v", last)
			}
		})
	}
}

func TestSettledRequiresNormalFinalAssistantMessage(t *testing.T) {
	for _, scenario := range []string{"missing-final", "aborted-after-old-success", "length-final"} {
		t.Run(scenario, func(t *testing.T) {
			f := newPiFixture(t, scenario)
			s := f.start(t, "")
			if err := s.Send("once", nil, nil); err != nil {
				t.Fatal(err)
			}
			events := collectTurn(t, s)
			if last := events[len(events)-1]; last.Type != agentruntime.EventError {
				t.Fatalf("invalid settlement succeeded: %+v", events)
			}
		})
	}
}

func TestLastCompleteMessageWinsAcrossRetry(t *testing.T) {
	f := newPiFixture(t, "retry-final")
	s := f.start(t, "")
	if err := s.Send("once", nil, nil); err != nil {
		t.Fatal(err)
	}
	events := collectTurn(t, s)
	if last := events[len(events)-1]; last.Type != agentruntime.EventResult || last.Content != "authoritative" {
		t.Fatalf("terminal = %+v", last)
	}
}

func TestPromptDeliveryClassification(t *testing.T) {
	t.Run("clean preflight rejection is retryable", func(t *testing.T) {
		f := newPiFixture(t, "reject")
		s := f.start(t, "")
		if err := s.Send("once", nil, nil); err == nil {
			t.Fatal("clean preflight rejection was classified as delivered")
		}
		for _, row := range readFakeRecords(t, f.record) {
			if row["type"] == "prompt" {
				return
			}
		}
		t.Fatal("prompt was not written")
	})
	for _, scenario := range []string{"event-before-reject", "ack-loss", "missing-id", "malformed-ack", "missing-success"} {
		t.Run(scenario, func(t *testing.T) {
			f := newPiFixture(t, scenario)
			s := f.start(t, "")
			if err := s.Send("once", nil, nil); err != nil {
				t.Fatalf("ambiguous delivery returned a retryable error: %v", err)
			}
			events := collectTurn(t, s)
			last := events[len(events)-1]
			if last.Type != agentruntime.EventError || last.Error == nil || strings.Contains(last.Error.Error(), "private") {
				t.Fatalf("terminal = %+v", last)
			}
			prompts := 0
			for _, row := range readFakeRecords(t, f.record) {
				if row["type"] == "prompt" {
					prompts++
				}
			}
			if prompts != 1 {
				t.Fatalf("prompt count = %d", prompts)
			}
		})
	}
}

func TestSlashPromptAndNativeImages(t *testing.T) {
	t.Run("slash body is escaped without rewriting", func(t *testing.T) {
		f := newPiFixture(t, "success")
		s := f.start(t, "")
		body := "/help\n/still-text"
		if err := s.Send(body, nil, nil); err != nil {
			t.Fatal(err)
		}
		if events := collectTurn(t, s); events[len(events)-1].Content != "answer:\n"+body {
			t.Fatalf("events = %+v", events)
		}
		for _, row := range readFakeRecords(t, f.record) {
			if row["type"] == "prompt" && row["message"] != "\n"+body {
				t.Fatalf("escaped prompt = %+v", row)
			}
		}
	})
	t.Run("images use native image content", func(t *testing.T) {
		f := newPiFixture(t, "success")
		s := f.start(t, "")
		if err := s.Send("inspect", []agentruntime.ImageAttachment{{MimeType: "image/png", Data: []byte("synthetic-image")}}, nil); err != nil {
			t.Fatal(err)
		}
		if events := collectTurn(t, s); events[len(events)-1].Content != "image:synthetic-image" {
			t.Fatalf("events = %+v", events)
		}
		for _, row := range readFakeRecords(t, f.record) {
			if row["type"] != "prompt" {
				continue
			}
			images, ok := row["images"].([]any)
			if !ok || len(images) != 1 {
				t.Fatalf("native images = %+v", row["images"])
			}
			image := images[0].(map[string]any)
			if image["type"] != "image" || image["mimeType"] != "image/png" || image["data"] != base64.StdEncoding.EncodeToString([]byte("synthetic-image")) {
				t.Fatalf("native image = %+v", image)
			}
			return
		}
		t.Fatal("missing prompt")
	})
	t.Run("text-only model rejects images before prompt delivery", func(t *testing.T) {
		f := newPiFixture(t, "text-only-model")
		s := f.start(t, "")
		err := s.Send("inspect", []agentruntime.ImageAttachment{{MimeType: "image/png", Data: []byte("synthetic-image")}}, nil)
		if err == nil || !strings.Contains(err.Error(), "model does not accept images") {
			t.Fatalf("text-only image delivery error = %v", err)
		}
		for _, row := range readFakeRecords(t, f.record) {
			if row["type"] == "prompt" {
				t.Fatal("prompt delivered to a text-only model")
			}
		}
	})
	t.Run("invalid image fails before prompt delivery", func(t *testing.T) {
		f := newPiFixture(t, "success")
		s := f.start(t, "")
		if err := s.Send("inspect", []agentruntime.ImageAttachment{{MimeType: "image/svg+xml", Data: []byte("private")}}, nil); err == nil {
			t.Fatal("unsupported image was accepted")
		}
		for _, row := range readFakeRecords(t, f.record) {
			if row["type"] == "prompt" {
				t.Fatal("prompt delivered after image validation failure")
			}
		}
	})
}

func TestAttachmentStagingIsAllOrNothing(t *testing.T) {
	t.Run("safe names and complete file references", func(t *testing.T) {
		f := newPiFixture(t, "success")
		s := f.start(t, "")
		files := []agentruntime.FileAttachment{
			{FileName: "../../first.txt", Data: []byte("first")},
			{FileName: `..\\second.txt`, Data: []byte("second")},
		}
		if err := s.Send("read", nil, files); err != nil {
			t.Fatal(err)
		}
		if events := collectTurn(t, s); events[len(events)-1].Type != agentruntime.EventResult {
			t.Fatalf("events = %+v", events)
		}
		var message string
		for _, row := range readFakeRecords(t, f.record) {
			if row["type"] == "prompt" {
				message, _ = row["message"].(string)
			}
		}
		for i, want := range []string{"001-first.txt", "002-second.txt"} {
			if !strings.Contains(message, want) {
				t.Fatalf("prompt lacks safe attachment %q: %q", want, message)
			}
			matches, err := filepath.Glob(filepath.Join(f.work, ".cc-stand", "pi-attachments", "turn-*", want))
			if err != nil || len(matches) != 1 {
				t.Fatalf("attachment %d matches = %v, %v", i, matches, err)
			}
			data, err := os.ReadFile(matches[0])
			if err != nil || string(data) != []string{"first", "second"}[i] {
				t.Fatalf("attachment %d = %q, %v", i, data, err)
			}
		}
		if strings.Contains(message, "../../") || strings.Contains(message, `..\\`) {
			t.Fatalf("unsafe attachment path in prompt: %q", message)
		}
	})
	t.Run("later write failure publishes no partial directory or prompt", func(t *testing.T) {
		f := newPiFixture(t, "success")
		s := f.start(t, "")
		files := []agentruntime.FileAttachment{{FileName: "ok.txt", Data: []byte("ok")}, {FileName: strings.Repeat("x", 300), Data: []byte("bad")}}
		if err := s.Send("read", nil, files); err == nil {
			t.Fatal("staging failure was accepted")
		}
		matches, err := filepath.Glob(filepath.Join(f.work, ".cc-stand", "pi-attachments", "turn-*"))
		if err != nil || len(matches) != 0 {
			t.Fatalf("partial attachment directories = %v, %v", matches, err)
		}
		for _, row := range readFakeRecords(t, f.record) {
			if row["type"] == "prompt" {
				t.Fatal("prompt delivered after partial staging failure")
			}
		}
	})
	t.Run("symlinked staging root is rejected", func(t *testing.T) {
		f := newPiFixture(t, "success")
		if err := os.Mkdir(filepath.Join(f.work, ".cc-stand"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(t.TempDir(), filepath.Join(f.work, ".cc-stand", "pi-attachments")); err != nil {
			t.Fatal(err)
		}
		s := f.start(t, "")
		if err := s.Send("read", nil, []agentruntime.FileAttachment{{FileName: "a.txt", Data: []byte("a")}}); err == nil {
			t.Fatal("symlinked attachment root was accepted")
		}
		for _, row := range readFakeRecords(t, f.record) {
			if row["type"] == "prompt" {
				t.Fatal("prompt delivered through symlinked staging root")
			}
		}
	})
}

func writePiTranscript(t *testing.T, partition, name, id, cwd string) string {
	t.Helper()
	if err := os.MkdirAll(partition, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(partition, name)
	header := map[string]any{"type": "session", "version": 3, "id": id, "timestamp": "2026-01-01T00:00:00Z", "cwd": cwd}
	data, err := json.Marshal(header)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestVerifiedResumeAndCanonicalPartition(t *testing.T) {
	f := newPiFixture(t, "success")
	first := f.start(t, "")
	id := first.CurrentSessionID()
	if err := first.Send("first", nil, nil); err != nil {
		t.Fatal(err)
	}
	_ = collectTurn(t, first)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if !f.agent.ValidateSessionID(context.Background(), id) {
		canonical, _ := filepath.EvalSymlinks(f.work)
		partition := partitionFor(filepath.Join(f.data, "pi", "sessions"), canonical)
		entries, _ := os.ReadDir(partition)
		_, locateErr := locateTranscript(partition, canonical, id)
		t.Fatalf("persisted native session did not validate: id=%q partition=%q entries=%v locate=%v", id, partition, entries, locateErr)
	}
	second := f.start(t, id)
	if second.CurrentSessionID() != id {
		t.Fatalf("resumed ID = %q, want %q", second.CurrentSessionID(), id)
	}
	if err := second.Send("second", nil, nil); err != nil {
		t.Fatal(err)
	}
	if events := collectTurn(t, second); events[len(events)-1].Content != "answer:second" {
		t.Fatalf("resume events = %+v", events)
	}
	launches := 0
	for _, row := range readFakeRecords(t, f.record) {
		if row["type"] == "launch" {
			launches++
			if launches == 2 && !strings.Contains(fmt.Sprint(row["args"]), "--session") {
				t.Fatalf("resume args = %v", row["args"])
			}
		}
	}
	if launches != 2 {
		t.Fatalf("launches = %d", launches)
	}

	canonical, err := filepath.EvalSymlinks(f.work)
	if err != nil {
		t.Fatal(err)
	}
	aliasRoot := t.TempDir()
	alias := filepath.Join(aliasRoot, "alias")
	if err := os.Symlink(canonical, alias); err != nil {
		t.Fatal(err)
	}
	aliased := newPiFixtureWithDirs(t, "success", alias, f.data, filepath.Join(aliasRoot, "alias-rpc.jsonl"))
	if !aliased.agent.ValidateSessionID(context.Background(), id) {
		t.Fatal("canonical symlink alias did not use the same private partition")
	}
}

func TestResumeRejectsInvalidTranscriptsBeforeLaunch(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	for _, test := range []struct {
		name  string
		setup func(*testing.T, piFixture, string)
	}{
		{name: "missing"},
		{name: "corrupt", setup: func(t *testing.T, f piFixture, partition string) {
			if err := os.MkdirAll(partition, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(partition, id+".jsonl"), []byte("not-json\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "wrong header id", setup: func(t *testing.T, f piFixture, partition string) {
			writePiTranscript(t, partition, id+".jsonl", "22222222-2222-4222-8222-222222222222", f.work)
		}},
		{name: "cross cwd", setup: func(t *testing.T, f piFixture, partition string) {
			writePiTranscript(t, partition, id+".jsonl", id, t.TempDir())
		}},
		{name: "ambiguous", setup: func(t *testing.T, f piFixture, partition string) {
			writePiTranscript(t, partition, id+".jsonl", id, f.work)
			writePiTranscript(t, partition, "2026-01-01_"+id+".jsonl", id, f.work)
		}},
		{name: "symlink", setup: func(t *testing.T, f piFixture, partition string) {
			target := writePiTranscript(t, t.TempDir(), id+".jsonl", id, f.work)
			if err := os.MkdirAll(partition, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(partition, id+".jsonl")); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newPiFixture(t, "success")
			canonical, err := filepath.EvalSymlinks(f.work)
			if err != nil {
				t.Fatal(err)
			}
			partition := partitionFor(filepath.Join(f.data, "pi", "sessions"), canonical)
			if test.setup != nil {
				test.setup(t, f, partition)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if _, err := f.agent.StartSession(ctx, id); err == nil {
				t.Fatal("invalid transcript was resumed")
			}
			if _, err := os.Stat(f.record); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("native process launched during invalid resume: %v", err)
			}
			if f.agent.ValidateSessionID(context.Background(), id) {
				t.Fatal("invalid transcript passed ValidateSessionID")
			}
		})
	}
}

func TestPrivateSessionStorageRejectsSymlinkedPartitionParent(t *testing.T) {
	for _, ancestor := range []bool{false, true} {
		t.Run(map[bool]string{false: "root", true: "ancestor"}[ancestor], func(t *testing.T) {
			f := newPiFixture(t, "success")
			root := filepath.Join(f.data, "pi", "sessions")
			target := root
			if ancestor {
				target = filepath.Dir(root)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(t.TempDir(), target); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if _, err := f.agent.StartSession(ctx, ""); err == nil {
				t.Fatal("symlinked private storage was accepted")
			}
		})
	}
}

func TestExactEpochInterruptAndControlOrdering(t *testing.T) {
	t.Run("clear queue precedes abort and responses are correlated", func(t *testing.T) {
		f := newPiFixture(t, "wait")
		s := f.start(t, "")
		if err := s.Send("work", nil, nil); err != nil {
			t.Fatal(err)
		}
		if event := readOneEvent(t, s); event.Content != "waiting" {
			t.Fatalf("initial event = %+v", event)
		}
		interrupt, ok := s.(agentruntime.TurnInterruptCapturer).CaptureTurnInterrupt()
		if !ok {
			t.Fatal("active turn was not capturable")
		}
		if err := interrupt(); err != nil {
			t.Fatal(err)
		}
		events := collectTurn(t, s)
		last := events[len(events)-1]
		if last.Type != agentruntime.EventError || !strings.Contains(last.Error.Error(), "interrupted") {
			t.Fatalf("interrupt terminal = %+v", last)
		}
		// The terminal event precedes async cleanup. Wait for the fake RPC
		// process to drain stdin and finish recording both control requests.
		select {
		case <-s.(*Session).waitDone:
		case <-time.After(5 * time.Second):
			t.Fatal("fake Pi RPC did not exit after interrupt")
		}
		var control []string
		for _, row := range readFakeRecords(t, f.record) {
			if row["type"] == "clear_queue" || row["type"] == "abort" {
				if row["id"] == "" {
					t.Fatalf("control request lacks ID: %+v", row)
				}
				control = append(control, row["type"].(string))
			}
		}
		if fmt.Sprint(control) != "[clear_queue abort]" {
			t.Fatalf("control order = %v", control)
		}
	})
	t.Run("control responses are not required to return", func(t *testing.T) {
		f := newPiFixture(t, "control-hang")
		s := f.start(t, "")
		if err := s.Send("work", nil, nil); err != nil {
			t.Fatal(err)
		}
		_ = readOneEvent(t, s)
		interrupt, _ := s.(agentruntime.TurnInterruptCapturer).CaptureTurnInterrupt()
		returned := make(chan error, 1)
		go func() { returned <- interrupt() }()
		select {
		case err := <-returned:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("interrupt waited for native control responses")
		}
		if events := collectTurn(t, s); events[len(events)-1].Type != agentruntime.EventError {
			t.Fatalf("events = %+v", events)
		}
	})
	t.Run("stale capture cannot affect successor epoch", func(t *testing.T) {
		f := newPiFixture(t, "capture")
		s := f.start(t, "")
		concrete := s.(*Session)
		if err := s.Send("first", nil, nil); err != nil {
			t.Fatal(err)
		}
		_ = readOneEvent(t, s)
		stale, ok := concrete.CaptureTurnInterrupt()
		if !ok {
			t.Fatal("first turn was not capturable")
		}
		if err := concrete.write(map[string]any{"id": "fake-release-1", "type": "fake_release"}); err != nil {
			t.Fatal(err)
		}
		if events := collectTurn(t, s); events[len(events)-1].Type != agentruntime.EventResult {
			t.Fatalf("first events = %+v", events)
		}
		if err := s.Send("second", nil, nil); err != nil {
			t.Fatal(err)
		}
		_ = readOneEvent(t, s)
		if err := stale(); err != nil {
			t.Fatal(err)
		}
		for _, row := range readFakeRecords(t, f.record) {
			if row["type"] == "clear_queue" || row["type"] == "abort" {
				t.Fatalf("stale capture emitted control request: %+v", row)
			}
		}
		if err := concrete.write(map[string]any{"id": "fake-release-2", "type": "fake_release"}); err != nil {
			t.Fatal(err)
		}
		if events := collectTurn(t, s); events[len(events)-1].Type != agentruntime.EventResult {
			t.Fatalf("stale interrupt damaged successor: %+v", events)
		}
	})
}

func TestEventQueueBoundsAndLargeFrames(t *testing.T) {
	t.Run("single legal large frame is preserved", func(t *testing.T) {
		q := newEventQueue()
		large := strings.Repeat("x", maxQueuedDisplayByte+1)
		if !q.publish(agentruntime.Event{Type: agentruntime.EventText, Content: large}, false) {
			t.Fatal("legal large display frame was rejected")
		}
		if !q.publish(agentruntime.Event{Type: agentruntime.EventResult, Done: true}, true) {
			t.Fatal("terminal was rejected behind large frame")
		}
		q.close()
		first, ok := <-q.out
		if !ok || first.Content != large {
			t.Fatalf("large frame length = %d, open = %v", len(first.Content), ok)
		}
		if terminal, ok := <-q.out; !ok || terminal.Type != agentruntime.EventResult {
			t.Fatalf("terminal = %+v, %v", terminal, ok)
		}
	})
	t.Run("coalescing cannot bypass display byte bound", func(t *testing.T) {
		q := newEventQueue()
		defer q.close()
		if !q.publish(agentruntime.Event{Type: agentruntime.EventText, Content: strings.Repeat("x", maxQueuedDisplayByte)}, false) {
			t.Fatal("initial display was rejected")
		}
		if q.publish(agentruntime.Event{Type: agentruntime.EventText, Content: "y"}, false) {
			t.Fatal("coalescing exceeded the display byte budget")
		}
		if !q.publish(agentruntime.Event{Type: agentruntime.EventError, Done: true}, true) {
			t.Fatal("overflow terminal could not use reserved capacity")
		}
	})
	t.Run("critical overflow retains accepted records and terminal", func(t *testing.T) {
		q := newEventQueue()
		if !q.publish(agentruntime.Event{Type: agentruntime.EventText, Content: "in-flight"}, false) {
			t.Fatal("in-flight blocker was rejected")
		}
		// Wait until the pump owns the blocker and is blocked delivering it. This
		// makes queue capacity independent of goroutine scheduling.
		deadline := time.Now().Add(time.Second)
		for {
			q.mu.Lock()
			inFlight := q.display == 0 && len(q.items) == 0
			q.mu.Unlock()
			if inFlight {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("pump did not take the in-flight blocker")
			}
			time.Sleep(time.Millisecond)
		}
		for i := 0; i < maxQueuedEvents-1; i++ {
			if !q.publish(agentruntime.Event{Type: agentruntime.EventToolUse, ToolCallID: fmt.Sprint(i)}, false) {
				t.Fatalf("critical record %d rejected before capacity", i)
			}
		}
		if q.publish(agentruntime.Event{Type: agentruntime.EventToolResult}, false) {
			t.Fatal("critical record exceeded bounded capacity")
		}
		if !q.publish(agentruntime.Event{Type: agentruntime.EventError, Done: true}, true) {
			t.Fatal("terminal did not use reserved slot")
		}
		q.close()
		count := 0
		for event := range q.out {
			count++
			if count == maxQueuedEvents+1 && event.Type != agentruntime.EventError {
				t.Fatalf("last event = %+v", event)
			}
		}
		if count != maxQueuedEvents+1 {
			t.Fatalf("delivered %d events, want %d", count, maxQueuedEvents+1)
		}
	})
}

func TestSlowConsumerDoesNotBlockAckOrLoseControlEvents(t *testing.T) {
	f := newPiFixture(t, "backpressure")
	s := f.start(t, "")
	if err := s.Send("work", nil, nil); err != nil {
		t.Fatal(err)
	}
	events := collectTurn(t, s)
	var text strings.Builder
	var toolUse, toolResult bool
	for _, event := range events {
		if event.Type == agentruntime.EventText {
			text.WriteString(event.Content)
		}
		if event.Type == agentruntime.EventToolUse && event.ToolCallID == "tool-backpressure" {
			toolUse = true
		}
		if event.Type == agentruntime.EventToolResult && event.ToolCallID == "tool-backpressure" {
			toolResult = true
		}
	}
	if text.Len() != 2000 || !toolUse || !toolResult {
		t.Fatalf("backpressure events text=%d use=%v result=%v", text.Len(), toolUse, toolResult)
	}
	if last := events[len(events)-1]; last.Type != agentruntime.EventResult || last.Content != "done" {
		t.Fatalf("terminal = %+v", last)
	}
}

func TestLargeNativeDisplayFrameCompletes(t *testing.T) {
	f := newPiFixture(t, "large-frame")
	s := f.start(t, "")
	if err := s.Send("work", nil, nil); err != nil {
		t.Fatal(err)
	}
	events := collectTurn(t, s)
	var size int
	for _, event := range events {
		size += len(event.Content)
	}
	if last := events[len(events)-1]; last.Type != agentruntime.EventResult || last.Content != "large complete" {
		t.Fatalf("large frame terminal = %+v (size %d)", last, size)
	}
}

func TestNativeHandshakeAllowsProviderInitialization(t *testing.T) {
	f := newPiFixture(t, "slow-handshake")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := f.agent.StartSession(ctx, "")
	if err != nil {
		t.Fatalf("provider initialization exceeded the native startup budget: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestToollessSessionIsolationAndCleanup(t *testing.T) {
	t.Run("configured model is selected after native startup", func(t *testing.T) {
		f := newPiFixture(t, "toolless-success")
		f.agent.model = "direct-glm/glm-5.3-flash"
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s, err := f.agent.StartToollessSession(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		rows := readFakeRecords(t, f.record)
		if args := fmt.Sprint(rows[0]["args"]); strings.Contains(args, "--model") {
			t.Fatalf("toolless startup must not combine --no-session with --model: %s", args)
		}
		for _, row := range rows {
			if row["type"] == "set_model" && row["provider"] == "direct-glm" && row["modelId"] == "glm-5.3-flash" {
				return
			}
		}
		t.Fatalf("configured toolless model was not selected after startup: %+v", rows)
	})
	t.Run("explicit controlled resources and native result", func(t *testing.T) {
		f := newPiFixture(t, "toolless-success")
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s, err := f.agent.StartToollessSession(ctx)
		if err != nil {
			t.Fatal(err)
		}
		concrete := s.(*Session)
		temporaryCWD := concrete.identity.cwd
		if temporaryCWD == f.work || !strings.Contains(filepath.Base(temporaryCWD), "cc-stand-pi-output-only-") {
			t.Fatalf("toolless cwd = %q", temporaryCWD)
		}
		for _, path := range []string{concrete.basePath, concrete.promptPath} {
			info, err := os.Lstat(path)
			if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
				t.Fatalf("controlled prompt %q = %v, %v", path, info, err)
			}
		}
		if err := s.Send("answer", nil, nil); err != nil {
			t.Fatal(err)
		}
		if events := collectTurn(t, s); events[len(events)-1].Content != "dream:answer" {
			t.Fatalf("toolless events = %+v", events)
		}
		if got := s.CurrentSessionID(); got != "native-toolless-session" {
			t.Fatalf("toolless native session ID = %q", got)
		}
		rows := readFakeRecords(t, f.record)
		args := fmt.Sprint(rows[0]["args"])
		for _, want := range []string{"--no-session", "--no-tools", "--no-extensions", "--no-mcp", "--no-skills", "--no-prompt-templates", "--no-context-files", "--system-prompt", "--append-system-prompt"} {
			if !strings.Contains(args, want) {
				t.Fatalf("toolless args missing %q: %s", want, args)
			}
		}
		if strings.Contains(args, "--session-id") {
			t.Fatalf("toolless args must not pin an ephemeral native session ID: %s", args)
		}
		if err := s.(agentruntime.EphemeralSessionCloser).CloseEphemeral(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(temporaryCWD); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("toolless temporary resources remain: %v", err)
		}
		matches, err := filepath.Glob(filepath.Join(f.data, "pi", "sessions", "*", "*.jsonl"))
		if err != nil || len(matches) != 0 {
			t.Fatalf("toolless transcripts = %v, %v", matches, err)
		}
	})
	t.Run("tool event violates output-only contract", func(t *testing.T) {
		f := newPiFixture(t, "success")
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s, err := f.agent.StartToollessSession(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		if err := s.Send("answer", nil, nil); err != nil {
			t.Fatal(err)
		}
		events := collectTurn(t, s)
		if last := events[len(events)-1]; last.Type != agentruntime.EventError || !strings.Contains(last.Error.Error(), "toolless_violation") {
			t.Fatalf("toolless violation terminal = %+v", last)
		}
	})
}

func TestExtensionUIRequestIsCancelled(t *testing.T) {
	f := newPiFixture(t, "extension-ui")
	s := f.start(t, "")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, row := range readFakeRecords(t, f.record) {
		if row["type"] == "extension_ui_response" {
			if row["id"] != "synthetic-ui" || row["cancelled"] != true {
				t.Fatalf("UI cancellation = %+v", row)
			}
			return
		}
	}
	t.Fatal("extension UI request was not cancelled")
}

func TestSendWithProgressCancellationBeforeWriteDeliversNothing(t *testing.T) {
	f := newPiFixture(t, "success")
	s := f.start(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.(agentruntime.SessionProgressSender).SendWithProgress(ctx, "private", nil, nil, nil); err == nil {
		t.Fatal("pre-cancelled send was accepted")
	}
	for _, row := range readFakeRecords(t, f.record) {
		if row["type"] == "prompt" {
			t.Fatal("pre-cancelled send wrote a prompt")
		}
	}
	if err := s.Send("next", nil, nil); err != nil {
		t.Fatalf("pre-write cancellation poisoned session: %v", err)
	}
	if events := collectTurn(t, s); events[len(events)-1].Type != agentruntime.EventResult {
		t.Fatalf("next events = %+v", events)
	}
}

func TestStartupIdentityFailuresAreBoundedAndSanitized(t *testing.T) {
	for _, scenario := range []string{"exit-before-handshake", "missing-handshake-id", "wrong-identity", "outside-session-file", "symlink-session-file"} {
		t.Run(scenario, func(t *testing.T) {
			f := newPiFixture(t, scenario)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			s, err := f.agent.StartSession(ctx, "")
			if err == nil {
				_ = s.Close()
				t.Fatal("invalid native startup was accepted")
			}
			if strings.Contains(err.Error(), f.work) || strings.Contains(err.Error(), f.data) {
				t.Fatalf("startup error leaked private path: %v", err)
			}
			rows := readFakeRecords(t, f.record)
			for _, row := range rows {
				if row["type"] == "prompt" {
					t.Fatal("prompt delivered during invalid startup")
				}
			}
			matches, globErr := filepath.Glob(filepath.Join(f.data, "pi", "sessions", "*", ".cc-stand-append-*"))
			if globErr != nil || len(matches) != 0 {
				t.Fatalf("startup prompt files remain = %v, %v", matches, globErr)
			}
		})
	}
}

func TestUniqueRequestIDsAcrossTurns(t *testing.T) {
	f := newPiFixture(t, "success")
	s := f.start(t, "")
	for _, prompt := range []string{"first", "second"} {
		if err := s.Send(prompt, nil, nil); err != nil {
			t.Fatal(err)
		}
		if events := collectTurn(t, s); events[len(events)-1].Type != agentruntime.EventResult {
			t.Fatalf("events = %+v", events)
		}
	}
	seen := map[string]string{}
	for _, row := range readFakeRecords(t, f.record) {
		id, _ := row["id"].(string)
		if id == "" {
			continue
		}
		typeName, _ := row["type"].(string)
		if previous, exists := seen[id]; exists {
			t.Fatalf("request ID %q reused by %s and %s", id, previous, typeName)
		}
		seen[id] = typeName
	}
	if len(seen) != 3 {
		t.Fatalf("request IDs = %+v", seen)
	}
}

func TestRoleTrustGateArguments(t *testing.T) {
	for _, role := range []string{"proxy", "execution"} {
		t.Run(role, func(t *testing.T) {
			f := newPiFixture(t, "success")
			f.agent.role = role
			s := f.start(t, "")
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			args := fmt.Sprint(readFakeRecords(t, f.record)[0]["args"])
			hasNoApprove := strings.Contains(args, "--no-approve")
			if hasNoApprove != (role == "proxy") {
				t.Fatalf("role %s trust args = %s", role, args)
			}
		})
	}
}

func TestSessionEnvironmentIsStartBound(t *testing.T) {
	f := newPiFixture(t, "success")
	f.agent.SetSessionEnv([]string{"PI_TEST_START_BOUND=first"})
	first := f.start(t, "")
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	f.agent.SetSessionEnv([]string{"PI_TEST_START_BOUND=second"})
	second := f.start(t, "")
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	var launches []map[string]any
	for _, row := range readFakeRecords(t, f.record) {
		if row["type"] == "launch" {
			launches = append(launches, row)
		}
	}
	if len(launches) != 2 {
		t.Fatalf("launches = %d", len(launches))
	}
	for i, want := range []string{"PI_TEST_START_BOUND=first", "PI_TEST_START_BOUND=second"} {
		env := fmt.Sprint(launches[i]["env"])
		if !strings.Contains(env, want) {
			t.Fatalf("launch %d environment lacks %q", i, want)
		}
		other := []string{"PI_TEST_START_BOUND=second", "PI_TEST_START_BOUND=first"}[i]
		if strings.Contains(env, other) {
			t.Fatalf("launch %d observed later environment %q", i, other)
		}
	}
}
