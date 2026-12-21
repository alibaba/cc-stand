package bridge

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	pluginGallerySourceFile = ".gallery-source.json"
	maxPluginArchiveBytes   = 15 * 1024 * 1024 // 15 MiB 压缩包上限
	maxPluginExtractBytes   = 20 * 1024 * 1024 // 20 MiB 解压/复制总大小上限
	maxPluginImportFiles    = 500              // 单插件最多 500 个文件
	maxRemoteRecipeBytes    = 256 * 1024       // 256 KiB 文档读取上限
)

var githubIdentPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// GallerySourceInfo 向控制台展示当前生效的社区插件索引源。
type GallerySourceInfo struct {
	URL        string `json:"url"`
	DefaultURL string `json:"default_url"`
	Source     string `json:"source"` // custom | env | default | disabled
}

type persistedGallerySource struct {
	URL      string `json:"url"`
	Disabled bool   `json:"disabled,omitempty"`
}

// GetGallerySource 返回当前插件索引源及其来源类型。
func (m *PluginManager) GetGallerySource() GallerySourceInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.gallerySourceInfoLocked()
}

func (m *PluginManager) gallerySourceInfoLocked() GallerySourceInfo {
	info := GallerySourceInfo{
		URL:        m.galleryURL,
		DefaultURL: DefaultPluginGalleryURL,
		Source:     "default",
	}
	if custom, ok := m.readGallerySourceFileLocked(); ok {
		if custom.Disabled {
			info.URL = ""
			info.Source = "disabled"
			return info
		}
		if strings.TrimSpace(custom.URL) != "" {
			info.URL = strings.TrimSpace(custom.URL)
			info.Source = "custom"
			return info
		}
	}
	if env := strings.TrimSpace(os.Getenv("CC_STAND_PLUGIN_GALLERY_URL")); env != "" {
		if m.galleryURL == "" {
			info.Source = "disabled"
		} else {
			info.Source = "env"
		}
		return info
	}
	if m.galleryURL == "" {
		info.Source = "disabled"
	}
	return info
}

// SetGallerySource 更新并持久化社区插件索引源：传空字符串恢复默认，传 off/none 关闭远程索引。
func (m *PluginManager) SetGallerySource(rawURL string) (GallerySourceInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	trimmed := strings.TrimSpace(rawURL)
	srcPath := filepath.Join(m.rootDir, pluginGallerySourceFile)

	switch strings.ToLower(trimmed) {
	case "":
		// 恢复默认（清除本地自定义文件，重新按环境/默认值解析）
		_ = os.Remove(srcPath)
		m.galleryURL = resolvePluginGalleryURL(os.Getenv("CC_STAND_PLUGIN_GALLERY_URL"), false)
	case "off", "none", "disabled", "false", "0":
		if err := m.writeGallerySourceFileLocked(persistedGallerySource{Disabled: true}); err != nil {
			return GallerySourceInfo{}, err
		}
		m.galleryURL = ""
	default:
		u, err := url.Parse(trimmed)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || strings.TrimSpace(u.Host) == "" {
			return GallerySourceInfo{}, fmt.Errorf("%w: 索引源地址必须是合法的 http(s) URL，或填 off 关闭", ErrPluginInvalid)
		}
		if err := m.writeGallerySourceFileLocked(persistedGallerySource{URL: trimmed}); err != nil {
			return GallerySourceInfo{}, err
		}
		m.galleryURL = trimmed
	}

	// 立即清空内存缓存，让下一次 /api/plugins 生效新索引源
	m.galleryCache = nil
	m.galleryAt = time.Time{}
	m.galleryTTL = 0
	return m.gallerySourceInfoLocked(), nil
}

func (m *PluginManager) readGallerySourceFileLocked() (persistedGallerySource, bool) {
	if strings.TrimSpace(m.rootDir) == "" {
		return persistedGallerySource{}, false
	}
	raw, err := os.ReadFile(filepath.Join(m.rootDir, pluginGallerySourceFile))
	if err != nil {
		return persistedGallerySource{}, false
	}
	var rec persistedGallerySource
	if json.Unmarshal(raw, &rec) != nil {
		return persistedGallerySource{}, false
	}
	return rec, true
}

