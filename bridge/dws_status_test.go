package bridge

import (
	"bytes"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/alibaba/cc-stand/dingconfig"
)

func TestWindowsPowerShellStartArgsEncodeMultilineCommand(t *testing.T) {
	command := `$ErrorActionPreference = 'Stop'
$env:DWS_CHANNEL = 'channel'
& 'C:\Users\me\.local\bin\dws.exe' auth login --format json`

	args := windowsPowerShellStartArgs(command)
	wantPrefix := []string{"/C", "start", "powershell", "-NoExit", "-ExecutionPolicy", "Bypass", "-EncodedCommand"}
	if len(args) != len(wantPrefix)+1 {
		t.Fatalf("unexpected Windows terminal args: %#v", args)
	}
	for i, want := range wantPrefix {
		if args[i] != want {
			t.Fatalf("arg %d = %q, want %q; args=%#v", i, args[i], want, args)
		}
	}
	for _, arg := range args {
		if strings.Contains(arg, "Invoke-RestMethod") || strings.Contains(arg, "\n") {
			t.Fatalf("raw multiline PowerShell must not reach cmd.exe args: %#v", args)
		}
	}

	encoded, err := base64.StdEncoding.DecodeString(args[len(args)-1])
	if err != nil {
		t.Fatalf("decode EncodedCommand: %v", err)
	}
	if len(encoded)%2 != 0 {
		t.Fatalf("EncodedCommand must contain UTF-16LE bytes, got %d bytes", len(encoded))
	}
	units := make([]uint16, len(encoded)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(encoded[i*2:])
	}
	if decoded := string(utf16.Decode(units)); decoded != command {
		t.Fatalf("decoded command mismatch:\n got: %q\nwant: %q", decoded, command)
	}
}

// TestOpenDWSCommandNoTerminalFallback 覆盖 Linux 无图形终端时 openDWSCommand
// 返回含无头/容器/云沙箱提示、且保留原始 command 的错误（防回归到误导性的"请手动执行"）。
func TestOpenDWSCommandNoTerminalFallback(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("no-terminal fallback only applies on linux")
	}
	// 把 PATH 指到空目录，确保 x-terminal-emulator/gnome-terminal/konsole 都不可见
	t.Setenv("PATH", t.TempDir())

	cmd := "dws auth login --format json"
	err := openDWSCommand(cmd)
	if err == nil {
		t.Fatal("openDWSCommand 应在无图形终端时返回错误")
	}
	msg := err.Error()
	if !strings.Contains(msg, "无头") && !strings.Contains(msg, "容器") && !strings.Contains(msg, "云沙箱") {
		t.Errorf("错误应含无头/容器/云沙箱提示, got: %s", msg)
	}
	if !strings.Contains(msg, cmd) {
		t.Errorf("错误应保留原始 command %q, got: %s", cmd, msg)
	}
}

func TestDWSInstallCommandForWindowsUsesControlledInstaller(t *testing.T) {
	command := dingtalkdws.InstallCommandForOS("windows")
	if command != "cc-stand dws install" {
		t.Fatalf("Windows install command = %q, want controlled CLI entry", command)
	}
	for _, forbidden := range []string{"Invoke-RestMethod", "Invoke-Expression", "install.ps1", "set -e", "| sh"} {
		if strings.Contains(command, forbidden) {
			t.Fatalf("Windows install command must not execute remote scripts (%q):\n%s", forbidden, command)
		}
	}
}

func TestDWSInstallCommandForUnixPreservesWrapper(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		command := dingtalkdws.InstallCommandForOS(goos)
		for _, want := range []string{"set -e", "scripts/install.sh | sh", "DINGTALK_DWS_AGENTCODE", "dws-official"} {
			if !strings.Contains(command, want) {
				t.Fatalf("%s install command missing existing wrapper behavior %q:\n%s", goos, want, command)
			}
		}
	}
}

