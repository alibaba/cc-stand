//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/internal/distribution"
)

var ccStandBin string

func TestMain(m *testing.M) {
	bin := strings.TrimSpace(os.Getenv("CC_STAND_TEST_BIN"))
	if bin == "" {
		root, err := repoRoot()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		dir, err := os.MkdirTemp("", "cc-stand-integration-bin-*")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer os.RemoveAll(dir)
		bin = filepath.Join(dir, "cc-stand")
		if os.PathSeparator == '\\' {
			bin += ".exe"
		}
		args := []string{"build", "-o", bin}
		if distribution.IsOSS() {
			args = append(args, "-tags=ccstand_oss")
		}
		cmd := exec.Command("go", append(args, "./cmd/cc-stand")...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err != nil {
			fmt.Fprintf(os.Stderr, "build cc-stand test binary: %v\n%s\n", err, out)
			os.Exit(1)
		}
	}
	ccStandBin = bin
	os.Exit(m.Run())
}

func TestPollOnceUsesConfiguredDataDirAndFakeDWS(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	logPath := filepath.Join(dir, "dws.log")
	dwsBin := writeFakeDWS(t, logPath)
	configPath := writeConfig(t, dir, dataDir, dwsBin, "127.0.0.1:0")

	out := runCCStand(t, configPath, dataDir, "poll-once", "--config", configPath)
	if !strings.Contains(out, "new_messages=1") {
		t.Fatalf("poll-once output = %q, want new_messages=1", out)
	}

	logData, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	logText := string(logData)
	if !strings.Contains(logText, "contact user get-self") {
		t.Fatalf("fake dws log missing get-self call:\n%s", logText)
	}
	if !strings.Contains(logText, "chat message list-direct") {
		t.Fatalf("fake dws log missing list-direct call:\n%s", logText)
	}
	for _, name := range []string{"state.db", "state.db.authoritative"} {
		if _, err := os.Stat(filepath.Join(dataDir, name)); err != nil {
			t.Fatalf("%s not written in configured data dir: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dataDir, "state.json")); !os.IsNotExist(err) {
		t.Fatalf("fresh SQLite state unexpectedly wrote legacy state.json: %v", err)
	}
}

func TestPollOnceRejectsMalformedPrimarySelectorBeforeMessageIO(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	logPath := filepath.Join(dir, "dws.log")
	dwsBin := writeMalformedPrimaryDWS(t, logPath)
	configPath := writeConfig(t, dir, dataDir, dwsBin, "127.0.0.1:0")

	cmd := exec.Command(ccStandBin, "poll-once", "--config", configPath)
	cmd.Env = cleanEnv(configPath, dataDir)
	out, err := cmd.CombinedOutput()
	logData, readErr := os.ReadFile(logPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	logText := string(logData)
	if err == nil {
		t.Fatalf("poll-once succeeded with malformed primary selector:\n%s\ndws calls:\n%s", out, logText)
	}
	if !strings.Contains(string(out), "no stable active primary") {
		t.Fatalf("poll-once error did not expose fail-closed primary discovery:\n%s", out)
	}
	if !strings.Contains(logText, "profile list --format json") {
		t.Fatalf("fake dws log missing profile discovery call:\n%s", logText)
	}
	for _, forbidden := range []string{
		"list-unread-conversations",
		"chat message list-",
		"chat message send",
		"chat message reply",
		"chat message add-emoji",
	} {
		if strings.Contains(logText, forbidden) {
			t.Fatalf("malformed primary selector reached message I/O %q:\n%s", forbidden, logText)
		}
	}
}

func TestServerHTTPLifecycleWithFakeDWS(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	logPath := filepath.Join(dir, "dws.log")
	dwsBin := writeFakeDWS(t, logPath)
	addr := freeAddr(t)
	configPath := writeConfig(t, dir, dataDir, dwsBin, addr)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var output bytes.Buffer
	cmd := exec.CommandContext(ctx, ccStandBin, "server", "--config", configPath, "--data-dir", dataDir, "--addr", addr)
	cmd.Env = cleanEnv(configPath, dataDir)
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatalf("start server: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})

	baseURL := "http://" + addr
	waitForHTTP(t, baseURL+"/healthz", &output)

	var status struct {
		App      string `json:"app"`
		DataDir  string `json:"data_dir"`
		ConfPath string `json:"config_path"`
	}
	getJSON(t, baseURL+"/api/status", &status)
	if status.App != "cc-stand" {
		t.Fatalf("status app = %q, want cc-stand", status.App)
	}
	if status.DataDir != dataDir {
		t.Fatalf("status data_dir = %q, want %q", status.DataDir, dataDir)
	}
	if status.ConfPath != configPath {
		t.Fatalf("status config_path = %q, want %q", status.ConfPath, configPath)
	}

	var pollResp struct {
		NewMessages int `json:"new_messages"`
	}
	postJSON(t, baseURL+"/api/poll-once", nil, &pollResp)
	if pollResp.NewMessages != 1 {
		t.Fatalf("poll-once new_messages = %d, want 1", pollResp.NewMessages)
	}

	var daemonResp struct {
		Status string `json:"status"`
	}
	postJSON(t, baseURL+"/api/daemon/start", nil, &daemonResp)
	if daemonResp.Status != "started" && daemonResp.Status != "running" {
		t.Fatalf("daemon start status = %q", daemonResp.Status)
	}
	postJSON(t, baseURL+"/api/daemon/stop", nil, &daemonResp)
	if daemonResp.Status != "stopped" && daemonResp.Status != "not_running" {
		t.Fatalf("daemon stop status = %q", daemonResp.Status)
	}
}

func TestInitMemoryPartialRoundCapThenResumeCompletes(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	logPath := filepath.Join(dir, "dws.log")
	completeGate := filepath.Join(dir, "complete-gate")
	dwsBin := writeInitMemoryPagedDWS(t, dir, logPath, completeGate)
	configPath := writeConfig(t, dir, dataDir, dwsBin, "127.0.0.1:0")

	since := time.Now().Add(-7 * 24 * time.Hour).Format("2006-01-02 15:04:05")
	msgFile := filepath.Join(dataDir, "messages", "sub_ci_direct.json")

	out := runCCStandStdout(t, configPath, dataDir, "init-memory", "--since", since, "--config", configPath, "sub_ci_direct")
	var first struct {
		Status    string `json:"status"`
		NextSince string `json:"next_since"`
	}
	if err := json.Unmarshal([]byte(out), &first); err != nil {
		t.Fatalf("parse init-memory output: %v\n%s", err, out)
	}
	if first.Status != "partial" {
		t.Fatalf("first run status = %q, want partial\n%s", first.Status, out)
	}
	if first.NextSince == "" {
		t.Fatalf("partial result missing next_since\n%s", out)
	}
	count, cursorSet := readMessageStore(t, msgFile)
	if count == 0 {
		t.Fatal("partial run did not persist any messages")
	}
	if !cursorSet {
		t.Fatal("partial run did not persist init cursor")
	}

	resumeTime, err := time.Parse(time.RFC3339, first.NextSince)
	if err != nil {
		t.Fatalf("parse next_since %q: %v", first.NextSince, err)
	}
	if err := os.WriteFile(completeGate, []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	logBefore, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}

	out = runCCStandStdout(t, configPath, dataDir, "init-memory", "--since", since, "--config", configPath, "sub_ci_direct")
	var second struct {
		Status       string `json:"status"`
		MessageCount int    `json:"message_count"`
	}
	if err := json.Unmarshal([]byte(out), &second); err != nil {
		t.Fatalf("parse resume init-memory output: %v\n%s", err, out)
	}
	if second.Status != "completed" {
		t.Fatalf("resume status = %q, want completed\n%s", second.Status, out)
	}

	logAfter, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	resumeCalls := string(logAfter[len(logBefore):])
	wantResumeAt := "--time " + resumeTime.Format("2006-01-02 15:04:05")
	if !strings.Contains(resumeCalls, wantResumeAt) {
		t.Fatalf("resume did not start from persisted cursor %q:\n%s", wantResumeAt, resumeCalls)
	}

	count, cursorSet = readMessageStore(t, msgFile)
	if cursorSet {
		t.Fatal("completed run left init cursor behind")
	}
	if second.MessageCount < count {
		t.Fatalf("scaffold window = %d messages, store has %d", second.MessageCount, count)
	}
	scaffold := filepath.Join(dataDir, "subscriptions", "sub_ci_direct", "style.md")
	if _, err := os.Stat(scaffold); err != nil {
		t.Fatalf("completed run did not write memory scaffold: %v", err)
	}
}

func readMessageStore(t *testing.T, path string) (count int, cursorSet bool) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read message store: %v", err)
	}
	var store struct {
		Messages   []json.RawMessage `json:"messages"`
		InitCursor *json.RawMessage  `json:"init_cursor"`
	}
	if err := json.Unmarshal(data, &store); err != nil {
		t.Fatalf("parse message store: %v", err)
	}
	return len(store.Messages), store.InitCursor != nil
}

// writeInitMemoryPagedDWS returns a fake dws that pages history forward from
// its own persisted progress instead of honoring --time, so every round
// advances the cursor without ever catching up on a 7-day window. Creating
// the gate file switches it to a single final message near now, letting the
// next run catch up and complete.
func writeInitMemoryPagedDWS(t *testing.T, dir, logPath, completeGate string) string {
	t.Helper()
	bin := filepath.Join(dir, "dws")
	lastMsFile := filepath.Join(dir, "last-ms")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %s
case "$*" in
  *"profile list"*)
    echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","status":"active"}]}'
    ;;
  *"contact user get-self"*|*"contact user search"*)
    echo '{"success":true,"result":[]}'
    ;;
  *"chat message list-direct"*)
    if [ -f %s ]; then
      ms=$(( ($(date +%%s) - 10) * 1000 ))
      printf '{"success":true,"result":{"messages":[{"openMessageId":"msg-final","openConversationId":"cid-ci-1","sender":"Alice","senderUserId":"user-1","senderOpenDingtalkId":"open-user-1","content":"final","createAt":%%s}]}}\n' "$ms"
      exit 0
    fi
    last=$(cat %s 2>/dev/null || echo 0)
    if [ "$last" = "0" ]; then
      last=$(( ($(date +%%s) - 604800 + 60) * 1000 ))
    fi
    start=$(( last / 1000 + 120 ))
    msgs=""
    i=0
    while [ $i -lt 50 ]; do
      ms=$(( (start + i * 120) * 1000 ))
      m="{\"openMessageId\":\"msg-page-$start-$i\",\"openConversationId\":\"cid-ci-1\",\"sender\":\"Alice\",\"senderUserId\":\"user-1\",\"senderOpenDingtalkId\":\"open-user-1\",\"content\":\"page message $i\",\"createAt\":$ms}"
      if [ -z "$msgs" ]; then msgs="$m"; else msgs="$msgs,$m"; fi
      i=$((i + 1))
    done
    echo $(( (start + 49 * 120) * 1000 )) > %s
    printf '{"success":true,"result":{"messages":[%%s]}}\n' "$msgs"
    ;;
  *)
    echo '{"success":true,"result":{}}'
    ;;
