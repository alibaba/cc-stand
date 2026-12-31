package larkcli

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Runs against the installed sidecar, or the staged binary on desktop CI.
// Synthetic credentials stay under a fresh HOME. A closed loopback proxy
// rejects external requests before any OAuth or app registration can occur.
func TestNativeLark1098(t *testing.T) {
	bin := os.Getenv("CC_STAND_TEST_NATIVE_LARK")
	if bin == "" {
		t.Skip("set CC_STAND_TEST_NATIVE_LARK to an isolated lark-cli 1.0.98 binary")
	}
	home := t.TempDir()
	// A fresh HOME alone still lets lark-cli 1.0.98 query the macOS
	// Keychain. Seed its file store so synthetic app setup stays headless.
	store := filepath.Join(home, "Library", "Application Support", "lark-cli")
	if err := os.MkdirAll(store, 0700); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	rand.Read(key)
	if err := os.WriteFile(filepath.Join(store, "master.key.file"), key, 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "separate config")
	for key, value := range map[string]string{"HOME": home, "PATH": "/usr/bin:/bin", "HTTPS_PROXY": "http://127.0.0.1:1", "HTTP_PROXY": "http://127.0.0.1:1", "NO_PROXY": "", "no_proxy": "", "LARK_CLI_NO_PROXY": "", "LARKSUITE_CLI_CONFIG_DIR": dir, "LARKSUITE_CLI_NO_UPDATE_NOTIFIER": "1", "LARKSUITE_CLI_NO_SKILLS_NOTIFIER": "1"} {
		t.Setenv(key, value)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--version")
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "LARKSUITE_CLI_CONFIG_DIR=" + dir, "LARKSUITE_CLI_NO_UPDATE_NOTIFIER=1", "LARKSUITE_CLI_NO_SKILLS_NOTIFIER=1"}
	version, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(version)) != "lark-cli version 1.0.98" {
		t.Fatal("unexpected native version", string(version), err)
	}
	t.Log(strings.TrimSpace(string(version)))
	t.Setenv("OPENCLAW_HOME", filepath.Join(home, "openclaw"))
	t.Setenv("HERMES_HOME", filepath.Join(home, "hermes"))
	// Model an interrupted configuration with no app credentials.
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"apps":[{"name":"first","appId":"","brand":"feishu","users":[]}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	a := NewInstance("first", dir, bin)
	before, err := a.Profiles(ctx)
	if err != nil || len(before) != 1 || before[0].Name != "first" || before[0].AppID != "" {
		t.Fatal("expected one incomplete profile", err)
	}
	for i, name := range []string{"first", "second"} {
		id := []string{"cli_a111111111111111", "cli_a222222222222222"}[i]
		if got, err := a.WithProfile(name).InitApp(ctx, "feishu", id, "synthetic-secret", nil); err != nil || got != id {
			t.Fatal(name, err)
		}
	}
	list, err := a.Profiles(ctx)
	if err != nil || len(list) != 2 || list[0].Name != "first" || list[0].AppID != "cli_a111111111111111" || list[1].Name != "second" {
		t.Fatal("config init did not preserve both profiles", err)
	}
	config, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil || strings.Contains(string(config), "synthetic-secret") {
		t.Fatal("expected encrypted CLI storage", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".lark-cli", "config.json")); !os.IsNotExist(err) {
		t.Fatal("default profile modified")
	}
	t.Log("config init --name + --app-secret-stdin preserved two isolated profiles")
	t.Log("repaired an empty App ID under simulated OpenClaw and Hermes host environments")
	ghost := a.WithProfile("First")
	for _, args := range [][]string{{"--scope", LoginScopes(true, true), "--no-wait", "--json"}, {"--device-code", "synthetic-device", "--json"}} {
		stdout, stderr, err := ghost.loginCommand(ctx, args...)
		var exit *exec.ExitError
		var doc struct {
			Error struct{ Subtype, Message string }
		}
		if !errors.As(err, &exit) || exit.ExitCode() != 3 || len(stdout) > 0 || json.Unmarshal(stderr, &doc) != nil || doc.Error.Subtype != "not_configured" || doc.Error.Message != `profile "First" not found` {
			t.Fatal("unexpected native failure", err)
		}
		var detail *LoginError
		if !errors.As(loginError(stderr, stdout, noLink), &detail) || detail.Subtype != "not_configured" || detail.Said.ID != "lark.profile_gone" {
			t.Fatal("lost CLI error")
		}
		t.Log(args[0], "rc=3 stderr not_configured, case-sensitive profile lookup")
	}
	_, err = a.StartLogin(ctx, LoginScopes(true, false))
	if err == nil || !strings.Contains(err.Error(), "network, proxy or VPN") {
		t.Fatal("expected device request at closed loopback proxy", err)
	}
	_, err = a.WithProfile("register").InitApp(ctx, "lark", "", "", func(string) {})
	if err == nil || !strings.Contains(err.Error(), "network, proxy or VPN") {
		t.Fatal("expected registration request at closed loopback proxy", err)
	}
	t.Log("auth login --no-wait --json and config init --new --name reached the closed proxy")
}

func TestLoginErrorProjection(t *testing.T) {
	for _, stream := range []string{`{"error":{"message":"web device disabled secret","console_url":"https://open.feishu.cn.invalid/app"}}`, `{"error":{"message":"device disabled secret","console_url":"https://evil@open.feishu.cn"}}`} {
		err := loginError(nil, []byte(stream), noLink).(*LoginError)
		if err.ConsoleURL != "" || err.Said.ID != "lark.device" || strings.Contains(err.Said.Text+err.Said.Detail, "secret") {
			t.Fatal(err)
		}
	}
	if _, err := New(" ").InitApp(t.Context(), "feishu", "cli_example", "value", nil); err == nil {
		t.Fatal("unnamed init accepted")
	}
	env := parseProxy("HTTPSEnable : 1\nHTTPSProxy : 127.0.0.1\nHTTPSPort : 7897")
	if len(env) == 0 || env[0] != "HTTPS_PROXY=http://127.0.0.1:7897" {
		t.Fatal(env)
	}
}
