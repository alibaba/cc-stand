package tree

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/alibaba/cc-stand/dingconfig"
	"gopkg.in/yaml.v3"
)

const (
	workspaceDirName = "workspace"
	standDirName     = ".stand"
	standFileName    = "stand.yaml"
)

type workspace struct {
	mu       sync.Mutex
	root     string
	selfPath string
}

type standMetadata struct {
	ID             string `yaml:"id"`
	ProxyAgent     string `yaml:"proxy_agent,omitempty"`
	ExecutionAgent string `yaml:"execution_agent,omitempty"`
	Character      string `yaml:"character,omitempty"`
	ConversationID string `yaml:"conversation_id,omitempty"`
	Placeholder    bool   `yaml:"placeholder,omitempty"`
}

// New returns a workspace rooted at dataDir/workspace. The directory is initialized on first use.
func New(dataDir string) (Workspace, error) {
	dataDirAbs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("tree: resolve data dir: %w", err)
	}
	return &workspace{
		root:     filepath.Join(dataDirAbs, workspaceDirName),
		selfPath: filepath.Join(dataDirAbs, "self.md"),
	}, nil
}

func (w *workspace) List(path string) ([]Entry, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ensureRoot(); err != nil {
		return nil, err
	}
	rel, abs, err := w.resolve(path, false)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, pathError(err, path)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: %s is not a directory", ErrInvalidPath, path)
	}
	dirEntries, err := os.ReadDir(abs)
	if err != nil {
		return nil, fmt.Errorf("tree: list %s: %w", path, err)
	}
	entries := make([]Entry, 0, len(dirEntries)+1)
	for _, dirEntry := range dirEntries {
		name := dirEntry.Name()
		if strings.HasPrefix(name, ".") || (rel == "" && name == "USER.md") {
			continue
		}
		entryRel := joinRel(rel, name)
		// 保留目录不出现在根目录的列表里；按路径列它的子目录照常。
		if isReservedDir(entryRel) {
			continue
		}
		entryAbs, err := w.resolveExisting(entryRel)
		if err != nil {
			// 断链、循环或指向树外的符号链接只跳过它自己，不让整个目录列不出来。
			if dirEntry.Type()&os.ModeSymlink != 0 {
				slog.Warn("tree: skip unusable symlink", "path", entryRel, "error", err)
				continue
			}
			return nil, err
		}
		entryInfo, err := os.Stat(entryAbs)
		if err != nil {
			return nil, pathError(err, entryRel)
		}
		switch {
		case entryInfo.IsDir():
			entry := Entry{Kind: KindFolder, Name: name, Path: entryRel}
			id, isStand, err := w.readStandID(entryRel)
			if err != nil {
				return nil, err
			}
			if isStand {
				entry.Kind = KindStand
				entry.ID = id
			}
			entries = append(entries, entry)
		case entryInfo.Mode().IsRegular() && filepath.Ext(name) == ".md":
			modified := entryInfo.ModTime().UTC()
			entries = append(entries, Entry{Kind: KindFile, Name: name, Path: entryRel, ModifiedAt: &modified})
		}
	}
	if rel == "" {
		entries = append(entries, Entry{Kind: KindFile, Name: "USER.md", Path: "USER.md"})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return entries, nil
}

func (w *workspace) ReadFile(path string) ([]byte, string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ensureRoot(); err != nil {
		return nil, "", err
	}
	abs, err := w.markdownPath(path, false)
	if err != nil {
		return nil, "", err
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return nil, "", pathError(err, path)
	}
	return data, contentETag(data), nil
}

func (w *workspace) WriteFile(path string, data []byte, ifMatch string) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ensureRoot(); err != nil {
		return "", err
	}
	abs, err := w.markdownPath(path, true)
	if err != nil {
		return "", err
	}
	if ifMatch != "" {
		current, err := os.ReadFile(abs)
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%w: %s does not exist", ErrConflict, path)
		}
		if err != nil {
			return "", fmt.Errorf("tree: read %s before write: %w", path, err)
		}
		if contentETag(current) != ifMatch {
			return "", fmt.Errorf("%w: %s", ErrConflict, path)
		}
	}
	if err := dingconfig.WriteFileAtomic(abs, data, 0o644); err != nil {
		return "", fmt.Errorf("tree: write %s: %w", path, err)
	}
	return contentETag(data), nil
}

