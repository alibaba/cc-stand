package deploy_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLaunchdPlistPreservesDWSAuthEnv(t *testing.T) {
	repoRoot := filepath.Clean("..")
	script := filepath.Join("deploy", "install-launchd.sh")
	tmp := t.TempDir()
	fakeBin := filepath.Join(tmp, "cc-stand")
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("bash", script, "__test_render_plist")
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(),
		"HOME="+tmp,
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"CC_STAND_BIN="+fakeBin,
		"CC_STAND_WEB_DIST="+filepath.Join(tmp, "web-dist"),
		"CC_STAND_ADDR=127.0.0.1:18420",
		"DWS_DISABLE_KEYCHAIN=1",
		"DWS_KEYCHAIN_DIR="+filepath.Join(tmp, ".dws", "keychain"),
		"DWS_CHANNEL=channel-for-test",
		"DINGTALK_DWS_AGENTCODE=QoderWork",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("render plist: %v\n%s", err, out)
	}
	plist := string(out)
	for _, want := range []string{
		"<key>CC_STAND_RUNTIME_OWNER</key>",
		"<string>source-launchd</string>",
		"<key>DISABLE_AUTO_UPDATE</key>",
		"<key>DWS_DISABLE_KEYCHAIN</key>",
		"<string>1</string>",
		"<key>DWS_KEYCHAIN_DIR</key>",
		"<string>" + filepath.Join(tmp, ".dws", "keychain") + "</string>",
		"<key>DWS_CHANNEL</key>",
		"<string>channel-for-test</string>",
		"<key>DINGTALK_DWS_AGENTCODE</key>",
		"<string>QoderWork</string>",
	} {
		if !strings.Contains(plist, want) {
			t.Fatalf("plist missing %q:\n%s", want, plist)
		}
	}
}

func TestLaunchdWrapperRaisesFileLimitAndDisablesProviderUpdates(t *testing.T) {
	repoRoot := filepath.Clean("..")
	script := filepath.Join("deploy", "install-launchd.sh")
	tmp := t.TempDir()
	fakeBin := filepath.Join(tmp, "cc-stand")
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("bash", script, "__test_render_wrapper")
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(),
		"HOME="+tmp,
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"CC_STAND_BIN="+fakeBin,
		"CC_STAND_ADDR=127.0.0.1:18420",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("render wrapper: %v\n%s", err, out)
	}
	wrapper := string(out)
	for _, want := range []string{
		"ulimit -n 65536",
		"export DISABLE_AUTO_UPDATE=1",
		"BASE=\"http://127.0.0.1:18420\"",
		"exec \"$STAND\" server",
	} {
		if !strings.Contains(wrapper, want) {
			t.Fatalf("wrapper missing %q:\n%s", want, wrapper)
		}
	}
}
