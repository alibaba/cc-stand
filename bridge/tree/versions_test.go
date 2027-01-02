package tree

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

type versionsFixture struct {
	*testing.T
	ws       Workspace
	versions *Versions
	dataDir  string
}

func newVersionsFixture(t *testing.T) *versionsFixture {
	t.Helper()
	if _, err := CheckGit(context.Background()); err != nil {
		t.Skipf("git: %v", err)
	}
	ws, dataDir := newTestWorkspace(t)
	if _, err := ws.List(""); err != nil {
		t.Fatal(err)
	}
	versions, err := NewVersions(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	versions.timeout = 30 * time.Second // 竞态检测下机器可能很慢；超时另有用例
	return &versionsFixture{T: t, ws: ws, versions: versions, dataDir: dataDir}
}

// disk 绕过应用直接写盘，模拟外部编辑器。
func (f *versionsFixture) disk(path, content string) {
	f.Helper()
	abs := filepath.Join(f.dataDir, "workspace", path)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		f.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		f.Fatal(err)
	}
}

func (f *versionsFixture) save(path, content string) *Record {
	f.Helper()
	record, err := f.versions.Track(path, "保存", ActorOwner, func() (string, error) {
		_, err := f.ws.WriteFile(path, []byte(content), "")
		return path, err
	})
	if err != nil {
		f.Fatalf("save %s: %v", path, err)
	}
	return record
}

func (f *versionsFixture) rename(path, name string) Entry {
	f.Helper()
	var entry Entry
	record, err := f.versions.Track(path, "改名或移动", ActorOwner, func() (_ string, err error) {
		entry, err = f.ws.Rename(path, name)
		return entry.Path, err
	})
	if err != nil || (record != nil && record.Err != nil) {
		f.Fatalf("rename %s: %#v, %v", path, record, err)
	}
	return entry
}

func (f *versionsFixture) history(path string) []Version {
	f.Helper()
	versions, versioned, err := f.versions.History(path, 100)
	if err != nil || !versioned {
		f.Fatalf("history %s: versioned=%v err=%v", path, versioned, err)
	}
	return versions
}

// contents 返回每一版的正文，新的在前。
func (f *versionsFixture) contents(path string) []string {
	f.Helper()
	var out []string
	for _, version := range f.history(path) {
		_, content, _, err := f.versions.Show(path, version.Commit)
		if err != nil {
			f.Fatalf("show %s %s: %v", path, version.Commit, err)
		}
		out = append(out, content)
	}
	return out
}

func (f *versionsFixture) wantContents(path string, want ...string) {
	f.Helper()
	if got := f.contents(path); strings.Join(got, "|") != strings.Join(want, "|") {
		f.Fatalf("versions of %s = %q, want %q", path, got, want)
	}
}

func TestVersionsFirstEditKeepsOriginal(t *testing.T) {
	f := newVersionsFixture(t)
	f.disk("公共/旧文档.md", "原文")

	record := f.save("公共/旧文档.md", "改过")
	if record == nil || record.Err != nil || len(record.Commit) != 40 {
		t.Fatalf("record = %#v", record)
	}
	f.wantContents("公共/旧文档.md", "改过", "原文")
	versions := f.history("公共/旧文档.md")
	if versions[0].Author != ActorOwner || versions[0].Commit != record.Commit || versions[0].Summary != "保存" || versions[0].Time.IsZero() {
		t.Errorf("saved version = %#v", versions[0])
	}
	// 改动前的内容不知道是谁写的，不能记在本人名下。
	if versions[1].Author != actorSystem {
		t.Errorf("snapshot author = %q", versions[1].Author)
	}
	// 外部编辑器改过、还没记下的内容，下次保存前也会先记一版。
	f.disk("公共/旧文档.md", "外部改动")
	f.save("公共/旧文档.md", "再改")
	f.wantContents("公共/旧文档.md", "再改", "外部改动", "改过", "原文")

	if record := f.save("公共/旧文档.md", "再改"); record == nil || record.Err != nil || record.Commit != "" {
		t.Errorf("unchanged save = %#v, want recorded without a new commit", record)
	}
	if _, _, diff, err := f.versions.Show("公共/旧文档.md", versions[0].Commit); err != nil || !strings.Contains(diff, "-原文") || !strings.Contains(diff, "+改过") {
		t.Errorf("diff = %q, %v", diff, err)
	}
}

func TestVersionsStayOutOfWorkspace(t *testing.T) {
	f := newVersionsFixture(t)
	f.save("文档.md", "正文")
	entries, err := os.ReadDir(filepath.Join(f.dataDir, "workspace"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".git") {
			t.Errorf("workspace contains %s", entry.Name())
		}
	}
	if _, err := os.Stat(filepath.Join(f.dataDir, versionsDirName, "HEAD")); err != nil {
		t.Error(err)
	}
}