func (w *workspace) CreateFolder(parentPath, name string) (Entry, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ensureRoot(); err != nil {
		return Entry{}, err
	}
	if err := validateName(name); err != nil {
		return Entry{}, err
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
	entryRel := joinRel(parentRel, name)
	if err := rejectReservedTarget(entryRel); err != nil {
		return Entry{}, err
	}
	entryAbs, err := w.resolveForCreate(entryRel)
	if err != nil {
		return Entry{}, err
	}
	if err := requireAbsent(entryAbs); err != nil {
		return Entry{}, err
	}
	if err := os.Mkdir(entryAbs, 0o755); err != nil {
		return Entry{}, fmt.Errorf("tree: create folder %s: %w", entryRel, err)
	}
	return Entry{Kind: KindFolder, Name: name, Path: entryRel}, nil
}

func (w *workspace) CreateStand(parentPath, name, agents string) (Stand, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ensureRoot(); err != nil {
		return Stand{}, err
	}
	if err := validateName(name); err != nil {
		return Stand{}, err
	}
	parentRel, parentAbs, err := w.resolve(parentPath, false)
	if err != nil {
		return Stand{}, err
	}
	if info, err := os.Stat(parentAbs); err != nil {
		return Stand{}, pathError(err, parentPath)
	} else if !info.IsDir() {
		return Stand{}, fmt.Errorf("%w: parent is not a directory", ErrInvalidPath)
	}
	if err := w.repairStandChain(parentAbs); err != nil {
		return Stand{}, err
	}
	rel := joinRel(parentRel, name)
	if err := rejectReservedTarget(rel); err != nil {
		return Stand{}, err
	}
	abs, err := w.resolveForCreate(rel)
	if err != nil {
		return Stand{}, err
	}
	if err := requireAbsent(abs); err != nil {
		return Stand{}, err
	}
	id, err := newStandID()
	if err != nil {
		return Stand{}, err
	}
	if err := os.MkdirAll(filepath.Join(abs, standDirName), 0o755); err != nil {
		return Stand{}, fmt.Errorf("tree: create stand %s: %w", rel, err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(abs)
		}
	}()
	if err := writeStandMetadata(abs, id); err != nil {
		return Stand{}, err
	}
	if agents == "" {
		agents = defaultAgents(name)
	}
	if err := dingconfig.WriteFileAtomic(filepath.Join(abs, "AGENTS.md"), []byte(agents), 0o644); err != nil {
		return Stand{}, fmt.Errorf("tree: write AGENTS.md: %w", err)
	}
	ok = true
	return Stand{ID: id, Name: name, Path: rel, ParentID: w.nearestParentID(parentAbs)}, nil
}

func (w *workspace) Rename(path, newName string) (Entry, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ensureRoot(); err != nil {
		return Entry{}, err
	}
	if err := validateName(newName); err != nil {
		return Entry{}, err
	}
	rel, abs, err := w.itemPath(path)
	if err != nil {
		return Entry{}, err
	}
	if rel == "" {
		return Entry{}, fmt.Errorf("%w: cannot rename root", ErrInvalidPath)
	}
	if err := rejectReservedSource(rel); err != nil {
		return Entry{}, err
	}
	if err := w.rejectSymlink(rel); err != nil {
		return Entry{}, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return Entry{}, pathError(err, path)
	}
	if info.IsDir() {
		if err := w.repairStandID(abs); err != nil {
			return Entry{}, err
		}
	} else if filepath.Ext(newName) != ".md" {
		// 去掉后缀的文件不再出现在树里，等于把它弄丢。
		return Entry{}, fmt.Errorf("%w: a file must keep the .md extension", ErrInvalidPath)
	}
	newRel := joinRel(filepath.Dir(rel), newName)
	if filepath.Dir(rel) == "." {
		newRel = newName
	}
	if err := rejectReservedTarget(newRel); err != nil {
		return Entry{}, err
	}
	newAbs, err := w.resolveForCreate(newRel)
	if err != nil {
		return Entry{}, err
	}
	if err := requireAbsent(newAbs); err != nil {
		return Entry{}, err
	}
	if err := os.Rename(abs, newAbs); err != nil {
		return Entry{}, fmt.Errorf("tree: rename %s: %w", rel, err)
	}
	w.rebaseKnowledge(rel, newRel)
	return w.entryAt(newRel)
}

func (w *workspace) Move(path, newParentPath string) (Entry, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ensureRoot(); err != nil {
		return Entry{}, err
	}
	rel, abs, err := w.resolve(path, false)
	if err != nil {
		return Entry{}, err
	}
	if rel == "" {
		return Entry{}, fmt.Errorf("%w: cannot move root", ErrInvalidPath)
	}
	if err := w.rejectSymlink(rel); err != nil {
		return Entry{}, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return Entry{}, pathError(err, path)
	}
	parentRel, parentAbs, err := w.resolve(newParentPath, false)
	if err != nil {
		return Entry{}, err
	}
	parentInfo, err := os.Stat(parentAbs)
	if err != nil {
		return Entry{}, pathError(err, newParentPath)
	}
	if !parentInfo.IsDir() {
		return Entry{}, fmt.Errorf("%w: destination is not a directory", ErrInvalidPath)
	}
	if info.IsDir() && pathInside(abs, parentAbs) {
		return Entry{}, fmt.Errorf("%w: cannot move a directory into itself", ErrInvalidPath)
	}
	if err := rejectReservedSource(rel); err != nil {
		return Entry{}, err
	}
	newRel := joinRel(parentRel, filepath.Base(rel))
	if err := rejectReservedTarget(newRel); err != nil {
		return Entry{}, err
	}
	// 保留目录底下只能在同一个对话 Stand 内部挪动，外面的东西不能移进去。
	if top := reservedTop(newRel); top != "" && top != reservedTop(rel) {
		return Entry{}, fmt.Errorf("%w: cannot move into %s", ErrInvalidPath, ConversationsDir)
	}
	if info.IsDir() {
		if err := w.repairStandID(abs); err != nil {
			return Entry{}, err
		}
	}
	if err := w.repairStandChain(parentAbs); err != nil {
		return Entry{}, err
	}
	newAbs, err := w.resolveForCreate(newRel)
	if err != nil {
		return Entry{}, err
	}
	if err := requireAbsent(newAbs); err != nil {
		return Entry{}, err
	}
	if err := os.Rename(abs, newAbs); err != nil {
		return Entry{}, fmt.Errorf("tree: move %s: %w", rel, err)
	}
	w.rebaseKnowledge(rel, newRel)
	return w.entryAt(newRel)
}

// rejectSymlink 不让符号链接本身被改名、移动：路径解析后指向的是链接背后的真实文件或目录，动的会是它。
func (w *workspace) rejectSymlink(rel string) error {
	info, err := os.Lstat(filepath.Join(w.root, rel))
	if err != nil {
		return pathError(err, rel)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s is a symbolic link", ErrInvalidPath, rel)
	}
	return nil
}

// rejectSymlinkChain 拒绝路径本身或其任意祖先目录是符号链接。
func (w *workspace) rejectSymlinkChain(rel string) error {
	cur := w.root
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			return pathError(err, rel)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s is a symbolic link", ErrInvalidPath, rel)
		}
	}
	return nil
}

