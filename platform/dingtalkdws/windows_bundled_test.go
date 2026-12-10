package dingtalkdws

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/internal/bundledws"
)

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func writeOldTarget(t *testing.T) (dir, target string, old []byte) {
	t.Helper()
	dir = t.TempDir()
	target = filepath.Join(dir, "dws.exe")
	old = []byte("old-working-dws")
	if err := os.WriteFile(target, old, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir, target, old
}

func noTempArtifacts(t *testing.T, dir string) {
	t.Helper()
	for _, pattern := range []string{".dws-install-*", "dws.exe.before-cc-stand-*"} {
		matches, err := filepath.Glob(filepath.Join(dir, pattern))
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) != 0 {
			t.Fatalf("leftover temp artifacts %s: %v", pattern, matches)
		}
	}
}

func assertFileContent(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s content = %q, want %q", path, got, want)
	}
}

func TestBundledWindowsInstallWritesPayloadAndReportsVersion(t *testing.T) {
	dir, target, _ := writeOldTarget(t)
	payload := []byte("new-bundled-dws")
	verifyCalls := 0
	result, err := InstallBundledWindowsDWS(context.Background(), target, WindowsBundledInstallOptions{
		Payload:        payload,
		ExpectedSHA256: sha256Hex(payload),
		GOARCH:         "amd64",
		VerifyVersion: func(_ context.Context, path string) (string, error) {
			verifyCalls++
			data, err := os.ReadFile(path)
			if err != nil {
				return "", err
			}
			if bytes.Equal(data, payload) {
				return "1.0.58", nil
			}
			return "", errors.New("old binary is below minimum")
		},
	})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if result.Action != "installed" || result.Version != "1.0.58" || result.Path != target {
		t.Fatalf("unexpected result: %#v", result)
	}
	if result.Source != "bundled windows_amd64" {
		t.Fatalf("source = %q", result.Source)
	}
	if verifyCalls != 2 {
		t.Fatalf("verify calls = %d, want 2 (existing then staged)", verifyCalls)
	}
	assertFileContent(t, target, payload)
	noTempArtifacts(t, dir)
}

func TestBundledWindowsInstallCreatesMissingTargetAndParent(t *testing.T) {
	target := filepath.Join(t.TempDir(), "nested", "bin", "dws.exe")
	payload := []byte("fresh-install-dws")
	verifyCalls := 0
	result, err := InstallBundledWindowsDWS(context.Background(), target, WindowsBundledInstallOptions{
		Payload:        payload,
		ExpectedSHA256: sha256Hex(payload),
		GOARCH:         "amd64",
		VerifyVersion: func(_ context.Context, path string) (string, error) {
			verifyCalls++
			data, err := os.ReadFile(path)
			if err != nil {
				return "", err
			}
			if !bytes.Equal(data, payload) {
				return "", errors.New("unexpected staged payload")
			}
			return "1.0.58", nil
		},
	})
	if err != nil {
		t.Fatalf("fresh install: %v", err)
	}
	if result.Action != "installed" || result.Version != "1.0.58" || result.Path != target {
		t.Fatalf("unexpected result: %#v", result)
	}
	if verifyCalls != 1 {
		t.Fatalf("verify calls = %d, want 1 for a missing target", verifyCalls)
	}
	assertFileContent(t, target, payload)
	noTempArtifacts(t, filepath.Dir(target))
}

func TestBundledWindowsInstallRejectsPayloadChecksumMismatch(t *testing.T) {
	dir, target, old := writeOldTarget(t)
	payload := []byte("new-bundled-dws")
	_, err := InstallBundledWindowsDWS(context.Background(), target, WindowsBundledInstallOptions{
		Payload:        payload,
		ExpectedSHA256: strings.Repeat("0", 64),
		GOARCH:         "amd64",
		VerifyVersion: func(_ context.Context, path string) (string, error) {
			data, err := os.ReadFile(path)
			if err != nil {
				return "", err
			}
			if bytes.Equal(data, payload) {
				return "1.0.58", nil
			}
			return "", errors.New("old binary")
		},
	})
	if err == nil || !strings.Contains(err.Error(), "SHA256") {
		t.Fatalf("expected checksum error, got %v", err)
	}
	assertFileContent(t, target, old)
	noTempArtifacts(t, dir)
}

