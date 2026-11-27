package acpsession

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
)

func TestClientRPCFilesTerminalsAndPermissions(t *testing.T) {
	root := t.TempDir()
	c := newClient(t.Context(), root, "yolo", nil, nil)
	defer c.closeTerminals()
	call := func(method string, params any) any {
		t.Helper()
		data, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		response, rpcErr := c.handleRequest(t.Context(), method, data)
		if rpcErr != nil {
			t.Fatalf("%s: %v", method, rpcErr)
		}
		return response
	}
	path := filepath.Join(root, "result.txt")
	call("fs/write_text_file", acp.WriteTextFileRequest{Path: path, Content: "ACP result"})
	read := call("fs/read_text_file", acp.ReadTextFileRequest{Path: path}).(acp.ReadTextFileResponse)
	if read.Content != "ACP result" {
		t.Fatalf("read back = %q", read.Content)
	}
	permission := call("session/request_permission", acp.RequestPermissionRequest{Options: []acp.PermissionOption{{OptionId: "once", Kind: acp.PermissionOptionKindAllowOnce}}}).(acp.RequestPermissionResponse)
	if permission.Outcome.Selected == nil || permission.Outcome.Selected.OptionId != "once" {
		t.Fatal("allow-once option lost")
	}
	for _, test := range []struct {
		method, data string
		code         int
	}{
		{"unknown", `{}`, -32601},
		{"fs/read_text_file", `{"synthetic-secret":`, -32602},
		{"fs/read_text_file", `{"path":"relative"}`, -32603},
		{"terminal/output", `{"terminalId":"missing"}`, -32603},
	} {
		_, err := c.handleRequest(t.Context(), test.method, json.RawMessage(test.data))
		if err == nil || err.Code != test.code || strings.Contains(err.Error(), "synthetic-secret") {
			t.Fatalf("%s error = %v", test.method, err)
		}
	}
	if runtime.GOOS == "windows" {
		return
	}
	terminal := call("terminal/create", acp.CreateTerminalRequest{Command: "/bin/sh", Args: []string{"-c", "printf ACP; exit 7"}}).(acp.CreateTerminalResponse)
	wait := call("terminal/wait_for_exit", acp.WaitForTerminalExitRequest{TerminalId: terminal.TerminalId}).(acp.WaitForTerminalExitResponse)
	if wait.ExitCode == nil || *wait.ExitCode != 7 {
		t.Fatalf("wait = %#v", wait)
	}
	output := call("terminal/output", acp.TerminalOutputRequest{TerminalId: terminal.TerminalId}).(acp.TerminalOutputResponse)
	if output.Output != "ACP" {
		t.Fatalf("terminal output = %#v", output)
	}
	call("terminal/kill", acp.KillTerminalRequest{TerminalId: terminal.TerminalId})
	call("terminal/release", acp.ReleaseTerminalRequest{TerminalId: terminal.TerminalId})
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

func TestPublicModelDiscoveryErrorOmitsArbitraryProviderFacts(t *testing.T) {
	for _, private := range []any{"/synthetic-private/path", "synthetic-private-token", "synthetic-private-payload"} {
		err := fmt.Errorf("acp: start: %v", private)
		if got := PublicModelDiscoveryError(err).Error(); strings.Contains(got, fmt.Sprint(private)) {
			t.Fatalf("discovery diagnostic exposed %q: %s", private, got)
		}
	}
	if got := PublicModelDiscoveryError(ErrModelCatalogUnavailable); !errors.Is(got, ErrModelCatalogUnavailable) {
		t.Fatalf("empty catalog reason = %v", got)
	}
}

func TestRPCPreservesCancellationAndProtocolErrorCodes(t *testing.T) {
	for _, err := range []error{context.Canceled, context.DeadlineExceeded} {
		if !errors.Is(publicError(err), err) {
			t.Fatalf("lost cancellation identity: %v", err)
		}
	}
	want := acp.NewInvalidParams(map[string]any{"field": "path"})
	_, got := dispatch(t.Context(), json.RawMessage(`{}`), func(context.Context, struct{}) (struct{}, error) { return struct{}{}, want })
	if got != want {
		t.Fatalf("protocol error changed: %v", got)
	}
}