func (m *PluginManager) writeGallerySourceFileLocked(rec persistedGallerySource) error {
	if strings.TrimSpace(m.rootDir) == "" {
		return fmt.Errorf("%w: plugin root dir is empty", ErrPluginInvalid)
	}
	if err := os.MkdirAll(m.rootDir, 0o755); err != nil {
		return fmt.Errorf("create plugins dir: %w", err)
	}
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(m.rootDir, pluginGallerySourceFile), raw, 0o600)
}

type githubRepoRef struct {
	Owner  string
	Repo   string
	Branch string
	Subdir string
}

// parseGitHubPluginSource 解析 github:owner/repo[/subdir] 或 https://github.com/owner/repo[/tree/branch[/subdir]]。
func parseGitHubPluginSource(raw string) (githubRepoRef, bool, error) {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(s), "github:") {
		rest := strings.Trim(strings.TrimSpace(s[len("github:"):]), "/")
		parts := strings.Split(rest, "/")
		if len(parts) < 2 {
			return githubRepoRef{}, true, fmt.Errorf("%w: GitHub 格式应为 github:owner/repo 或 github:owner/repo/subdir", ErrPluginInvalid)
		}
		owner := parts[0]
		repo := strings.TrimSuffix(parts[1], ".git")
		if !githubIdentPattern.MatchString(owner) || !githubIdentPattern.MatchString(repo) {
			return githubRepoRef{}, true, fmt.Errorf("%w: 非法 GitHub 仓库标识", ErrPluginInvalid)
		}
		subdir := ""
		if len(parts) > 2 {
			subdir = path.Clean(strings.Join(parts[2:], "/"))
			if subdir == "." || subdir == ".." || strings.HasPrefix(subdir, "../") {
				return githubRepoRef{}, true, fmt.Errorf("%w: 非法子目录路径", ErrPluginInvalid)
			}
		}
		return githubRepoRef{Owner: owner, Repo: repo, Subdir: subdir}, true, nil
	}

	if strings.HasPrefix(strings.ToLower(s), "https://github.com/") || strings.HasPrefix(strings.ToLower(s), "http://github.com/") {
		u, err := url.Parse(s)
		if err != nil {
			return githubRepoRef{}, true, fmt.Errorf("%w: 无效的 GitHub URL", ErrPluginInvalid)
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) < 2 {
			return githubRepoRef{}, true, fmt.Errorf("%w: GitHub URL 缺少 owner/repo", ErrPluginInvalid)
		}
		owner := parts[0]
		repo := strings.TrimSuffix(parts[1], ".git")
		if !githubIdentPattern.MatchString(owner) || !githubIdentPattern.MatchString(repo) {
			return githubRepoRef{}, true, fmt.Errorf("%w: 非法 GitHub 仓库标识", ErrPluginInvalid)
		}
		ref := githubRepoRef{Owner: owner, Repo: repo}
		if len(parts) >= 4 && (parts[2] == "tree" || parts[2] == "blob") {
			ref.Branch = parts[3]
			if len(parts) > 4 {
				sub := parts[4:]
				// 如果用户贴的是指向 plugin.yaml 或 RECIPE.md 的 blob 链接，自动取父目录
				if parts[2] == "blob" && len(sub) > 0 {
					sub = sub[:len(sub)-1]
				}
				if len(sub) > 0 {
					cleaned := path.Clean(strings.Join(sub, "/"))
					if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
						return githubRepoRef{}, true, fmt.Errorf("%w: 非法子目录路径", ErrPluginInvalid)
					}
					if cleaned != "." {
						ref.Subdir = cleaned
					}
				}
			}
		}
		return ref, true, nil
	}
	return githubRepoRef{}, false, nil
}

// ImportPluginFromSource 从 GitHub 仓库或本机目录导入并静态校验一个插件，放入 plugins/<id>/ 等待本人确认安装（不自动授权、不执行任何脚本）。
func (m *PluginManager) ImportPluginFromSource(ctx context.Context, rawSource string) (PluginEntry, error) {
	source := strings.TrimSpace(rawSource)
	if source == "" {
		return PluginEntry{}, fmt.Errorf("%w: 请输入 GitHub 仓库或本机文件夹路径", ErrPluginInvalid)
	}

	if ref, isGH, err := parseGitHubPluginSource(source); isGH {
		if err != nil {
			return PluginEntry{}, err
		}
		return m.importFromGitHub(ctx, ref)
	}

	if strings.HasPrefix(strings.ToLower(source), "http://") || strings.HasPrefix(strings.ToLower(source), "https://") {
		return PluginEntry{}, fmt.Errorf("%w: 当前快速导入仅支持 GitHub 仓库（github:owner/repo 或 https://github.com/...）和本机文件夹", ErrPluginInvalid)
	}

	return m.importFromLocalDir(source)
}