func TestVersionsRestore(t *testing.T) {
	f := newVersionsFixture(t)
	f.disk("文档.md", "原文")
	f.save("文档.md", "改过")
	original := f.history("文档.md")[1].Commit
	f.disk("文档.md", "还没记下的外部改动")
	_, etag, err := f.ws.ReadFile("文档.md")
	if err != nil {
		t.Fatal(err)
	}
	write := func(ifMatch string) func([]byte) error {
		return func(data []byte) error { _, err := f.ws.WriteFile("文档.md", data, ifMatch); return err }
	}

	if _, err := f.versions.Restore("文档.md", original, ActorOwner, write("旧的 ETag")); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale restore error = %v", err)
	}
	if data, _, _ := f.ws.ReadFile("文档.md"); string(data) != "还没记下的外部改动" {
		t.Fatalf("stale restore changed the file: %q", data)
	}
	record, err := f.versions.Restore("文档.md", original, ActorOwner, write(etag))
	if err != nil || record.Err != nil || record.Commit == "" {
		t.Fatalf("restore = %#v, %v", record, err)
	}
	// 恢复是新的一版，恢复前的内容还在。
	f.wantContents("文档.md", "原文", "还没记下的外部改动", "改过", "原文")

	f.save("别的.md", "机密")
	other := f.history("别的.md")[0].Commit
	for name, commit := range map[string]string{"another document's version": other, "unknown": strings.Repeat("0", 40), "not a commit": "HEAD"} {
		if _, err := f.versions.Restore("文档.md", commit, ActorOwner, write("")); !errors.Is(err, ErrNotFound) {
			t.Errorf("restore %s error = %v", name, err)
		}
	}
}

func TestVersionsRestoreAbortsWithoutSnapshot(t *testing.T) {
	f := newVersionsFixture(t)
	f.save("文档.md", "一")
	first := f.history("文档.md")[0].Commit
	f.disk("文档.md", "还没记下")
	f.versions.lock <- struct{}{} // 另一次操作一直占着
	f.versions.timeout = 50 * time.Millisecond
	called := false
	_, err := f.versions.Restore("文档.md", first, ActorOwner, func([]byte) error { called = true; return nil })
	if !errors.Is(err, ErrVersions) || called {
		t.Fatalf("restore without snapshot: err=%v write called=%v", err, called)
	}
}

func TestVersionsFollowRenamesAndMoves(t *testing.T) {
	f := newVersionsFixture(t)
	f.save("资料/登录.md", "一")
	f.disk("资料/从没存过.md", "外部新建")
	f.save("资料/登录.md", "二")
	f.rename("资料/登录.md", "登录失败.md")
	f.save("资料/登录失败.md", "三")
	// 目录改名：里面的文档都接得上，包括从没在应用里存过的。
	f.rename("资料", "手册")
	f.wantContents("手册/登录失败.md", "三", "三", "二", "二", "一")
	f.wantContents("手册/从没存过.md", "外部新建", "外部新建")

	moved := f.history("手册/登录失败.md")[0]
	if _, _, diff, err := f.versions.Show("手册/登录失败.md", moved.Commit); err != nil || diff != "" {
		t.Errorf("moved version diff = %q, %v", diff, err)
	}
	// 原来的路径上新建的是另一份文档，不能带出旧的历史。
	f.save("手册/登录.md", "新文档")
	f.wantContents("手册/登录.md", "新文档")
	// 只看最近几版时也要能跨过改名。
	if versions, _, err := f.versions.History("手册/登录失败.md", 3); err != nil || len(versions) != 3 {
		t.Errorf("limited history = %d versions, %v", len(versions), err)
	}
}

func TestVersionsDoNotMixSimilarDocuments(t *testing.T) {
	f := newVersionsFixture(t)
	template := "# 周报\n\n## 本周\n\n## 下周\n\n## 风险\n"
	f.save("周报1.md", template)
	f.save("周报1.md", template+"只属于第一份\n")
	f.save("周报2.md", template)
	f.wantContents("周报2.md", template)
}

