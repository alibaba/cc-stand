package tree

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

var generatedStandID = regexp.MustCompile(`^stand_[0-9a-f]{12}$`)

func TestRootInitializedOnFirstUse(t *testing.T) {
	workspace, dataDir := newTestWorkspace(t)
	root := filepath.Join(dataDir, "workspace")
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("New initialized root early: %v", err)
	}

	stands, err := workspace.Stands()
	if err != nil {
		t.Fatal(err)
	}
	if len(stands) != 1 || stands[0] != (Stand{ID: RootID, Name: "root", Path: "", ParentID: ""}) {
		t.Fatalf("unexpected root stand: %#v", stands)
	}
	assertStoredStandID(t, root, RootID)

	rootStand, err := workspace.Stand(RootID)
	if err != nil {
		t.Fatal(err)
	}
	if rootStand.ID != RootID {
		t.Fatalf("Stand(RootID) = %#v", rootStand)
	}
	if _, err := workspace.Stand("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Stand(missing) error = %v", err)
	}
}

func TestCreateFolderAndStand(t *testing.T) {
	workspace, dataDir := newTestWorkspace(t)
	folder, err := workspace.CreateFolder("", "notes")
	if err != nil {
		t.Fatal(err)
	}
	if folder != (Entry{Kind: KindFolder, Name: "notes", Path: "notes"}) {
		t.Fatalf("folder = %#v", folder)
	}
	stand, err := workspace.CreateStand("notes", "research", "")
	if err != nil {
		t.Fatal(err)
	}
	if !generatedStandID.MatchString(stand.ID) {
		t.Fatalf("invalid stand id %q", stand.ID)
	}
	if stand.Name != "research" || stand.Path != filepath.Join("notes", "research") || stand.ParentID != RootID {
		t.Fatalf("stand = %#v", stand)
	}
	agents, err := os.ReadFile(filepath.Join(dataDir, "workspace", "notes", "research", "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"# research", "## 它是谁", "## 怎么做事", "## 边界（不能放宽上层边界）"} {
		if !strings.Contains(string(agents), part) {
			t.Errorf("default AGENTS.md missing %q:\n%s", part, agents)
		}
	}

	custom, err := workspace.CreateStand("", "custom", "custom instructions")
	if err != nil {
		t.Fatal(err)
	}
	customAgents, _, err := workspace.ReadFile(filepath.Join(custom.Path, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(customAgents) != "custom instructions" {
		t.Fatalf("custom AGENTS.md = %q", customAgents)
	}

	entries, err := workspace.List("")
	if err != nil {
		t.Fatal(err)
	}
	if !hasEntry(entries, KindFolder, "notes") || !hasEntry(entries, KindStand, "custom") || !hasEntry(entries, KindFile, "USER.md") {
		t.Fatalf("root entries = %#v", entries)
	}
}

func TestRenameAndMoveKeepStandID(t *testing.T) {
	workspace, _ := newTestWorkspace(t)
	stand, err := workspace.CreateStand("", "before", "")
	if err != nil {
		t.Fatal(err)
	}
	renamed, err := workspace.Rename(stand.ID, "after")
	if err != nil {
		t.Fatal(err)
	}
	if renamed.Kind != KindStand || renamed.Path != "after" || renamed.ID != stand.ID {
		t.Fatalf("renamed = %#v", renamed)
	}
	if _, err := workspace.CreateFolder("", "archive"); err != nil {
		t.Fatal(err)
	}
	moved, err := workspace.Move("after", "archive")
	if err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join("archive", "after")
	if moved.Path != wantPath || moved.ID != stand.ID {
		t.Fatalf("moved = %#v", moved)
	}
	got, err := workspace.Stand(stand.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != wantPath || got.Name != "after" || got.ParentID != RootID {
		t.Fatalf("Stand after move = %#v", got)
	}
}

func TestStandsParentIDAndSorting(t *testing.T) {
	workspace, _ := newTestWorkspace(t)
	parent, err := workspace.CreateStand("", "parent", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.CreateFolder(parent.Path, "folder"); err != nil {
		t.Fatal(err)
	}
	child, err := workspace.CreateStand(filepath.Join(parent.Path, "folder"), "child", "")
	if err != nil {
		t.Fatal(err)
	}
	if child.ParentID != parent.ID {
		t.Fatalf("child ParentID = %q, want %q", child.ParentID, parent.ID)
	}
	stands, err := workspace.Stands()
	if err != nil {
		t.Fatal(err)
	}
	paths := make([]string, len(stands))
	for i, stand := range stands {
		paths[i] = stand.Path
	}
	wantPaths := []string{"", parent.Path, child.Path}
	if !reflect.DeepEqual(paths, wantPaths) {
		t.Fatalf("paths = %v, want %v", paths, wantPaths)
	}
	byID := make(map[string]Stand)
	for _, stand := range stands {
		byID[stand.ID] = stand
	}
	if byID[parent.ID].ParentID != RootID || byID[child.ID].ParentID != parent.ID || byID[RootID].ParentID != "" {
		t.Fatalf("unexpected parents: %#v", stands)
	}
}

func TestUserFileMapsToSelfMD(t *testing.T) {
	workspace, dataDir := newTestWorkspace(t)
	entries, err := workspace.List("")
	if err != nil {
		t.Fatal(err)
	}
	if countEntry(entries, "USER.md") != 1 {
		t.Fatalf("empty root does not list USER.md exactly once: %#v", entries)
	}

	etag, err := workspace.WriteFile("USER.md", []byte("about me"), "")
	if err != nil {
		t.Fatal(err)
	}
	selfPath := filepath.Join(dataDir, "self.md")
	self, err := os.ReadFile(selfPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(self) != "about me" {
		t.Fatalf("self.md = %q", self)
	}
	if _, err := os.Lstat(filepath.Join(dataDir, "workspace", "USER.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("workspace USER.md was created: %v", err)
	}
	data, readETag, err := workspace.ReadFile("USER.md")
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "about me" || readETag != etag || etag != sha256Hex(data) {
		t.Fatalf("ReadFile = %q, %q; write etag %q", data, readETag, etag)
	}
	entries, err = workspace.List("")
	if err != nil {
		t.Fatal(err)
	}
	if countEntry(entries, "USER.md") != 1 {
		t.Fatalf("USER.md listed more than once: %#v", entries)
	}
}

func TestPathTraversalAndEscapingSymlinkRejected(t *testing.T) {
	workspace, dataDir := newTestWorkspace(t)
	if _, err := workspace.CreateStand("", "safe", ""); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.md"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dataDir, "workspace", "escape")); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{"../outside.md", "safe/../../outside.md", filepath.Join(string(filepath.Separator), "tmp", "outside.md")} {
		if _, _, err := workspace.ReadFile(path); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("ReadFile(%q) error = %v", path, err)
		}
		if _, err := workspace.WriteFile(path, []byte("bad"), ""); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("WriteFile(%q) error = %v", path, err)
		}
	}
	for _, test := range []struct {
		name string
		call func() error
	}{
		{"read symlink", func() error { _, _, err := workspace.ReadFile("escape/secret.md"); return err }},
		{"write symlink", func() error { _, err := workspace.WriteFile("escape/new.md", []byte("bad"), ""); return err }},
		{"list symlink", func() error { _, err := workspace.List("escape"); return err }},
		{"create through symlink", func() error { _, err := workspace.CreateFolder("escape", "new"); return err }},
	} {
		if err := test.call(); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("%s error = %v", test.name, err)
		}
	}
}

func TestListSkipsUnusableSymlinks(t *testing.T) {
	workspace, dataDir := newTestWorkspace(t)
	if _, err := workspace.CreateStand("", "客服", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.WriteFile("正常.md", []byte("正文"), ""); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dataDir, "workspace")
	for name, target := range map[string]string{
		"断链":    "不存在",
		"循环":    "循环",
		"越界":    t.TempDir(),
		"有效":    "客服",
		"有效.md": "正常.md",
	} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}

	entries, err := workspace.List("")
	if err != nil {
		t.Fatalf("list with unusable symlinks: %v", err)
	}
	for _, name := range []string{"断链", "循环", "越界"} {
		if countEntry(entries, name) != 0 {
			t.Errorf("unusable symlink %s listed: %#v", name, entries)
		}
	}
	if !hasEntry(entries, KindStand, "客服") || !hasEntry(entries, KindFile, "正常.md") ||
		!hasEntry(entries, KindStand, "有效") || !hasEntry(entries, KindFile, "有效.md") {
		t.Errorf("usable entries missing: %#v", entries)
	}
}

func TestRenameAndMoveRejectSymlink(t *testing.T) {
	workspace, dataDir := newTestWorkspace(t)
	if _, err := workspace.WriteFile("公共/文档.md", []byte("正文"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.CreateFolder("", "归档"); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dataDir, "workspace")
	for name, target := range map[string]string{"链接": "公共", "链接.md": "公共/文档.md"} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}

	for name, call := range map[string]func() error{
		"rename directory link": func() error { _, err := workspace.Rename("链接", "新名"); return err },
		"rename file link":      func() error { _, err := workspace.Rename("链接.md", "新名.md"); return err },
		"move directory link":   func() error { _, err := workspace.Move("链接", "归档"); return err },
		"move file link":        func() error { _, err := workspace.Move("链接.md", "归档"); return err },
	} {
		if err := call(); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("%s error = %v", name, err)
		}
	}
	if data, _, err := workspace.ReadFile("公共/文档.md"); err != nil || string(data) != "正文" {
		t.Fatalf("link target changed: %q, %v", data, err)
	}
}

func TestRenameAndMoveMarkdown(t *testing.T) {
	workspace, _ := newTestWorkspace(t)
	if _, err := workspace.WriteFile("登录.md", []byte("正文"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.WriteFile("子目录/USER.md", []byte("普通文档"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.CreateFolder("", "手册"); err != nil {
		t.Fatal(err)
	}

	renamed, err := workspace.Rename("登录.md", "登录失败.md")
	if err != nil || renamed.Kind != KindFile || renamed.Path != "登录失败.md" {
		t.Fatalf("rename = %#v, %v", renamed, err)
	}
	moved, err := workspace.Move("登录失败.md", "手册")
	if err != nil || moved.Path != filepath.Join("手册", "登录失败.md") {
		t.Fatalf("move = %#v, %v", moved, err)
	}
	// 去掉后缀，或落到根下的 USER.md，文件都会从树里消失。
	if _, err := workspace.Rename(moved.Path, "登录失败"); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("rename without .md error = %v", err)
	}
	if _, err := workspace.Move("子目录/USER.md", ""); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("move onto root USER.md error = %v", err)
	}
	if _, err := workspace.Move("子目录/USER.md", "手册"); err != nil {
		t.Errorf("USER.md below the root is an ordinary document: %v", err)
	}
	if _, err := workspace.WriteFile("草稿.md", []byte("草稿"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.Rename("草稿.md", "user.md"); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("rename to root user.md error = %v", err)
	}
	if data, _, err := workspace.ReadFile(moved.Path); err != nil || string(data) != "正文" {
		t.Fatalf("content = %q, %v", data, err)
	}
}

func TestWriteFileETagAndMarkdownOnly(t *testing.T) {
	workspace, _ := newTestWorkspace(t)
	first, err := workspace.WriteFile("doc.md", []byte("first"), "")
	if err != nil {
		t.Fatal(err)
	}
	if first != sha256Hex([]byte("first")) {
		t.Fatalf("etag = %q", first)
	}
	if _, err := workspace.WriteFile("doc.md", []byte("bad"), "stale"); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale write error = %v", err)
	}
	data, _, err := workspace.ReadFile("doc.md")
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "first" {
		t.Fatalf("conflicting write changed data to %q", data)
	}
	second, err := workspace.WriteFile("doc.md", []byte("second"), first)
	if err != nil {
		t.Fatal(err)
	}
	if second != sha256Hex([]byte("second")) {
		t.Fatalf("second etag = %q", second)
	}
	if _, err := workspace.WriteFile("missing.md", []byte("data"), first); !errors.Is(err, ErrConflict) {
		t.Fatalf("missing file with If-Match error = %v", err)
	}
	if _, _, err := workspace.ReadFile("doc.txt"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("ReadFile(.txt) error = %v", err)
	}
	if _, err := workspace.WriteFile("doc.txt", []byte("data"), ""); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("WriteFile(.txt) error = %v", err)
	}
}

func TestDirectoryValidation(t *testing.T) {
	workspace, _ := newTestWorkspace(t)
	stand, err := workspace.CreateStand("", "stand", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.CreateFolder(stand.Path, "child"); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.Move(stand.Path, filepath.Join(stand.Path, "child")); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("Move into own child error = %v", err)
	}
	if _, err := workspace.CreateFolder("", "stand"); !errors.Is(err, ErrExists) {
		t.Fatalf("CreateFolder existing error = %v", err)
	}
	for _, name := range []string{"", ".hidden", "a/b", ".."} {
		if _, err := workspace.CreateFolder("", name); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("CreateFolder name %q error = %v", name, err)
		}
	}
}

func TestAbsBoundaries(t *testing.T) {
	workspace, dataDir := newTestWorkspace(t)
	parent, err := workspace.CreateStand("", "parent", "")
	if err != nil {
		t.Fatal(err)
	}
	child, err := workspace.CreateStand(parent.Path, "child", "")
	if err != nil {
		t.Fatal(err)
	}
	abs, err := workspace.Abs(parent.ID, "docs")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dataDir, "workspace", "parent", "docs")
	if resolvedWant, err := filepath.EvalSymlinks(filepath.Dir(want)); err == nil {
		want = filepath.Join(resolvedWant, "docs")
	}
	if abs != want {
		t.Fatalf("Abs = %q, want %q", abs, want)
	}
	if _, err := workspace.Abs(parent.ID, "../outside"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("Abs escaping stand error = %v", err)
	}
	if _, err := workspace.Abs(parent.ID, child.Name); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("Abs into nested stand error = %v", err)
	}
	if _, err := workspace.Abs(RootID, parent.Path); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("Abs root into child stand error = %v", err)
	}
}