func TestBundledWindowsInstallVersionTooOldKeepsOldBinary(t *testing.T) {
	dir, target, old := writeOldTarget(t)
	payload := []byte("new-bundled-dws")
	_, err := InstallBundledWindowsDWS(context.Background(), target, WindowsBundledInstallOptions{
		Payload:        payload,
		ExpectedSHA256: sha256Hex(payload),
		GOARCH:         "amd64",
		VerifyVersion:  func(context.Context, string) (string, error) { return "1.0.0", nil },
	})
	if err == nil || !strings.Contains(err.Error(), "低于最低要求") {
		t.Fatalf("expected version error, got %v", err)
	}
	assertFileContent(t, target, old)
	noTempArtifacts(t, dir)
}

func TestBundledWindowsInstallWithoutPayloadFails(t *testing.T) {
	dir, target, old := writeOldTarget(t)
	_, err := InstallBundledWindowsDWS(context.Background(), target, WindowsBundledInstallOptions{
		GOARCH:        "amd64",
		VerifyVersion: func(context.Context, string) (string, error) { return "", errors.New("old binary") },
	})
	if err == nil || !strings.Contains(err.Error(), "未内嵌 Windows DWS") {
		t.Fatalf("expected missing payload error, got %v", err)
	}
	assertFileContent(t, target, old)
	noTempArtifacts(t, dir)
}

func TestBundledWindowsInstallSkipsExistingCurrentVersion(t *testing.T) {
	dir, target, old := writeOldTarget(t)
	result, err := InstallBundledWindowsDWS(context.Background(), target, WindowsBundledInstallOptions{
		GOARCH:        "amd64",
		VerifyVersion: func(context.Context, string) (string, error) { return "1.0.58", nil },
	})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if result.Action != "skipped" || result.Source != "existing" {
		t.Fatalf("unexpected result: %#v", result)
	}
	assertFileContent(t, target, old)
	noTempArtifacts(t, dir)
}

func TestReplaceWindowsBinaryRestoresOldVersionOnFailure(t *testing.T) {
	dir, target, old := writeOldTarget(t)
	_, err := replaceWindowsBinary(filepath.Join(dir, "missing-staged.exe"), target, time.Now())
	if err == nil || !strings.Contains(err.Error(), "已恢复旧版本") {
		t.Fatalf("expected restore error, got %v", err)
	}
	assertFileContent(t, target, old)
	noTempArtifacts(t, dir)
}

// TestBundledWindowsPayloadMatchesPinned 用真实官方 dws.exe 校验 pinned.json
// 的 binary_sha256，并走一遍完整落盘流程。CI 没有 30 MB 资产时跳过；
// 本地设置 CC_STAND_TEST_WINDOWS_DWS=/path/dws.exe 可执行。
func TestBundledWindowsPayloadMatchesPinned(t *testing.T) {
	payloadPath := os.Getenv("CC_STAND_TEST_WINDOWS_DWS")
	if payloadPath == "" {
		t.Skip("set CC_STAND_TEST_WINDOWS_DWS to the extracted official dws.exe")
	}
	payload, err := os.ReadFile(payloadPath)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := bundledws.Pinned()
	if err != nil {
		t.Fatal(err)
	}
	asset, ok := manifest.Assets["windows_amd64"]
	if !ok {
		t.Fatal("pinned.json missing windows_amd64")
	}
	if got := sha256Hex(payload); got != asset.BinarySHA256 {
		t.Fatalf("official dws.exe sha = %s, pinned = %s", got, asset.BinarySHA256)
	}
	target := filepath.Join(t.TempDir(), "dws.exe")
	result, err := InstallBundledWindowsDWS(context.Background(), target, WindowsBundledInstallOptions{
		Payload:        payload,
		ExpectedSHA256: asset.BinarySHA256,
		GOARCH:         "amd64",
		VerifyVersion:  func(context.Context, string) (string, error) { return manifest.Version, nil },
	})
	if err != nil {
		t.Fatalf("install pinned payload: %v", err)
	}
	if result.Action != "installed" || result.Version != manifest.Version {
		t.Fatalf("unexpected result: %#v", result)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if sha256Hex(got) != asset.BinarySHA256 {
		t.Fatal("installed dws.exe changed payload")
	}
}
