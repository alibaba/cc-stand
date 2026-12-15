//go:build !windows

package acpsession

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/alibaba/cc-stand/agent/runtime"
)

func TestQoderACPClientSessionUpdatesAndValueHelpers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sink := newEventSink(16)
	client := newClient(ctx, t.TempDir(), "default", nil, sink)
	client.beginTurn()

	updates := []acp.SessionUpdate{
		acp.UpdateAgentMessageText("answer"),
		acp.UpdateAgentThought(acp.ResourceBlock(acp.EmbeddedResourceResource{
			TextResourceContents: &acp.TextResourceContents{Text: "reasoning", Uri: "file:///reasoning.txt"},
		})),
		acp.StartToolCall("tool-start", "Read file", acp.WithStartRawInput(map[string]any{"path": "README.md"})),
		acp.UpdateToolCall(
			"tool-start",
			acp.WithUpdateRawOutput(map[string]any{"ok": true}),
			acp.WithUpdateStatus(acp.ToolCallStatusCompleted),
		),
		acp.StartToolCall("tool-failed", "Edit file"),
		acp.UpdateToolCall(
			"tool-failed",
			acp.WithUpdateContent([]acp.ToolCallContent{
				acp.ToolContent(acp.TextBlock("failure details")),
				acp.ToolDiffContent("main.go", "new"),
				acp.ToolTerminalRef("terminal-1"),
			}),
			acp.WithUpdateStatus(acp.ToolCallStatusFailed),
		),
		acp.UpdatePlan(acp.PlanEntry{Content: "finish coverage", Status: acp.PlanEntryStatusInProgress}),
	}
	for _, update := range updates {
		if err := client.SessionUpdate(ctx, acp.SessionNotification{SessionId: "session-1", Update: update}); err != nil {
			t.Fatalf("SessionUpdate: %v", err)
		}
	}

	wantTypes := []agentruntime.EventType{
		agentruntime.EventText,
		agentruntime.EventThinking,
		agentruntime.EventToolUse,
		agentruntime.EventToolResult,
		agentruntime.EventToolUse,
		agentruntime.EventToolResult,
		agentruntime.EventThinking,
	}
	got := make([]agentruntime.Event, 0, len(wantTypes))
	for range wantTypes {
		select {
		case event := <-sink.ch:
			got = append(got, event)
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for ACP session update")
		}
	}
	for i, want := range wantTypes {
		if got[i].Type != want || got[i].SessionID != "session-1" {
			t.Fatalf("event[%d] = %#v, want type %s and session ID", i, got[i], want)
		}
	}
	if got[0].Content != "answer" || got[1].Content != "reasoning" {
		t.Fatalf("message/thought events = %#v, %#v", got[0], got[1])
	}
	if got[2].ToolName != "Read file" || got[2].ToolCallID != "tool-start" || !strings.Contains(got[2].ToolInput, "README.md") {
		t.Fatalf("tool start event = %#v", got[2])
	}
	if got[3].ToolSuccess == nil || !*got[3].ToolSuccess || got[3].ToolResult != `{"ok":true}` {
		t.Fatalf("completed tool event = %#v", got[3])
	}
	if got[5].ToolSuccess == nil || *got[5].ToolSuccess || !strings.Contains(got[5].ToolResult, "Agent tool failed") || strings.Contains(got[5].ToolResult, "failure details") {
		t.Fatalf("failed tool event = %#v", got[5])
	}
	if got[6].Content != "[in_progress] finish coverage" {
		t.Fatalf("plan event = %#v", got[6])
	}
	if text, produced := client.endTurn(); text != "answer" || !produced {
		t.Fatalf("turn text = %q produced=%v", text, produced)
	}
	client.beginTurn()
	if text, produced := client.endTurn(); text != "" || produced {
		t.Fatalf("beginTurn did not clear text: %q produced=%v", text, produced)
	}

	for _, update := range []acp.SessionUpdate{
		acp.UpdateAgentMessageText(""),
		acp.UpdateAgentThoughtText(""),
		acp.UpdateToolCall("silent"),
		acp.UpdatePlan(),
		{},
	} {
		if err := client.SessionUpdate(ctx, acp.SessionNotification{SessionId: "session-1", Update: update}); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case event := <-sink.ch:
		t.Fatalf("empty updates emitted %#v", event)
	default:
	}

	if got := contentBlockText(acp.ImageBlock("AA==", "image/png")); got != "" {
		t.Fatalf("image content text = %q", got)
	}
	if got := toolCallResultText("plain output", nil); got != "plain output" {
		t.Fatalf("plain tool output = %q", got)
	}
	if got := toolCallResultText(nil, nil); got != "" {
		t.Fatalf("empty tool output = %q", got)
	}
	if got := anyToStringMap(nil); len(got) != 0 {
		t.Fatalf("nil map = %#v", got)
	}
	direct := map[string]any{"key": "value"}
	copyMap := anyToStringMap(direct)
	copyMap["key"] = "changed"
	if direct["key"] != "value" {
		t.Fatal("anyToStringMap returned the original map")
	}
	if got := anyToStringMap("value"); got["value"] != `"value"` {
		t.Fatalf("scalar map = %#v", got)
	}
	if got := anyToStringMap(func() {}); got["value"] == nil {
		t.Fatalf("unmarshalable map = %#v", got)
	}
	if compactJSON(nil) != "" || compactJSON("text") != "text" || compactJSON(map[string]int{"n": 1}) != `{"n":1}` {
		t.Fatal("compactJSON did not normalize supported values")
	}
	if got := compactJSON(func() {}); !strings.Contains(got, "0x") {
		t.Fatalf("compactJSON fallback = %q", got)
	}
}