func TestDuplicateStandIDFails(t *testing.T) {
	workspace, dataDir := newTestWorkspace(t)
	first, err := workspace.CreateStand("", "first", "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := workspace.CreateStand("", "second", "")
	if err != nil {
		t.Fatal(err)
	}
	writeTestStandID(t, filepath.Join(dataDir, "workspace", second.Path), first.ID)
	if _, err := workspace.Stands(); err == nil || !strings.Contains(err.Error(), "duplicate stand id") {
		t.Fatalf("Stands duplicate error = %v", err)
	}
	if _, err := workspace.Stand(first.ID); err == nil || !strings.Contains(err.Error(), "duplicate stand id") {
		t.Fatalf("Stand duplicate error = %v", err)
	}
}

func TestBrokenStandMetadataReadAndRepair(t *testing.T) {
	workspace, dataDir := newTestWorkspace(t)
	parent, err := workspace.CreateStand("", "parent", "")
	if err != nil {
		t.Fatal(err)
	}
	parentMetadata := filepath.Join(dataDir, "workspace", parent.Path, ".stand", "stand.yaml")
	if err := os.WriteFile(parentMetadata, []byte("id: [broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	stands, err := workspace.Stands()
	if err != nil {
		t.Fatal(err)
	}
	if got := standAtPath(stands, parent.Path).ID; got != "" {
		t.Fatalf("broken stand id = %q, want empty", got)
	}
	if _, err := workspace.Stand(parent.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old broken id lookup error = %v", err)
	}
	child, err := workspace.CreateStand(parent.Path, "child", "")
	if err != nil {
		t.Fatal(err)
	}
	repairedID := child.ParentID
	if !generatedStandID.MatchString(repairedID) || repairedID == parent.ID {
		t.Fatalf("repaired parent id = %q", repairedID)
	}

	if err := os.WriteFile(parentMetadata, []byte("not: [valid"), 0o644); err != nil {
		t.Fatal(err)
	}
	renamed, err := workspace.Rename(parent.Path, "renamed")
	if err != nil {
		t.Fatal(err)
	}
	if !generatedStandID.MatchString(renamed.ID) {
		t.Fatalf("Rename did not repair id: %#v", renamed)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "workspace", renamed.Path, ".stand", "stand.yaml"), []byte("id: [broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.CreateFolder("", "destination"); err != nil {
		t.Fatal(err)
	}
	moved, err := workspace.Move(renamed.Path, "destination")
	if err != nil {
		t.Fatal(err)
	}
	if !generatedStandID.MatchString(moved.ID) {
		t.Fatalf("Move did not repair id: %#v", moved)
	}

	rootMetadata := filepath.Join(dataDir, "workspace", ".stand", "stand.yaml")
	if err := os.WriteFile(rootMetadata, []byte("broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.CreateStand("", "root-repair", ""); err != nil {
		t.Fatal(err)
	}
	assertStoredStandID(t, filepath.Join(dataDir, "workspace"), RootID)
}

func newTestWorkspace(t *testing.T) (Workspace, string) {
	t.Helper()
	dataDir := t.TempDir()
	workspace, err := New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	return workspace, dataDir
}

func hasEntry(entries []Entry, kind Kind, name string) bool {
	for _, entry := range entries {
		if entry.Kind == kind && entry.Name == name {
			return true
		}
	}
	return false
}

func countEntry(entries []Entry, name string) int {
	count := 0
	for _, entry := range entries {
		if entry.Name == name {
			count++
		}
	}
	return count
}

func standAtPath(stands []Stand, path string) Stand {
	for _, stand := range stands {
		if stand.Path == path {
			return stand
		}
	}
	return Stand{}
}

func assertStoredStandID(t *testing.T, standPath, want string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(standPath, ".stand", "stand.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var metadata standMetadata
	if err := yaml.Unmarshal(data, &metadata); err != nil {
		t.Fatal(err)
	}
	if metadata.ID != want {
		t.Fatalf("stored id = %q, want %q", metadata.ID, want)
	}
}

func writeTestStandID(t *testing.T, standPath, id string) {
	t.Helper()
	data, err := yaml.Marshal(standMetadata{ID: id})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(standPath, ".stand", "stand.yaml"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestStandAgentsAndAgentsChain(t *testing.T) {
	workspace, dataDir := newTestWorkspace(t)
	root := filepath.Join(dataDir, "workspace")
	if _, err := workspace.Stands(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("根的说明"), 0o644); err != nil {
		t.Fatal(err)
	}
	team, err := workspace.CreateStand("", "team", "团队的说明")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.CreateFolder("team", "plain"); err != nil {
		t.Fatal(err)
	}
	review, err := workspace.CreateStand("team/plain", "review", "评审的说明")
	if err != nil {
		t.Fatal(err)
	}
	// 在 stand.yaml 里指定 Agent
	data, _ := yaml.Marshal(standMetadata{ID: review.ID, ProxyAgent: "codex", ExecutionAgent: "claude"})
	if err := os.WriteFile(filepath.Join(root, "team", "plain", "review", ".stand", "stand.yaml"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := workspace.Stand(review.ID)
	if err != nil || got.ProxyAgent != "codex" || got.ExecutionAgent != "claude" || got.ParentID != team.ID {
		t.Fatalf("stand = %#v, %v", got, err)
	}

	chain, err := workspace.AgentsChain(review.ID)
	if err != nil {
		t.Fatal(err)
	}
	var paths, contents []string
	for _, doc := range chain {
		paths = append(paths, doc.Path)
		contents = append(contents, doc.Content)
	}
	if !reflect.DeepEqual(paths, []string{"AGENTS.md", "team/AGENTS.md", "team/plain/review/AGENTS.md"}) ||
		contents[0] != "根的说明" || contents[1] != "团队的说明" || contents[2] != "评审的说明" {
		t.Fatalf("chain = %#v", chain)
	}
	if _, err := workspace.AgentsChain("stand_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing stand error = %v", err)
	}
}

func TestRepairKeepsStandAgents(t *testing.T) {
	workspace, dataDir := newTestWorkspace(t)
	parent, err := workspace.CreateStand("", "parent", "")
	if err != nil {
		t.Fatal(err)
	}
	// id 丢了，但 Agent 配置和形象还在
	metadata := filepath.Join(dataDir, "workspace", parent.Path, ".stand", "stand.yaml")
	if err := os.WriteFile(metadata, []byte("proxy_agent: codex\ncharacter: fox\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 根的 id 写错了，配置也要留着
	rootMetadata := filepath.Join(dataDir, "workspace", ".stand", "stand.yaml")
	if err := os.WriteFile(rootMetadata, []byte("id: wrong\nexecution_agent: claude\ncharacter: owl\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	child, err := workspace.CreateStand(parent.Path, "child", "")
	if err != nil {
		t.Fatal(err)
	}
	repaired, err := workspace.Stand(child.ParentID)
	if err != nil || !generatedStandID.MatchString(repaired.ID) || repaired.ProxyAgent != "codex" || repaired.Character != "fox" {
		t.Fatalf("repaired stand = %#v, %v", repaired, err)
	}
	assertStoredStandID(t, filepath.Join(dataDir, "workspace"), RootID)
	root, err := workspace.Stand(RootID)
	if err != nil || root.ExecutionAgent != "claude" || root.Character != "owl" {
		t.Fatalf("repaired root = %#v, %v", root, err)
	}
}

func TestUpdateStand(t *testing.T) {
	workspace, dataDir := newTestWorkspace(t)
	created, err := workspace.CreateStand("", "team", "")
	if err != nil {
		t.Fatal(err)
	}
	text := func(value string) *string { return &value }
	stored := func() standMetadata {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dataDir, "workspace", "team", ".stand", "stand.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		var metadata standMetadata
		if err := yaml.Unmarshal(data, &metadata); err != nil {
			t.Fatal(err)
		}
		return metadata
	}

	// 只改形象：id 不动，写进 stand.yaml，去掉首尾空白
	updated, err := workspace.UpdateStand(created.ID, StandPatch{Character: text(" fox ")})
	if err != nil || updated.ID != created.ID || updated.Character != "fox" || updated.ProxyAgent != "" {
		t.Fatalf("after character = %#v, %v", updated, err)
	}
	if got := stored(); got != (standMetadata{ID: created.ID, Character: "fox"}) {
		t.Fatalf("stored = %#v", got)
	}
	// 只改 Agent：形象留着
	updated, err = workspace.UpdateStand(created.ID, StandPatch{ProxyAgent: text("codex"), ExecutionAgent: text("claude")})
	if err != nil || updated.Character != "fox" || updated.ProxyAgent != "codex" || updated.ExecutionAgent != "claude" {
		t.Fatalf("after agents = %#v, %v", updated, err)
	}
	// 再改形象：Agent 留着
	if _, err := workspace.UpdateStand(created.ID, StandPatch{Character: text("owl")}); err != nil {
		t.Fatal(err)
	}
	want := Stand{ID: created.ID, Name: "team", Path: "team", ParentID: RootID, ProxyAgent: "codex", ExecutionAgent: "claude", Character: "owl"}
	if got, err := workspace.Stand(created.ID); err != nil || got != want {
		t.Fatalf("Stand = %#v, %v", got, err)
	}
	stands, err := workspace.Stands()
	if err != nil || standAtPath(stands, "team") != want {
		t.Fatalf("Stands = %#v, %v", stands, err)
	}
	// 空串清掉，stand.yaml 里不留这一项
	updated, err = workspace.UpdateStand(created.ID, StandPatch{Character: text(""), ProxyAgent: text("")})
	if err != nil || updated.Character != "" || updated.ProxyAgent != "" || updated.ExecutionAgent != "claude" {
		t.Fatalf("after clear = %#v, %v", updated, err)
	}
	if got := stored(); got != (standMetadata{ID: created.ID, ExecutionAgent: "claude"}) {
		t.Fatalf("stored after clear = %#v", got)
	}
	data, err := os.ReadFile(filepath.Join(dataDir, "workspace", "team", ".stand", "stand.yaml"))
	if err != nil || strings.Contains(string(data), "character") {
		t.Fatalf("stand.yaml after clear = %q, %v", data, err)
	}
	if _, err := workspace.UpdateStand("stand_missing", StandPatch{Character: text("fox")}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing stand error = %v", err)
	}
}

func TestRecent(t *testing.T) {
	workspace, dataDir := newTestWorkspace(t)
	root := filepath.Join(dataDir, "workspace")
	files, err := workspace.Recent(10)
	if err != nil || files == nil || len(files) != 0 {
		t.Fatalf("empty workspace Recent = %#v, %v", files, err)
	}
	if _, err := workspace.CreateStand("", "team", "团队的说明"); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.CreateFolder("team", "docs"); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))
	// 写文件并把修改时间定在 base 之后第 minutes 分钟
	write := func(path string, minutes int) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("内容"), 0o644); err != nil {
			t.Fatal(err)
		}
		at := base.Add(time.Duration(minutes) * time.Minute)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "team", "AGENTS.md"), 1)
	write(filepath.Join(root, "team", "docs", "深.md"), 4)
	write(filepath.Join(root, "notes.md"), 3)
	write(filepath.Join(root, "b.md"), 2)
	write(filepath.Join(root, "a.md"), 2)
	// 下面这些都不该出现
	write(filepath.Join(root, "USER.md"), 9)
	write(filepath.Join(dataDir, "self.md"), 9)
	write(filepath.Join(root, "team", "data.txt"), 9)
	write(filepath.Join(root, ".hidden.md"), 9)
	write(filepath.Join(root, ".git", "x.md"), 9)
	write(filepath.Join(root, "team", ".stand", "inner.md"), 9)
	write(filepath.Join(root, "team", "docs", ".cache", "y.md"), 9)
	write(filepath.Join(outside, "secret.md"), 9)
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.md"), filepath.Join(root, "link.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "team", "docs"), filepath.Join(root, "inside")); err != nil {
		t.Fatal(err)
	}

	files, err = workspace.Recent(0)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, file := range files {
		paths = append(paths, file.Path)
	}
	// 新的在前，同一时间按路径排
	wantPaths := []string{filepath.Join("team", "docs", "深.md"), "notes.md", "a.md", "b.md", filepath.Join("team", "AGENTS.md")}
	if !reflect.DeepEqual(paths, wantPaths) {
		t.Fatalf("Recent paths = %v, want %v", paths, wantPaths)
	}
	first := files[0]
	if first.Name != "深.md" || !first.ModifiedAt.Equal(base.Add(4*time.Minute)) || first.ModifiedAt.Location() != time.UTC {
		t.Fatalf("first recent file = %#v", first)
	}
	// 只有根下的 USER.md 不算，子目录里同名的照常算
	write(filepath.Join(root, "team", "USER.md"), 5)
	files, err = workspace.Recent(2)
	if err != nil || len(files) != 2 || files[0].Path != filepath.Join("team", "USER.md") || files[1].Path != wantPaths[0] {
		t.Fatalf("Recent(2) = %#v, %v", files, err)
	}
}

func TestConversationStandMetadataRoundTrip(t *testing.T) {
	workspace, dataDir := newTestWorkspace(t)
	stand, created, err := workspace.EnsureConversationStand("sub-1", "张三")
	if err != nil || !created {
		t.Fatalf("ensure = %#v, %v, %v", stand, created, err)
	}
	if !generatedStandID.MatchString(stand.ID) || stand.Name != "张三" || stand.Path != filepath.Join(ConversationsDir, "张三") ||
		stand.ParentID != RootID || stand.ConversationID != "sub-1" || !stand.Placeholder {
		t.Fatalf("conversation stand = %#v", stand)
	}
	standDir := filepath.Join(dataDir, "workspace", ConversationsDir, "张三")
	var stored map[string]any
	data, err := os.ReadFile(filepath.Join(standDir, ".stand", "stand.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(data, &stored); err != nil {
		t.Fatal(err)
	}
	if stored["id"] != stand.ID || stored["conversation_id"] != "sub-1" || stored["placeholder"] != true {
		t.Fatalf("stand.yaml = %v", stored)
	}
	agents, err := os.ReadFile(filepath.Join(standDir, "AGENTS.md"))
	if err != nil || !strings.HasPrefix(string(agents), "# 张三\n") || !strings.Contains(string(agents), "负责处理「张三」这个对话。") {
		t.Fatalf("AGENTS.md = %q, %v", agents, err)
	}

	// 再要一次：还是同一个，不新建；名字变了也不影响
	again, created, err := workspace.EnsureConversationStand("sub-1", "张三（改名了）")
	if err != nil || created || again != stand {
		t.Fatalf("second ensure = %#v, %v, %v", again, created, err)
	}
	// Stands 和按 id 查都带着这两项
	if got, err := workspace.Stand(stand.ID); err != nil || got != stand {
		t.Fatalf("Stand() = %#v, %v", got, err)
	}
	stands, err := workspace.Stands()
	if err != nil || standAtPath(stands, stand.Path) != stand {
		t.Fatalf("Stands() = %#v, %v", stands, err)
	}

	// 改配置、迁移对话 id 都不丢这两项
	agent := "claude"
	updated, err := workspace.UpdateStand(stand.ID, StandPatch{ProxyAgent: &agent})
	if err != nil || updated.ConversationID != "sub-1" || !updated.Placeholder || updated.ProxyAgent != "claude" {
		t.Fatalf("UpdateStand = %#v, %v", updated, err)
	}
	if n, err := workspace.RenameConversation("sub-1", "sub-new"); err != nil || n != 1 {
		t.Fatalf("RenameConversation = %d, %v", n, err)
	}
	if n, err := workspace.RenameConversation("sub-1", "sub-other"); err != nil || n != 0 {
		t.Fatalf("RenameConversation(gone) = %d, %v", n, err)
	}
	got, err := workspace.Stand(stand.ID)
	if err != nil || got.ConversationID != "sub-new" || !got.Placeholder || got.ProxyAgent != "claude" {
		t.Fatalf("after RenameConversation = %#v, %v", got, err)
	}
	if same, created, err := workspace.EnsureConversationStand("sub-new", ""); err != nil || created || same.ID != stand.ID {
		t.Fatalf("ensure by new id = %#v, %v, %v", same, created, err)
	}

	// 补 id 的修复也保留这两项
	meta, _ := yaml.Marshal(map[string]any{"conversation_id": "sub-new", "placeholder": true})
	if err := os.WriteFile(filepath.Join(standDir, ".stand", "stand.yaml"), meta, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.CreateStand(stand.Path, "子", ""); err != nil {
		t.Fatal(err)
	}
	stands, err = workspace.Stands()
	if err != nil {
		t.Fatal(err)
	}
	repaired := standAtPath(stands, stand.Path)
	if repaired.ID == "" || repaired.ConversationID != "sub-new" || !repaired.Placeholder {
		t.Fatalf("repaired stand = %#v", repaired)
	}
}

func TestConversationStandDirectoryNames(t *testing.T) {
	workspace, _ := newTestWorkspace(t)
	for raw, want := range map[string]string{
		"张三":                    "张三",
		"  A/B\\C: 项目?群  ":      "A B C 项目 群",
		"..hidden.":             "hidden",
		"a\tb\nc":               "a b c",
		strings.Repeat("长", 80): strings.Repeat("长", 60),
		" . ":                   "",
		"///":                   "",
	} {
		if got := SanitizeName(raw); got != want {
			t.Errorf("SanitizeName(%q) = %q, want %q", raw, got, want)
		}
	}
	first, _, err := workspace.EnsureConversationStand("sub-a", "项目/群")
	if err != nil || first.Name != "项目 群" {
		t.Fatalf("first = %#v, %v", first, err)
	}
	// 同名的另一个对话：带上短 id；没有可用名字的：用短 id
	second, _, err := workspace.EnsureConversationStand("sub-b", "项目 群")
	if err != nil || !regexp.MustCompile(`^项目 群-[0-9a-f]{8}$`).MatchString(second.Name) || second.ID == first.ID {
		t.Fatalf("second = %#v, %v", second, err)
	}
	nameless, _, err := workspace.EnsureConversationStand("sub-c", " / ")
	if err != nil || !regexp.MustCompile(`^对话-[0-9a-f]{8}$`).MatchString(nameless.Name) {
		t.Fatalf("nameless = %#v, %v", nameless, err)
	}
	if _, _, err := workspace.EnsureConversationStand(" ", "x"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("empty conversation id error = %v", err)
	}
}

func TestReservedConversationsDirHiddenButReachable(t *testing.T) {
	workspace, dataDir := newTestWorkspace(t)
	stand, _, err := workspace.EnsureConversationStand("sub-1", "张三")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.CreateFolder("", "资料"); err != nil {
		t.Fatal(err)
	}
	notePath := filepath.Join(stand.Path, "memory", "note.md")
	if err := os.MkdirAll(filepath.Join(dataDir, "workspace", stand.Path, "memory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.WriteFile(notePath, []byte("记一笔"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.WriteFile("资料/a.md", []byte("a"), ""); err != nil {
		t.Fatal(err)
	}

	// 根目录的列表和「最近改过」都看不到保留目录和它底下的东西
	entries, err := workspace.List("")
	if err != nil {
		t.Fatal(err)
	}
	if hasEntry(entries, KindFolder, ConversationsDir) || hasEntry(entries, KindStand, ConversationsDir) || !hasEntry(entries, KindFolder, "资料") {
		t.Fatalf("root entries = %#v", entries)
	}
	recent, err := workspace.Recent(0)
	if err != nil {
		t.Fatal(err)
	}
	sawNormal := false
	for _, file := range recent {
		if strings.HasPrefix(file.Path, ConversationsDir) {
			t.Fatalf("recent lists %s", file.Path)
		}
		sawNormal = sawNormal || file.Path == filepath.Join("资料", "a.md")
	}
	if !sawNormal {
		t.Fatalf("recent = %#v", recent)
	}

	// 按路径照常：列子目录、读写文件；Stands 里也有它
	entries, err = workspace.List(ConversationsDir)
	if err != nil || !hasEntry(entries, KindStand, "张三") {
		t.Fatalf("List(conversations) = %#v, %v", entries, err)
	}
	entries, err = workspace.List(filepath.Join(stand.Path, "memory"))
	if err != nil || !hasEntry(entries, KindFile, "note.md") {
		t.Fatalf("List(stand/memory) = %#v, %v", entries, err)
	}
	if data, _, err := workspace.ReadFile(notePath); err != nil || string(data) != "记一笔" {
		t.Fatalf("ReadFile = %q, %v", data, err)
	}
	if data, _, err := workspace.ReadFile(filepath.Join(stand.Path, "AGENTS.md")); err != nil || !strings.Contains(string(data), "张三") {
		t.Fatalf("read AGENTS.md = %q, %v", data, err)
	}
	stands, err := workspace.Stands()
	if err != nil || standAtPath(stands, stand.Path).ID != stand.ID {
		t.Fatalf("Stands() = %#v, %v", stands, err)
	}
	if abs, err := workspace.Abs(stand.ID, "张三"); err != nil || !strings.HasSuffix(abs, filepath.Join(ConversationsDir, "张三", "张三")) {
		t.Fatalf("Abs = %q, %v", abs, err)
	}
}

func TestReservedConversationsNameProtected(t *testing.T) {
	workspace, _ := newTestWorkspace(t)
	stand, _, err := workspace.EnsureConversationStand("sub-1", "张三")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.CreateFolder("", "资料"); err != nil {
		t.Fatal(err)
	}
	other, err := workspace.CreateStand("", "评审", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.CreateFolder("资料", ConversationsDir); err != nil {
		t.Fatalf("a nested folder may use the name: %v", err)
	}
	for _, name := range []string{"笔记", "草稿"} {
		if _, err := workspace.CreateFolder(stand.Path, name); err != nil {
			t.Fatalf("folders inside a conversation stand are allowed: %v", err)
		}
	}
	invalid := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, ErrInvalidPath) {
			t.Errorf("%s: error = %v, want ErrInvalidPath", name, err)
		}
	}
	// 根下不能建、改名、移动出一个叫这个名字的项（不分大小写）
	_, err = workspace.CreateFolder("", ConversationsDir)
	invalid("create folder", err)
	_, err = workspace.CreateStand("", "Conversations", "")
	invalid("create stand", err)
	_, err = workspace.Rename("资料", ConversationsDir)
	invalid("rename to reserved", err)
	_, err = workspace.Move(filepath.Join("资料", ConversationsDir), "")
	invalid("move to root as reserved", err)
	// 保留目录的直接下一层由系统管：不能往里建、往里移，也不能直接改名、移走
	_, err = workspace.CreateFolder(ConversationsDir, "x")
	invalid("create inside reserved", err)
	_, err = workspace.CreateStand(ConversationsDir, "x", "")
	invalid("create stand inside reserved", err)
	_, err = workspace.Move("资料", ConversationsDir)
	invalid("move into reserved", err)
	_, err = workspace.Move("评审", stand.Path)
	invalid("move into a conversation stand", err)
	_, err = workspace.Rename(ConversationsDir, "别的")
	invalid("rename reserved", err)
	_, err = workspace.Move(ConversationsDir, "资料")
	invalid("move reserved", err)
	_, err = workspace.Rename(stand.Path, "李四")
	invalid("rename placeholder by path", err)
	_, err = workspace.Rename(stand.ID, "李四")
	invalid("rename placeholder by id", err)
	_, err = workspace.Move(stand.Path, "资料")
	invalid("move placeholder", err)
	name := ConversationsDir
	_, err = workspace.UpdateStand(other.ID, StandPatch{Name: &name})
	invalid("name a stand as reserved", err)
	// 同一个对话 Stand 内部可以整理
	if moved, err := workspace.Move(filepath.Join(stand.Path, "草稿"), filepath.Join(stand.Path, "笔记")); err != nil || moved.Path != filepath.Join(stand.Path, "笔记", "草稿") {
		t.Fatalf("move inside a conversation stand = %#v, %v", moved, err)
	}
	if renamed, err := workspace.Rename(filepath.Join(stand.Path, "笔记"), "记录"); err != nil || renamed.Path != filepath.Join(stand.Path, "记录") {
		t.Fatalf("rename inside a conversation stand = %#v, %v", renamed, err)
	}
	if got, err := workspace.Stand(stand.ID); err != nil || got.Path != stand.Path {
		t.Fatalf("placeholder moved: %#v, %v", got, err)
	}
}

func TestNamePlaceholderStandMovesToRoot(t *testing.T) {
	workspace, dataDir := newTestWorkspace(t)
	stand, _, err := workspace.EnsureConversationStand("sub-1", "张三")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.WriteFile(filepath.Join(stand.Path, "MEMORY.md"), []byte("记忆"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.CreateFolder("", "已占用"); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]error{"已占用": ErrExists, "a/b": ErrInvalidPath, "  ": ErrInvalidPath, ".x": ErrInvalidPath} {
		name := name
		if _, err := workspace.UpdateStand(stand.ID, StandPatch{Name: &name}); !errors.Is(err, want) {
			t.Errorf("name %q error = %v, want %v", name, err, want)
		}
	}
	if got, err := workspace.Stand(stand.ID); err != nil || got != stand {
		t.Fatalf("failed naming changed the stand: %#v, %v", got, err)
	}

	name, character := "  小张助手 ", "coding"
	named, err := workspace.UpdateStand(stand.ID, StandPatch{Name: &name, Character: &character})
	if err != nil {
		t.Fatal(err)
	}
	want := Stand{ID: stand.ID, Name: "小张助手", Path: "小张助手", ParentID: RootID, Character: "coding", ConversationID: "sub-1"}
	if named != want {
		t.Fatalf("named = %#v, want %#v", named, want)
	}
	if got, err := workspace.Stand(stand.ID); err != nil || got != want {
		t.Fatalf("Stand() after naming = %#v, %v", got, err)
	}
	root := filepath.Join(dataDir, "workspace")
	if _, err := os.Stat(filepath.Join(root, ConversationsDir, "张三")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old directory still there: %v", err)
	}
	if data, _, err := workspace.ReadFile(filepath.Join("小张助手", "MEMORY.md")); err != nil || string(data) != "记忆" {
		t.Fatalf("files did not move: %q, %v", data, err)
	}
	data, err := os.ReadFile(filepath.Join(root, "小张助手", ".stand", "stand.yaml"))
	if err != nil || strings.Contains(string(data), "placeholder") || !strings.Contains(string(data), "conversation_id: sub-1") {
		t.Fatalf("stand.yaml = %q, %v", data, err)
	}
	entries, err := workspace.List("")
	if err != nil || !hasEntry(entries, KindStand, "小张助手") {
		t.Fatalf("root entries = %#v, %v", entries, err)
	}
	// 对话还认得它，不再另建占位
	if same, created, err := workspace.EnsureConversationStand("sub-1", "张三"); err != nil || created || same != want {
		t.Fatalf("ensure after naming = %#v, %v, %v", same, created, err)
	}
	// 转正之后不能当占位删
	if err := workspace.RemovePlaceholderStand(stand.ID); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("RemovePlaceholderStand(named) error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "小张助手", "MEMORY.md")); err != nil {
		t.Fatalf("named stand was touched: %v", err)
	}
}

func TestRenameStandInPlace(t *testing.T) {
	workspace, _ := newTestWorkspace(t)
	if _, err := workspace.CreateFolder("", "工作"); err != nil {
		t.Fatal(err)
	}
	stand, err := workspace.CreateStand("工作", "评审", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.CreateStand("工作", "已占用", ""); err != nil {
		t.Fatal(err)
	}
	name := "代码评审"
	renamed, err := workspace.UpdateStand(stand.ID, StandPatch{Name: &name})
	if err != nil {
		t.Fatal(err)
	}
	if renamed != (Stand{ID: stand.ID, Name: "代码评审", Path: filepath.Join("工作", "代码评审"), ParentID: RootID}) {
		t.Fatalf("renamed = %#v", renamed)
	}
	// 同名不动；撞名冲突；根不能改名
	if same, err := workspace.UpdateStand(stand.ID, StandPatch{Name: &name}); err != nil || same != renamed {
		t.Fatalf("same name = %#v, %v", same, err)
	}
	taken := "已占用"
	if _, err := workspace.UpdateStand(stand.ID, StandPatch{Name: &taken}); !errors.Is(err, ErrExists) {
		t.Fatalf("taken name error = %v", err)
	}
	if _, err := workspace.UpdateStand(RootID, StandPatch{Name: &name}); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("rename root error = %v", err)
	}
	if got, err := workspace.Stand(stand.ID); err != nil || got != renamed {
		t.Fatalf("Stand() = %#v, %v", got, err)
	}
}

func TestRemovePlaceholderStand(t *testing.T) {
	workspace, dataDir := newTestWorkspace(t)
	stand, _, err := workspace.EnsureConversationStand("sub-1", "张三")
	if err != nil {
		t.Fatal(err)
	}
	normal, err := workspace.CreateStand("", "评审", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := workspace.RemovePlaceholderStand(normal.ID); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("remove normal stand error = %v", err)
	}
	if err := workspace.RemovePlaceholderStand(RootID); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("remove root error = %v", err)
	}
	if err := workspace.RemovePlaceholderStand("stand_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("remove missing error = %v", err)
	}
	// 占位标记写在 conversations/ 外面的 Stand 上也不删
	meta, _ := yaml.Marshal(map[string]any{"id": normal.ID, "placeholder": true})
	if err := os.WriteFile(filepath.Join(dataDir, "workspace", "评审", ".stand", "stand.yaml"), meta, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := workspace.RemovePlaceholderStand(normal.ID); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("remove placeholder outside reserved dir error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "workspace", "评审", "AGENTS.md")); err != nil {
		t.Fatalf("normal stand was touched: %v", err)
	}
	if err := workspace.RemovePlaceholderStand(stand.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "workspace", stand.Path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("placeholder directory still there: %v", err)
	}
	if _, err := workspace.Stand(stand.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Stand() after remove error = %v", err)
	}
}

func TestViewResolvesAgainstOneSnapshot(t *testing.T) {
	workspace, dataDir := newTestWorkspace(t)
	if _, err := workspace.WriteFile("AGENTS.md", []byte("根规则"), ""); err != nil {
		t.Fatal(err)
	}
	parent, err := workspace.CreateStand("", "工作", "工作规则")
	if err != nil {
		t.Fatal(err)
	}
	child, err := workspace.CreateStand("工作", "评审", "评审规则")
	if err != nil {
		t.Fatal(err)
	}
	own, _, err := workspace.EnsureConversationStand("sub-1", "张三")
	if err != nil {
		t.Fatal(err)
	}
	view, err := workspace.View()
	if err != nil {
		t.Fatal(err)
	}
	for _, stand := range []Stand{parent, child, own} {
		got, err := view.Stand(stand.ID)
		want, wantErr := workspace.Stand(stand.ID)
		if err != nil || wantErr != nil || got != want {
			t.Fatalf("view.Stand(%s) = %#v, %v; workspace = %#v, %v", stand.ID, got, err, want, wantErr)
		}
		gotAbs, err := view.Abs(stand.ID, "资料")
		wantAbs, wantErr := workspace.Abs(stand.ID, "资料")
		if err != nil || wantErr != nil || gotAbs != wantAbs {
			t.Fatalf("view.Abs(%s) = %q, %v; workspace = %q, %v", stand.ID, gotAbs, err, wantAbs, wantErr)
		}
		gotChain, err := view.AgentsChain(stand.ID)
		wantChain, wantErr := workspace.AgentsChain(stand.ID)
		if err != nil || wantErr != nil || !reflect.DeepEqual(gotChain, wantChain) || len(gotChain) < 2 {
			t.Fatalf("view.AgentsChain(%s) = %#v, %v; workspace = %#v, %v", stand.ID, gotChain, err, wantChain, wantErr)
		}
	}
	// 和直接问树一样守边界：不能落进嵌在里面的 Stand，不能越出去
	if _, err := view.Abs(parent.ID, "评审"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("view.Abs into a nested stand error = %v", err)
	}
	if _, err := view.Abs(RootID, filepath.Join(ConversationsDir, "张三", "x")); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("view.Abs from root into a conversation stand error = %v", err)
	}
	if _, err := view.Abs(child.ID, ".."); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("view.Abs escaping error = %v", err)
	}
	if _, err := view.Stand("stand_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("view.Stand(missing) error = %v", err)
	}
	if _, err := view.AgentsChain("stand_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("view.AgentsChain(missing) error = %v", err)
	}
	// 快照不跟着后来的变化走；重新取一份才看得到
	if _, err := workspace.Rename("工作", "事务"); err != nil {
		t.Fatal(err)
	}
	if got, _ := view.Stand(child.ID); got.Path != filepath.Join("工作", "评审") {
		t.Fatalf("snapshot followed a later rename: %#v", got)
	}
	fresh, err := workspace.View()
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := fresh.Stand(child.ID); got.Path != filepath.Join("事务", "评审") {
		t.Fatalf("fresh view = %#v", got)
	}
	// 树里有重复的 Stand id 时取不到快照
	writeTestStandID(t, filepath.Join(dataDir, "workspace", "事务"), child.ID)
	if _, err := workspace.View(); err == nil {
		t.Fatal("View() with duplicate stand ids succeeded")
	}
}

func TestEnsureConversationStandsBatch(t *testing.T) {
	workspace, _ := newTestWorkspace(t)
	existing, _, err := workspace.EnsureConversationStand("sub-a", "甲")
	if err != nil {
		t.Fatal(err)
	}
	stands, created, err := workspace.EnsureConversationStands([]ConversationRef{
		{ID: "sub-a", Name: "甲"}, {ID: "sub-b", Name: "乙"}, {ID: "sub-c", Name: "乙"}, {ID: "sub-b", Name: "乙（重复）"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(created, []bool{false, true, true, false}) {
		t.Fatalf("created = %v", created)
	}
	if stands[0] != existing || stands[1].Name != "乙" || stands[2].Name == "乙" || !strings.HasPrefix(stands[2].Name, "乙-") || stands[3] != stands[1] {
		t.Fatalf("stands = %#v", stands)
	}
	for i, conversationID := range []string{"sub-a", "sub-b", "sub-c"} {
		got, err := workspace.Stand(stands[i].ID)
		if err != nil || got != stands[i] || got.ConversationID != conversationID || !got.Placeholder {
			t.Fatalf("stand %d on disk = %#v, %v; returned %#v", i, got, err, stands[i])
		}
	}
	if _, _, err := workspace.EnsureConversationStands([]ConversationRef{{ID: "sub-d", Name: "丁"}, {ID: " "}}); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("empty id in batch error = %v", err)
	}
	if out, created, err := workspace.EnsureConversationStands(nil); err != nil || len(out) != 0 || len(created) != 0 {
		t.Fatalf("empty batch = %v, %v, %v", out, created, err)
	}
}