func TestVersionsSkipRuntimeFiles(t *testing.T) {
	f := newVersionsFixture(t)
	stand, err := f.ws.CreateStand("", "客服", "")
	if err != nil {
		t.Fatal(err)
	}
	f.disk("客服/MEMORY.md", "Stand 自己的记忆") // Stand 目录有 MEMORY.md 不算工作子目录
	f.disk("客服/退款/MEMORY.md", "这类事情的记忆")
	for _, path := range []string{
		"USER.md", "客服/AGENTS.md", "客服/MEMORY.md", "客服/memory/2026-12-24.md", "客服/skills/退款/SKILL.md",
		"客服/退款/产出.md", "客服/退款/附件/说明.md", ConversationsDir + "/某个群/笔记.md",
	} {
		if record := f.save(path, "运行时内容"); record != nil {
			t.Errorf("%s was tracked: %#v", path, record)
		}
		if _, versioned, err := f.versions.History(path, 10); versioned || err != nil {
			t.Errorf("history of %s: versioned=%v err=%v", path, versioned, err)
		}
	}
	if _, err := os.Stat(f.versions.gitDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("runtime files must not even create the repository: %v", err)
	}
	if _, err := f.versions.Restore("客服/AGENTS.md", strings.Repeat("0", 40), ActorOwner, nil); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("restore runtime file error = %v", err)
	}

	f.save("客服/常见问题.md", "知识")
	f.disk("客服/附件.txt", "不是文档")
	f.rename(stand.Path, "客户服务")
	f.wantContents("客户服务/常见问题.md", "知识", "知识")
	s := &gitSession{v: f.versions}
	defer s.close()
	if got := s.tracked("."); len(got) != 1 || got[0] != "客户服务/常见问题.md" {
		t.Errorf("tracked files = %q", got)
	}
}

func TestVersionsNamingConversationStand(t *testing.T) {
	f := newVersionsFixture(t)
	stand, _, err := f.ws.EnsureConversationStand("conv-1", "项目群")
	if err != nil {
		t.Fatal(err)
	}
	f.disk(stand.Path+"/结论.md", "起名前写的")
	name := "评审"
	record, err := f.versions.Track(stand.Path, "改名或移动", ActorOwner, func() (string, error) {
		updated, err := f.ws.UpdateStand(stand.ID, StandPatch{Name: &name})
		return updated.Path, err
	})
	if err != nil || record == nil || record.Err != nil || record.Commit == "" {
		t.Fatalf("naming = %#v, %v", record, err)
	}
	f.wantContents("评审/结论.md", "起名前写的")
}

func TestVersionsUnusualFiles(t *testing.T) {
	f := newVersionsFixture(t)
	f.save("普通.md", "别的文档")
	names := []string{"[草稿]*.md", "带 空格 'x' \"y\".md", "-开头.md", "é 组合字符.md", "百分号%20.md"}
	if runtime.GOOS == "windows" {
		names = []string{"[草稿].md", "带 空格.md", "-开头.md"}
	}
	for _, name := range names {
		if record := f.save(name, "一"); record.Err != nil || record.Commit == "" {
			t.Fatalf("%s: %#v", name, record)
		}
		f.save(name, "二")
		f.wantContents(name, "二", "一")
		f.rename(name, "改-"+name)
		f.wantContents("改-"+name, "二", "二", "一")
	}
	// 目录里自带一个 Git 仓库、.gitignore 忽略了文档，都照样记。
	f.disk("笔记库/.gitignore", "*.md\n")
	if out, err := exec.Command("git", "init", "--quiet", filepath.Join(f.dataDir, "workspace", "笔记库")).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	f.save("笔记库/日记.md", "一")
	f.wantContents("笔记库/日记.md", "一")
}

func TestVersionsThroughSymlink(t *testing.T) {
	f := newVersionsFixture(t)
	f.save("公共/手册.md", "一")
	if err := os.Symlink("公共", filepath.Join(f.dataDir, "workspace", "链接")); err != nil {
		t.Skip(err)
	}
	f.save("链接/手册.md", "二")
	f.wantContents("公共/手册.md", "二", "一")
	f.wantContents("链接/手册.md", "二", "一")
}