func (w *workspace) Recent(limit int) ([]RecentFile, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ensureRoot(); err != nil {
		return nil, err
	}
	files := make([]RecentFile, 0)
	// WalkDir 不跟符号链接：链接到的目录不进去，链接到的文件不算普通文件，所以走不出 workspace/。
	err := filepath.WalkDir(w.root, func(abs string, dirEntry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name := dirEntry.Name()
		rel, err := filepath.Rel(w.root, abs)
		if err != nil {
			return err
		}
		if dirEntry.IsDir() {
			// 点开头的目录和保留目录（对话自己的 Stand）都不进去。
			if abs != w.root && (strings.HasPrefix(name, ".") || isReservedDir(rel)) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(name, ".") || !dirEntry.Type().IsRegular() || filepath.Ext(name) != ".md" {
			return nil
		}
		// 根下的 USER.md 落在 self.md，树里同名的文件 List 也不列。
		if rel == "USER.md" {
			return nil
		}
		info, err := dirEntry.Info()
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		files = append(files, RecentFile{Path: rel, Name: name, ModifiedAt: info.ModTime().UTC()})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("tree: list recent files: %w", err)
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].ModifiedAt.Equal(files[j].ModifiedAt) {
			return files[i].Path < files[j].Path
		}
		return files[i].ModifiedAt.After(files[j].ModifiedAt)
	})
	if limit > 0 && len(files) > limit {
		files = files[:limit]
	}
	return files, nil
}

