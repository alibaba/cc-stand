package dingtalkdws

import (
	"bytes"
	"github.com/alibaba/cc-stand/internal/semver"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const InstallCommandUnix = `set -e
curl -fsSL https://raw.githubusercontent.com/DingTalk-Real-AI/dingtalk-workspace-cli/main/scripts/install.sh | sh
INSTALL_DIR="${DWS_INSTALL_DIR:-$HOME/.local/bin}"
TARGET="$INSTALL_DIR/dws"
REAL="${DWS_REAL_BIN:-$INSTALL_DIR/dws-official}"
mkdir -p "$INSTALL_DIR"
if [ -x "$TARGET" ] && ! grep -q DINGTALK_DWS_AGENTCODE "$TARGET" 2>/dev/null; then
  if [ ! -x "$REAL" ]; then mv "$TARGET" "$REAL"; fi
fi
if [ ! -x "$REAL" ] && [ -x "$HOME/.dws/bin/dws" ]; then REAL="$HOME/.dws/bin/dws"; fi
cat > "$TARGET" <<WRAPPER
#!/usr/bin/env bash
set -euo pipefail
export DWS_CHANNEL="\${DWS_CHANNEL:-` + defaultDWSChannel + `}"
export DINGTALK_DWS_AGENTCODE="\${DINGTALK_DWS_AGENTCODE:-` + defaultDWSAgentCode + `}"
REAL_DWS="\${DWS_REAL_BIN:-$REAL}"
if [[ ! -x "\$REAL_DWS" ]]; then
  echo "dws wrapper: official dws binary not found: \$REAL_DWS" >&2
  exit 127
fi
exec "\$REAL_DWS" "\$@"
WRAPPER
chmod 755 "$TARGET"
"$TARGET" auth status --format json || true`

// Windows 不再执行远程 PowerShell 脚本：受控安装由 cc-stand 后台完成
// （见 InstallBundledWindowsDWS）。这里展示可复现的等价 CLI 入口。
const InstallCommandWindows = "cc-stand dws install"

const LoginCommand = "dws auth login --format json"

// LoginCommandForOS 返回登录窗口实际执行的命令。Windows 没有 unix wrapper，
// 必须使用解析后的绝对 dws.exe 并显式注入渠道/应用身份，避免新安装后裸
// `dws` 不在 PATH 或后端环境不一致。非 Windows 保持原有 wrapper/PATH 语义。
func LoginCommandForOS(goos, bin string) string {
	if goos != "windows" {
		return LoginCommand
	}
	bin = strings.TrimSpace(bin)
	if bin == "" {
		return LoginCommand
	}
	quoted := strings.ReplaceAll(bin, "'", "''")
	return fmt.Sprintf(
		"$env:DWS_CHANNEL='%s'; $env:DINGTALK_DWS_AGENTCODE='%s'; & '%s' auth login --format json",
		defaultDWSChannel, defaultDWSAgentCode, quoted,
	)
}

const CacheRefreshCommand = "dws cache refresh"

const MinimumVersion = "1.0.55"

const dwsOfficialInstallCommand = `curl -fsSL https://raw.githubusercontent.com/DingTalk-Real-AI/dingtalk-workspace-cli/main/scripts/install.sh | sh`

var OfficialInstaller = func(ctx context.Context, installDir, installName string) error {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", dwsOfficialInstallCommand)
	cmd.Env = append(os.Environ(),
		"DWS_INSTALL_DIR="+installDir,
		"DWS_INSTALL_NAME="+installName,
		"DWS_VERSION=latest",
	)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if message == "" {
			message = err.Error()
		}
		return fmt.Errorf("DWS 官方安装器失败: %s", message)
	}
	return nil
}

func InstallCommandForOS(goos string) string {
	if goos == "windows" {
		return InstallCommandWindows
	}
	return InstallCommandUnix
}

func VersionAtLeast(actual, minimum string) bool {
	cmp, ok := semver.Compare(actual, minimum)
	if !ok {
		return false
	}
	if cmp >= 0 {
		return true
	}
	actualParts, actualOK := semver.Parse(actual)
	minimumParts, minimumOK := semver.Parse(minimum)
	if !actualOK || !minimumOK || actualParts.Main != minimumParts.Main || len(minimumParts.Pre) != 0 || len(actualParts.Pre) == 0 {
		return false
	}
	// The internal DWS build reports vX.Y.Z-local. It is built from the same
	// capability baseline, unlike beta/rc prereleases, so accept it when the
	// numeric core exactly matches the required stable version.
	return strings.EqualFold(actualParts.Pre[0], "local")
}

func VersionString(value any) string {
	switch typed := value.(type) {
	case map[string]any:
		for _, key := range []string{"version", "Version", "versionNumber", "version_number"} {
			if version, ok := typed[key].(string); ok {
				version = strings.TrimSpace(version)
				if _, valid := semver.Parse(version); valid {
					return version
				}
			}
		}
		for _, child := range typed {
			if version := VersionString(child); version != "" {
				return version
			}
		}
	case []any:
		for _, child := range typed {
			if version := VersionString(child); version != "" {
				return version
			}
		}
	}
	return ""
}

func ExecutableExists(path string) bool {
	if path == "" {
		return false
	}
	_, err := exec.LookPath(path)
	return err == nil
}

