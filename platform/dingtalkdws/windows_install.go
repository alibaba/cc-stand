package dingtalkdws

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const windowsVerifyTimeout = 20 * time.Second

type WindowsInstallResult struct {
	// Action 为 installed（已落盘）或 skipped（现有版本已达标）。
	Action  string `json:"action"`
	Version string `json:"version"`
	Path    string `json:"path"`
	Source  string `json:"source"`
}

type WindowsBundledInstallOptions struct {
	// Payload 是构建内嵌的官方 dws.exe；为空表示当前构建未覆盖 Windows。
	Payload []byte
	// ExpectedSHA256 来自 pinned.json 的 binary_sha256，用于运行时防篡改。
	ExpectedSHA256 string
	// GOARCH 默认取 runtime.GOARCH；测试可显式指定。
	GOARCH string
	// VerifyVersion 默认执行 `dws.exe version --format json` 并校验最低版本。
	VerifyVersion func(context.Context, string) (string, error)
	Now           func() time.Time
}

// InstallBundledWindowsDWS 把构建内嵌的官方 dws.exe 落盘到 target：
// 先写临时文件并校验 SHA256/版本，再原子替换；任何失败都保留旧可用版本。
// 不下载、不执行 PowerShell，也不修改执行策略。
func InstallBundledWindowsDWS(ctx context.Context, target string, opts WindowsBundledInstallOptions) (*WindowsInstallResult, error) {
	if strings.TrimSpace(target) == "" {
		return nil, fmt.Errorf("DWS 安装目标路径为空")
	}
	arch := strings.TrimSpace(opts.GOARCH)
	if arch == "" {
		arch = runtime.GOARCH
	}
	verify := opts.VerifyVersion
	if verify == nil {
		verify = verifyWindowsDWSVersion
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}

	if info, statErr := os.Stat(target); statErr == nil {
		if info.IsDir() {
			return nil, fmt.Errorf("DWS 安装目标 %s 是目录", target)
		}
		if version, verr := verify(ctx, target); verr == nil && VersionAtLeast(version, MinimumVersion) {
			return &WindowsInstallResult{
				Action:  "skipped",
				Version: version,
				Path:    target,
				Source:  "existing",
			}, nil
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, fmt.Errorf("检查现有 DWS %s: %w", target, statErr)
	}

	if len(opts.Payload) == 0 {
		return nil, fmt.Errorf("当前 cc-stand 构建未内嵌 Windows DWS 二进制（平台 windows_%s）；请使用 Windows 发布产物", arch)
	}
	if expected := strings.TrimSpace(opts.ExpectedSHA256); expected != "" {
		sum := sha256.Sum256(opts.Payload)
		actual := hex.EncodeToString(sum[:])
		if !strings.EqualFold(actual, expected) {
			return nil, fmt.Errorf("内嵌 dws.exe SHA256 校验失败: 期望 %s，实际 %s", expected, actual)
		}
	}

	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("创建 DWS 安装目录 %s: %w", dir, err)
	}
	staged, err := writeWindowsPayload(dir, opts.Payload)
	if err != nil {
		return nil, err
	}
	defer os.Remove(staged)

	version, err := verify(ctx, staged)
	if err != nil {
		return nil, fmt.Errorf("校验内嵌 DWS 失败: %w", err)
	}
	if !VersionAtLeast(version, MinimumVersion) {
		return nil, fmt.Errorf("内嵌 DWS 版本 %s 低于最低要求 %s", version, MinimumVersion)
	}

	backup, err := replaceWindowsBinary(staged, target, now())
	if err != nil {
		return nil, err
	}
	if backup != "" {
		// 新版本已就位；备份只用于失败回滚，成功后尽力清理。
		_ = os.Remove(backup)
	}
	return &WindowsInstallResult{
		Action:  "installed",
		Version: version,
		Path:    target,
		Source:  "bundled windows_" + arch,
	}, nil
}

func writeWindowsPayload(dir string, payload []byte) (string, error) {
	out, err := os.CreateTemp(dir, ".dws-install-*.exe")
	if err != nil {
		return "", fmt.Errorf("创建 dws.exe 临时文件: %w", err)
	}
	outPath := out.Name()
	ok := false
	defer func() {
		_ = out.Close()
		if !ok {
			_ = os.Remove(outPath)
		}
	}()
	if err := out.Chmod(0o755); err != nil {
		return "", fmt.Errorf("设置 dws.exe 临时文件权限: %w", err)
	}
	if _, err := out.Write(payload); err != nil {
		return "", fmt.Errorf("写入 dws.exe: %w", err)
	}
	if err := out.Sync(); err != nil {
		return "", fmt.Errorf("刷新 dws.exe: %w", err)
	}
	if err := out.Close(); err != nil {
		return "", fmt.Errorf("关闭 dws.exe: %w", err)
	}
	ok = true
	return outPath, nil
}

// replaceWindowsBinary 先把旧文件改名为唯一备份，再把新文件 rename 到位；
// 新文件 rename 失败时恢复旧文件。返回的 backup 在成功后由调用方清理。
func replaceWindowsBinary(staged, target string, now time.Time) (string, error) {
	backup := ""
	if _, err := os.Stat(target); errors.Is(err, os.ErrNotExist) {
		if err := os.Rename(staged, target); err != nil {
			return "", fmt.Errorf("安装 dws.exe 失败: %w", err)
		}
		return "", nil
	} else if err != nil {
		return "", fmt.Errorf("检查 DWS 目标 %s: %w", target, err)
	}

	backup = fmt.Sprintf("%s.before-cc-stand-%d", target, now.UnixNano())
	if err := os.Rename(target, backup); err != nil {
		return "", fmt.Errorf("保留旧 dws.exe 失败（可能正在被占用，请关闭后重试）: %w", err)
	}
	if err := os.Rename(staged, target); err != nil {
		if restoreErr := os.Rename(backup, target); restoreErr != nil {
			return backup, fmt.Errorf("安装新 dws.exe 失败且恢复旧版本失败: %w；旧版本备份在 %s", errors.Join(err, restoreErr), backup)
		}
		return "", fmt.Errorf("安装新 dws.exe 失败，已恢复旧版本: %w", err)
	}
	return backup, nil
}

func verifyWindowsDWSVersion(ctx context.Context, bin string) (string, error) {
	verifyCtx, cancel := context.WithTimeout(ctx, windowsVerifyTimeout)
	defer cancel()
	out, err := RunCommand(verifyCtx, bin, "version", "--format", "json")
	if err != nil {
		return "", fmt.Errorf("无法执行 DWS（可能被企业执行策略 AppLocker/WDAC/EDR 或安全软件阻止）: %w", err)
	}
	var value any
	if err := json.Unmarshal(out, &value); err != nil {
		return "", fmt.Errorf("解析 DWS 版本输出: %w", err)
	}
	version := VersionString(value)
	if version == "" {
		return "", fmt.Errorf("DWS 版本输出缺少可识别版本号")
	}
	if !VersionAtLeast(version, MinimumVersion) {
		return "", fmt.Errorf("DWS 版本 %s 低于最低要求 %s", version, MinimumVersion)
	}
	return version, nil
}
