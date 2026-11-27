//go:build !windows

package qwenwork

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestResumeReplacesProcessAndReusesSharedIdentity(t *testing.T) {
	m, old := authFixture(t, time.Hour)
	before, err := os.ReadFile(m.path())
	if err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	bin := filepath.Join(t.TempDir(), "original native cli")
	quoted := "'" + strings.ReplaceAll(os.Args[0], "'", "'\\''") + "'"
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec "+quoted+" -test.run=^TestResumeNativeHelper$ -- \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestResumeLauncherHelper$")
	cmd.Env = append(os.Environ(), "CC_STAND_QWEN_RESUME_HELPER=1", "QW_TEST_DIR="+m.dir,
		"QW_TEST_CWD="+cwd, "QW_TEST_BIN="+bin, "QODERCN_JOB_TOKEN=synthetic-wrong",
		"QODERCN_REFRESH_TOKEN=synthetic-must-not-inherit", "QODER_SDK_AUTH_PAYLOAD_FILE=synthetic-must-not-inherit")
	cmd.Stdin = strings.NewReader("synthetic manual input")
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("resume failed: %v", err)
	}
	var got struct {
		PID                        int
		CWD, Input                 string
		Args                       []string
		Token                      string
		Scene, Endpoint, ConfigDir string
		RefreshInherited           bool
	}
	if err := json.Unmarshal(output, &got); err != nil {
		t.Fatalf("native output was not structured: %v", err)
	}
	canonical, _ := canonicalDir(cwd)
	if got.PID != cmd.Process.Pid || got.CWD != canonical || got.Input != "synthetic manual input" {
		t.Fatalf("foreground process/stdio was not preserved: %+v", got)
	}
	if got.Token != old.Access || got.RefreshInherited || got.Scene != "qwork" || got.Endpoint != gateway || got.ConfigDir != filepath.Join(m.dir, "cli") {
		t.Fatal("native CLI did not receive the shared group's access-only environment")
	}
	args := strings.Join(got.Args, " ")
	if !strings.Contains(args, "--resume synthetic-existing-session") || !strings.Contains(args, "--model synthetic-model") || strings.Contains(args, "--print") || strings.Contains(args, "stream-json") || strings.Contains(args, old.Access) || strings.Contains(args, old.Refresh) {
		t.Fatalf("incorrect interactive arguments: %v", got.Args)
	}
	after, _ := os.ReadFile(m.path())
	if string(before) != string(after) {
		t.Fatal("valid shared credentials were replaced or refreshed")
	}
}

func TestResumeLauncherHelper(t *testing.T) {
	if os.Getenv("CC_STAND_QWEN_RESUME_HELPER") != "1" {
		return
	}
	err := Resume(context.Background(), map[string]any{"auth_dir": os.Getenv("QW_TEST_DIR"),
		"work_dir": os.Getenv("QW_TEST_CWD"), "qoderclicn_bin": os.Getenv("QW_TEST_BIN"), "model": "synthetic-model"}, "synthetic-existing-session")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(1)
}

func TestResumeNativeHelper(t *testing.T) {
	if os.Getenv("CC_STAND_QWEN_RESUME_HELPER") != "1" {
		return
	}
	var token struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal([]byte(os.Getenv("QODERCN_JOB_TOKEN")), &token)
	cwd, _ := os.Getwd()
	input, _ := io.ReadAll(os.Stdin)
	var args []string
	for i, a := range os.Args {
		if a == "--" {
			args = os.Args[i+1:]
			break
		}
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"PID": os.Getpid(), "CWD": cwd,
		"Input": string(input), "Args": args, "Token": token.Token, "Scene": os.Getenv("QODERCN_SCENE"),
		"Endpoint": os.Getenv("QODERCN_SERVER_ENDPOINT"), "ConfigDir": os.Getenv("QODERCN_CONFIG_DIR"),
		"RefreshInherited": os.Getenv("QODERCN_REFRESH_TOKEN") != "" || os.Getenv("QODER_SDK_AUTH_PAYLOAD_FILE") != ""})
	os.Exit(0)
}

func TestPrepareResumeRefreshesBeforeInteractiveLaunch(t *testing.T) {
	m, old := authFixture(t, time.Minute)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/deviceToken/refresh":
			calls.Add(1)
			writeJSON(w, map[string]any{"device_token": testToken("next", m.now().Add(time.Hour).Unix()), "refresh_token": "synthetic-next-refresh", "expires_in": 3600})
		case "/api/v1/adapter/user/account-context":
			writeJSON(w, accountJSON(testIdentity))
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	m.baseURL = server.URL
	cfg := nativeConfig{WorkDir: t.TempDir(), ConfigDir: filepath.Join(m.dir, "cli"), Env: os.Environ()}
	for range 2 {
		prepared, err := prepareResume(t.Context(), m, cfg)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range prepared.Env {
			if strings.HasPrefix(item, "QODERCN_JOB_TOKEN=") && (strings.Contains(item, old.Access) || strings.Contains(item, "refresh")) {
				t.Fatal("resume passed stale or refresh credentials")
			}
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("refresh calls=%d", calls.Load())
	}
	stored, err := m.read()
	if err != nil || stored.Refresh != "synthetic-next-refresh" {
		t.Fatal("rotated credentials not shared with subsequent tasks")
	}
}

func TestResumeRejectsInvalidIdentityOrWorkspaceBeforeAuth(t *testing.T) {
	root := t.TempDir()
	authDir := filepath.Join(root, "no-login")
	for _, id := range []string{"", "--last", "../other-session", "s\nother", "s\x00other"} {
		if err := Resume(t.Context(), map[string]any{"auth_dir": authDir, "work_dir": root, "qoderclicn_bin": os.Args[0]}, id); err == nil {
			t.Fatal("invalid session ID accepted")
		}
	}
	for _, cwd := range []string{"relative", filepath.Join(root, "missing")} {
		if err := Resume(t.Context(), map[string]any{"auth_dir": authDir, "work_dir": cwd, "qoderclicn_bin": os.Args[0]}, "existing"); err == nil {
			t.Fatal("invalid workspace accepted")
		}
	}
	if _, err := os.Stat(authDir); !os.IsNotExist(err) {
		t.Fatal("invalid launch touched shared credentials")
	}
}