func TestQoderACPClientPermissionCancellationAndErrors(t *testing.T) {
	request := acp.RequestPermissionRequest{
		SessionId: "session-1",
		Options: []acp.PermissionOption{
			{OptionId: "allow-once", Kind: acp.PermissionOptionKindAllowOnce, Name: "Allow"},
			{OptionId: "reject-once", Kind: acp.PermissionOptionKindRejectOnce, Name: "Reject"},
		},
		ToolCall: acp.ToolCallUpdate{ToolCallId: "tool-1", RawInput: "raw"},
	}

	requestCtx, cancelRequest := context.WithCancel(context.Background())
	cancelRequest()
	requestSink := newEventSink(2)
	requestClient := newClient(context.Background(), t.TempDir(), "default", nil, requestSink)
	response, err := requestClient.RequestPermission(requestCtx, request)
	if err != nil || response.Outcome.Cancelled == nil {
		t.Fatalf("request cancellation = %#v, %v", response, err)
	}
	<-requestSink.ch

	clientCtx, cancelClient := context.WithCancel(context.Background())
	cancelClient()
	clientSink := newEventSink(2)
	cancelledClient := newClient(clientCtx, t.TempDir(), "default", nil, clientSink)
	response, err = cancelledClient.RequestPermission(context.Background(), request)
	if err != nil || response.Outcome.Cancelled == nil {
		t.Fatalf("client cancellation = %#v, %v", response, err)
	}
	// emit selects between delivering the event and the already-cancelled client
	// context. Either outcome is valid, so only validate an event when one won
	// that race instead of waiting forever for an optional delivery.
	select {
	case event := <-clientSink.ch:
		if event.Type != agentruntime.EventPermissionRequest {
			t.Fatalf("cancelled client event = %#v", event)
		}
	default:
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sink := newEventSink(2)
	client := newClient(ctx, t.TempDir(), "default", nil, sink)
	result := make(chan acp.RequestPermissionResponse, 1)
	go func() {
		response, _ := client.RequestPermission(context.Background(), request)
		result <- response
	}()
	select {
	case event := <-sink.ch:
		if event.Type != agentruntime.EventPermissionRequest || event.ToolName != "Agent tool" {
			t.Fatalf("permission event = %#v", event)
		}
	case <-time.After(time.Second):
		t.Fatal("permission event timeout")
	}
	client.cancelPendingPermissions()
	select {
	case response = <-result:
		if response.Outcome.Selected == nil || response.Outcome.Selected.OptionId != "reject-once" {
			t.Fatalf("cancel pending response = %#v", response)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel pending response timeout")
	}

	if err := client.respondPermission("missing", agentruntime.PermissionResult{Behavior: "allow"}); err == nil {
		t.Fatal("missing permission request was accepted")
	}
	pending := &pendingPermission{result: make(chan agentruntime.PermissionResult, 1)}
	client.permissionsMu.Lock()
	client.permissions["duplicate"] = pending
	client.permissionsMu.Unlock()
	if err := client.respondPermission(" duplicate ", agentruntime.PermissionResult{Behavior: "allow"}); err != nil {
		t.Fatal(err)
	}
	if err := client.respondPermission("duplicate", agentruntime.PermissionResult{Behavior: "allow"}); err == nil {
		t.Fatal("duplicate permission answer was accepted")
	}

	client.emit(agentruntime.Event{Type: agentruntime.EventText})
	clientWithoutSink := newClient(ctx, t.TempDir(), "default", nil, nil)
	clientWithoutSink.emit(agentruntime.Event{Type: agentruntime.EventText})
	if _, ok := selectACPOption(nil, true, false); ok {
		t.Fatal("empty permission options produced a selection")
	}
}

func TestQoderACPClientFilesystemAndTerminalFailureBranches(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := newClient(ctx, root, "default", nil, nil)
	t.Cleanup(client.closeTerminals)

	if _, err := client.ReadTextFile(ctx, acp.ReadTextFileRequest{Path: "relative.txt"}); err == nil {
		t.Fatal("relative read path was accepted")
	}
	missing := filepath.Join(root, "missing.txt")
	if _, err := client.ReadTextFile(ctx, acp.ReadTextFileRequest{Path: missing}); err == nil {
		t.Fatal("missing read path was accepted")
	}
	file := filepath.Join(root, "file.txt")
	if err := os.WriteFile(file, []byte("one\ntwo"), 0o644); err != nil {
		t.Fatal(err)
	}
	line, limit := 99, 1
	read, err := client.ReadTextFile(ctx, acp.ReadTextFileRequest{Path: file, Line: &line, Limit: &limit})
	if err != nil || read.Content != "" {
		t.Fatalf("read past end = %#v, %v", read, err)
	}
	negative := -1
	read, err = client.ReadTextFile(ctx, acp.ReadTextFileRequest{Path: file, Limit: &negative})
	if err != nil || read.Content != "one\ntwo" {
		t.Fatalf("negative limit read = %#v, %v", read, err)
	}
	if _, err := client.WriteTextFile(ctx, acp.WriteTextFileRequest{Path: filepath.Join(filepath.Dir(root), "outside.txt"), Content: "no"}); err == nil {
		t.Fatal("outside write path was accepted")
	}
	missingRoot := filepath.Join(t.TempDir(), "missing-root")
	if _, err := resolvePath(missingRoot, filepath.Join(missingRoot, "child"), true); err == nil {
		t.Fatal("missing root was accepted")
	}

	fileCWD := file
	if _, err := client.CreateTerminal(ctx, acp.CreateTerminalRequest{Command: "/bin/true", Cwd: &fileCWD}); err == nil {
		t.Fatal("file terminal cwd was accepted")
	}
	for _, variable := range []acp.EnvVariable{
		{Name: "", Value: "x"},
		{Name: "A=B", Value: "x"},
		{Name: "VALID", Value: "bad\x00value"},
	} {
		if _, err := client.CreateTerminal(ctx, acp.CreateTerminalRequest{Command: "/bin/true", Env: []acp.EnvVariable{variable}}); err == nil {
			t.Fatalf("invalid terminal env %#v was accepted", variable)
		}
	}
	if _, err := client.CreateTerminal(ctx, acp.CreateTerminalRequest{Command: filepath.Join(root, "not-a-command")}); err == nil {
		t.Fatal("missing terminal command was accepted")
	}

	outputLimit := 3
	terminal, err := client.CreateTerminal(ctx, acp.CreateTerminalRequest{
		Command: "/bin/sh", Args: []string{"-c", "printf 'éabc'; exit 7"}, OutputByteLimit: &outputLimit,
	})
	if err != nil {
		t.Fatal(err)
	}
	wait, err := client.WaitForTerminalExit(ctx, acp.WaitForTerminalExitRequest{TerminalId: terminal.TerminalId})
	if err != nil || wait.ExitCode == nil || *wait.ExitCode != 7 {
		t.Fatalf("terminal failure wait = %#v, %v", wait, err)
	}
	output, err := client.TerminalOutput(ctx, acp.TerminalOutputRequest{TerminalId: terminal.TerminalId})
	if err != nil || output.Output != "abc" || !output.Truncated || output.ExitStatus == nil {
		t.Fatalf("terminal failure output = %#v, %v", output, err)
	}
	if _, err := client.KillTerminal(ctx, acp.KillTerminalRequest{TerminalId: terminal.TerminalId}); err != nil {
		t.Fatalf("kill completed terminal: %v", err)
	}
	if _, err := client.ReleaseTerminal(ctx, acp.ReleaseTerminalRequest{TerminalId: terminal.TerminalId}); err != nil {
		t.Fatalf("release completed terminal: %v", err)
	}

	for _, call := range []func() error{
		func() error {
			_, err := client.KillTerminal(ctx, acp.KillTerminalRequest{TerminalId: "missing"})
			return err
		},
		func() error {
			_, err := client.TerminalOutput(ctx, acp.TerminalOutputRequest{TerminalId: "missing"})
			return err
		},
		func() error {
			_, err := client.WaitForTerminalExit(ctx, acp.WaitForTerminalExitRequest{TerminalId: "missing"})
			return err
		},
		func() error {
			_, err := client.ReleaseTerminal(ctx, acp.ReleaseTerminalRequest{TerminalId: "missing"})
			return err
		},
	} {
		if err := call(); err == nil {
			t.Fatal("missing terminal operation succeeded")
		}
	}

	active, err := client.CreateTerminal(ctx, acp.CreateTerminalRequest{Command: "/bin/sh", Args: []string{"-c", "sleep 30"}})
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, cancelWait := context.WithCancel(context.Background())
	cancelWait()
	if _, err := client.WaitForTerminalExit(waitCtx, acp.WaitForTerminalExitRequest{TerminalId: active.TerminalId}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled terminal wait error = %v", err)
	}
	if _, err := client.KillTerminal(ctx, acp.KillTerminalRequest{TerminalId: active.TerminalId}); err != nil {
		t.Fatalf("kill active terminal: %v", err)
	}
	finishCtx, cancelFinish := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelFinish()
	if _, err := client.WaitForTerminalExit(finishCtx, acp.WaitForTerminalExitRequest{TerminalId: active.TerminalId}); err != nil {
		t.Fatalf("wait killed terminal: %v", err)
	}
	_, _ = client.ReleaseTerminal(ctx, acp.ReleaseTerminalRequest{TerminalId: active.TerminalId})

	released, err := client.CreateTerminal(ctx, acp.CreateTerminalRequest{Command: "/bin/sh", Args: []string{"-c", "sleep 30"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.ReleaseTerminal(ctx, acp.ReleaseTerminalRequest{TerminalId: released.TerminalId}); err != nil {
		t.Fatalf("release active terminal: %v", err)
	}
	closed, err := client.CreateTerminal(ctx, acp.CreateTerminalRequest{Command: "/bin/sh", Args: []string{"-c", "sleep 30"}})
	if err != nil {
		t.Fatal(err)
	}
	client.closeTerminals()
	if _, err := client.terminal(closed.TerminalId); err == nil {
		t.Fatal("closeTerminals retained terminal")
	}
}

func TestQoderProcessBuffersAndEventSinkEdges(t *testing.T) {
	var nilProcess *process
	if nilProcess.Close() != nil {
		t.Fatal("nil ACP process helpers failed")
	}
	proc := &process{stderr: &lockedTailBuffer{limit: 4}}
	if _, err := proc.stderr.Write([]byte("abcdef")); err != nil {
		t.Fatal(err)
	}
	if proc.stderr.String() != "cdef" {
		t.Fatalf("stderr buffer = %q", proc.stderr.String())
	}
	waitErr := errors.New("wait failed")
	proc.waitMu.Lock()
	proc.waitErr = waitErr
	proc.waitMu.Unlock()
	if !errors.Is(proc.WaitErr(), waitErr) {
		t.Fatalf("WaitErr = %v", proc.WaitErr())
	}

	buffer := &terminalTailBuffer{limit: 3}
	n, err := buffer.Write([]byte("éabc"))
	if err != nil || n != len([]byte("éabc")) || buffer.String() != "abc" || !buffer.Truncated() {
		t.Fatalf("terminal tail buffer = n:%d text:%q truncated:%v err:%v", n, buffer.String(), buffer.Truncated(), err)
	}

	var nilSink *eventSink
	nilSink.emit(context.Background(), agentruntime.Event{Type: agentruntime.EventText})
	nilSink.close()
	sink := newEventSink(1)
	sink.emit(context.Background(), agentruntime.Event{Type: agentruntime.EventText, Content: "one"})
	sink.close()
	sink.close()
	sink.emit(context.Background(), agentruntime.Event{Type: agentruntime.EventText, Content: "ignored"})
	event, ok := <-sink.ch
	if !ok || event.Content != "one" {
		t.Fatalf("closed sink first event = %#v, %v", event, ok)
	}
	if _, ok := <-sink.ch; ok {
		t.Fatal("closed sink accepted a later event")
	}
}
