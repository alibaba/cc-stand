package bridge

import (
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/internal/bundledws"
)

const fakeBundledDWSVersion = "1.0.57"

func fakeDWSScript(version string) []byte {
	return []byte("#!/usr/bin/env bash\n" +
		"if [ \"$1\" = \"version\" ]; then echo '{\"version\":\"" + version + "\"}'; exit 0; fi\n" +
		"exit 0\n")
}

// setupBundledDWSEnv 提供空 HOME、清空 DWS_REAL_BIN，并注入 fake
// bundled payload——CI 容器没有真实资产与 ~/.local/bin/dws，不得依赖。
func setupBundledDWSEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DWS_REAL_BIN", "")
	old := bundledDWSPayload
	bundledDWSPayload = func() ([]byte, error) {
		return fakeDWSScript(fakeBundledDWSVersion), nil
	}
	t.Cleanup(func() { bundledDWSPayload = old })
	return home
}

func writeFakeDWSBinary(t *testing.T, path, version string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, fakeDWSScript(version), 0o755); err != nil {
		t.Fatal(err)
	}
}

func bundledDWSContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestEnsureBundledDWSInstallsWhenMissing(t *testing.T) {
	home := setupBundledDWSEnv(t)
	res, err := EnsureBundledDWS(bundledDWSContext(t))
	if err != nil {
		t.Fatalf("EnsureBundledDWS: %v", err)
	}
	if res.Action != "installed" {
		t.Fatalf("action = %q, want installed", res.Action)
	}
	if res.Version != fakeBundledDWSVersion {
		t.Fatalf("version = %q, want %s", res.Version, fakeBundledDWSVersion)
	}
	official := filepath.Join(home, ".local", "bin", "dws-official")
	if info, err := os.Stat(official); err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Fatalf("dws-official 未落盘或不可执行: %v", err)
	}
	wrapper, err := os.ReadFile(filepath.Join(home, ".local", "bin", "dws"))
	if err != nil {
		t.Fatalf("wrapper 未安装: %v", err)
	}
	if !strings.Contains(string(wrapper), official) || !strings.Contains(string(wrapper), "DWS_REAL_BIN") {
		t.Fatalf("wrapper 未指向 %s:\n%s", official, wrapper)
	}

	// 幂等：第二次运行跳过且不重写。
	again, err := EnsureBundledDWS(bundledDWSContext(t))
	if err != nil {
		t.Fatalf("第二次 EnsureBundledDWS: %v", err)
	}
	if again.Action != "skip" {
		t.Fatalf("第二次 action = %q, want skip", again.Action)
	}
}

func TestEnsureBundledDWSReplacesOutdatedOfficial(t *testing.T) {
	home := setupBundledDWSEnv(t)
	binDir := filepath.Join(home, ".local", "bin")
	official := filepath.Join(binDir, "dws-official")
	writeFakeDWSBinary(t, official, "1.0.54")
	writeFakeDWSBinary(t, filepath.Join(binDir, "dws"), "1.0.54")
	wrapperBefore := "#!/usr/bin/env bash\nREAL_DWS=\"${DWS_REAL_BIN:-" + official + "}\"\nexec \"$REAL_DWS\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(binDir, "dws"), []byte(wrapperBefore), 0o755); err != nil {
		t.Fatal(err)
	}

	res, err := EnsureBundledDWS(bundledDWSContext(t))
	if err != nil {
		t.Fatalf("EnsureBundledDWS: %v", err)
	}
	if res.Action != "installed" {
		t.Fatalf("action = %q, want installed", res.Action)
	}
	wrapper, err := os.ReadFile(filepath.Join(binDir, "dws"))
	if err != nil {
		t.Fatal(err)
	}
	if string(wrapper) != wrapperBefore {
		t.Fatalf("已指向 official 的 wrapper 不应被重写:\n%s", wrapper)
	}
	if _, err := os.Stat(official + ".before-cc-stand-wrapper"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wrapper 不应产生备份: %v", err)
	}
}