func TestVersionsIgnoreUserGitSettings(t *testing.T) {
	f := newVersionsFixture(t)
	home := t.TempDir()
	hooks := filepath.Join(home, "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hooks, "pre-commit"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	config := "[core]\n\thooksPath = " + filepath.ToSlash(hooks) + "\n\tautocrlf = input\n[commit]\n\tgpgsign = true\n[gpg]\n\tprogram = false\n[user]\n\tname = 不该出现\n"
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GIT_DIR", filepath.Join(home, "别的仓库"))
	t.Setenv("GIT_INDEX_FILE", filepath.Join(home, "index"))
	t.Setenv("GIT_AUTHOR_NAME", "不该出现")
	f.disk(".gitattributes", "* text eol=lf\n*.md filter=missing\n")

	f.save("文档.md", "一\r\n二\r\n")
	f.wantContents("文档.md", "一\r\n二\r\n")
	if author := f.history("文档.md")[0].Author; author != ActorOwner {
		t.Errorf("author = %q", author)
	}
}

// 记版本卡住时，保存照常生效，读树和找 Stand 不受影响。
func TestVersionsNeverBlockTheWorkspace(t *testing.T) {
	f := newVersionsFixture(t)
	f.save("文档.md", "一")
	f.versions.timeout = 300 * time.Millisecond
	f.versions.lock <- struct{}{}
	done := make(chan *Record, 1)
	go func() {
		record, _ := f.versions.Track("文档.md", "保存", ActorOwner, func() (string, error) {
			_, err := f.ws.WriteFile("文档.md", []byte("二"), "")
			return "文档.md", err
		})
		done <- record
	}()
	start := time.Now()
	if _, err := f.ws.Stands(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ws.View(); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Errorf("workspace reads waited %s for git", elapsed)
	}
	record := <-done
	if record == nil || !errors.Is(record.Err, ErrVersions) {
		t.Fatalf("record = %#v, want an error", record)
	}
	if data, _, _ := f.ws.ReadFile("文档.md"); string(data) != "二" {
		t.Fatalf("save was lost: %q", data)
	}
	<-f.versions.lock
	// 恢复后下一次保存把漏掉的内容补上。
	f.versions.timeout = 30 * time.Second
	f.save("文档.md", "三")
	f.wantContents("文档.md", "三", "二", "一")
}

func TestVersionsHungGitTimesOutAndRecovers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as git")
	}
	f := newVersionsFixture(t)
	f.save("文档.md", "一")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\ntrap '' TERM\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := os.Getenv("PATH")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+path)
	f.versions.timeout = 200 * time.Millisecond
	start := time.Now()
	record := f.save("文档.md", "二")
	if record == nil || !errors.Is(record.Err, ErrVersions) || !strings.Contains(record.Err.Error(), "超时") {
		t.Fatalf("record = %#v", record)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("hung git held the save for %s", elapsed)
	}

	t.Setenv("PATH", path)
	f.versions.timeout = 30 * time.Second
	// 被强杀的 Git 留下的锁文件：新的可能还在用，旧的清掉。
	lock := filepath.Join(f.versions.gitDir, "index.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if record := f.save("文档.md", "三"); record.Err == nil {
		t.Error("a fresh lock must not be removed")
	}
	old := time.Now().Add(-2 * staleGitLock)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}
	f.save("文档.md", "四")
	f.wantContents("文档.md", "四", "三", "一")
}

// 写了索引却没提交成的内容，不能混进别的文档的版本里。
func TestVersionsFailedCommitDoesNotLeak(t *testing.T) {
	f := newVersionsFixture(t)
	f.save("甲.md", "一")
	lock := filepath.Join(f.versions.gitDir, "refs", "heads", "main.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if record := f.save("甲.md", "二"); record.Err == nil {
		t.Fatal("commit must fail while the branch is locked")
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	f.save("乙.md", "新文档")
	s := &gitSession{v: f.versions}
	files := strings.TrimSpace(string(s.git(nil, "show", "--format=", "--name-only", "-z", "HEAD")))
	s.close()
	if strings.Trim(files, "\x00") != "乙.md" {
		t.Errorf("乙.md's version contains %q", files)
	}
	f.wantContents("甲.md", "一")
	f.save("甲.md", "三")
	f.wantContents("甲.md", "三", "二", "一")
}

func TestVersionsRejectPathsOutsideWorkspace(t *testing.T) {
	f := newVersionsFixture(t)
	for _, path := range []string{"/etc/passwd.md", "../outside.md", "a/../../outside.md"} {
		if _, _, err := f.versions.History(path, 10); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("History(%q) error = %v", path, err)
		}
		if _, _, _, err := f.versions.Show(path, "x"); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("Show(%q) error = %v", path, err)
		}
		if _, err := f.versions.Restore(path, "x", ActorOwner, nil); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("Restore(%q) error = %v", path, err)
		}
	}
}

func TestVersionsWithoutGit(t *testing.T) {
	f := newVersionsFixture(t)
	t.Setenv("PATH", t.TempDir())
	record := f.save("文档.md", "正文")
	if record == nil || !errors.Is(record.Err, ErrVersions) || !strings.Contains(record.Err.Error(), "没有找到 git") {
		t.Fatalf("record = %#v", record)
	}
	if data, _, err := f.ws.ReadFile("文档.md"); err != nil || string(data) != "正文" {
		t.Fatalf("save without git = %q, %v", data, err)
	}
	if _, _, err := f.versions.History("文档.md", 10); !errors.Is(err, ErrVersions) {
		t.Errorf("history error = %v", err)
	}
}