func (m *PluginManager) importFromGitHub(ctx context.Context, ref githubRepoRef) (PluginEntry, error) {
	base := strings.TrimRight(m.githubArchiveBaseURL, "/")
	if base == "" {
		base = "https://api.github.com"
	}
	tarURL := fmt.Sprintf("%s/repos/%s/%s/tarball", base, url.PathEscape(ref.Owner), url.PathEscape(ref.Repo))
	if ref.Branch != "" {
		tarURL += "/" + url.PathEscape(ref.Branch)
	}

	reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, tarURL, nil)
	if err != nil {
		return PluginEntry{}, fmt.Errorf("build github download request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "cc-stand-plugin-importer")
	if token := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); token != "" && base == "https://api.github.com" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return PluginEntry{}, fmt.Errorf("下载 GitHub 仓库失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return PluginEntry{}, fmt.Errorf("%w: 下载 GitHub 仓库失败（HTTP %d），请检查仓库是否公开以及路径是否正确", ErrPluginInvalid, resp.StatusCode)
	}

	tmpDir, err := os.MkdirTemp("", "cc-stand-plugin-import-*")
	if err != nil {
		return PluginEntry{}, fmt.Errorf("create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	repoRoot, err := extractSafeTarGz(io.LimitReader(resp.Body, maxPluginArchiveBytes+1), tmpDir)
	if err != nil {
		return PluginEntry{}, err
	}

	candidateDir := repoRoot
	if ref.Subdir != "" {
		resolved, err := resolveSafeSubdir(repoRoot, ref.Subdir)
		if err != nil {
			return PluginEntry{}, fmt.Errorf("%w: 子目录 %q 不存在或非法", ErrPluginInvalid, ref.Subdir)
		}
		candidateDir = resolved
	} else {
		// 根目录无 plugin.yaml 时，如果仓库下恰好只有一个包含 plugin.yaml 的子目录则自动定位；多个时提示指定子目录
		if _, err := os.Stat(filepath.Join(repoRoot, pluginManifestFile)); err != nil {
			found := findPluginDirsInTree(repoRoot, 3)
			switch len(found) {
			case 1:
				candidateDir = found[0]
			case 0:
				return PluginEntry{}, fmt.Errorf("%w: 仓库中未找到 %s", ErrPluginInvalid, pluginManifestFile)
			default:
				rels := make([]string, 0, len(found))
				for _, f := range found {
					if rel, rErr := filepath.Rel(repoRoot, f); rErr == nil {
						rels = append(rels, filepath.ToSlash(rel))
					}
				}
				return PluginEntry{}, fmt.Errorf("%w: 仓库包含多个插件目录（%s），请使用 github:%s/%s/<子目录> 指定", ErrPluginInvalid, strings.Join(rels, "、"), ref.Owner, ref.Repo)
			}
		}
	}

	return m.stageValidatedPluginDir(candidateDir)
}

func (m *PluginManager) importFromLocalDir(rawPath string) (PluginEntry, error) {
	expanded := rawPath
	if expanded == "~" || strings.HasPrefix(expanded, "~/") || strings.HasPrefix(expanded, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return PluginEntry{}, fmt.Errorf("%w: 无法解析主目录", ErrPluginInvalid)
		}
		if expanded == "~" {
			expanded = home
		} else {
			expanded = filepath.Join(home, expanded[2:])
		}
	}
	absPath, err := filepath.Abs(expanded)
	if err != nil {
		return PluginEntry{}, fmt.Errorf("%w: 无效路径 %q", ErrPluginInvalid, rawPath)
	}
	realPath, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		return PluginEntry{}, fmt.Errorf("%w: 本地目录不存在：%s", ErrPluginInvalid, rawPath)
	}
	info, err := os.Stat(realPath)
	if err != nil || !info.IsDir() {
		return PluginEntry{}, fmt.Errorf("%w: 路径不是目录：%s", ErrPluginInvalid, rawPath)
	}
	return m.stageValidatedPluginDir(realPath)
}

