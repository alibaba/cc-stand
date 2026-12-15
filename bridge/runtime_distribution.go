package bridge

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	RuntimeOwnerEnv              = "CC_STAND_RUNTIME_OWNER"
	WebResourceMarkerName        = ".cc-stand-web-resource.json"
	webResourceMarkerProtocol    = "cc-stand/web-resource-v1"
	RuntimeOwnerStandalone       = "standalone"
	RuntimeOwnerSourceLaunchd    = "source-launchd"
	RuntimeOwnerDesktop          = "desktop"
	RuntimeOwnerCustom           = "custom"
	RuntimeOwnerUnknown          = "unknown"
	RuntimeWebSourceEmbedded     = "embedded"
	RuntimeWebSourceExternal     = "external"
	RuntimeWebSourceUnavailable  = "unavailable"
	UpdateActionApply            = "apply"
	UpdateActionSourceRestart    = "source_restart"
	UpdateActionDesktopInstaller = "desktop_installer"
	UpdateActionManual           = "manual"
)

// RuntimeDistributionConfig is the complete input needed to select a coherent
// Web UI and the update mechanism that owns the running installation.
type RuntimeDistributionConfig struct {
	Build          BuildInfo
	EmbeddedWebFS  fs.FS
	DataDir        string
	ExecutablePath string
	RuntimeOwner   string
	WebDistPath    string
	Platform       string
}

// RuntimeDistributionInfo is diagnostic output; it never grants update
// authority. Owner is resolved from an explicit launcher declaration or a
// narrow legacy-layout migration rule.
type RuntimeDistributionInfo struct {
	Owner      string `json:"owner"`
	WebSource  string `json:"web_source"`
	WebDist    string `json:"web_dist,omitempty"`
	Reason     string `json:"reason,omitempty"`
	IsLegacy   bool   `json:"legacy,omitempty"`
	IsCoherent bool   `json:"coherent"`
}

// UpdatePolicy describes the only update action valid for this runtime owner.
// CanApply is true only when the server may replace its own executable.
type UpdatePolicy struct {
	Action   string `json:"action"`
	CanApply bool   `json:"can_apply"`
	Guidance string `json:"guidance,omitempty"`
}

// RuntimeDistribution is a deep module shared by Web mounting and update
// handling. Keeping both decisions together prevents a binary-only update from
// silently serving Web resources owned by another installation mechanism.
type RuntimeDistribution struct {
	webFS  fs.FS
	info   RuntimeDistributionInfo
	policy UpdatePolicy
}

func (d RuntimeDistribution) WebFS() fs.FS                  { return d.webFS }
func (d RuntimeDistribution) Info() RuntimeDistributionInfo { return d.info }
func (d RuntimeDistribution) UpdatePolicy() UpdatePolicy    { return d.policy }

type webResourceMarker struct {
	Protocol string `json:"protocol"`
	Version  string `json:"version"`
	Commit   string `json:"commit,omitempty"`
}

// ResolveRuntimeDistribution resolves launcher ownership, Web coherence and
// update policy as one immutable decision. It performs no writes.
func ResolveRuntimeDistribution(cfg RuntimeDistributionConfig) RuntimeDistribution {
	owner, legacy := resolveRuntimeOwner(cfg)
	policy := updatePolicyForOwner(owner, cfg.Platform)
	info := RuntimeDistributionInfo{
		Owner:     owner,
		WebDist:   strings.TrimSpace(cfg.WebDistPath),
		IsLegacy:  legacy,
		WebSource: RuntimeWebSourceUnavailable,
	}

	external, externalOK := externalWebFS(cfg.WebDistPath)
	switch owner {
	case RuntimeOwnerSourceLaunchd, RuntimeOwnerDesktop:
		managedSnapshot, snapshotOK := snapshotManagedWebFS(cfg.WebDistPath, cfg.Build)
		if externalOK && snapshotOK {
			info.WebSource = RuntimeWebSourceExternal
			info.IsCoherent = true
			return RuntimeDistribution{webFS: managedSnapshot, info: info, policy: policy}
		}
		info.Reason = "managed Web resources do not match the running binary; using embedded Web UI"
		if cfg.EmbeddedWebFS != nil {
			info.WebSource = RuntimeWebSourceEmbedded
			info.IsCoherent = true
			return RuntimeDistribution{webFS: cfg.EmbeddedWebFS, info: info, policy: policy}
		}
		return RuntimeDistribution{info: info, policy: policy}
	case RuntimeOwnerStandalone:
		if cfg.EmbeddedWebFS != nil {
			info.WebSource = RuntimeWebSourceEmbedded
			info.IsCoherent = true
			return RuntimeDistribution{webFS: cfg.EmbeddedWebFS, info: info, policy: policy}
		}
		info.Reason = "embedded Web UI is unavailable"
		return RuntimeDistribution{info: info, policy: policy}
	case RuntimeOwnerCustom:
		if externalOK {
			info.WebSource = RuntimeWebSourceExternal
			info.IsCoherent = webResourceMatches(cfg.WebDistPath, cfg.Build)
			return RuntimeDistribution{webFS: external, info: info, policy: policy}
		}
		info.Reason = "custom Web resource directory is unavailable; using embedded Web UI"
		if cfg.EmbeddedWebFS != nil {
			info.WebSource = RuntimeWebSourceEmbedded
			info.IsCoherent = true
			return RuntimeDistribution{webFS: cfg.EmbeddedWebFS, info: info, policy: policy}
		}
		return RuntimeDistribution{info: info, policy: policy}
	default:
		info.Reason = "unknown runtime owner; using embedded Web UI and disabling in-app update"
		if cfg.EmbeddedWebFS != nil {
			info.WebSource = RuntimeWebSourceEmbedded
			info.IsCoherent = true
			return RuntimeDistribution{webFS: cfg.EmbeddedWebFS, info: info, policy: policy}
		}
		return RuntimeDistribution{info: info, policy: policy}
	}
}

