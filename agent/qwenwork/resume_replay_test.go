//go:build !windows

package qwenwork

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/creack/pty"
)

// Opt-in production check: a synthetic stream-json conversation is displayed by
// the original CLI's TUI through the built cc-stand launcher. No TUI prompt or
// external message is submitted. Credentials are shared, never copied to a fixture.
func TestQwenWorkTerminalResumeReplay(t *testing.T) {
	if os.Getenv("CC_STAND_QWEN_TERMINAL_REPLAY") != "1" {
		t.Skip("set CC_STAND_QWEN_TERMINAL_REPLAY=1 and CC_STAND_TEST_BIN to a built CLI")
	}
	launcher := os.Getenv("CC_STAND_TEST_BIN")
	if !filepath.IsAbs(launcher) {
		t.Fatal("CC_STAND_TEST_BIN must be the absolute built CLI path")
	}
	authDir := os.Getenv("CC_STAND_QWENWORK_AUTH_DIR")
	if authDir == "" {
		authDir = DefaultAuthDir()
	}
	credentials := filepath.Join(authDir, "credentials.json")
	before, err := os.ReadFile(credentials)
	if err != nil {
		t.Fatal("normal group login is required before running this replay")
	}
	root := t.TempDir()
	cwd, configDir := filepath.Join(root, "workspace"), filepath.Join(root, "cli")
	if err := os.Mkdir(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := New(map[string]any{"auth_dir": authDir, "work_dir": cwd, "config_dir": configDir})
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Stop()
	a := raw.(*Agent)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	s, err := a.StartSession(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	nonce := "QW-TERMINAL-" + time.Now().UTC().Format("150405.000000")
	if err := s.Send("只回复以下验证字符串，不要调用工具或发消息："+nonce, nil, nil); err != nil {
		t.Fatal(err)
	}
	toolCalls := 0
	modelReply := ""
	done := false
	for !done {
		select {
		case event := <-s.Events():
			switch event.Type {
			case agentruntime.EventToolUse:
				toolCalls++
			case agentruntime.EventPermissionRequest:
				_ = s.RespondPermission(event.RequestID, agentruntime.PermissionResult{Behavior: "deny"})
			case agentruntime.EventResult:
				modelReply, done = event.Content, true
			case agentruntime.EventError:
				t.Fatal("native synthetic model turn failed")
			}
		case <-ctx.Done():
			t.Fatal("native synthetic model turn timed out")
		}
	}
	id := s.CurrentSessionID()
	if id == "" || !strings.Contains(modelReply, nonce) || toolCalls != 0 {
		t.Fatal("synthetic session did not meet the output-only replay contract")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(launcher, "qwenwork", "resume", "--session", id, "--cwd", cwd,
		"--auth-dir", authDir, "--config-dir", configDir, "--qoderclicn-bin", a.bin)
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "DISABLE_AUTO_UPDATE=1")
	terminal, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 40, Cols: 160})
	if err != nil {
		t.Fatal("interactive launcher failed to start")
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	cleaned := false
	cleanup := func() {
		if cleaned {
			return
		}
		cleaned = true
		_ = cmd.Process.Signal(syscall.SIGTERM)
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		select {
		case <-waited:
		case <-time.After(2 * time.Second):
			_ = cmd.Process.Kill()
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			_ = terminal.Close()
			select {
			case <-waited:
			case <-time.After(2 * time.Second):
				t.Error("interactive process did not terminate")
			}
		}
		_ = terminal.Close()
	}
	defer cleanup()
	restored := make(chan bool, 1)
	go func() {
		var output strings.Builder
		buffer := make([]byte, 4096)
		for output.Len() < 2<<20 {
			n, err := terminal.Read(buffer)
			output.Write(buffer[:n])
			if strings.Contains(output.String(), nonce) {
				restored <- true
				_, _ = io.Copy(io.Discard, terminal)
				return
			}
			if err != nil {
				break
			}
		}
		restored <- false
	}()
	select {
	case ok := <-restored:
		if !ok {
			t.Fatal("the original TUI did not display the restored synthetic history")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the original TUI did not display the restored synthetic history before timeout")
	}
	cleanup()
	if t.Failed() {
		return
	}
	after, err := os.ReadFile(credentials)
	unchanged := err == nil && sha256.Sum256(before) == sha256.Sum256(after)
	if !unchanged {
		t.Fatal("this replay unexpectedly changed the shared credential store")
	}
	record := map[string]any{"schema": 1, "verified_at": time.Now().UTC().Format(time.RFC3339),
		"native_session_to_tui": true, "original_session_history_displayed": true,
		"interactive_process_cleanup_confirmed": true,
		"credential_store_reused":               true, "credential_store_unchanged": unchanged,
		"model_tool_calls": toolCalls, "tui_prompts_submitted": 0, "dws_writes": 0}
	if path := os.Getenv("CC_STAND_QWEN_TERMINAL_REPLAY_OUT"); path != "" {
		data, _ := json.MarshalIndent(record, "", "  ")
		if err := os.WriteFile(path, append(data, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
}