func TestCheckGitRejectsOldVersion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as git")
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	for output, ok := range map[string]bool{
		"git version 2.37.9":                 false,
		"git version 1.99.0":                 false,
		"git version 2.38.0":                 true,
		"git version 2.50.1 (Apple Git-155)": true,
		"git version 2.45.2.windows.1":       true,
		"git version 3.0.0":                  true,
		"unknown":                            false,
	} {
		if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho '"+output+"'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := CheckGit(context.Background()); (err == nil) != ok {
			t.Errorf("CheckGit with %q error = %v", output, err)
		}
	}
}

func TestVersionsRecoverInterruptedInit(t *testing.T) {
	f := newVersionsFixture(t)
	// 建到一半退出：有 HEAD，没有第一次提交，也没有 attributes。
	if out, err := exec.Command("git", "init", "--quiet", "--bare", f.versions.gitDir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	f.save("文档.md", "一")
	f.wantContents("文档.md", "一")
	// 运行中整个版本库被删掉：重新建，不报错。
	if err := os.RemoveAll(f.versions.gitDir); err != nil {
		t.Fatal(err)
	}
	f.save("文档.md", "二")
	f.wantContents("文档.md", "二", "一")
}

func TestVersionsConcurrentSaves(t *testing.T) {
	f := newVersionsFixture(t)
	var wg sync.WaitGroup
	for _, name := range []string{"甲.md", "乙.md", "丙.md", "丁.md"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, content := range []string{"一", "二", "三"} {
				record, err := f.versions.Track(name, "保存", ActorOwner, func() (string, error) {
					_, err := f.ws.WriteFile(name, []byte(content), "")
					return name, err
				})
				if err != nil || record.Err != nil {
					t.Errorf("%s %s: %#v, %v", name, content, record, err)
				}
			}
		}()
	}
	wg.Wait()
	for _, name := range []string{"甲.md", "乙.md", "丙.md", "丁.md"} {
		f.wantContents(name, "三", "二", "一")
	}
}

func TestVersionsFailedChangeIsReturned(t *testing.T) {
	f := newVersionsFixture(t)
	f.save("文档.md", "一")
	boom := errors.New("boom")
	if record, err := f.versions.Track("文档.md", "保存", ActorOwner, func() (string, error) { return "", boom }); !errors.Is(err, boom) || record != nil {
		t.Fatalf("Track = %#v, %v", record, err)
	}
	f.wantContents("文档.md", "一")
	var none *Versions
	if record, err := none.Track("文档.md", "保存", ActorOwner, func() (string, error) { return "文档.md", nil }); record != nil || err != nil {
		t.Fatalf("nil Versions = %#v, %v", record, err)
	}
}

func TestRemoveAndUnremove(t *testing.T) {
	f := newVersionsFixture(t)
	f.save("资料/甲.md", "一")
	f.save("资料/甲.md", "二")
	f.disk("资料/图.png", "附件")
	f.disk("资料/.DS_Store", "x")
	remove := func(path string) string {
		t.Helper()
		var id string
		record, err := f.versions.Track(path, "删除", ActorOwner, func() (_ string, err error) {
			id, err = f.ws.Remove(path)
			return path, err
		})
		if err != nil || record.Err != nil || record.Commit == "" || record.Before == "" {
			t.Fatalf("remove %s = %#v, %v", path, record, err)
		}
		if err := f.ws.SetTrashAnchor(id, record.Before); err != nil {
			t.Fatalf("SetTrashAnchor(%s): %v", id, err)
		}
		return id
	}
	id := remove("资料")
	if _, err := f.ws.List("资料"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removed folder still lists: %v", err)
	}
	if got := f.history("资料/甲.md"); len(got) != 0 {
		t.Errorf("removed document still has history: %#v", got)
	}
	record, err := f.versions.TrackUnremove(ActorOwner, func() (string, string, error) {
		entry, anchor, err := f.ws.Unremove(id)
		return entry.Path, anchor, err
	})
	if err != nil || record.Err != nil {
		t.Fatalf("unremove = %#v, %v", record, err)
	}
	// 撤销后内容、附件和以前的版本都在。
	f.wantContents("资料/甲.md", "二", "二", "一")
	if data, err := os.ReadFile(filepath.Join(f.dataDir, "workspace", "资料", "图.png")); err != nil || string(data) != "附件" {
		t.Errorf("attachment = %q, %v", data, err)
	}
	if _, _, err := f.ws.Unremove(id); !errors.Is(err, ErrNotFound) {
		t.Errorf("second unremove error = %v", err)
	}

	// 原处又有了同名的：不覆盖，还能再试。
	id = remove("资料/甲.md")
	f.save("资料/甲.md", "另一份")
	f.wantContents("资料/甲.md", "另一份")
	if _, _, err := f.ws.Unremove(id); !errors.Is(err, ErrExists) {
		t.Errorf("unremove over an existing file error = %v", err)
	}
	for _, bad := range []string{"", "..", "../workspace", "20261225-000000-zzzzzzzz"} {
		if _, _, err := f.ws.Unremove(bad); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("Unremove(%q) error = %v", bad, err)
		}
	}
}