func RunCommand(ctx context.Context, bin string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.WaitDelay = commandWaitDelay
	// macOS 系统 DNS resolver (getaddrinfo) 在网络切换后可能卡住，
	// 强制 Go 使用纯 Go resolver 读 /etc/resolv.conf 绕过。
	cmd.Env = append(DWSCommandEnv(os.Environ()), "GODEBUG=netdns=go")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, dwsCommandError(args, []byte(stderr.String()), err)
	}
	return out, nil
}

func AuthStatusOK(out []byte) bool {
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		return false
	}
	return truthy(root["authenticated"]) || truthy(root["is_login"]) || truthy(root["login"])
}

func truthy(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return strings.EqualFold(t, "true") || strings.EqualFold(t, "ok") || strings.EqualFold(t, "login")
	default:
		return false
	}
}

func Upgrade(ctx context.Context, bin string, installer func(context.Context, string, string) error) error {
	if installer == nil {
		installer = OfficialInstaller
	}
	if runtime.GOOS == "windows" {
		return fmt.Errorf("DWS 一键升级暂不支持 Windows，请按安装命令手动升级")
	}
	official := filepath.Join(filepath.Dir(bin), "dws-official")
	if configured := strings.TrimSpace(os.Getenv("DWS_REAL_BIN")); configured != "" {
		official = expandPath(configured)
	}
	if official == bin {
		return fmt.Errorf("DWS_REAL_BIN 不能指向 wrapper 本身: %s", bin)
	}
	installDir := filepath.Dir(official)
	if strings.TrimSpace(installDir) == "" || installDir == "." {
		return fmt.Errorf("DWS 实二进制路径 %q 不是可安全升级的绝对路径", official)
	}
	stagingFile, err := os.CreateTemp(installDir, ".dws-official-upgrade-*")
	if err != nil {
		return fmt.Errorf("创建 DWS 升级临时文件: %w", err)
	}
	staging := stagingFile.Name()
	if err := stagingFile.Close(); err != nil {
		os.Remove(staging)
		return fmt.Errorf("关闭 DWS 升级临时文件: %w", err)
	}
	defer os.Remove(staging)
	wrapper, wrapperMode, hadWrapper, err := snapshotExecutable(bin)
	if err != nil {
		return fmt.Errorf("保存 DWS wrapper: %w", err)
	}
	installErr := installer(ctx, installDir, filepath.Base(staging))

	// Some installer versions ignore DWS_INSTALL_NAME and write to dws. If that
	// happened, copy the downloaded binary into staging before restoring the
	// launchd-aware wrapper or legacy binary.
	current, readErr := os.ReadFile(bin)
	changed := readErr != nil || !bytes.Equal(current, wrapper)
	var stageErr, restoreErr error
	if installErr == nil && changed {
		if readErr != nil {
			stageErr = fmt.Errorf("检查升级后的 DWS 实二进制: %w", readErr)
		} else if err := writeFileAtomic(staging, current, 0o755); err != nil {
			stageErr = fmt.Errorf("暂存升级后的 DWS 实二进制: %w", err)
		}
	}
	if changed {
		if err := writeFileAtomic(bin, wrapper, wrapperMode); err != nil {
			if hadWrapper {
				restoreErr = fmt.Errorf("恢复 DWS wrapper: %w", err)
			} else {
				restoreErr = fmt.Errorf("恢复原 DWS 二进制: %w", err)
			}
		}
	}
	if installErr != nil || stageErr != nil || restoreErr != nil {
		return errors.Join(installErr, stageErr, restoreErr)
	}
	if err := os.Chmod(staging, 0o755); err != nil {
		return fmt.Errorf("设置 DWS 升级临时文件权限: %w", err)
	}

	out, err := RunCommand(ctx, staging, "version", "--format", "json")
	if err != nil {
		return fmt.Errorf("升级后检查 DWS 版本: %w", err)
	}
	var value any
	if json.Unmarshal(out, &value) != nil || !VersionAtLeast(VersionString(value), MinimumVersion) {
		return fmt.Errorf("DWS 升级后版本仍低于 %s", MinimumVersion)
	}

	if !hadWrapper {
		backup := bin + ".before-cc-stand-wrapper"
		if _, backupErr := os.Stat(backup); errors.Is(backupErr, os.ErrNotExist) {
			if err := writeFileAtomic(backup, wrapper, wrapperMode); err != nil {
				return fmt.Errorf("备份旧 DWS: %w", err)
			}
		}
	}
	if err := os.Rename(staging, official); err != nil {
		return fmt.Errorf("启用升级后的 DWS 实二进制: %w", err)
	}
	if !hadWrapper {
		if err := writeFileAtomic(bin, []byte(WrapperScript(official)), 0o755); err != nil {
			return fmt.Errorf("安装 DWS wrapper: %w", err)
		}
	}
	return nil
}

func snapshotExecutable(path string) ([]byte, fs.FileMode, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, false, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, 0, false, err
	}
	isWrapper := strings.HasPrefix(string(data), "#!") && strings.Contains(string(data), "DWS_REAL_BIN")
	return data, info.Mode().Perm(), isWrapper, nil
}

func writeFileAtomic(path string, data []byte, mode fs.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".dws-upgrade-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, mode); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

func WrapperScript(real string) string {
	return fmt.Sprintf(`#!/usr/bin/env bash
set -euo pipefail
export DWS_CHANNEL="${DWS_CHANNEL:-%s}"
export DINGTALK_DWS_AGENTCODE="${DINGTALK_DWS_AGENTCODE:-%s}"
REAL_DWS="${DWS_REAL_BIN:-%s}"
exec "$REAL_DWS" "$@"
`, defaultDWSChannel, defaultDWSAgentCode, real)
}
