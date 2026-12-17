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