func TestUnremoveFollowsOwnAnchorAcrossSamePathDelete(t *testing.T) {
	f := newVersionsFixture(t)
	removeWithAnchor := func(path string) string {
		t.Helper()
		var id string
		record, err := f.versions.Track(path, "删除", ActorOwner, func() (_ string, err error) {
			id, err = f.ws.Remove(path)
			return path, err
		})
		if err != nil || record == nil || record.Err != nil || record.Before == "" {
			t.Fatalf("remove %s = %#v, %v", path, record, err)
		}
		if err := f.ws.SetTrashAnchor(id, record.Before); err != nil {
			t.Fatalf("SetTrashAnchor: %v", err)
		}
		return id
	}

	// 删除 A -> 同路径新建并删除 B -> 撤销 A，必须精确接回 A 的历史，不能接到 B。
	f.save("文档.md", "A1")
	f.save("文档.md", "A2")
	idA := removeWithAnchor("文档.md")

	f.save("文档.md", "B1")
	f.save("文档.md", "B2")
	b2Commit := f.history("文档.md")[0].Commit
	_ = removeWithAnchor("文档.md")

	record, err := f.versions.TrackUnremove(ActorOwner, func() (string, string, error) {
		entry, anchor, err := f.ws.Unremove(idA)
		return entry.Path, anchor, err
	})
	if err != nil || record == nil || record.Err != nil {
		t.Fatalf("unremove A = %#v, %v", record, err)
	}
	f.wantContents("文档.md", "A2", "A2", "A1")
	if _, _, _, err := f.versions.Show("文档.md", b2Commit); !errors.Is(err, ErrNotFound) {
		t.Errorf("Show(B2) on restored A = %v, want ErrNotFound", err)
	}
	if _, err := f.versions.Restore("文档.md", b2Commit, ActorOwner, func([]byte) error { return nil }); !errors.Is(err, ErrNotFound) {
		t.Errorf("Restore(B2) on restored A = %v, want ErrNotFound", err)
	}

	// 删除时未记下版本锚点（例如版本库出错）：撤销后只从当前内容重新起算，绝不接到同路径 B 的历史。
	f.save("无锚点.md", "旧A")
	idNoAnchor, err := f.ws.Remove("无锚点.md")
	if err != nil {
		t.Fatal(err)
	}
	f.save("无锚点.md", "新B1")
	f.save("无锚点.md", "新B2")
	bCommit := f.history("无锚点.md")[0].Commit
	_ = removeWithAnchor("无锚点.md")
	if _, err := f.versions.TrackUnremove(ActorOwner, func() (string, string, error) {
		entry, anchor, err := f.ws.Unremove(idNoAnchor)
		return entry.Path, anchor, err
	}); err != nil {
		t.Fatalf("unremove without anchor: %v", err)
	}
	f.wantContents("无锚点.md", "旧A")
	if _, _, _, err := f.versions.Show("无锚点.md", bCommit); !errors.Is(err, ErrNotFound) {
		t.Errorf("unremove without anchor leaked B commit: %v", err)
	}
}