// stageValidatedPluginDir 校验候选目录并将文件复制到 <data_dir>/plugins/<id>/（未安装待确认态）。
func (m *PluginManager) stageValidatedPluginDir(srcDir string) (PluginEntry, error) {
	check := CheckPluginDir(srcDir)
	if !check.OK || !pluginIDPattern.MatchString(check.ID) {
		reason := strings.Join(check.Errors, "；")
		if reason == "" {
			reason = "plugin.yaml 校验失败"
		}
		return PluginEntry{}, fmt.Errorf("%w: %s", ErrPluginInvalid, reason)
	}
	id := check.ID

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := os.MkdirAll(m.rootDir, 0o755); err != nil {
		return PluginEntry{}, fmt.Errorf("create plugins dir: %w", err)
	}
	dstDir := filepath.Join(m.rootDir, id)

	// 如果源目录本身就已经在 plugins/<id>/，直接返回其待确认条目
	sameDir := false
	if realDst, err := filepath.EvalSymlinks(dstDir); err == nil && realDst == srcDir {
		sameDir = true
	}

	if !sameDir {
		if _, err := os.Stat(dstDir); err == nil {
			if st, ok, _ := m.getStateLocked(id); ok && st.Installed {
				return PluginEntry{}, fmt.Errorf("%w: 插件 %q 已安装，请先卸载后再重新导入", ErrPluginInvalid, id)
			}
			// 覆盖前先清理旧的未安装草稿目录
			if err := os.RemoveAll(dstDir); err != nil {
				return PluginEntry{}, fmt.Errorf("replace draft plugin dir: %w", err)
			}
		}
		if err := copySafePluginDir(srcDir, dstDir); err != nil {
			_ = os.RemoveAll(dstDir)
			return PluginEntry{}, err
		}
	}

	manifest, err := readAndValidateManifest(m.manifestPath(id), id)
	if err != nil {
		if !sameDir {
			_ = os.RemoveAll(dstDir)
		}
		return PluginEntry{}, fmt.Errorf("%w: %v", ErrPluginInvalid, err)
	}
	states, err := m.loadStatesLocked()
	if err != nil {
		return PluginEntry{}, err
	}
	return m.buildEntryLocked(id, manifest, true, states[id]), nil
}

func extractSafeTarGz(r io.Reader, dstRoot string) (string, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return "", fmt.Errorf("读取归档失败：%w", err)
	}
	if int64(len(raw)) > maxPluginArchiveBytes {
		return "", fmt.Errorf("%w: 仓库压缩包超过 %d MiB 上限", ErrPluginInvalid, maxPluginArchiveBytes/(1024*1024))
	}
	gz, err := gzip.NewReader(strings.NewReader(string(raw)))
	if err != nil {
		return "", fmt.Errorf("%w: 归档不是有效的 tar.gz：%v", ErrPluginInvalid, err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	var (
		totalBytes int64
		fileCount  int
		topDirs    = map[string]bool{}
	)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("%w: 解压归档失败：%v", ErrPluginInvalid, err)
		}
		// 只允许普通文件（含旧式 TypeRegA）和目录，跳过符号链接/硬链接/设备文件防止逃逸
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA && hdr.Typeflag != tar.TypeDir {
			continue
		}
		cleaned := path.Clean(strings.TrimPrefix(hdr.Name, "/"))
		if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
			continue
		}
		parts := strings.Split(cleaned, "/")
		if len(parts) > 0 && parts[0] != "" {
			topDirs[parts[0]] = true
		}
		if shouldSkipPluginImportPath(parts) {
			continue
		}
		targetPath := filepath.Join(dstRoot, filepath.FromSlash(cleaned))
		relCheck, err := filepath.Rel(dstRoot, targetPath)
		if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("%w: 归档包含越界路径 %q", ErrPluginInvalid, hdr.Name)
		}
		if hdr.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(targetPath, 0o755); err != nil {
				return "", err
			}
			continue
		}
		fileCount++
		if fileCount > maxPluginImportFiles {
			return "", fmt.Errorf("%w: 文件数量超过 %d 上限", ErrPluginInvalid, maxPluginImportFiles)
		}
		if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
			return "", err
		}
		mode := fs.FileMode(hdr.Mode) & 0o755
		if mode == 0 {
			mode = 0o644
		}
		out, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			return "", err
		}
		n, copyErr := io.Copy(out, io.LimitReader(tr, maxPluginExtractBytes-totalBytes+1))
		closeErr := out.Close()
		if copyErr != nil {
			return "", copyErr
		}
		if closeErr != nil {
			return "", closeErr
		}
		totalBytes += n
		if totalBytes > maxPluginExtractBytes {
			return "", fmt.Errorf("%w: 插件解压体积超过 %d MiB 上限", ErrPluginInvalid, maxPluginExtractBytes/(1024*1024))
		}
	}

	if len(topDirs) == 1 {
		for dir := range topDirs {
			candidate := filepath.Join(dstRoot, dir)
			if st, err := os.Stat(candidate); err == nil && st.IsDir() {
				return candidate, nil
			}
		}
	}
	return dstRoot, nil
}

