package bridge

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// 核对插件的文件。
//
// 本人同意的是安装或重新确认那一刻的文件。那时记下目录摘要，之后任何文件变了（从源更新、Stand 改写、
// 手工编辑）都和记录对不上，插件停在 pending_reapproval，本人重新确认后才继续运行。
//
// 范围和导入时复制的文件一致，.git、node_modules、__pycache__、.DS_Store 不算。
// 插件运行时产生的文件要写进 CC_STAND_PLUGIN_DATA_DIR，写在自己目录里会被当成改了代码。

// pluginDigest 是一次摘要的结果；stamp 是当时的文件元数据，没变就不用重新读内容。
type pluginDigest struct {
	stamp  string
	digest string
}

// walkPluginFiles 按路径顺序列出参与核对的文件；符号链接只看链接本身，不跟随。
func walkPluginFiles(dir string, visit func(rel, path string, info fs.FileInfo) error) error {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == "." {
			return err
		}
		rel = filepath.ToSlash(rel)
		if shouldSkipPluginImportPath(strings.Split(rel, "/")) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return visit(rel, path, info)
	})
}

// pluginFilesStamp 只看文件的路径、权限位、大小和修改时间。
func pluginFilesStamp(dir string) (string, error) {
	h := sha256.New()
	err := walkPluginFiles(dir, func(rel, _ string, info fs.FileInfo) error {
		_, err := fmt.Fprintf(h, "%q %v %d %d\n", rel, info.Mode(), info.Size(), info.ModTime().UnixNano())
		return err
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// pluginContentDigest 是全部文件的路径、类型、可执行位和内容的摘要。
func pluginContentDigest(dir string) (string, error) {
	h := sha256.New()
	err := walkPluginFiles(dir, func(rel, path string, info fs.FileInfo) error {
		content := sha256.New()
		switch {
		case info.Mode().IsRegular():
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			_, err = io.Copy(content, f)
			_ = f.Close()
			if err != nil {
				return err
			}
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			_, _ = io.WriteString(content, target)
		}
		_, err := fmt.Fprintf(h, "%q %v %x\n", rel, info.Mode()&(fs.ModeType|0o111), content.Sum(nil))
		return err
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// contentDigestLocked 返回插件目录现在的摘要。
func (m *PluginManager) contentDigestLocked(id string) (string, error) {
	dir := filepath.Join(m.rootDir, id)
	stamp, err := pluginFilesStamp(dir)
	if err != nil {
		return "", fmt.Errorf("read plugin files: %w", err)
	}
	if last, ok := m.digests[id]; ok && last.stamp == stamp {
		return last.digest, nil
	}
	digest, err := pluginContentDigest(dir)
	if err != nil {
		return "", fmt.Errorf("read plugin files: %w", err)
	}
	m.digests[id] = pluginDigest{stamp: stamp, digest: digest}
	return digest, nil
}

// contentChangedLocked 判断插件的文件是否和本人上次确认时不同；读不出来也算不同。
// 官方插件的实现编在 cc-stand 里：清单没有改成运行命令、请求外部地址、加载自己的页面或技能时，没有要核对的文件。
func (m *PluginManager) contentChangedLocked(entry PluginEntry, manifest PluginManifest, state PluginStateRecord) bool {
	if entry.Official && len(entry.RunCommands) == 0 && len(entry.RequestURLs) == 0 && entry.PageKind != "html" && len(manifest.Skills) == 0 {
		return false
	}
	digest, err := m.contentDigestLocked(entry.ID)
	return err != nil || digest != state.ApprovedDigest
}