func TestDWSExecutableExistsAcceptsWindowsExeWithoutUnixModeBits(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows executable mode behavior")
	}
	bin := filepath.Join(t.TempDir(), "dws.exe")
	if err := os.WriteFile(bin, []byte("placeholder"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !dingtalkdws.ExecutableExists(bin) {
		t.Fatalf("Windows executable should be detected without Unix execute bits: %s", bin)
	}
}

func TestDWSFixRequiresBackgroundDeviceLoginWhenUnauthenticated(t *testing.T) {
	server, calls := newDWSFixTestServer(t, `
case "$*" in
  "auth status --format json") echo '{"authenticated":false}' ;;
  "version --format json") echo '{"version":"1.2.3"}' ;;
  "cache refresh") echo '{"success":true}' ;;
  *) echo "unexpected args: $*" >&2; exit 1 ;;
esac
`)

	rec := postDWSFix(t, server)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusConflict, rec.Body.String())
	}
	if strings.Contains(readCalls(t, calls), "cache refresh") {
		t.Fatalf("cache refresh must not run before background authentication; calls=%s", readCalls(t, calls))
	}
	for _, want := range []string{"后台", "扫码登录"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("response must explain background recovery step %q: %s", want, rec.Body.String())
		}
	}
}

func TestDWSFixReportsCacheRefreshFailureWithNextStep(t *testing.T) {
	server, _ := newDWSFixTestServer(t, `
case "$*" in
  "auth status --format json") echo '{"authenticated":true}' ;;
  "version --format json") echo '{"version":"1.2.3"}' ;;
  "contact user get-self --format json") echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Tester","userId":"u1","openId":"o1"}}]}' ;;
  "cache refresh") echo 'cache backend unavailable' >&2; exit 1 ;;
  *) echo "unexpected args: $*" >&2; exit 1 ;;
esac
`)

	rec := postDWSFix(t, server)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body=%s", rec.Code, rec.Body.String())
	}
	for _, want := range []string{"cache backend unavailable", "重试"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("response missing %q: %s", want, rec.Body.String())
		}
	}
}

func TestDWSFixFailsWhenPostRepairHealthCheckIsOffline(t *testing.T) {
	statusCount := filepath.Join(t.TempDir(), "auth-status-count")
	server, _ := newDWSFixTestServer(t, fmt.Sprintf(`
case "$*" in
  "auth status --format json")
    n=0; [ -f %q ] && n=$(cat %q); n=$((n + 1)); echo "$n" > %q
    if [ "$n" -eq 1 ]; then echo '{"authenticated":true}'; else echo '{"authenticated":false}'; fi
    ;;
  "version --format json") echo '{"version":"1.2.3"}' ;;
  "contact user get-self --format json") echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Tester","userId":"u1","openId":"o1"}}]}' ;;
  "cache refresh") echo '{"success":true}' ;;
  *) echo "unexpected args: $*" >&2; exit 1 ;;
esac
`, statusCount, statusCount, statusCount))

	rec := postDWSFix(t, server)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusServiceUnavailable, rec.Body.String())
	}
	for _, want := range []string{"仍未登录", "扫码登录"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("response missing %q: %s", want, rec.Body.String())
		}
	}
}

func TestDWSFixReturnsOnlineOnlyAfterHealthCheck(t *testing.T) {
	server, calls := newDWSFixTestServer(t, `
case "$*" in
  "auth status --format json") echo '{"authenticated":true}' ;;
  "version --format json") echo '{"version":"1.2.3"}' ;;
  "contact user get-self --format json") echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Tester","nick":"Tester","userId":"u1","openId":"o1"}}]}' ;;
  "cache refresh") echo '{"success":true}' ;;
  *) echo "unexpected args: $*" >&2; exit 1 ;;
esac
`)

	rec := postDWSFix(t, server)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var got struct {
		Status string            `json:"status"`
		Health DWSStatusResponse `json:"health"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.Status != "online" || !got.Health.Authenticated || !got.Health.SelfOK {
		t.Fatalf("response = %+v, want verified online health", got)
	}
	if count := strings.Count(readCalls(t, calls), "auth status --format json"); count != 2 {
		t.Fatalf("auth status calls = %d, want pre/post checks; calls=%s", count, readCalls(t, calls))
	}
}

func TestDWSFixReusesDaemonStartedDuringRestartWindow(t *testing.T) {
	server, _ := newDWSFixTestServer(t, `
case "$*" in
  "auth status --format json") echo '{"authenticated":true}' ;;
  "version --format json") echo '{"version":"1.2.3"}' ;;
  "contact user get-self --format json") echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Tester","nick":"Tester","userId":"u1","openId":"o1"}}]}' ;;
  "cache refresh") echo '{"success":true}' ;;
  *) echo '{"messages":[]}' ;;
