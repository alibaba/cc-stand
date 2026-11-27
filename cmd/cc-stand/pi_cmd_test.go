package main

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestPiResumeCommandFreezesExplicitIdentity(t *testing.T) {
	root := t.TempDir()
	sessionRoot := filepath.Join(root, "private sessions")
	var out, errOut bytes.Buffer
	calls := 0
	resume := func(_ context.Context, opts map[string]any, sessionID string) error {
		calls++
		if sessionID != "existing-session" || opts["work_dir"] != root || opts["session_root"] != sessionRoot || opts["cli_path"] != "/opt/pi/bin/pi" ||
			opts["model"] != "synthetic-model" || opts["thinking"] != "low" {
			t.Fatalf("session=%q options=%v", sessionID, opts)
		}
		cliArgs, ok := opts["cli_args"].([]string)
		if !ok || len(cliArgs) != 1 || cliArgs[0] != "--synthetic-flag" {
			t.Fatalf("cli_args = %#v", opts["cli_args"])
		}
		return nil
	}
	args := []string{"resume", "--session", "existing-session", "--cwd", root, "--session-root", sessionRoot, "--cli-path", "/opt/pi/bin/pi",
		"--model", "synthetic-model", "--thinking", "low", "--cli-args", `["--synthetic-flag"]`}
	if code := runPiWithResume(args, &out, &errOut, resume); code != 0 || calls != 1 {
		t.Fatalf("code=%d calls=%d err=%s", code, calls, errOut.String())
	}
	if code := runPiWithResume([]string{"resume", "--cwd", root, "--session-root", sessionRoot}, &out, &errOut, resume); code != 2 || calls != 1 {
		t.Fatalf("missing session code=%d calls=%d", code, calls)
	}
	if code := runPiWithResume([]string{"resume", "--session", "s", "--cwd", root}, &out, &errOut, resume); code != 2 || calls != 1 {
		t.Fatalf("missing storage code=%d calls=%d", code, calls)
	}
	resumeErr := errors.New("synthetic resume failure")
	resume = func(context.Context, map[string]any, string) error { return resumeErr }
	if code := runPiWithResume(args, &out, &errOut, resume); code != 1 || !bytes.Contains(errOut.Bytes(), []byte("synthetic resume failure")) {
		t.Fatalf("failure code=%d err=%s", code, errOut.String())
	}
}

func TestPiHelpDoesNotLaunchCLI(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"resume", "--help"}} {
		var out, errOut bytes.Buffer
		code := runPiWithResume(args, &out, &errOut, func(context.Context, map[string]any, string) error {
			t.Fatal("help launched native CLI")
			return nil
		})
		if code != 0 || out.Len()+errOut.Len() == 0 {
			t.Fatalf("args=%v code=%d", args, code)
		}
	}
}