func TestWriteNewFileIsAtomicAndNeverOverwrites(t *testing.T) {
	ws, dataDir := newTestWorkspace(t)
	if _, err := ws.WriteNewFile("资料/新建.md", []byte("初稿")); err != nil {
		t.Fatalf("WriteNewFile new: %v", err)
	}
	if _, err := ws.WriteNewFile("资料/新建.md", []byte("覆盖")); !errors.Is(err, ErrExists) {
		t.Fatalf("WriteNewFile existing = %v, want ErrExists", err)
	}
	data, _, err := ws.ReadFile("资料/新建.md")
	if err != nil || string(data) != "初稿" {
		t.Fatalf("content = %q, %v", data, err)
	}
	if _, err := ws.WriteNewFile("USER.md", []byte("x")); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("WriteNewFile USER.md = %v, want ErrInvalidPath", err)
	}
	// 目标位置已有断链符号链接时返回 ErrExists，不覆盖也不报 500。
	if runtime.GOOS != "windows" {
		linkAbs := filepath.Join(dataDir, "workspace", "资料", "断链.md")
		if err := os.Symlink(filepath.Join(dataDir, "workspace", "资料", "不存在.md"), linkAbs); err != nil {
			t.Fatal(err)
		}
		if _, err := ws.WriteNewFile("资料/断链.md", []byte("x")); !errors.Is(err, ErrExists) {
			t.Errorf("WriteNewFile over broken symlink = %v, want ErrExists", err)
		}
	}

	// 并发创建同名文件：只能成功一次，其余全部返回 ErrExists，获胜内容完整不被覆盖。
	const workers = 12
	errs := make(chan error, workers)
	for i := range workers {
		content := []byte("worker-" + string(rune('A'+i)))
		go func() {
			_, err := ws.WriteNewFile("资料/并发.md", content)
			errs <- err
		}()
	}
	var okCount, existsCount int
	for range workers {
		err := <-errs
		switch {
		case err == nil:
			okCount++
		case errors.Is(err, ErrExists):
			existsCount++
		default:
			t.Errorf("unexpected concurrent WriteNewFile error: %v", err)
		}
	}
	if okCount != 1 || existsCount != workers-1 {
		t.Fatalf("concurrent WriteNewFile ok=%d exists=%d, want 1 and %d", okCount, existsCount, workers-1)
	}
	got, err := os.ReadFile(filepath.Join(dataDir, "workspace", "资料", "并发.md"))
	if err != nil || !strings.HasPrefix(string(got), "worker-") {
		t.Fatalf("concurrent winner content = %q, %v", got, err)
	}
}

func TestRemoveRefusesStandsAndRuntimeFiles(t *testing.T) {
	workspace, dataDir := newTestWorkspace(t)
	if _, err := workspace.CreateFolder("", "分组"); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.CreateStand("分组", "客服", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := workspace.EnsureConversationStand("conv", "项目群"); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		"别处/a/memory/b.md": "", "别处/b/skills/c/SKILL.md": "", "分组/客服/退款/MEMORY.md": "", "分组/客服/退款/产出.md": "", "分组/客服/memory/a.md": "", "普通/文档.md": "x", "普通/附件.txt": "",
	} {
		abs := filepath.Join(dataDir, "workspace", path)
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("普通", filepath.Join(dataDir, "workspace", "链接")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"", "USER.md", "分组", "分组/客服", "分组/客服/AGENTS.md", "分组/客服/退款",
		"分组/客服/memory", "分组/客服/memory/a.md", ConversationsDir, ConversationsDir + "/项目群", "链接", "../self.md", "别处", "别处/a", "别处/b",
	} {
		if _, err := workspace.Remove(path); !errors.Is(err, ErrInvalidPath) && !errors.Is(err, ErrNotFound) {
			t.Errorf("Remove(%q) error = %v", path, err)
		}
	}
	if stands, err := workspace.Stands(); err != nil || len(stands) != 3 {
		t.Fatalf("stands = %d, %v", len(stands), err)
	}
	// 工作子目录本身不能删，里面的普通文档可以。
	if _, err := workspace.Remove("分组/客服/退款/产出.md"); err != nil {
		t.Errorf("remove a document in a work folder: %v", err)
	}
	if _, err := workspace.Remove("普通/文档.md"); err != nil {
		t.Errorf("remove a document: %v", err)
	}
	if _, err := workspace.Remove("普通"); err != nil {
		t.Errorf("remove a folder with an attachment: %v", err)
	}
}

func TestCreateFileAndLocalPath(t *testing.T) {
	workspace, dataDir := newTestWorkspace(t)
	if _, err := workspace.CreateFolder("", "资料"); err != nil {
		t.Fatal(err)
	}
	entry, err := workspace.CreateFile("资料", "计划.md")
	if err != nil || entry.Kind != KindFile || entry.Path != filepath.Join("资料", "计划.md") {
		t.Fatalf("CreateFile = %#v, %v", entry, err)
	}
	for name, want := range map[string]error{"计划.md": ErrExists, "计划": ErrInvalidPath, "a/b.md": ErrInvalidPath, ".md": ErrInvalidPath} {
		if _, err := workspace.CreateFile("资料", name); !errors.Is(err, want) {
			t.Errorf("CreateFile(%q) error = %v, want %v", name, err, want)
		}
	}
	if _, err := workspace.CreateFile("", "user.md"); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("CreateFile user.md error = %v", err)
	}
	if _, err := workspace.CreateFile("没有", "a.md"); !errors.Is(err, ErrNotFound) {
		t.Errorf("CreateFile in a missing folder error = %v", err)
	}
	entries, err := workspace.List("资料")
	if err != nil || len(entries) != 1 || entries[0].ModifiedAt == nil || time.Since(*entries[0].ModifiedAt) > time.Minute {
		t.Fatalf("List = %#v, %v", entries, err)
	}
	if abs, dir, err := workspace.LocalPath("USER.md"); err != nil || dir || abs != filepath.Join(dataDir, "self.md") {
		t.Errorf("LocalPath(USER.md) = %q, %v, %v", abs, dir, err)
	}
	if _, dir, err := workspace.LocalPath("资料"); err != nil || !dir {
		t.Errorf("LocalPath(folder) dir = %v, %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "workspace", "脚本.command"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"脚本.command", "../self.md", "/etc/hosts"} {
		if _, _, err := workspace.LocalPath(path); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("LocalPath(%q) error = %v, want ErrInvalidPath", path, err)
		}
	}
}

