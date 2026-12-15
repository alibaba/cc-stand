//go:build windows

package bridge

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	if os.Getenv(shellExampleHelperEnv) == "1" {
		if len(os.Args) != 3 || os.Args[1] != "reply" || os.Args[2] != "-stdin" {
			os.Exit(11)
		}
		body, err := io.ReadAll(os.Stdin)
		body = bytes.TrimPrefix(body, []byte{0xef, 0xbb, 0xbf})
		if err != nil || string(body) != os.Getenv(shellExampleHelperBodyEnv) {
			os.Exit(12)
		}
		if capturePath := os.Getenv(shellExampleCaptureEnv); capturePath != "" {
			if err := os.WriteFile(capturePath, body, 0o600); err != nil {
				os.Exit(13)
			}
		}
		_, _ = io.WriteString(os.Stdout, `{"status":"draft_created"}`)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestReplyStdinExampleWindowsExecutesPilotPathWithSpaces(t *testing.T) {
	scenario := loadReplyCommandScenario(t)
	pilotDir := filepath.Join(t.TempDir(), "pilot dir")
	if err := os.MkdirAll(pilotDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pilot := filepath.Join(pilotDir, "cc-stand.exe")
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := copyFile(testBinary, pilot); err != nil {
		t.Fatal(err)
	}

	t.Setenv(shellExampleHelperEnv, "1")
	t.Setenv(shellExampleHelperBodyEnv, scenario.Expect.DraftContains)
	capturePath := filepath.Join(t.TempDir(), "reply.capture")
	t.Setenv(shellExampleCaptureEnv, capturePath)
	script := replyStdinExample("windows", pilot, "", "", scenario.Expect.DraftContains)
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("execute generated PowerShell example: %v\n%s\nscript:\n%s", err, output, script)
	}
	if !strings.Contains(string(output), "draft_created") {
		t.Fatalf("generated PowerShell example did not preserve child output: %s\nscript:\n%s", output, script)
	}
	captured, err := os.ReadFile(capturePath)
	if err != nil {
		t.Fatalf("read captured reply body: %v", err)
	}
	if string(captured) != scenario.Expect.DraftContains {
		t.Fatalf("captured reply body = %q, want %q", captured, scenario.Expect.DraftContains)
	}
}

func copyFile(source, target string) error {
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	return os.WriteFile(target, data, 0o755)
}