esac
`)
	_, initialCancel := context.WithCancel(context.Background())
	server.daemonMu.Lock()
	server.daemonCancel = initialCancel
	server.daemonRunning = true
	server.daemonGen = 1
	server.daemonMu.Unlock()
	restartWindow := make(chan struct{})
	continueRestart := make(chan struct{})
	server.waitDaemonRestart = func() {
		close(restartWindow)
		<-continueRestart
	}

	response := make(chan *httptest.ResponseRecorder, 1)
	go func() { response <- postDWSFix(t, server) }()
	select {
	case <-restartWindow:
	case <-time.After(5 * time.Second):
		t.Fatal("DWS fix did not enter restart barrier")
	}
	if _, err := server.StartDaemon(); err != nil {
		t.Fatalf("concurrent StartDaemon() error = %v", err)
	}
	close(continueRestart)
	rec := <-response
	if rec.Code != http.StatusOK {
		t.Fatalf("DWS fix status = %d, body=%s", rec.Code, rec.Body.String())
	}
	server.daemonMu.Lock()
	gotGeneration := server.daemonGen
	server.daemonMu.Unlock()
	if gotGeneration != 2 {
		t.Fatalf("daemon generation = %d, want one concurrent restart generation", gotGeneration)
	}

	stopReq := httptest.NewRequest(http.MethodPost, "/api/daemon/stop", nil)
	stopRec := httptest.NewRecorder()
	server.Handler().ServeHTTP(stopRec, stopReq)
	if stopRec.Code != http.StatusOK {
		t.Fatalf("stop status = %d, body=%s", stopRec.Code, stopRec.Body.String())
	}
}

func TestDWSFixUpgradesOldCLIAndPreservesWrapper(t *testing.T) {
	t.Setenv("DWS_REAL_BIN", "")
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	official := filepath.Join(dir, "dws-official")
	calls := filepath.Join(dir, "calls")
	oldOfficial := `#!/bin/sh