func copySafePluginDir(srcDir, dstDir string) error {
	var (
		totalBytes int64
		fileCount  int
	)
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	return filepath.WalkDir(srcDir, func(curr string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcDir, curr)
		if err != nil || rel == "." {
			return err
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if shouldSkipPluginImportPath(parts) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		// 拒绝符号链接，防止导入时把外部敏感文件拷进插件目录
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: 插件目录包含符号链接 %q，已拒绝导入", ErrPluginInvalid, filepath.ToSlash(rel))
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		fileCount++
		if fileCount > maxPluginImportFiles {
			return fmt.Errorf("%w: 文件数量超过 %d 上限", ErrPluginInvalid, maxPluginImportFiles)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		totalBytes += info.Size()
		if totalBytes > maxPluginExtractBytes {
			return fmt.Errorf("%w: 插件目录体积超过 %d MiB 上限", ErrPluginInvalid, maxPluginExtractBytes/(1024*1024))
		}
		in, err := os.Open(curr)
		if err != nil {
			return err
		}
		defer in.Close()
		mode := info.Mode().Perm() & 0o755
		if mode == 0 {
			mode = 0o644
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			_ = out.Close()
			return err
		}
		return out.Close()
	})
}

func shouldSkipPluginImportPath(parts []string) bool {
	for _, p := range parts {
		switch p {
		case ".git", "node_modules", "__pycache__", ".DS_Store":
			return true
		}
	}
	return false
}

func resolveSafeSubdir(rootDir, rel string) (string, error) {
	if err := validateRelativePluginPath(rel); err != nil {
		return "", err
	}
	realRoot, err := filepath.EvalSymlinks(rootDir)
	if err != nil {
		return "", err
	}
	full := filepath.Join(rootDir, filepath.FromSlash(filepath.Clean(rel)))
	realFull, err := filepath.EvalSymlinks(full)
	if err != nil {
		return "", err
	}
	if realFull != realRoot && !strings.HasPrefix(realFull, realRoot+string(os.PathSeparator)) {
		return "", errors.New("subdir escapes repository root")
	}
	info, err := os.Stat(realFull)
	if err != nil || !info.IsDir() {
		return "", errors.New("target is not a directory")
	}
	return realFull, nil
}

func findPluginDirsInTree(root string, maxDepth int) []string {
	var found []string
	_ = filepath.WalkDir(root, func(curr string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		rel, rErr := filepath.Rel(root, curr)
		if rErr != nil {
			return nil
		}
		depth := 0
		if rel != "." {
			parts := strings.Split(filepath.ToSlash(rel), "/")
			if shouldSkipPluginImportPath(parts) {
				return filepath.SkipDir
			}
			depth = len(parts)
		}
		if depth > maxDepth {
			return filepath.SkipDir
		}
		if _, statErr := os.Stat(filepath.Join(curr, pluginManifestFile)); statErr == nil {
			found = append(found, curr)
			return filepath.SkipDir
		}
		return nil
	})
	return found
}

// toRawGitHubDocURL 把 GitHub blob/tree URL 规范为受限的 raw.githubusercontent.com 文档地址。
func toRawGitHubDocURL(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme != "https" {
		return ""
	}
	if u.Host == "raw.githubusercontent.com" {
		return u.String()
	}
	if u.Host != "github.com" {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) >= 5 && parts[2] == "blob" {
		return fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/%s/%s",
			parts[0], parts[1], parts[3], strings.Join(parts[4:], "/"))
	}
	return ""
}

func fetchRemoteRecipeDoc(rawURL string) (string, bool) {
	target := toRawGitHubDocURL(rawURL)
	if target == "" {
		return "", false
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(target)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRemoteRecipeBytes))
	if err != nil {
		return "", false
	}
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return "", false
	}
	return text, true
}
