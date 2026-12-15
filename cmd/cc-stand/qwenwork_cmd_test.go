package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
)

func TestQwenWorkCommandReadOnlyStatusAndValidation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "absent")
	var out, errOut bytes.Buffer
	if code := runQwenWork([]string{"status", "--auth-dir", dir}, &out, &errOut); code != 0 || !strings.Contains(out.String(), `"login_required":true`) {
		t.Fatalf("code=%d out=%s err=%s", code, out.String(), errOut.String())
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("status created directory")
	}
	if code := runQwenWork([]string{"status", "--team-id", "synthetic"}, &out, &errOut); code != 2 {
		t.Fatalf("invalid flags=%d", code)
	}
	if err := validateDefaultAgentType("qwenwork"); err != nil {
		t.Fatal(err)
	}
}

func TestQwenWorkHelpReturnsSuccessWithoutReadingIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "invalid-default.yaml")
	if err := os.WriteFile(path, []byte("invalid: [yaml"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_CONFIG", path)
	for _, args := range [][]string{{"--help"}, {"-h"}, {"login", "--help"}, {"status", "--help"}, {"refresh", "--help"}, {"logout", "--help"}, {"resume", "--help"}} {
		var out, errOut bytes.Buffer
		code := runQwenWorkWithResume(args, &out, &errOut, func(context.Context, map[string]any, string) error {
			t.Fatal("help launched the native CLI")
			return nil
		})
		if code != 0 || out.Len()+errOut.Len() == 0 {
			t.Fatalf("args=%v code=%d missing help=%t", args, code, out.Len()+errOut.Len() == 0)
		}
	}
}

func TestQwenWorkResumeResolvesProfileAndExplicitOverrides(t *testing.T) {
	root := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = filepath.Join(root, "data")
	cfg.Agents["qwen"] = dingconfig.AgentConfig{Type: "qwenwork", Model: "synthetic-model", PermissionMode: "bypassPermissions", Options: map[string]any{
		"auth_dir": filepath.Join(root, "account"), "config_dir": filepath.Join(root, "cli"), "qoderclicn_bin": "/synthetic/native"}}
	path := filepath.Join(root, "config.yaml")
	if err := dingconfig.Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	calls := 0
	resume := func(ctx context.Context, opts map[string]any, id string) error {
		calls++
		if ctx.Err() != nil || id != "existing-session" || opts["auth_dir"] != filepath.Join(root, "override") || opts["config_dir"] != filepath.Join(root, "cli") || opts["qoderclicn_bin"] != "/synthetic/native" || opts["work_dir"] != root || opts["model"] != "synthetic-model" || opts["mode"] != "bypassPermissions" {
			t.Fatalf("incorrect resume options: %v", opts)
		}
		return nil
	}
	args := []string{"resume", "--config", path, "--agent", "qwen", "--auth-dir", filepath.Join(root, "override"), "--cwd", root, "--session", "existing-session"}
	if code := runQwenWorkWithResume(args, &out, &errOut, resume); code != 0 || calls != 1 || out.Len() != 0 {
		t.Fatalf("code=%d calls=%d out=%s err=%s", code, calls, out.String(), errOut.String())
	}
	if code := runQwenWorkWithResume([]string{"resume", "--config", path, "--agent", "wrong", "--auth-dir", root, "--session", "s"}, &out, &errOut, resume); code != 1 || calls != 1 {
		t.Fatal("explicit auth-dir bypassed invalid profile validation")
	}
	if code := runQwenWorkWithResume([]string{"resume", "--config", path}, &out, &errOut, resume); code != 2 || calls != 1 {
		t.Fatal("missing session launched a new native session")
	}
}

func TestQwenWorkResumeExplicitIdentityDoesNotReadUnrelatedDefaultConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "invalid-default.yaml")
	if err := os.WriteFile(path, []byte("invalid: [yaml"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_CONFIG", path)
	authDir := filepath.Join(t.TempDir(), "explicit-identity")
	opts, err := qwenWorkResumeOptions("", "", authDir)
	if err != nil || opts["auth_dir"] != authDir {
		t.Fatalf("explicit launch consulted unrelated configuration: %v", err)
	}
	if _, err := qwenWorkResumeOptions(path, "", authDir); err == nil {
		t.Fatal("explicit config failure was silently ignored")
	}
}

func TestQwenWorkAuthDirectoryMatchesRuntimeAndProfile(t *testing.T) {
	root := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = filepath.Join(root, "data")
	cfg.Agents["qwen"] = dingconfig.AgentConfig{Type: "qwenwork", Options: map[string]any{"auth_dir": filepath.Join(root, "account")}}
	path := filepath.Join(root, "config.yaml")
	if err := dingconfig.Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	if got, err := qwenWorkAuthDir(path, "", ""); err != nil || got != filepath.Join(cfg.Runtime.DataDir, "qwenwork") {
		t.Fatalf("default=%q err=%v", got, err)
	}
	if got, err := qwenWorkAuthDir(path, "qwen", ""); err != nil || got != filepath.Join(root, "account") {
		t.Fatalf("profile=%q err=%v", got, err)
	}
	if _, err := qwenWorkAuthDir(path, "missing", ""); err == nil {
		t.Fatal("missing profile accepted")
	}
}