func (w *workspace) Stands() ([]Stand, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ensureRoot(); err != nil {
		return nil, err
	}
	return w.stands()
}

func (w *workspace) Stand(id string) (Stand, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ensureRoot(); err != nil {
		return Stand{}, err
	}
	return w.stand(id)
}

func (w *workspace) Abs(standID, rel string) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ensureRoot(); err != nil {
		return "", err
	}
	stands, err := w.stands()
	if err != nil {
		return "", err
	}
	return w.absIn(stands, standID, rel)
}

// absIn 是 Abs 的本体，Stand 的位置取自 stands（一次扫描的结果）。
func (w *workspace) absIn(stands []Stand, standID, rel string) (string, error) {
	stand, err := standIn(stands, standID)
	if err != nil {
		return "", err
	}
	_, standAbs, err := w.resolve(stand.Path, false)
	if err != nil {
		return "", err
	}
	clean, err := cleanRel(rel)
	if err != nil {
		return "", err
	}
	candidateRel := joinRel(stand.Path, clean)
	_, candidateAbs, err := w.resolve(candidateRel, true)
	if err != nil {
		return "", err
	}
	resolvedStand, err := filepath.EvalSymlinks(standAbs)
	if err != nil {
		return "", fmt.Errorf("tree: resolve stand %s: %w", standID, err)
	}
	if !pathInside(resolvedStand, candidateAbs) {
		return "", fmt.Errorf("%w: path escapes stand %s", ErrInvalidPath, standID)
	}
	for _, other := range stands {
		// 只有嵌在这个 Stand 里面的 Stand 才可能把目标路径包进去；扫描不跟符号链接，
		// 所以「在里面」按相对路径判断就够，别的 Stand 不用逐个去解析。
		if other.Path == stand.Path || !pathInside(stand.Path, other.Path) {
			continue
		}
		_, otherAbs, err := w.resolve(other.Path, false)
		if err != nil {
			return "", err
		}
		resolvedOther, err := filepath.EvalSymlinks(otherAbs)
		if err != nil {
			return "", fmt.Errorf("tree: resolve stand %s: %w", other.ID, err)
		}
		if pathInside(resolvedStand, resolvedOther) && pathInside(resolvedOther, candidateAbs) {
			return "", fmt.Errorf("%w: path is inside stand %s", ErrInvalidPath, other.ID)
		}
	}
	return candidateAbs, nil
}

func (w *workspace) ensureRoot() error {
	if err := os.MkdirAll(filepath.Join(w.root, standDirName), 0o755); err != nil {
		return fmt.Errorf("tree: initialize workspace: %w", err)
	}
	resolvedRoot, err := filepath.EvalSymlinks(w.root)
	if err != nil {
		return fmt.Errorf("tree: resolve workspace root: %w", err)
	}
	w.root = resolvedRoot
	metadataPath := filepath.Join(w.root, standDirName, standFileName)
	if _, err := os.Stat(metadataPath); errors.Is(err, os.ErrNotExist) {
		if err := writeStandMetadata(w.root, RootID); err != nil {
			return err
		}
	} else if err != nil {
		return fmt.Errorf("tree: stat root stand metadata: %w", err)
	}
	return nil
}

func (w *workspace) markdownPath(path string, allowMissing bool) (string, error) {
	if filepath.Ext(path) != ".md" {
		return "", fmt.Errorf("%w: only .md files are supported", ErrInvalidPath)
	}
	rel, err := cleanRel(path)
	if err != nil {
		return "", err
	}
	if rel == "USER.md" {
		return w.selfPath, nil
	}
	_, abs, err := w.resolve(rel, allowMissing)
	return abs, err
}

