package dingtalkdws

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDWSCommandEnvAddsApplicationIdentityDefaults(t *testing.T) {
	env := DWSCommandEnv([]string{"PATH=C:\\tools"})
	if got := envValue(env, "DWS_CHANNEL"); got != "7fc02261ecddc57e5e7d9a0616353407aea0b891" {
		t.Fatalf("DWS_CHANNEL = %q", got)
	}
	if got := envValue(env, "DINGTALK_DWS_AGENTCODE"); got != "qwenwork" {
		t.Fatalf("DINGTALK_DWS_AGENTCODE = %q", got)
	}
}

func TestDWSCommandEnvPreservesExplicitApplicationIdentity(t *testing.T) {
	env := DWSCommandEnv([]string{
		"DWS_CHANNEL=custom-channel",
		"DINGTALK_DWS_AGENTCODE=CustomAgent",
	})
	if got := envValue(env, "DWS_CHANNEL"); got != "custom-channel" {
		t.Fatalf("DWS_CHANNEL = %q", got)
	}
	if got := envValue(env, "DINGTALK_DWS_AGENTCODE"); got != "CustomAgent" {
		t.Fatalf("DINGTALK_DWS_AGENTCODE = %q", got)
	}
}

func TestDeviceLoginFailureMessageOmitsAuthorizationCodeAndProgress(t *testing.T) {
	out := `● Step 1: Requesting device authorization code...
authorization code: SENS-1234
https://login.dingtalk.com/oauth2/device/verify.htm?user_code=SENS-1234
● Step 2: Waiting for user authorization...
{"error":{"category":"auth","code":2,"message":"device authorization failed: DWS 应用凭证验证未通过"}}`
	got := deviceLoginFailureMessage(out, errors.New("exit status 1"))
	if !strings.Contains(got, "DWS 应用凭证验证未通过") {
		t.Fatalf("missing final DWS error: %q", got)
	}
	for _, secret := range []string{"SENS-1234", "user_code", "Step 1", "Step 2"} {
		if strings.Contains(got, secret) {
			t.Fatalf("device login error leaked %q: %q", secret, got)
		}
	}
}

func envValue(env []string, name string) string {
	prefix := name + "="
	for i := len(env) - 1; i >= 0; i-- {
		if strings.HasPrefix(env[i], prefix) {
			return strings.TrimPrefix(env[i], prefix)
		}
	}
	return ""
}

// writeFakeDWS 写一个假的 dws 可执行脚本，body 为 sh 脚本主体。
func writeFakeDWS(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "dws")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRunDeviceLoginSuccess(t *testing.T) {
	bin := writeFakeDWS(t, `
echo "  链接: https://login.dingtalk.com/oauth2/device/verify.htm?user_code=ABCD-WXYZ"
echo '{"success":true,"message":"登录成功"}'
exit 0
`)
	a := &Adapter{DWSBin: bin}
	var gotCode, gotURL string
	err := a.RunDeviceLogin(context.Background(), func(code, url string) {
		gotCode, gotURL = code, url
	})
	if err != nil {
		t.Fatalf("expected success, got %v", err)
	}
	if gotCode != "ABCD-WXYZ" {
		t.Fatalf("user_code = %q, want ABCD-WXYZ", gotCode)
	}
	want := "https://login.dingtalk.com/oauth2/device/verify.htm?user_code=ABCD-WXYZ"
	if gotURL != want {
		t.Fatalf("verify url = %q, want %q", gotURL, want)
	}
}

func TestRunDeviceLoginExpired(t *testing.T) {
	bin := writeFakeDWS(t, `
echo "verify.htm?user_code=EXPI-RED0"
echo '{"error":{"message":"授权超时（5分钟），请重试"}}'
exit 1
`)
	a := &Adapter{DWSBin: bin}
	err := a.RunDeviceLogin(context.Background(), func(string, string) {})
	if err == nil || !strings.Contains(err.Error(), "授权超时") {
		t.Fatalf("expected 授权超时 error, got %v", err)
	}
}

func TestRunDeviceLoginGenericFailure(t *testing.T) {
	bin := writeFakeDWS(t, `
echo "boom" >&2
exit 2
`)
	a := &Adapter{DWSBin: bin}
	err := a.RunDeviceLogin(context.Background(), func(string, string) {
		t.Fatal("onCode should not fire when no verify link is printed")
	})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected failure carrying stderr, got %v", err)
	}
}