esac
`, shellQuote(logPath), shellQuote(completeGate), shellQuote(lastMsFile), shellQuote(lastMsFile))
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func writeConfig(t *testing.T, dir, dataDir, dwsBin, addr string) string {
	t.Helper()
	configPath := filepath.Join(dir, "config.yaml")
	body := fmt.Sprintf(`runtime:
  data_dir: %s
  listen_interval: 1s
  message_process_delay: 10ms
  server_addr: %s
agents: {}
platforms:
  dingtalkdws:
    type: dingtalkdws
    options:
      dws_bin: %s
subscriptions:
  - id: sub_ci_direct
    name: CI Direct
    platform: dingtalkdws
    source:
      type: user
      target: user-1
      target_open_id: open-user-1
    mode: translate_private
    send_policy: approval
    trigger_scope: none
notifications:
  enabled: false
`, yamlQuote(dataDir), yamlQuote(addr), yamlQuote(dwsBin))
	if err := os.WriteFile(configPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return configPath
}

func writeFakeDWS(t *testing.T, logPath string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %s
case "$*" in
  *"profile list"*)
    echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","status":"active"}]}'
    ;;
  *"contact user get-self"*)
    echo '{"success":true,"result":[]}'
    ;;
  *"contact user search"*)
    echo '{"success":true,"result":[]}'
    ;;
  *"chat message list-direct"*)
    ms=$((($(date +%%s)-1)*1000))
    cat <<JSON
{"success":true,"result":{"messages":[{"openMessageId":"msg-ci-1","openConversationId":"cid-ci-1","sender":"Alice","senderUserId":"user-1","senderOpenDingtalkId":"open-user-1","content":"hello from fake dws","createAt":${ms}}]}}
JSON
    ;;
  *"chat message send"*)
    echo '{"success":true,"result":{"messageId":"sent-ci-1"}}'
    ;;
  *)
    echo '{"success":true,"result":{}}'
    ;;
esac
`, shellQuote(logPath))
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func writeMalformedPrimaryDWS(t *testing.T, logPath string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %s
case "$*" in
  *"profile list"*)
    echo '{"success":true,"primaryProfile":"corp-primary:user-primary:extra","currentProfile":"corp-secondary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}'
    ;;
  *"contact user get-self"*|*"contact user search"*)
    echo '{"success":true,"result":[]}'
    ;;
  *)
    echo '{"success":true,"result":{}}'
    ;;