func (w *workspace) itemPath(pathOrID string) (string, string, error) {
	rel, abs, err := w.resolve(pathOrID, false)
	if err == nil {
		if _, statErr := os.Stat(abs); statErr == nil {
			return rel, abs, nil
		}
	}
	if pathOrID != "" {
		stand, standErr := w.stand(pathOrID)
		if standErr == nil {
			return w.resolve(stand.Path, false)
		}
		if !errors.Is(standErr, ErrNotFound) {
			return "", "", standErr
		}
	}
	if err != nil {
		return "", "", err
	}
	return "", "", fmt.Errorf("%w: %s", ErrNotFound, pathOrID)
}

func (w *workspace) entryAt(rel string) (Entry, error) {
	abs, err := w.resolveExisting(rel)
	if err != nil {
		return Entry{}, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return Entry{}, pathError(err, rel)
	}
	entry := Entry{Name: filepath.Base(rel), Path: rel, Kind: KindFile}
	if info.IsDir() {
		entry.Kind = KindFolder
		id, isStand, err := w.readStandID(rel)
		if err != nil {
			return Entry{}, err
		}
		if isStand {
			entry.Kind = KindStand
			entry.ID = id
		}
	}
	return entry, nil
}

func (w *workspace) stands() ([]Stand, error) {
	stands := make([]Stand, 0)
	byPath := make(map[string]Stand)
	ids := make(map[string]string)
	err := filepath.WalkDir(w.root, func(abs string, dirEntry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !dirEntry.IsDir() {
			return nil
		}
		if abs != w.root && strings.HasPrefix(dirEntry.Name(), ".") {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(w.root, abs)
		if err != nil {
			return err
		}
		if rel == "." {
			rel = ""
		}
		id, isStand, err := w.readStandID(rel)
		if err != nil {
			return err
		}
		if !isStand {
			return nil
		}
		name := dirEntry.Name()
		parentID := ""
		if rel == "" {
			name = "root"
			id = RootID
		} else {
			for parent := filepath.Dir(rel); ; parent = filepath.Dir(parent) {
				if parent == "." {
					parent = ""
				}
				if parentStand, ok := byPath[parent]; ok {
					parentID = parentStand.ID
					break
				}
				if parent == "" {
					break
				}
			}
		}
		config := w.readStandConfig(rel)
		stand := Stand{
			ID: id, Name: name, Path: rel, ParentID: parentID,
			ProxyAgent: config.ProxyAgent, ExecutionAgent: config.ExecutionAgent, Character: config.Character,
			ConversationID: config.ConversationID, Placeholder: config.Placeholder,
		}
		if id != "" {
			if previous, exists := ids[id]; exists {
				return fmt.Errorf("tree: duplicate stand id %q at %s and %s", id, previous, rel)
			}
			ids[id] = rel
		}
		stands = append(stands, stand)
		byPath[rel] = stand
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("tree: list stands: %w", err)
	}
	sort.Slice(stands, func(i, j int) bool { return stands[i].Path < stands[j].Path })
	return stands, nil
}

func (w *workspace) stand(id string) (Stand, error) {
	stands, err := w.stands()
	if err != nil {
		return Stand{}, err
	}
	return standIn(stands, id)
}

func standIn(stands []Stand, id string) (Stand, error) {
	for _, stand := range stands {
		if stand.ID == id && id != "" {
			return stand, nil
		}
	}
	return Stand{}, fmt.Errorf("%w: stand %q", ErrNotFound, id)
}

func (w *workspace) readStandID(rel string) (string, bool, error) {
	standDirRel := joinRel(rel, standDirName)
	standDirAbs, err := w.resolveExisting(standDirRel)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	info, err := os.Stat(standDirAbs)
	if err != nil || !info.IsDir() {
		return "", false, nil
	}
	id, err := w.readStoredStandID(standDirRel)
	if err != nil {
		return "", true, err
	}
	if rel == "" {
		return RootID, true, nil
	}
	return id, true, nil
}

func (w *workspace) readStoredStandID(standDirRel string) (string, error) {
	metadataAbs, err := w.resolveExisting(joinRel(standDirRel, standFileName))
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(metadataAbs)
	if err != nil {
		return "", nil
	}
	var metadata standMetadata
	if err := yaml.Unmarshal(data, &metadata); err != nil {
		return "", nil
	}
	return metadata.ID, nil
}

func (w *workspace) repairStandChain(abs string) error {
	for {
		if err := w.repairStandID(abs); err != nil {
			return err
		}
		if abs == w.root {
			return nil
		}
		parent := filepath.Dir(abs)
		if parent == abs || !pathInside(w.root, parent) {
			return nil
		}
		abs = parent
	}
}

func (w *workspace) repairStandID(abs string) error {
	rel, err := filepath.Rel(w.root, abs)
	if err != nil {
		return fmt.Errorf("tree: locate stand: %w", err)
	}
	if rel == "." {
		rel = ""
	}
	id, isStand, err := w.readStandID(rel)
	if err != nil || !isStand {
		return err
	}
	if rel == "" {
		storedID, err := w.readStoredStandID(standDirName)
		if err != nil {
			return err
		}
		if storedID == RootID {
			return nil
		}
		// 补 id 时保留原来写着的配置。
		metadata := w.readStandConfig(rel)
		metadata.ID = RootID
		return writeStandMetadataFull(abs, metadata)
	}
	if id != "" {
		return nil
	}
	id, err = newStandID()
	if err != nil {
		return err
	}
	// 补 id 时保留原来写着的配置。
	metadata := w.readStandConfig(rel)
	metadata.ID = id
	return writeStandMetadataFull(abs, metadata)
}

func (w *workspace) nearestParentID(parentAbs string) string {
	for abs := parentAbs; pathInside(w.root, abs); abs = filepath.Dir(abs) {
		rel, err := filepath.Rel(w.root, abs)
		if err != nil {
			return ""
		}
		if rel == "." {
			rel = ""
		}
		id, isStand, err := w.readStandID(rel)
		if err == nil && isStand {
			return id
		}
		if abs == w.root {
			break
		}
	}
	return ""
}

func (w *workspace) resolve(path string, allowMissing bool) (string, string, error) {
	rel, err := cleanRel(path)
	if err != nil {
		return "", "", err
	}
	abs, err := w.resolveRel(rel, allowMissing)
	if errors.Is(err, os.ErrNotExist) {
		return rel, "", pathError(err, rel)
	}
	return rel, abs, err
}

func (w *workspace) resolveExisting(rel string) (string, error) {
	_, abs, err := w.resolve(rel, false)
	return abs, err
}

func (w *workspace) resolveForCreate(rel string) (string, error) {
	_, abs, err := w.resolve(rel, true)
	return abs, err
}

func (w *workspace) resolveRel(rel string, allowMissing bool) (string, error) {
	abs := filepath.Join(w.root, rel)
	if !pathInside(w.root, abs) {
		return "", fmt.Errorf("%w: %s", ErrInvalidPath, rel)
	}
	resolvedRoot, err := filepath.EvalSymlinks(w.root)
	if err != nil {
		return "", fmt.Errorf("tree: resolve workspace root: %w", err)
	}
	if !allowMissing {
		resolved, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return "", err
		}
		if !pathInside(resolvedRoot, resolved) {
			return "", fmt.Errorf("%w: symlink escapes workspace", ErrInvalidPath)
		}
		return resolved, nil
	}
	ancestor := abs
	missing := make([]string, 0)
	for {
		if _, err := os.Lstat(ancestor); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return "", fmt.Errorf("%w: no existing ancestor", ErrInvalidPath)
		}
		missing = append(missing, filepath.Base(ancestor))
		ancestor = parent
	}
	resolved, err := filepath.EvalSymlinks(ancestor)
	if err != nil {
		return "", err
	}
	if !pathInside(resolvedRoot, resolved) {
		return "", fmt.Errorf("%w: symlink escapes workspace", ErrInvalidPath)
	}
	for i := len(missing) - 1; i >= 0; i-- {
		resolved = filepath.Join(resolved, missing[i])
	}
	return resolved, nil
}