func resolveRuntimeOwner(cfg RuntimeDistributionConfig) (string, bool) {
	switch strings.TrimSpace(cfg.RuntimeOwner) {
	case RuntimeOwnerStandalone:
		// Standalone is inferred only when no launcher owner and no external Web
		// directory are present. Accepting it as a declaration would turn this
		// launcher protocol into a self-update authority escape hatch.
		return RuntimeOwnerUnknown, false
	case RuntimeOwnerSourceLaunchd:
		return RuntimeOwnerSourceLaunchd, false
	case RuntimeOwnerDesktop:
		return RuntimeOwnerDesktop, false
	case RuntimeOwnerCustom:
		return RuntimeOwnerCustom, false
	case "":
		webDist := strings.TrimSpace(cfg.WebDistPath)
		if webDist == "" {
			return RuntimeOwnerStandalone, false
		}
		if samePath(webDist, filepath.Join(strings.TrimSpace(cfg.DataDir), "web-dist")) {
			return RuntimeOwnerSourceLaunchd, true
		}
		if isLegacyDesktopLayout(webDist, cfg.ExecutablePath, cfg.Platform) {
			return RuntimeOwnerDesktop, true
		}
		return RuntimeOwnerCustom, false
	default:
		return RuntimeOwnerUnknown, false
	}
}

func updatePolicyForOwner(owner, platform string) UpdatePolicy {
	switch owner {
	case RuntimeOwnerStandalone:
		if strings.EqualFold(strings.TrimSpace(platform), "windows") {
			return UpdatePolicy{Action: UpdateActionManual, Guidance: "请下载并安装新版本；Windows 运行中的程序不能安全替换自身。"}
		}
		return UpdatePolicy{Action: UpdateActionApply, CanApply: true, Guidance: "可在此处更新并重启服务。"}
	case RuntimeOwnerSourceLaunchd:
		return UpdatePolicy{Action: UpdateActionSourceRestart, Guidance: "这是源码部署，请在仓库目录执行 git pull && make restart。"}
	case RuntimeOwnerDesktop:
		return UpdatePolicy{Action: UpdateActionDesktopInstaller, Guidance: "这是桌面 App 管理的服务，请使用新版桌面安装包更新。"}
	default:
		return UpdatePolicy{Action: UpdateActionManual, Guidance: "当前运行方式由外部资源或未知启动器管理，请按原安装方式更新。"}
	}
}

func externalWebFS(rawPath string) (fs.FS, bool) {
	path := strings.TrimSpace(rawPath)
	if path == "" {
		return nil, false
	}
	info, err := os.Stat(filepath.Join(path, "index.html"))
	if err != nil || info.IsDir() {
		return nil, false
	}
	return os.DirFS(path), true
}