esac
`, shellQuote(logPath))
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func runCCStand(t *testing.T, configPath, dataDir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(ccStandBin, args...)
	cmd.Env = cleanEnv(configPath, dataDir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cc-stand %s failed: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// runCCStandStdout returns stdout only, so JSON output can be parsed without
// slog INFO lines that go to stderr.
func runCCStandStdout(t *testing.T, configPath, dataDir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(ccStandBin, args...)
	cmd.Env = cleanEnv(configPath, dataDir)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("cc-stand %s failed: %v\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), err, stdout.String(), stderr.String())
	}
	return stdout.String()
}

func cleanEnv(configPath, dataDir string) []string {
	env := os.Environ()
	env = append(env, "CC_STAND_CONFIG="+configPath, "CC_STAND_DATA_DIR="+dataDir)
	return env
}

func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		next := filepath.Dir(dir)
		if next == dir {
			return "", fmt.Errorf("cannot find repo root from %s", dir)
		}
		dir = next
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func waitForHTTP(t *testing.T, url string, output *bytes.Buffer) {
	t.Helper()
	// Freshly linked binaries can spend more than ten seconds in macOS
	// executable scanning before main starts. Keep the readiness bound finite,
	// but leave enough room for that first-run delay.
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(url)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 500 {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("server did not become ready at %s\noutput:\n%s", url, output.String())
}

func getJSON(t *testing.T, url string, out any) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		t.Fatalf("GET %s status = %d", url, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatal(err)
	}
}

func postJSON(t *testing.T, url string, in any, out any) {
	t.Helper()
	var body bytes.Buffer
	if in != nil {
		if err := json.NewEncoder(&body).Encode(in); err != nil {
			t.Fatal(err)
		}
	}
	resp, err := http.Post(url, "application/json", &body)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		t.Fatalf("POST %s status = %d", url, resp.StatusCode)
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
}

func yamlQuote(s string) string {
	return strconv.Quote(s)
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}