func cleanRel(path string) (string, error) {
	if filepath.IsAbs(path) {
		return "", fmt.Errorf("%w: absolute path %q", ErrInvalidPath, path)
	}
	clean := filepath.Clean(path)
	if clean == "." {
		return "", nil
	}
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: path escapes workspace", ErrInvalidPath)
	}
	return clean, nil
}

func validateName(name string) error {
	if name == "" || strings.Contains(name, "/") || strings.HasPrefix(name, ".") || name == ".." {
		return fmt.Errorf("%w: invalid name %q", ErrInvalidPath, name)
	}
	return nil
}

func requireAbsent(path string) error {
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("%w: %s", ErrExists, path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("tree: check destination: %w", err)
	}
	return nil
}

func writeStandMetadata(standAbs, id string) error {
	return writeStandMetadataFull(standAbs, standMetadata{ID: id})
}

func writeStandMetadataFull(standAbs string, metadata standMetadata) error {
	data, err := yaml.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("tree: encode stand metadata: %w", err)
	}
	if err := dingconfig.WriteFileAtomic(filepath.Join(standAbs, standDirName, standFileName), data, 0o644); err != nil {
		return fmt.Errorf("tree: write stand metadata: %w", err)
	}
	return nil
}

func newStandID() (string, error) {
	var random [6]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("tree: generate stand id: %w", err)
	}
	return "stand_" + hex.EncodeToString(random[:]), nil
}

