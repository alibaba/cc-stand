package dingtalkdws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type BundledDWSInstall struct {
	// Action: skip=本机已达标；promoted=本机真实 dws 达标被提升；
	// installed=从构建内嵌二进制落盘。
	Action  string `json:"action"`
	Bin     string `json:"bin"`
	Version string `json:"version"`
}

// EnsureBundledDWS 在本机无 dws 或版本低于门禁时，把构建内嵌的 DWS
// 官方二进制落盘到 ~/.local/bin/dws-official 并安装现有 wrapper。
// 幂等：官方二进制已达标则跳过；本机真实 dws 达标则提升为 official。
// 在线升级路径（Upgrade / 一键升级按钮）不受影响。
func EnsureBundled(ctx context.Context, payloadSource func() ([]byte, error)) (*BundledDWSInstall, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("解析 HOME 目录: %w", err)
	}
	installDir := filepath.Join(home, ".local", "bin")
	dwsPath := filepath.Join(installDir, "dws")
	official := filepath.Join(installDir, "dws-official")
	if configured := strings.TrimSpace(os.Getenv("DWS_REAL_BIN")); configured != "" {
		official = expandPath(configured)
		installDir = filepath.Dir(official)
	}
	if official == dwsPath {
		return nil, fmt.Errorf("DWS_REAL_BIN 不能指向 wrapper 路径 %s", dwsPath)
	}

	if version, ok := dwsBinaryMeetsMinimum(ctx, official); ok {
		return &BundledDWSInstall{Action: "skip", Bin: official, Version: version}, nil
	}

	// 本机已有达标的真实 dws（非 wrapper）：提升为 official，不覆盖用户资产。
	if version, ok := dwsBinaryMeetsMinimum(ctx, dwsPath); ok && !isDWSWrapperFile(dwsPath) {
		if err := backupRealDWS(dwsPath); err != nil {
			return nil, err
		}
		if err := os.Rename(dwsPath, official); err != nil {
			return nil, fmt.Errorf("提升本机 dws 为 dws-official: %w", err)
		}
		if err := ensureDWSWrapper(dwsPath, official); err != nil {
			return nil, err
		}
		return &BundledDWSInstall{Action: "promoted", Bin: official, Version: version}, nil
	}

	payload, err := payloadSource()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建 DWS 安装目录 %s: %w", installDir, err)
	}
	if !isDWSWrapperFile(dwsPath) {
		if err := backupRealDWS(dwsPath); err != nil {
			return nil, err
		}
	}
	if err := writeFileAtomic(official, payload, 0o755); err != nil {
		return nil, fmt.Errorf("落盘 bundled DWS 二进制: %w", err)
	}
	version, ok := dwsBinaryMeetsMinimum(ctx, official)
	if !ok {
		os.Remove(official)
		return nil, fmt.Errorf("bundled DWS 落盘后版本仍低于 %s", MinimumVersion)
	}
	if err := ensureDWSWrapper(dwsPath, official); err != nil {
		return nil, err
	}
	return &BundledDWSInstall{Action: "installed", Bin: official, Version: version}, nil
}

// dwsBinaryMeetsMinimum 返回 path 处二进制版本及其是否满足门禁。
func dwsBinaryMeetsMinimum(ctx context.Context, path string) (string, bool) {
	if path == "" {
		return "", false
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Mode().Perm()&0o111 == 0 {
		return "", false
	}
	out, err := RunCommand(ctx, path, "version", "--format", "json")
	if err != nil {
		return "", false
	}
	var value any
	if json.Unmarshal(out, &value) != nil {
		return "", false
	}
	version := VersionString(value)
	return version, version != "" && VersionAtLeast(version, MinimumVersion)
}

func isDWSWrapperFile(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return strings.HasPrefix(string(data), "#!") && strings.Contains(string(data), "DWS_REAL_BIN")
}

// backupRealDWS 把非 wrapper 的旧真实 dws 备份一次；不存在则跳过。
func backupRealDWS(path string) error {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("检查旧 DWS %s: %w", path, err)
	}
	backup := path + ".before-cc-stand-wrapper"
	if _, err := os.Stat(backup); !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("读取旧 DWS %s: %w", path, err)
	}
	if err := writeFileAtomic(backup, data, 0o755); err != nil {
		return fmt.Errorf("备份旧 DWS: %w", err)
	}
	return nil
}

// ensureDWSWrapper 保证 dwsPath 是指向 real 的 wrapper；已指向则不动。
func ensureDWSWrapper(dwsPath, real string) error {
	if data, err := os.ReadFile(dwsPath); err == nil &&
		strings.HasPrefix(string(data), "#!") &&
		strings.Contains(string(data), "DWS_REAL_BIN") &&
		strings.Contains(string(data), real) {
		return nil
	}
	if err := writeFileAtomic(dwsPath, []byte(WrapperScript(real)), 0o755); err != nil {
		return fmt.Errorf("安装 DWS wrapper: %w", err)
	}
	return nil
}