// snapshotManagedWebFS makes the validated resource set immutable for this
// process. make restart replaces the external directory before stopping the old
// server; serving a live os.DirFS would let that old backend observe new assets.
func snapshotManagedWebFS(rawPath string, build BuildInfo) (fs.FS, bool) {
	path := strings.TrimSpace(rawPath)
	if path == "" || !webResourceMatches(path, build) {
		return nil, false
	}
	source := os.DirFS(path)
	snapshot := make(webSnapshotFS)
	walkErr := fs.WalkDir(source, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return &fs.PathError{Op: "snapshot", Path: name, Err: fs.ErrInvalid}
		}
		data, err := fs.ReadFile(source, name)
		if err != nil {
			return err
		}
		snapshot[name] = webSnapshotEntry{data: data, info: info}
		return nil
	})
	if walkErr != nil || !webResourceMatches(path, build) {
		return nil, false
	}
	if _, ok := snapshot["index.html"]; !ok {
		return nil, false
	}
	return snapshot, true
}

type webSnapshotEntry struct {
	data []byte
	info fs.FileInfo
}

type webSnapshotFS map[string]webSnapshotEntry

func (snapshot webSnapshotFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	entry, ok := snapshot[name]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return &openWebSnapshotFile{Reader: bytes.NewReader(entry.data), info: entry.info}, nil
}

type openWebSnapshotFile struct {
	*bytes.Reader
	info fs.FileInfo
}

func (file *openWebSnapshotFile) Stat() (fs.FileInfo, error) { return file.info, nil }
func (file *openWebSnapshotFile) Close() error               { return nil }

func webResourceMatches(webDist string, build BuildInfo) bool {
	raw, err := os.ReadFile(filepath.Join(strings.TrimSpace(webDist), WebResourceMarkerName))
	if err != nil {
		return false
	}
	var marker webResourceMarker
	if err := json.Unmarshal(raw, &marker); err != nil {
		return false
	}
	wantVersion := strings.TrimSpace(build.Version)
	wantCommit := strings.TrimSpace(build.Commit)
	if wantVersion == "" || wantCommit == "" {
		return false
	}
	if marker.Protocol != webResourceMarkerProtocol || strings.TrimSpace(marker.Version) != wantVersion {
		return false
	}
	gotCommit := strings.TrimSpace(marker.Commit)
	return gotCommit != "" && wantCommit == gotCommit
}

func samePath(left, right string) bool {
	if strings.TrimSpace(left) == "" || strings.TrimSpace(right) == "" {
		return false
	}
	leftAbs, leftErr := filepath.Abs(left)
	rightAbs, rightErr := filepath.Abs(right)
	if leftErr != nil || rightErr != nil {
		return filepath.Clean(left) == filepath.Clean(right)
	}
	return filepath.Clean(leftAbs) == filepath.Clean(rightAbs)
}

func isLegacyDesktopLayout(webDist, executablePath, platform string) bool {
	if strings.TrimSpace(webDist) == "" || strings.TrimSpace(executablePath) == "" {
		return false
	}
	if !legacyDesktopSidecarName(filepath.Base(executablePath), platform) {
		return false
	}
	execDir := filepath.Dir(executablePath)
	resourceRoot, ok := legacyDesktopResourceRoot(execDir, platform)
	if !ok {
		return false
	}
	knownExecDir := samePath(execDir, resourceRoot) || samePath(execDir, filepath.Join(resourceRoot, "resources"))
	knownWebDir := samePath(webDist, filepath.Join(resourceRoot, "web-dist")) ||
		samePath(webDist, filepath.Join(resourceRoot, "resources", "web-dist"))
	return knownExecDir && knownWebDir
}

func legacyDesktopSidecarName(name, platform string) bool {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "darwin":
		return name == "cc-stand"
	case "windows":
		return strings.EqualFold(name, "cc-stand.exe")
	default:
		return false
	}
}

func legacyDesktopResourceRoot(execDir, platform string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "darwin":
		for current := filepath.Clean(execDir); ; current = filepath.Dir(current) {
			parent := filepath.Dir(current)
			grandparent := filepath.Dir(parent)
			if strings.EqualFold(filepath.Base(current), "Resources") &&
				strings.EqualFold(filepath.Base(parent), "Contents") &&
				strings.HasSuffix(strings.ToLower(filepath.Base(grandparent)), ".app") {
				return current, true
			}
			if parent == current {
				break
			}
		}
	case "windows":
		if strings.EqualFold(filepath.Base(execDir), "cc-stand") {
			return execDir, true
		}
		parent := filepath.Dir(execDir)
		if strings.EqualFold(filepath.Base(execDir), "resources") &&
			strings.EqualFold(filepath.Base(parent), "cc-stand") {
			return parent, true
		}
	}
	return "", false
}