func defaultAgents(name string) string {
	return "# " + name + "\n\n## 它是谁\n\n待补充。\n\n## 怎么做事\n\n待补充。\n\n## 边界（不能放宽上层边界）\n\n待补充。\n"
}

func contentETag(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func joinRel(parent, name string) string {
	if parent == "" || parent == "." {
		return name
	}
	if name == "" {
		return parent
	}
	return filepath.Join(parent, name)
}

func pathInside(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func pathError(err error, path string) error {
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %s", ErrNotFound, path)
	}
	return fmt.Errorf("tree: %s: %w", path, err)
}

func (w *workspace) AgentsChain(standID string) ([]Doc, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ensureRoot(); err != nil {
		return nil, err
	}
	stands, err := w.stands()
	if err != nil {
		return nil, err
	}
	return w.agentsChainIn(stands, standID, nil)
}

// agentsChainIn 是 AgentsChain 的本体，Stand 的位置取自 stands。read 非空时记着读过的 AGENTS.md
// （nil 表示没有这个文件），同一批里祖先的规则只读一次。
func (w *workspace) agentsChainIn(stands []Stand, standID string, read map[string]*Doc) ([]Doc, error) {
	byID := make(map[string]Stand, len(stands))
	for _, stand := range stands {
		byID[stand.ID] = stand
	}
	current, ok := byID[standID]
	if !ok || standID == "" {
		return nil, fmt.Errorf("%w: stand %q", ErrNotFound, standID)
	}
	var chain []Stand
	for seen := 0; seen <= len(stands); seen++ {
		chain = append(chain, current)
		parent, ok := byID[current.ParentID]
		if current.ParentID == "" || !ok {
			break
		}
		current = parent
	}
	docs := make([]Doc, 0, len(chain))
	for i := len(chain) - 1; i >= 0; i-- {
		rel := joinRel(chain[i].Path, "AGENTS.md")
		doc, known := read[rel]
		if !known {
			var err error
			if doc, err = w.readAgents(rel); err != nil {
				return nil, err
			}
			if read != nil {
				read[rel] = doc
			}
		}
		if doc != nil {
			docs = append(docs, *doc)
		}
	}
	return docs, nil
}

// readAgents 读一份 AGENTS.md；没有这个文件返回 nil。
func (w *workspace) readAgents(rel string) (*Doc, error) {
	abs, err := w.resolveExisting(rel)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(abs)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("tree: read %s: %w", rel, err)
	}
	return &Doc{Path: rel, Content: string(data)}, nil
}

// view 是 View 的实现：一次扫描得到的 Stand 列表，加上这一批里读过的 AGENTS.md。
type view struct {
	w      *workspace
	stands []Stand
	agents map[string]*Doc
}

func (w *workspace) View() (View, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ensureRoot(); err != nil {
		return nil, err
	}
	stands, err := w.stands()
	if err != nil {
		return nil, err
	}
	return &view{w: w, stands: stands, agents: map[string]*Doc{}}, nil
}