case "$*" in
  "auth status --format json") echo '{"authenticated":true}' ;;
  "version --format json") echo '{"version":"1.0.44"}' ;;
  *) echo "old DWS must not receive $*" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(official, []byte(oldOfficial), 0o755); err != nil {
		t.Fatal(err)
	}
	wrapper := dingtalkdws.WrapperScript(official)
	if err := os.WriteFile(bin, []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}

	newOfficial := `#!/bin/sh
echo "$*" >> ` + fmt.Sprintf("%q", calls) + `
case "$*" in
  "auth status --format json") echo '{"authenticated":true}' ;;
  "version --format json") echo '{"version":"1.0.55"}' ;;
  "cache refresh") echo '{"success":true}' ;;
  "profile list --format json") echo '{"success":true,"primaryProfile":"corp-primary","profiles":[{"corpId":"corp-primary","status":"active"}]}' ;;
  *"contact user get-self"*) echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Tester","userId":"1001","openId":"o1"}}]}' ;;
  *"aisearch search"*) echo '{"result":[]}' ;;
  *"chat message list-unread-conversations"*) echo '{"result":[]}' ;;
  *) echo "unexpected args: $*" >&2; exit 1 ;;
esac
`
	previousInstaller := runDWSOfficialInstaller
	runDWSOfficialInstaller = func(_ context.Context, installDir, installName string) error {
		if installDir != dir || !strings.HasPrefix(installName, ".dws-official-upgrade-") {
			t.Fatalf("installer target = %s/%s", installDir, installName)
		}
		target := filepath.Join(installDir, installName)
		if err := os.WriteFile(target, []byte(newOfficial), 0o755); err != nil {
			return err
		}
		return nil
	}
	defer func() { runDWSOfficialInstaller = previousInstaller }()

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin},
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))
	rec := postDWSFix(t, server)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var got struct {
		Status string            `json:"status"`
		Action string            `json:"action"`
		Checks []string          `json:"checks"`
		Health DWSStatusResponse `json:"health"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.Status != "online" || got.Action != "upgrade" || !got.Health.VersionOK {
		t.Fatalf("response = %+v, want verified upgrade", got)
	}
	if strings.Join(got.Checks, ",") != "profile,search,fetch" {
		t.Fatalf("checks = %v", got.Checks)
	}
	if data, err := os.ReadFile(bin); err != nil || string(data) != wrapper {
		t.Fatalf("wrapper was not preserved: err=%v\n%s", err, data)
	}
	if data, err := os.ReadFile(official); err != nil || !strings.Contains(string(data), `"1.0.55"`) {
		t.Fatalf("official binary was not upgraded: err=%v\n%s", err, data)
	}
	for _, want := range []string{"profile list", "aisearch search", "list-unread-conversations"} {
		if gotCalls := readCalls(t, calls); !strings.Contains(gotCalls, want) {
			t.Fatalf("post-upgrade check %q missing; calls=%s", want, gotCalls)
		}
	}
}

func TestUpgradeDWSRestoresWrapperWhenInstallerFailsAfterOverwrite(t *testing.T) {
	t.Setenv("DWS_REAL_BIN", "")
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	official := filepath.Join(dir, "dws-official")
	wrapper := dingtalkdws.WrapperScript(official)
	if err := os.WriteFile(bin, []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	previousInstaller := runDWSOfficialInstaller
	runDWSOfficialInstaller = func(_ context.Context, _, _ string) error {
		if err := os.WriteFile(bin, []byte("partial download"), 0o755); err != nil {
			return err
		}
		return fmt.Errorf("download interrupted")
	}
	defer func() { runDWSOfficialInstaller = previousInstaller }()

	err := upgradeDWS(context.Background(), bin)
	if err == nil || !strings.Contains(err.Error(), "download interrupted") {
		t.Fatalf("upgradeDWS() error = %v", err)
	}
	data, readErr := os.ReadFile(bin)
	if readErr != nil || string(data) != wrapper {
		t.Fatalf("wrapper was not restored after failure: err=%v\n%s", readErr, data)
	}
}

func TestUpgradeDWSLeavesOfficialUntouchedWhenStagedInstallerFails(t *testing.T) {
	t.Setenv("DWS_REAL_BIN", "")
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	official := filepath.Join(dir, "dws-official")
	previousOfficial := []byte("#!/bin/sh\necho old-official\n")
	if err := os.WriteFile(official, previousOfficial, 0o751); err != nil {
		t.Fatal(err)
	}
	wrapper := dingtalkdws.WrapperScript(official)
	if err := os.WriteFile(bin, []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	var staging string
	previousInstaller := runDWSOfficialInstaller
	runDWSOfficialInstaller = func(_ context.Context, installDir, installName string) error {
		staging = filepath.Join(installDir, installName)
		if staging == official || !strings.HasPrefix(installName, ".dws-official-upgrade-") {
			t.Fatalf("installer target = %s/%s", installDir, installName)
		}
		if err := os.WriteFile(staging, []byte("partial download"), 0o700); err != nil {
			return err
		}
		return fmt.Errorf("download interrupted")
	}
	defer func() { runDWSOfficialInstaller = previousInstaller }()

	err := upgradeDWS(context.Background(), bin)
	if err == nil || !strings.Contains(err.Error(), "download interrupted") {
		t.Fatalf("upgradeDWS() error = %v", err)
	}
	data, readErr := os.ReadFile(official)
	if readErr != nil || !bytes.Equal(data, previousOfficial) {
		t.Fatalf("official binary changed: err=%v\n%s", readErr, data)
	}
	info, statErr := os.Stat(official)
	if statErr != nil || info.Mode().Perm() != 0o751 {
		t.Fatalf("official mode = %v, err=%v; want 0751", info.Mode().Perm(), statErr)
	}
	if data, err := os.ReadFile(bin); err != nil || string(data) != wrapper {
		t.Fatalf("wrapper changed: err=%v\n%s", err, data)
	}
	if _, err := os.Stat(staging); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging file still exists: %s, err=%v", staging, err)
	}
}

func TestUpgradeDWSLeavesOfficialUntouchedWhenStagedVersionIsTooOld(t *testing.T) {
	t.Setenv("DWS_REAL_BIN", "")
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	official := filepath.Join(dir, "dws-official")
	previousOfficial := []byte("#!/bin/sh\necho old-official\n")
	if err := os.WriteFile(official, previousOfficial, 0o751); err != nil {
		t.Fatal(err)
	}
	wrapper := dingtalkdws.WrapperScript(official)
	if err := os.WriteFile(bin, []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	candidate := []byte(`#!/bin/sh
case "$*" in
  "version --format json") echo '{"version":"1.0.50"}' ;;
  *) exit 1 ;;