func TestDocContentRevisionQuietWindowAndRename(t *testing.T) {
	f := newVersionsFixture(t)
	f.disk("笔记/规范.md", "初始版本\n")
	base, err := f.versions.EnsureSnapshot("笔记/规范.md")
	if err != nil || base.Commit == "" {
		t.Fatalf("EnsureSnapshot = %#v, %v", base, err)
	}

	// 1. 外部编辑在静默期内不提交也不报告，改回原文后也不产生新提交。
	f.disk("笔记/规范.md", "临时草稿\n")
	rev, err := f.versions.DocContentRevision("笔记/规范.md", time.Now(), time.Minute)
	if err != nil || !rev.Exists || !rev.QuietWait || rev.Commit != "" {
		t.Fatalf("during quiet window = %#v, %v", rev, err)
	}
	f.disk("笔记/规范.md", "初始版本\n")
	rev, err = f.versions.DocContentRevision("笔记/规范.md", time.Now().Add(2*time.Minute), time.Minute)
	if err != nil || rev.QuietWait || rev.Commit != base.Commit {
		t.Fatalf("reverted during quiet window = %#v, %v (want base %s)", rev, err, base.Commit)
	}

	// 2. 静默期过后检测到正文变化，产出新 Commit 和 Diff。
	f.disk("笔记/规范.md", "修订版 B\n")
	revB, err := f.versions.DocContentRevision("笔记/规范.md", time.Now().Add(2*time.Minute), time.Minute)
	if err != nil || !revB.Exists || revB.QuietWait || revB.Commit == "" || revB.Commit == base.Commit {
		t.Fatalf("after quiet window = %#v, %v", revB, err)
	}
	if !strings.Contains(revB.Diff, "+修订版 B") {
		t.Errorf("diff missing updated line: %q", revB.Diff)
	}

	// 3. 纯改名不改变有效正文修订 SHA。
	f.rename("笔记/规范.md", "新规范.md")
	revRenamed, err := f.versions.DocContentRevision("笔记/新规范.md", time.Now().Add(2*time.Minute), time.Minute)
	if err != nil || revRenamed.Commit != revB.Commit {
		t.Fatalf("pure rename changed content revision: got %#v, want %s", revRenamed, revB.Commit)
	}

	// 4. 再改回初始内容（A -> B -> A），产生不同于 B 和初始基线的新有效修订。
	f.disk("笔记/新规范.md", "初始版本\n")
	revA2, err := f.versions.DocContentRevision("笔记/新规范.md", time.Now().Add(4*time.Minute), time.Minute)
	if err != nil || revA2.Commit == "" || revA2.Commit == revB.Commit || revA2.Commit == base.Commit {
		t.Fatalf("A->B->A revision = %#v, %v (base=%s, B=%s)", revA2, err, base.Commit, revB.Commit)
	}

	// 5. 已超过静默期的外部编辑在提交快照后不再额外等待第二次静默期。
	f.disk("笔记/新规范.md", "已静默的外部编辑\n")
	abs := filepath.Join(f.dataDir, "workspace", "笔记", "新规范.md")
	now := time.Now()
	oldTime := now.Add(-30 * time.Second)
	if err := os.Chtimes(abs, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	revImmediate, err := f.versions.DocContentRevision("笔记/新规范.md", now, 10*time.Second)
	if err != nil || revImmediate.QuietWait || revImmediate.Commit == "" || revImmediate.Commit == revA2.Commit {
		t.Fatalf("already-quiet external edit waited twice: %#v, %v", revImmediate, err)
	}

	// 6. Git 异常时返回错误，不能被掩盖为 QuietWait=true。
	t.Setenv("PATH", t.TempDir())
	f.versions.ready = false
	if revErr, err := f.versions.DocContentRevision("笔记/新规范.md", now, time.Minute); err == nil || revErr.QuietWait {
		t.Fatalf("expected git error instead of QuietWait, got rev=%#v err=%v", revErr, err)
	}
}