func (v *view) Stand(id string) (Stand, error) {
	return standIn(v.stands, id)
}

func (v *view) AgentsChain(standID string) ([]Doc, error) {
	v.w.mu.Lock()
	defer v.w.mu.Unlock()
	return v.w.agentsChainIn(v.stands, standID, v.agents)
}

func (v *view) Abs(standID, rel string) (string, error) {
	v.w.mu.Lock()
	defer v.w.mu.Unlock()
	return v.w.absIn(v.stands, standID, rel)
}

// readStandConfig 读 .stand/stand.yaml 里 id 以外的配置（Agent、形象、所属对话）；读不到按默认处理。
func (w *workspace) readStandConfig(rel string) standMetadata {
	metadataAbs, err := w.resolveExisting(joinRel(joinRel(rel, standDirName), standFileName))
	if err != nil {
		return standMetadata{}
	}
	data, err := os.ReadFile(metadataAbs)
	if err != nil {
		return standMetadata{}
	}
	var metadata standMetadata
	if yaml.Unmarshal(data, &metadata) != nil {
		return standMetadata{}
	}
	return standMetadata{
		ProxyAgent:     strings.TrimSpace(metadata.ProxyAgent),
		ExecutionAgent: strings.TrimSpace(metadata.ExecutionAgent),
		Character:      strings.TrimSpace(metadata.Character),
		ConversationID: strings.TrimSpace(metadata.ConversationID),
		Placeholder:    metadata.Placeholder,
	}
}

func (w *workspace) UpdateStand(standID string, patch StandPatch) (Stand, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ensureRoot(); err != nil {
		return Stand{}, err
	}
	stand, err := w.stand(standID)
	if err != nil {
		return Stand{}, err
	}
	_, abs, err := w.resolve(stand.Path, false)
	if err != nil {
		return Stand{}, err
	}
	before := metadataOf(stand)
	// 改名：还没起名的对话 Stand 移到根下并转正，其余原地改名。
	newRel := stand.Path
	if patch.Name != nil {
		name := strings.TrimSpace(*patch.Name)
		if stand.Path == "" {
			return Stand{}, fmt.Errorf("%w: cannot rename root", ErrInvalidPath)
		}
		if err := validateName(name); err != nil {
			return Stand{}, err
		}
		switch {
		case stand.Placeholder:
			newRel = name
		case name != stand.Name:
			newRel = joinRel(filepath.Dir(stand.Path), name)
		}
		if err := rejectReservedTarget(newRel); err != nil {
			return Stand{}, err
		}
	}
	newAbs := abs
	if newRel != stand.Path {
		if newAbs, err = w.resolveForCreate(newRel); err != nil {
			return Stand{}, err
		}
		if err := requireAbsent(newAbs); err != nil {
			return Stand{}, err
		}
		stand.Placeholder = false
	}
	if patch.ProxyAgent != nil {
		stand.ProxyAgent = strings.TrimSpace(*patch.ProxyAgent)
	}
	if patch.ExecutionAgent != nil {
		stand.ExecutionAgent = strings.TrimSpace(*patch.ExecutionAgent)
	}
	if patch.Character != nil {
		stand.Character = strings.TrimSpace(*patch.Character)
	}
	if err := writeStandMetadataFull(abs, metadataOf(stand)); err != nil {
		return Stand{}, err
	}
	if newRel != stand.Path {
		if err := os.Rename(abs, newAbs); err != nil {
			// 目录没挪成：把刚写的配置改回去，不留下「已转正却还在原处」的 Stand。
			_ = writeStandMetadataFull(abs, before)
			return Stand{}, fmt.Errorf("tree: rename stand %s: %w", stand.Path, err)
		}
		w.rebaseKnowledge(stand.Path, newRel)
		stand.Name, stand.Path = filepath.Base(newRel), newRel
		stand.ParentID = w.nearestParentID(filepath.Dir(newAbs))
	}
	return stand, nil
}

func metadataOf(stand Stand) standMetadata {
	return standMetadata{
		ID: stand.ID, ProxyAgent: stand.ProxyAgent, ExecutionAgent: stand.ExecutionAgent, Character: stand.Character,
		ConversationID: stand.ConversationID, Placeholder: stand.Placeholder,
	}
}