func TestEnsureBundledDWSPromotesAdequateRealDWS(t *testing.T) {
	home := setupBundledDWSEnv(t)
	binDir := filepath.Join(home, ".local", "bin")
	dwsPath := filepath.Join(binDir, "dws")
	writeFakeDWSBinary(t, dwsPath, "1.0.60")

	res, err := EnsureBundledDWS(bundledDWSContext(t))
	if err != nil {
		t.Fatalf("EnsureBundledDWS: %v", err)
	}
	if res.Action != "promoted" {
		t.Fatalf("action = %q, want promoted", res.Action)
	}
	if _, err := os.Stat(filepath.Join(binDir, "dws-official")); err != nil {
		t.Fatalf("dws-official 未生成: %v", err)
	}
	if _, err := os.Stat(dwsPath + ".before-cc-stand-wrapper"); err != nil {
		t.Fatalf("旧 dws 未备份: %v", err)
	}
	wrapper, err := os.ReadFile(dwsPath)
	if err != nil || !strings.Contains(string(wrapper), "DWS_REAL_BIN") {
		t.Fatalf("wrapper 未安装: %v", err)
	}
}

func TestEnsureBundledDWSBacksUpOutdatedRealDWS(t *testing.T) {
	home := setupBundledDWSEnv(t)
	binDir := filepath.Join(home, ".local", "bin")
	dwsPath := filepath.Join(binDir, "dws")
	writeFakeDWSBinary(t, dwsPath, "1.0.50")
	oldContent, err := os.ReadFile(dwsPath)
	if err != nil {
		t.Fatal(err)
	}

	res, err := EnsureBundledDWS(bundledDWSContext(t))
	if err != nil {
		t.Fatalf("EnsureBundledDWS: %v", err)
	}
	if res.Action != "installed" {
		t.Fatalf("action = %q, want installed", res.Action)
	}
	backup, err := os.ReadFile(dwsPath + ".before-cc-stand-wrapper")
	if err != nil {
		t.Fatalf("旧 dws 未备份: %v", err)
	}
	if string(backup) != string(oldContent) {
		t.Fatal("备份内容与旧 dws 不一致")
	}
}

func TestEnsureBundledDWSPayloadUnavailable(t *testing.T) {
	home := setupBundledDWSEnv(t)
	old := bundledDWSPayload
	bundledDWSPayload = func() ([]byte, error) {
		return nil, errors.New("当前 cc-stand 构建未内嵌 DWS 二进制（平台 linux_arm64），请走在线安装")
	}
	t.Cleanup(func() { bundledDWSPayload = old })

	_, err := EnsureBundledDWS(bundledDWSContext(t))
	if err == nil || !strings.Contains(err.Error(), "未内嵌") {
		t.Fatalf("期望未内嵌错误, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(home, ".local", "bin", "dws-official")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("失败时不应落盘: %v", statErr)
	}
}

// TestPinnedDWSVersionMeetsMinimum 防止门禁升到 bundled 钉住版本之上。
func TestPinnedDWSVersionMeetsMinimum(t *testing.T) {
	m, err := bundledws.Pinned()
	if err != nil {
		t.Fatalf("bundledws.Pinned(): %v", err)
	}
	if !dingtalkdws.VersionAtLeast(m.Version, dingtalkdws.MinimumVersion) {
		t.Fatalf("bundled DWS %s 低于门禁 %s，请更新 pinned.json", m.Version, dingtalkdws.MinimumVersion)
	}
}

func TestEnsureBundledWindowsDWSWithoutPayload(t *testing.T) {
	if bundledws.Available() {
		t.Skip("this build embeds a DWS payload")
	}
	target := filepath.Join(t.TempDir(), "dws.exe")
	_, err := EnsureBundledWindowsDWS(context.Background(), target)
	if err == nil || !strings.Contains(err.Error(), "未内嵌") {
		t.Fatalf("expected missing payload error, got %v", err)
	}
	if _, statErr := os.Stat(target); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("failed install must not create target: %v", statErr)
	}
}
