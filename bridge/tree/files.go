package tree

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

// 知识文档的新建、删除和撤销。删除是移到 <data_dir>/trash/<id>/，不真的删，也不自动清理。

const (
	trashDirName    = "trash"
	trashItemName   = "item"
	trashOriginName = "origin"
)

var trashIDPattern = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-f]{8}$`)

// runtimePath 判断一个路径是不是不归版本管：运行时文件，以及 CC 工作子目录里的一切（它随时在写）。
func runtimePath(root, rel string, dir bool) bool {
	if runtimeFile(rel, dir) {
		return true
	}
	parts := strings.Split(rel, "/")
	if !dir {
		parts = parts[:len(parts)-1]
	}
	for i := range parts {
		if isWorkDir(filepath.Join(root, filepath.Join(parts[:i+1]...))) {
			return true
		}
	}
	return false
}

// runtimeFile 判断一个路径是不是运行时文件：记忆、工作指南、技能、点开头的项、根下的 USER.md，
// 以及对话自己还没起名的 Stand。它们不能当知识文档导入和删除。
func runtimeFile(rel string, dir bool) bool {
	parts := strings.Split(rel, "/")
	if strings.EqualFold(parts[0], ConversationsDir) || strings.EqualFold(rel, "USER.md") {
		return true
	}
	for i, part := range parts {
		if strings.HasPrefix(part, ".") {
			return true
		}
		if i == len(parts)-1 && !dir {
			return strings.EqualFold(part, "MEMORY.md") || strings.EqualFold(part, "AGENTS.md")
		}
		if strings.EqualFold(part, "memory") || strings.EqualFold(part, "skills") {
			return true
		}
	}
	return false
}

// isWorkDir 判断一个目录是不是 CC 的工作子目录：CC 用到它时会在里面放一份 MEMORY.md（见 initCCFolder）。
// Stand 自己的目录也可能有 MEMORY.md，不算。
func isWorkDir(abs string) bool {
	if _, err := os.Lstat(filepath.Join(abs, "MEMORY.md")); err != nil {
		return false
	}
	_, err := os.Lstat(filepath.Join(abs, standDirName))
	return errors.Is(err, os.ErrNotExist)
}

func (w *workspace) CreateFile(parentPath, name string) (Entry, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ensureRoot(); err != nil {
		return Entry{}, err
	}
	if err := validateName(name); err != nil {
		return Entry{}, err
	}
	if filepath.Ext(name) != ".md" {
		return Entry{}, fmt.Errorf("%w: only .md files are supported", ErrInvalidPath)
	}
	parentRel, parentAbs, err := w.resolve(parentPath, false)
	if err != nil {
		return Entry{}, err
	}
	if info, err := os.Stat(parentAbs); err != nil {
		return Entry{}, pathError(err, parentPath)
	} else if !info.IsDir() {
		return Entry{}, fmt.Errorf("%w: parent is not a directory", ErrInvalidPath)
	}
	rel := joinRel(parentRel, name)
	if err := rejectReservedTarget(rel); err != nil {
		return Entry{}, err
	}
	abs, err := w.resolveForCreate(rel)
	if err != nil {
		return Entry{}, err
	}
	if err := requireAbsent(abs); err != nil {
		return Entry{}, err
	}
	if err := dingconfig.WriteFileAtomic(abs, nil, 0o644); err != nil {
		return Entry{}, fmt.Errorf("tree: create %s: %w", rel, err)
	}
	return w.entryAt(rel)
}

func (w *workspace) Remove(path string) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ensureRoot(); err != nil {
		return "", err
	}
	rel, abs, err := w.resolve(path, false)
	if err != nil {
		return "", err
	}
	if rel == "" {
		return "", fmt.Errorf("%w: cannot remove root", ErrInvalidPath)
	}
	if err := w.rejectSymlink(rel); err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", pathError(err, path)
	}
	if err := w.rejectRuntimeFiles(filepath.ToSlash(rel), abs, info.IsDir()); err != nil {
		return "", err
	}
	random := make([]byte, 4)
	if _, err := rand.Read(random); err != nil {
		return "", fmt.Errorf("tree: remove %s: %w", rel, err)
	}
	id := time.Now().Format("20060102-150405") + "-" + hex.EncodeToString(random)
	trash := w.trashDir(id)
	if err := os.MkdirAll(trash, 0o700); err != nil {
		return "", fmt.Errorf("tree: remove %s: %w", rel, err)
	}
	if err := os.WriteFile(filepath.Join(trash, trashOriginName), []byte(rel), 0o600); err != nil {
		return "", fmt.Errorf("tree: remove %s: %w", rel, err)
	}
	if err := os.Rename(abs, filepath.Join(trash, trashItemName)); err != nil {
		return "", fmt.Errorf("tree: remove %s: %w", rel, err)
	}
	return id, nil
}

// rejectRuntimeFiles 不让删掉 Stand、运行时文件，以及含有它们的文件夹。
func (w *workspace) rejectRuntimeFiles(rel, abs string, dir bool) error {
	refuse := func(what string) error {
		return fmt.Errorf("%w: %s belongs to a stand and cannot be removed here", ErrInvalidPath, what)
	}
	if runtimeFile(rel, dir) {
		return refuse(rel)
	}
	if !dir {
		return nil
	}
	return filepath.WalkDir(abs, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("tree: remove %s: %w", rel, err)
		}
		for _, name := range []string{standDirName, "MEMORY.md", "AGENTS.md"} {
			if strings.EqualFold(entry.Name(), name) {
				return refuse(rel)
			}
		}
		if entry.IsDir() && (strings.EqualFold(entry.Name(), "memory") || strings.EqualFold(entry.Name(), "skills")) {
			return refuse(rel)
		}
		return nil
	})
}

func (w *workspace) Unremove(trashID string) (Entry, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ensureRoot(); err != nil {
		return Entry{}, err
	}
	if !trashIDPattern.MatchString(trashID) {
		return Entry{}, fmt.Errorf("%w: trash id %q", ErrInvalidPath, trashID)
	}
	trash := w.trashDir(trashID)
	origin, err := os.ReadFile(filepath.Join(trash, trashOriginName))
	if err != nil {
		return Entry{}, pathError(err, trashID)
	}
	rel, err := cleanRel(string(origin))
	if err != nil {
		return Entry{}, err
	}
	abs, err := w.resolveForCreate(rel)
	if err != nil {
		return Entry{}, err
	}
	if err := requireAbsent(abs); err != nil {
		return Entry{}, err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return Entry{}, fmt.Errorf("tree: restore %s: %w", rel, err)
	}
	if err := os.Rename(filepath.Join(trash, trashItemName), abs); err != nil {
		return Entry{}, pathError(err, trashID)
	}
	_ = os.RemoveAll(trash) // 只剩 origin 这一个记录
	return w.entryAt(rel)
}

func (w *workspace) trashDir(id string) string {
	return filepath.Join(filepath.Dir(w.selfPath), trashDirName, id)
}

func (w *workspace) LocalPath(path string) (string, bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ensureRoot(); err != nil {
		return "", false, err
	}
	rel, err := cleanRel(path)
	if err != nil {
		return "", false, err
	}
	if rel == "USER.md" {
		return w.selfPath, false, nil
	}
	_, abs, err := w.resolve(rel, false)
	if err != nil {
		return "", false, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", false, pathError(err, path)
	}
	if !info.IsDir() && filepath.Ext(abs) != ".md" {
		return "", false, fmt.Errorf("%w: only .md files are supported", ErrInvalidPath)
	}
	return abs, info.IsDir(), nil
}

// RuntimeDir 判断一个目录是不是放 Stand 自己的记忆、技能这类东西的，不该往里导入文档。
func RuntimeDir(path string) bool {
	rel, err := cleanRel(path)
	return err == nil && rel != "" && runtimeFile(filepath.ToSlash(rel), true)
}

// ImportSkip 说明为什么一份要导入的文档不能放到 path；能放时返回空串。exists 表示那里已经有东西。
func ImportSkip(dataDir, path string) string {
	rel, err := cleanRel(path)
	switch {
	case err != nil || filepath.Ext(rel) != ".md":
		return "invalid"
	case runtimeFile(filepath.ToSlash(rel), false):
		return "runtime"
	}
	if _, err := os.Lstat(filepath.Join(dataDir, workspaceDirName, rel)); err == nil {
		return "exists"
	}
	return ""
}
