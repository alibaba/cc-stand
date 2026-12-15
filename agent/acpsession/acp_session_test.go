//go:build !windows

package acpsession

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/alibaba/cc-stand/agent/runtime"
)

func installFakeQoderACP(t *testing.T, handler string) (string, string) {
	t.Helper()
	binDir := t.TempDir()
	argsPath := filepath.Join(binDir, "args.txt")
	messagesPath := filepath.Join(binDir, "messages.txt")
	script := `#!/bin/sh
printf '%s\n' "$@" > "$QODER_ARGS_FILE"
if [ -n "${QODER_PWD_FILE:-}" ]; then
  pwd > "$QODER_PWD_FILE"
fi
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$QODER_MESSAGES_FILE"
` + handler + `
done
`
	path := filepath.Join(binDir, "qodercli")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QODER_ARGS_FILE", argsPath)
	t.Setenv("QODER_MESSAGES_FILE", messagesPath)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return argsPath, messagesPath
}

func waitQoderResult(t *testing.T, events <-chan agentruntime.Event) agentruntime.Event {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case event, ok := <-events:
			if !ok {
				t.Fatal("Qoder events closed before result")
			}
			if event.Type == agentruntime.EventError {
				t.Fatalf("Qoder ACP error: %v", event.Error)
			}
			if event.Type == agentruntime.EventResult {
				return event
			}
		case <-timer.C:
			t.Fatal("timeout waiting for Qoder ACP result")
		}
	}
}

func TestQoderACPClientPermissionRoundTripAndYOLO(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sink := newEventSink(4)
	client := newClient(ctx, t.TempDir(), "default", nil, sink)
	request := acp.RequestPermissionRequest{
		SessionId: "session-1",
		Options: []acp.PermissionOption{
			{OptionId: "allow-once", Kind: acp.PermissionOptionKindAllowOnce, Name: "Allow once"},
			{OptionId: "reject-once", Kind: acp.PermissionOptionKindRejectOnce, Name: "Reject"},
		},
		ToolCall: acp.ToolCallUpdate{ToolCallId: "tool-1", Title: acp.Ptr("Run tests"), RawInput: map[string]any{"command": "go test ./..."}},
	}
	response := make(chan acp.RequestPermissionResponse, 1)
	go func() {
		result, _ := client.RequestPermission(ctx, request)
		response <- result
	}()
	event := <-sink.ch
	if event.Type != agentruntime.EventPermissionRequest || event.RequestID == "" || event.ToolCallID != "tool-1" {
		t.Fatalf("permission event = %#v", event)
	}
	if err := client.respondPermission(event.RequestID, agentruntime.PermissionResult{Behavior: "allow"}); err != nil {
		t.Fatal(err)
	}
	result := <-response
	if result.Outcome.Selected == nil || result.Outcome.Selected.OptionId != "allow-once" {
		t.Fatalf("permission response = %#v", result)
	}

	yolo := newClient(ctx, t.TempDir(), "yolo", nil, newEventSink(1))
	request.Options = append(request.Options, acp.PermissionOption{OptionId: "allow-always", Kind: acp.PermissionOptionKindAllowAlways, Name: "Always"})
	result, err := yolo.RequestPermission(ctx, request)
	if err != nil || result.Outcome.Selected == nil || result.Outcome.Selected.OptionId != "allow-once" {
		t.Fatalf("YOLO permission response = %#v, %v", result, err)
	}
}

func TestQoderACPClientConstrainsFilesystemAndRunsTerminal(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	insideFile := filepath.Join(root, "inside.txt")
	if err := os.WriteFile(insideFile, []byte("one\ntwo\nthree"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := newClient(ctx, root, "default", []string{"QODER_TERMINAL_TEST=yes"}, nil)
	line, limit := 2, 1
	read, err := client.ReadTextFile(ctx, acp.ReadTextFileRequest{Path: insideFile, Line: &line, Limit: &limit})
	if err != nil || read.Content != "two" {
		t.Fatalf("read inside = %#v, %v", read, err)
	}
	writePath := filepath.Join(root, "new", "file.txt")
	if _, err := client.WriteTextFile(ctx, acp.WriteTextFileRequest{Path: writePath, Content: "ok"}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ReadTextFile(ctx, acp.ReadTextFileRequest{Path: filepath.Join(outside, "secret")}); err == nil {
		t.Fatal("outside read was allowed")
	}
	if _, err := client.WriteTextFile(ctx, acp.WriteTextFileRequest{Path: filepath.Join(root, "escape", "secret"), Content: "bad"}); err == nil {
		t.Fatal("symlink escape write was allowed")
	}

	terminal, err := client.CreateTerminal(ctx, acp.CreateTerminalRequest{
		SessionId: "session-1", Command: "/bin/sh", Args: []string{"-c", `printf '%s' "$QODER_TERMINAL_TEST"`},
	})
	if err != nil {
		t.Fatal(err)
	}
	wait, err := client.WaitForTerminalExit(ctx, acp.WaitForTerminalExitRequest{TerminalId: terminal.TerminalId})
	if err != nil || wait.ExitCode == nil || *wait.ExitCode != 0 {
		t.Fatalf("terminal wait = %#v, %v", wait, err)
	}
	output, err := client.TerminalOutput(ctx, acp.TerminalOutputRequest{TerminalId: terminal.TerminalId})
	if err != nil || output.Output != "yes" || output.ExitStatus == nil {
		t.Fatalf("terminal output = %#v, %v", output, err)
	}
	if _, err := client.ReleaseTerminal(ctx, acp.ReleaseTerminalRequest{TerminalId: terminal.TerminalId}); err != nil {
		t.Fatal(err)
	}
}