esac
`)
	var staging string
	previousInstaller := runDWSOfficialInstaller
	runDWSOfficialInstaller = func(_ context.Context, installDir, installName string) error {
		staging = filepath.Join(installDir, installName)
		return os.WriteFile(staging, candidate, 0o755)
	}
	defer func() { runDWSOfficialInstaller = previousInstaller }()

	err := upgradeDWS(context.Background(), bin)
	if err == nil || !strings.Contains(err.Error(), "版本仍低于") {
		t.Fatalf("upgradeDWS() error = %v", err)
	}
	data, readErr := os.ReadFile(official)
	if readErr != nil || !bytes.Equal(data, previousOfficial) {
		t.Fatalf("official binary changed: err=%v\n%s", readErr, data)
	}
	info, statErr := os.Stat(official)
	if statErr != nil || info.Mode().Perm() != 0o751 {
		t.Fatalf("official mode = %v, err=%v; want 0751", info.Mode().Perm(), statErr)
	}
	if data, err := os.ReadFile(bin); err != nil || string(data) != wrapper {
		t.Fatalf("wrapper changed: err=%v\n%s", err, data)
	}
	if _, err := os.Stat(staging); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging file still exists: %s, err=%v", staging, err)
	}
}

func TestUpgradeDWSPromotesLegacyRawBinaryAndBacksItUp(t *testing.T) {
	t.Setenv("DWS_REAL_BIN", "")
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	official := filepath.Join(dir, "dws-official")
	legacy := []byte("#!/bin/sh\necho legacy\n")
	if err := os.WriteFile(bin, legacy, 0o755); err != nil {
		t.Fatal(err)
	}
	newOfficial := `#!/bin/sh
case "$*" in
  "version --format json") echo '{"version":"1.0.55"}' ;;
  *) echo ok ;;
esac
`
	previousInstaller := runDWSOfficialInstaller
	runDWSOfficialInstaller = func(_ context.Context, _, _ string) error {
		return os.WriteFile(bin, []byte(newOfficial), 0o755)
	}
	defer func() { runDWSOfficialInstaller = previousInstaller }()

	if err := upgradeDWS(context.Background(), bin); err != nil {
		t.Fatalf("upgradeDWS() error = %v", err)
	}
	if data, err := os.ReadFile(bin); err != nil || !strings.Contains(string(data), "DWS_REAL_BIN") {
		t.Fatalf("wrapper was not installed: err=%v\n%s", err, data)
	}
	if data, err := os.ReadFile(official); err != nil || string(data) != newOfficial {
		t.Fatalf("new official binary was not promoted: err=%v\n%s", err, data)
	}
	if data, err := os.ReadFile(bin + ".before-cc-stand-wrapper"); err != nil || !bytes.Equal(data, legacy) {
		t.Fatalf("legacy binary backup = %q, err=%v", data, err)
	}
}

func newDWSFixTestServer(t *testing.T, body string) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	bin := filepath.Join(dir, "dws")
	script := "#!/bin/sh\necho \"$*\" >> " + fmt.Sprintf("%q", calls) + "\n" + body
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin},
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	return mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store)), calls
}

func postDWSFix(t *testing.T, server *Server) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/dws/fix", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	return rec
}

func readCalls(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
