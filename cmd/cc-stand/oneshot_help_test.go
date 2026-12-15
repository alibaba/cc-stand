package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/bridge"
)

func TestOneShotHelpExitsZero(t *testing.T) {
	t.Setenv("EDITOR", "false")
	t.Setenv("VISUAL", "")
	t.Setenv(bridge.ProxySubscriptionEnv, "")
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "")
	t.Setenv("CC_STAND_EXEC_ID", "")

	cases := []struct {
		name string
		run  func(stdout, stderr io.Writer) error
		need string
	}{
		{"handoff-id --help", func(stdout, stderr io.Writer) error {
			if code := runHandoffIDCommand([]string{"--help"}, stdout, stderr); code != 0 {
				return fmt.Errorf("exit %d", code)
			}
			return nil
		}, "stable-key"},
		{"handoff-id -h", func(stdout, stderr io.Writer) error {
			if code := runHandoffIDCommand([]string{"-h"}, stdout, stderr); code != 0 {
				return fmt.Errorf("exit %d", code)
			}
			return nil
		}, "stable-key"},
		{"todo --help", func(stdout, stderr io.Writer) error {
			return runTodoCommand([]string{"--help"}, stdout)
		}, "list|get"},
		{"todo list --help", func(stdout, stderr io.Writer) error {
			return runTodoCommand([]string{"list", "--help"}, stdout)
		}, "item-id"},
		{"todo get -h", func(stdout, stderr io.Writer) error {
			return runTodoCommand([]string{"get", "-h"}, stdout)
		}, "task-id"},
		{"mission --help", func(stdout, stderr io.Writer) error {
			return runMissionCommand([]string{"--help"}, strings.NewReader(""), stdout)
		}, "--scope"},
		{"mission list --help", func(stdout, stderr io.Writer) error {
			return runMissionCommand([]string{"list", "--help"}, strings.NewReader(""), stdout)
		}, "scope"},
		{"mission start --help", func(stdout, stderr io.Writer) error {
			return runMissionCommand([]string{"start", "--help"}, strings.NewReader(""), stdout)
		}, "stdin"},
		{"mission show --help", func(stdout, stderr io.Writer) error {
			return runMissionCommand([]string{"show", "--help"}, strings.NewReader(""), stdout)
		}, "offset"},
		{"mission update --help", func(stdout, stderr io.Writer) error {
			return runMissionCommand([]string{"update", "--help"}, strings.NewReader(""), stdout)
		}, "stdin"},
		{"mission archive --help", func(stdout, stderr io.Writer) error {
			return runMissionCommand([]string{"archive", "--help"}, strings.NewReader(""), stdout)
		}, "subscription"},
		{"act --help", func(stdout, stderr io.Writer) error {
			return runActCommand([]string{"--help"}, strings.NewReader(""), stdout)
		}, "stdin"},
		{"react-text --help", func(stdout, stderr io.Writer) error {
			return runReactTextCommand([]string{"--help"}, stdout)
		}, "-message-id"},
		{"react --help", func(stdout, stderr io.Writer) error {
			return runEmojiCommand([]string{"--help"}, false, stdout)
		}, "-message-id"},
		{"unreact --help", func(stdout, stderr io.Writer) error {
			return runEmojiCommand([]string{"--help"}, true, stdout)
		}, "-message-id"},
		{"progress --help", func(stdout, stderr io.Writer) error {
			return runProgressCommand([]string{"--help"}, stdout)
		}, "kind"},
		{"ignore --help", func(stdout, stderr io.Writer) error {
			return runIgnoreCommand([]string{"--help"}, stdout)
		}, "-item"},
		{"rich --help", func(stdout, stderr io.Writer) error {
			runRich([]string{"--help"})
			return nil
		}, "list|read|search"},
		{"rich list --help", func(stdout, stderr io.Writer) error {
			return runRichListCommand([]string{"--help"}, stdout)
		}, "format"},
		{"rich read --help", func(stdout, stderr io.Writer) error {
			return runRichReadCommand([]string{"--help"}, stdout)
		}, "minutes-id"},
		{"rich search --help", func(stdout, stderr io.Writer) error {
			runRichSearch([]string{"--help"})
			return nil
		}, "limit"},
		{"prompt --help", func(stdout, stderr io.Writer) error {
			return runPromptCommand([]string{"--help"}, strings.NewReader(""), stdout)
		}, "--json"},
		{"prompt show --help", func(stdout, stderr io.Writer) error {
			return runPromptCommand([]string{"show", "--help"}, strings.NewReader(""), stdout)
		}, "json"},
		{"prompt edit --help", func(stdout, stderr io.Writer) error {
			return runPromptCommand([]string{"edit", "--help"}, strings.NewReader(""), stdout)
		}, "prompt edit"},
		{"prompt set --help", func(stdout, stderr io.Writer) error {
			return runPromptCommand([]string{"set", "--help"}, strings.NewReader(""), stdout)
		}, "file"},
		{"prompt preset --help", func(stdout, stderr io.Writer) error {
			return runPromptCommand([]string{"preset", "--help"}, strings.NewReader(""), stdout)
		}, "role"},
		{"prompt reset --help", func(stdout, stderr io.Writer) error {
			return runPromptCommand([]string{"reset", "--help"}, strings.NewReader(""), stdout)
		}, "prompt reset"},
		{"prompt preview --help", func(stdout, stderr io.Writer) error {
			return runPromptCommand([]string{"preview", "--help"}, strings.NewReader(""), stdout)
		}, "subscription"},
		{"prompt subscription --help", func(stdout, stderr io.Writer) error {
			return runPromptCommand([]string{"subscription", "--help"}, strings.NewReader(""), stdout)
		}, "prompt"},
		{"prompt subscription show --help", func(stdout, stderr io.Writer) error {
			return runPromptCommand([]string{"subscription", "show", "--help"}, strings.NewReader(""), stdout)
		}, "json"},
		{"recall --help", func(stdout, stderr io.Writer) error {
			return runRecallCommand([]string{"--help"}, stdout)
		}, "--item"},
		{"health --help", func(stdout, stderr io.Writer) error {
			if code := runHealthCommand([]string{"--help"}, stdout, stderr); code != 0 {
				return fmt.Errorf("exit %d", code)
			}
			return nil
		}, "--source"},
		{"agent --help", func(stdout, stderr io.Writer) error {
			runAgent([]string{"--help"})
			return nil
		}, "--config"},
		{"search --help", func(stdout, stderr io.Writer) error {
			runSearch([]string{"--help"})
			return nil
		}, "--exclude-muted"},
		{"search person --help", func(stdout, stderr io.Writer) error {
			runSearch([]string{"person", "--help"})
			return nil
		}, "--json"},
		{"search group --help", func(stdout, stderr io.Writer) error {
			runSearch([]string{"group", "--help"})
			return nil
		}, "--json"},
		{"execution --help", func(stdout, stderr io.Writer) error {
			runExecution([]string{"--help"})
			return nil
		}, "--id"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := collectHelp(t, tc.run)
			if err != nil {
				t.Fatalf("exit error: %v\n%s", err, got)
			}
			if strings.Contains(got, "help requested") {
				t.Fatalf("help was reported as a parse error:\n%s", got)
			}
			if !strings.Contains(strings.ToLower(got), "usage") && !strings.Contains(got, "用法") {
				t.Fatalf("missing usage:\n%s", got)
			}
			if tc.need != "" && !strings.Contains(got, tc.need) {
				t.Fatalf("missing %q:\n%s", tc.need, got)
			}
		})
	}
}

func collectHelp(t *testing.T, run func(stdout, stderr io.Writer) error) (string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	var runErr error
	out, errOut := captureStd(t, func() {
		runErr = run(&stdout, &stderr)
	})
	return stdout.String() + stderr.String() + out + errOut, runErr
}

func captureStd(t *testing.T, fn func()) (string, string) {
	t.Helper()
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = outW.Close() }()
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = errW.Close() }()
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outW, errW
	defer func() {
		os.Stdout, os.Stderr = oldOut, oldErr
	}()
	fn()
	_ = outW.Close()
	_ = errW.Close()
	var outBuf, errBuf bytes.Buffer
	if _, err := io.Copy(&outBuf, outR); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(&errBuf, errR); err != nil {
		t.Fatal(err)
	}
	return outBuf.String(), errBuf.String()
}
