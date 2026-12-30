package tree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

// 知识文档的版本，存在 <data_dir>/knowledge.git，工作树是 workspace/。
//
//   - Git 目录不放在 workspace/ 里：Agent 在 workspace/ 底下工作，会把含 .git 的目录当成同一个项目，
//     多读上级 Stand 的 AGENTS.md，还会让不同 Stand 共用自动记忆。
//   - 这个仓库只归 cc-stand 用，不读用户的 Git 配置：全局钩子、签名、换行转换都不该影响记版本。
//   - 改动前后各记一版：外部编辑器改过、还没记下的内容不会因为一次保存或恢复而丢掉。
//   - 记版本不能挡住别的事：Git 用自己的锁，一次操作里总共不超过 versionTimeout；workspace 的锁不等它。

const (
	versionsDirName = "knowledge.git"
	versionTimeout  = 5 * time.Second
	// 进程被强杀时 Git 会留下锁文件。只有 cc-stand 写这个仓库，超过这么久的就是残留的。
	staleGitLock = 30 * time.Second
	// 查一个版本属不属于这份文档时最多往回看多少版。
	maxVersionWalk = 10000
)

// ErrVersions 表示版本库用不了或没记成，错误文本可以直接给用户看。
var ErrVersions = errors.New("版本功能暂不可用")

// Actor 是一次改动的作者。
type Actor string

const (
	ActorOwner  Actor = "owner"    // 本人
	ActorStand  Actor = "stand"    // 带全局管理身份的 Stand
	actorSystem Actor = "cc-stand" // 改动前补记的内容，不知道是谁改的
)

// Record 说明一次改动有没有记下版本。
type Record struct {
	Commit string // 内容没变化时为空
	Before string // 本次提交前 HEAD（已含改动前 snapshot），供删除后保存精确历史锚点
	Err    error  // 不为空表示改动已生效，但没记下版本
}

// Version 是一份文档的一个版本。
type Version struct {
	Commit  string    `json:"commit_sha"`
	Time    time.Time `json:"committed_at"`
	Author  Actor     `json:"author"`
	Summary string    `json:"summary"`
	// Proposal 是这一版采纳的修改建议：哪个 Stand、在哪个对话里、为什么改。别的改动没有。
	Proposal *Proposal `json:"proposal,omitempty"`

	path  string // 这一版时文档的路径
	moved bool   // 这一版只是改名或移动

	proposal string // 采纳的建议的 id
}

// DocRevision 是单篇文档最近一次有效正文修订的检查结果，供文档变化 CC 使用。
type DocRevision struct {
	Exists      bool
	Commit      string
	CommittedAt time.Time
	Author      Actor
	Summary     string
	Diff        string
	// QuietWait 为真表示文档刚被改动、仍在静默窗口内，等待连续保存收敛后再报告。
	QuietWait bool
}

// Versions 给知识文档记版本，并发安全。nil 表示不记版本。
type Versions struct {
	root    string
	gitDir  string
	timeout time.Duration
	lock    chan struct{} // 容量 1，拿到才能跑 Git
	ready   bool          // 仓库已建好，索引和最近一版一致；拿着 lock 时读写
}

// NewVersions 返回 dataDir 的版本库；第一次用到时才建。
func NewVersions(dataDir string) (*Versions, error) {
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("tree: resolve data dir: %w", err)
	}
	return &Versions{
		root: filepath.Join(abs, workspaceDirName), gitDir: filepath.Join(abs, versionsDirName),
		timeout: versionTimeout, lock: make(chan struct{}, 1),
	}, nil
}

// Track 执行 change，并给 path（文件或目录）底下的知识文档在前后各记一版。change 返回改动后的路径。
// 版本没记成不影响 change，只写在 Record 里；底下没有要记版本的文档时 Record 为 nil。
func (v *Versions) Track(path, summary string, actor Actor, change func() (string, error)) (*Record, error) {
	return v.track(path, summary, actor, change)
}

// TrackUnremove 执行一次撤销删除并记一版。只有当 change 返回了删除时保存的有效版本锚点时，
// 才把放回来的文档精确接回那个锚点的历史；否则不接续旧历史，避免误接到同路径的其他文档上。
func (v *Versions) TrackUnremove(actor Actor, change func() (path, anchor string, err error)) (*Record, error) {
	path, anchor, err := change()
	if err != nil || v == nil {
		return nil, err
	}
	rel := v.realPath(path)
	docs := v.docs(rel)
	if len(docs) == 0 {
		return nil, nil
	}
	s := &gitSession{v: v}
	defer s.close()
	message := "撤销删除"
	if anchor != "" && commitSHAPattern.MatchString(anchor) && s.commitExists(anchor) {
		message += restoredNote(anchor, rel)
	}
	return s.record(s.commit(actor, message, docs)), nil
}

// movedNote 写进提交信息，查历史时沿着它往回找。
func movedNote(from, to string) string {
	return "\n\nMoved-From: " + url.PathEscape(from) + "\nMoved-To: " + url.PathEscape(to)
}

// restoredNote 写进撤销删除的提交信息，查历史时直接跳回被删文档删除前的锚点提交。
func restoredNote(anchor, rel string) string {
	return "\n\nRestored-From: " + anchor + "\nRestored-Path: " + url.PathEscape(rel)
}

// Add 把一批刚建好的文档记成一版。
func (v *Versions) Add(paths []string, summary string, actor Actor) *Record {
	if v == nil {
		return nil
	}
	s := &gitSession{v: v}
	defer s.close()
	var docs []string
	for _, path := range paths {
		docs = append(docs, v.docs(v.realPath(path))...)
	}
	if len(docs) == 0 {
		return nil
	}
	return s.record(s.commit(actor, summary, docs))
}

func (v *Versions) track(path, summary string, actor Actor, change func() (string, error)) (*Record, error) {
	if v == nil {
		_, err := change()
		return nil, err
	}
	s := &gitSession{v: v}
	defer s.close()
	src := v.realPath(path)
	before := v.docs(src)
	s.snapshot(before)
	changed, err := change()
	if err != nil {
		return nil, err
	}
	dst := v.realPath(changed)
	paths := v.docs(dst)
	if len(before) == 0 && len(paths) == 0 {
		return nil, nil
	}
	if dst == src {
		paths = append(paths, before...) // 删除时改动后已经没有了
	} else {
		paths = append(paths, s.tracked(src)...)
	}
	if dst != src {
		summary += movedNote(src, dst)
	}
	beforeHead := s.head()
	commit := s.commit(actor, summary, paths)
	rec := s.record(commit)
	if rec.Err == nil && commit != "" {
		rec.Before = beforeHead
	}
	return rec, nil
}

// Restore 把一份文档恢复成某个版本的内容，并记成新的一版。write 负责写盘和校验 ETag。
// 恢复前没能记下当前内容时中止，不调用 write。
func (v *Versions) Restore(path, commit string, actor Actor, write func(data []byte) error) (*Record, error) {
	if v == nil {
		return nil, ErrVersions
	}
	rel, err := v.docPath(path)
	if err != nil {
		return nil, err
	}
	if v.excluded(rel, false) {
		return nil, fmt.Errorf("%w: %s has no versions", ErrInvalidPath, path)
	}
	s := &gitSession{v: v}
	defer s.close()
	s.snapshot(v.docs(rel))
	version, err := s.find(rel, commit)
	if err != nil {
		return nil, err
	}
	data := s.git(nil, "cat-file", "blob", version.Commit+":"+version.path)
	if s.err != nil {
		return nil, s.err
	}
	if err := write(data); err != nil {
		return nil, err
	}
	summary := "恢复到 " + version.Time.Local().Format("2006-01-02 15:04") + " 的版本"
	return s.record(s.commit(actor, summary, v.docs(rel))), nil
}

// History 列一份文档的版本，新的在前，改名、移动之前的也算。versioned 为 false 表示这类文件不记版本。
func (v *Versions) History(path string, limit int) (versions []Version, versioned bool, err error) {
	if v == nil {
		return nil, false, nil
	}
	rel, err := v.docPath(path)
	if err != nil {
		return nil, false, err
	}
	if v.excluded(rel, false) {
		return nil, false, nil
	}
	s := &gitSession{v: v}
	defer s.close()
	versions = s.history(rel, limit)
	s.explain(versions)
	return versions, true, s.err
}

// Show 取一份文档某个版本的正文，以及它相对上一版的改动；改名、移动的版本没有改动。
func (v *Versions) Show(path, commit string) (version Version, content, diff string, err error) {
	if v == nil {
		return Version{}, "", "", ErrVersions
	}
	rel, err := v.docPath(path)
	if err != nil {
		return Version{}, "", "", err
	}
	s := &gitSession{v: v}
	defer s.close()
	version, err = s.find(rel, commit)
	if err != nil {
		return Version{}, "", "", err
	}
	content = string(s.git(nil, "cat-file", "blob", version.Commit+":"+version.path))
	if !version.moved {
		diff = string(s.git(nil, "show", "--format=", "--no-renames", "--no-color", "--no-ext-diff", version.Commit, "--", version.path))
	}
	return version, content, diff, s.err
}

// docPath 是从请求里拿到的路径用的 realPath：绝对路径、越出 workspace/ 以及经符号链接逃逸的路径直接拒绝。
func (v *Versions) docPath(path string) (string, error) {
	rel, err := cleanRel(path)
	if err != nil {
		return "", err
	}
	root, err := filepath.EvalSymlinks(v.root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return filepath.ToSlash(rel), nil
		}
		return "", fmt.Errorf("tree: resolve workspace root: %w", err)
	}
	abs := filepath.Join(root, rel)
	ancestor := abs
	var missing []string
	for {
		if _, err := os.Lstat(ancestor); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%w: %s", ErrInvalidPath, path)
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return "", fmt.Errorf("%w: %s", ErrInvalidPath, path)
		}
		missing = append(missing, filepath.Base(ancestor))
		ancestor = parent
	}
	resolved, err := filepath.EvalSymlinks(ancestor)
	if err != nil {
		return "", fmt.Errorf("%w: %s", ErrInvalidPath, path)
	}
	if !pathInside(root, resolved) {
		return "", fmt.Errorf("%w: symlink escapes workspace", ErrInvalidPath)
	}
	for i := len(missing) - 1; i >= 0; i-- {
		resolved = filepath.Join(resolved, missing[i])
	}
	realRel, err := filepath.Rel(root, resolved)
	if err != nil || !pathInside(root, resolved) {
		return "", fmt.Errorf("%w: %s", ErrInvalidPath, path)
	}
	if realRel == "." {
		realRel = ""
	}
	return filepath.ToSlash(realRel), nil
}

// hasSymlinkComponent 判断 rel（相对 v.root）本身或其任意祖先目录是否为符号链接。
func (v *Versions) hasSymlinkComponent(rel string) bool {
	cur := v.root
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			return false
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return true
		}
	}
	return false
}

// CheckDoc 校验并规范化单篇普通知识文档路径：拒绝越界、符号链接（含祖先目录）、目录和非知识文档。
func (v *Versions) CheckDoc(path string) (string, error) {
	if v == nil {
		return "", ErrVersions
	}
	clean, err := cleanRel(path)
	if err != nil {
		return "", err
	}
	cleanSlash := filepath.ToSlash(clean)
	if cleanSlash == "" {
		return "", fmt.Errorf("%w: %s", ErrInvalidPath, path)
	}
	if v.hasSymlinkComponent(cleanSlash) {
		return "", fmt.Errorf("%w: %s is a symbolic link", ErrInvalidPath, cleanSlash)
	}
	rel, err := v.docPath(cleanSlash)
	if err != nil {
		return "", err
	}
	if rel == "" || v.excluded(rel, false) {
		return "", fmt.Errorf("%w: %s is not a knowledge document", ErrInvalidPath, path)
	}
	return rel, nil
}

// realPath 把路径换成 workspace/ 里真实文件的位置：经符号链接改的是链接背后的文件，版本也记在它名下。
func (v *Versions) realPath(path string) string {
	if rel, err := v.docPath(path); err == nil {
		return rel
	}
	if rel, err := cleanRel(path); err == nil {
		return filepath.ToSlash(rel)
	}
	return path
}

// excluded 判断一个路径是不是不记版本：运行时文件，以及不是 Markdown 的文件。
func (v *Versions) excluded(rel string, dir bool) bool {
	return runtimePath(v.root, rel, dir) || (!dir && filepath.Ext(rel) != ".md")
}

// Unversioned 判断一份文件是不是按规则不记版本的（工作指南、记忆等）。
func (v *Versions) Unversioned(path string) bool {
	if v == nil {
		return false
	}
	rel, err := v.docPath(path)
	if err != nil {
		return true
	}
	return v.excluded(rel, false)
}

// EnsureSnapshot 把单篇知识文档尚未记下的磁盘内容先记成一版，返回最近一次有效正文修订。
// 创建文档变化 CC 前调用它建立基线，避免刚建 CC 就把已有内容当成变化触发。
func (v *Versions) EnsureSnapshot(path string) (Version, error) {
	if v == nil {
		return Version{}, nil
	}
	rel, err := v.docPath(path)
	if err != nil {
		return Version{}, err
	}
	if v.excluded(rel, false) {
		return Version{}, fmt.Errorf("%w: %s is not a knowledge document", ErrInvalidPath, path)
	}
	info, err := os.Stat(filepath.Join(v.root, rel))
	if err != nil {
		return Version{}, pathError(err, path)
	}
	if info.IsDir() {
		return Version{}, fmt.Errorf("%w: %s is a directory", ErrInvalidPath, path)
	}
	s := &gitSession{v: v}
	defer s.close()
	s.snapshot([]string{rel})
	if s.err != nil {
		return Version{}, s.err
	}
	for _, ver := range s.history(rel, 50) {
		if !ver.moved {
			return ver, s.err
		}
	}
	return Version{}, s.err
}

// DocContentRevision 检查单篇知识文档最近一次有效正文修订（忽略纯改名/移动）。
// 磁盘有未提交改动且修改时间在 quiet 静默窗口内时，不提交也不报告，避免外部连续保存或
// 静默窗口内改回原文产生误触发；最近有效提交也在 quiet 内时同样等待合并。
func (v *Versions) DocContentRevision(path string, now time.Time, quiet time.Duration) (DocRevision, error) {
	if v == nil {
		return DocRevision{}, ErrVersions
	}
	rel, err := v.docPath(path)
	if err != nil {
		return DocRevision{}, err
	}
	if v.excluded(rel, false) {
		return DocRevision{}, fmt.Errorf("%w: %s is not a knowledge document", ErrInvalidPath, path)
	}
	abs := filepath.Join(v.root, rel)
	info, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DocRevision{Exists: false}, nil
		}
		return DocRevision{}, pathError(err, path)
	}
	if info.IsDir() {
		return DocRevision{}, fmt.Errorf("%w: %s is a directory", ErrInvalidPath, path)
	}
	disk, err := os.ReadFile(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DocRevision{Exists: false}, nil
		}
		return DocRevision{}, pathError(err, path)
	}
	if now.IsZero() {
		now = time.Now()
	}

	s := &gitSession{v: v}
	defer s.close()
	dirty := true
	if v.exists() && s.open() {
		if committed, runErr := s.run(nil, "cat-file", "blob", "HEAD:"+rel); runErr == nil && bytes.Equal(disk, committed) {
			dirty = false
		}
	}
	if s.err != nil {
		return DocRevision{}, s.err
	}
	justSnapshotted := false
	if dirty {
		if quiet > 0 && now.Sub(info.ModTime()) < quiet {
			return DocRevision{Exists: true, QuietWait: true}, nil
		}
		if s.commit(actorSystem, "改动前的内容", []string{rel}) != "" {
			justSnapshotted = true
		}
		if s.err != nil {
			return DocRevision{}, s.err
		}
	}
	if !v.exists() {
		return DocRevision{Exists: true}, nil
	}
	var latest *Version
	for _, ver := range s.history(rel, 50) {
		if !ver.moved {
			vCopy := ver
			latest = &vCopy
			break
		}
	}
	if s.err != nil {
		return DocRevision{}, s.err
	}
	if latest == nil {
		return DocRevision{Exists: true}, nil
	}
	if !justSnapshotted && quiet > 0 && now.Sub(latest.Time) < quiet {
		return DocRevision{Exists: true, Commit: latest.Commit, CommittedAt: latest.Time, QuietWait: true}, nil
	}
	diff := string(s.git(nil, "show", "--format=", "--no-renames", "--no-color", "--no-ext-diff", latest.Commit, "--", latest.path))
	if s.err != nil {
		return DocRevision{}, s.err
	}
	return DocRevision{
		Exists:      true,
		Commit:      latest.Commit,
		CommittedAt: latest.Time,
		Author:      latest.Author,
		Summary:     latest.Summary,
		Diff:        diff,
	}, nil
}

// docs 列出一个文件或目录底下要记版本的文档；不跟符号链接。
func (v *Versions) docs(rel string) []string {
	resolved, err := v.docPath(rel)
	if err != nil {
		return nil
	}
	var out []string
	root := filepath.Join(v.root, filepath.FromSlash(resolved))
	_ = filepath.WalkDir(root, func(abs string, entry fs.DirEntry, err error) error {
		if err != nil {
			if entry != nil && entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		path, relErr := filepath.Rel(v.root, abs)
		if relErr != nil {
			return nil
		}
		path = filepath.ToSlash(path)
		switch {
		case entry.IsDir() && path != "." && v.excluded(path, true):
			return filepath.SkipDir
		case entry.Type().IsRegular() && !v.excluded(path, false):
			out = append(out, path)
		}
		return nil
	})
	return out
}

// gitSession 是一次操作里的一串 Git 命令。第一条命令时才拿锁、建仓库、开始计时；
// 任何一步失败就记在 err 里，后面的都不再执行。
type gitSession struct {
	v      *Versions
	ctx    context.Context
	cancel context.CancelFunc
	locked bool
	index  string // 不为空时用这个文件当索引，不动正式的
	err    error
}

func (s *gitSession) open() bool {
	if s.ctx != nil || s.err != nil {
		return s.err == nil
	}
	s.ctx, s.cancel = context.WithTimeout(context.Background(), s.v.timeout)
	select {
	case s.v.lock <- struct{}{}:
		s.locked = true
	case <-s.ctx.Done():
		s.fail(s.ctx.Err())
		return false
	}
	s.removeStaleLocks()
	if _, err := os.Stat(filepath.Join(s.v.gitDir, "HEAD")); err != nil || !s.v.ready {
		s.v.ready = false
		s.init()
		s.v.ready = s.err == nil
	}
	return s.err == nil
}

func (s *gitSession) close() {
	if s.cancel != nil {
		s.cancel()
	}
	if s.locked {
		if s.err != nil {
			s.v.ready = false // 可能停在写了索引、还没提交的地方；下次先还原
		}
		<-s.v.lock
	}
}

// init 建仓库。每一步都能重复执行，中途退出后下次接着来。
func (s *gitSession) init() {
	if _, err := CheckGit(s.ctx); err != nil {
		s.fail(err)
		return
	}
	if _, err := s.exec(nil, "init", "--quiet", "--bare", "--template=", "--initial-branch=main", s.v.gitDir); err != nil {
		s.fail(fmt.Errorf("git init: %w", err))
		return
	}
	// 用户放进来的 .gitattributes 可能要求转换换行或走 LFS；版本必须和磁盘上的字节一致。
	info := filepath.Join(s.v.gitDir, "info")
	if err := os.MkdirAll(info, 0o755); err != nil {
		s.fail(err)
		return
	}
	if err := os.WriteFile(filepath.Join(info, "attributes"), []byte("* -text -ident -filter -working-tree-encoding\n"), 0o644); err != nil {
		s.fail(err)
		return
	}
	if _, err := s.run(nil, "rev-parse", "--verify", "--quiet", "HEAD"); err != nil {
		s.git(nil, "commit", "--quiet", "--allow-empty", "--message=建立版本库")
	}
	// 上次没提交成的内容不能混进这次的版本；它们还在磁盘上，下次改动那份文档时会补记。
	s.git(nil, "read-tree", "--reset", "HEAD")
}

func (s *gitSession) removeStaleLocks() {
	for _, name := range []string{"index.lock", "HEAD.lock", "config.lock", "refs/heads/main.lock"} {
		path := filepath.Join(s.v.gitDir, name)
		if info, err := os.Lstat(path); err == nil && time.Since(info.ModTime()) > staleGitLock {
			slog.Warn("tree: remove stale git lock", "lock", name, "error", os.Remove(path))
		}
	}
}

// snapshot 在改动之前把 docs 现在的内容记下来：外部改过、还没记下的内容不知道是谁写的，记在 cc-stand 名下。
func (s *gitSession) snapshot(docs []string) {
	s.commit(actorSystem, "改动前的内容", docs)
}

// commit 把 paths 现在的样子记成一版，不在了的记为删除；返回提交号，没有变化时为空。
func (s *gitSession) commit(actor Actor, message string, paths []string) string {
	if len(paths) == 0 || !s.open() {
		return ""
	}
	// 直接写索引：不看 .gitignore，目录里另有 .git 时也照样记。
	s.git([]byte(strings.Join(paths, "\x00")+"\x00"), "update-index", "--add", "--remove", "--replace", "-z", "--stdin")
	if s.err != nil {
		return ""
	}
	_, err := s.run(nil, "diff", "--cached", "--quiet")
	var exit *exec.ExitError
	if err == nil {
		return ""
	} else if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		s.fail(err)
		return ""
	}
	s.git(nil, "commit", "--quiet", "--author="+string(actor)+" <"+string(actor)+"@localhost>", "--message="+sanitizeCommitMessage(message))
	return strings.TrimSpace(string(s.git(nil, "rev-parse", "HEAD")))
}

// sanitizeCommitMessage 清除提交主题行（首行）中的控制字符，防止 \x1e/\x1f/\x00 破坏 git log 字段解析。
func sanitizeCommitMessage(msg string) string {
	subject, rest, hasRest := strings.Cut(msg, "\n")
	subject = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, subject)
	if !hasRest {
		return subject
	}
	return subject + "\n" + rest
}

// tracked 列出版本库里某个路径底下的文档。
func (s *gitSession) tracked(rel string) []string {
	return strings.FieldsFunc(string(s.git(nil, "ls-files", "-z", "--", rel)), func(r rune) bool { return r == 0 })
}

// head 返回当前 HEAD 的完整提交号；仓库出错时返回空。
func (s *gitSession) head() string {
	if !s.open() {
		return ""
	}
	out, err := s.run(nil, "rev-parse", "--verify", "--quiet", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// commitExists 检查一个提交号是否存在于当前版本库。
func (s *gitSession) commitExists(sha string) bool {
	if !s.open() {
		return false
	}
	_, err := s.run(nil, "cat-file", "-e", sha+"^{commit}")
	return err == nil
}

// versionTrailers 接在 git log 的格式后面：改名、移动的新旧位置，和采纳的是哪条建议。
const versionTrailers = "%x1f%(trailers:key=Moved-From,valueonly,separator=)%x1f%(trailers:key=Moved-To,valueonly,separator=)" +
	"%x1f%(trailers:key=" + proposalTrailer + ",valueonly,separator=)"

func versionOf(fields []string, path string) Version {
	version := Version{Commit: fields[0], Author: Actor(fields[2]), Summary: fields[3], path: path, proposal: strings.TrimSpace(fields[6])}
	version.Time, _ = time.Parse(time.RFC3339, fields[1])
	return version
}

// history 沿着改名、移动与精确撤销删除的记录往回列版本。不用 git log --follow：它按内容相似猜，
// 照同一个模板建的两份文档会被认成同一份。
func (s *gitSession) history(rel string, limit int) []Version {
	return s.historyFrom(rel, "HEAD", limit)
}

func (s *gitSession) historyFrom(rel, rev string, limit int) []Version {
	var out []Version
	seen := map[string]bool{}
	for len(out) < limit {
		raw := s.git(nil, "log", "-z", "--no-renames", "--name-status", "--max-count="+strconv.Itoa(limit-len(out)),
			"--format=%x1e%H%x1f%aI%x1f%an%x1f%s"+versionTrailers+"%x1f%(trailers:key=Restored-From,valueonly,separator=)%x1f%(trailers:key=Restored-Path,valueonly,separator=)",
			rev, "--", rel)
		if s.err != nil {
			return nil
		}
		jumped := false
		for _, block := range strings.Split(string(raw), "\x1e")[1:] {
			head, status, _ := strings.Cut(block, "\x00")
			fields := strings.Split(head, "\x1f")
			if len(fields) != 9 {
				s.fail(fmt.Errorf("unexpected git log output"))
				return nil
			}
			status = strings.TrimLeft(status, "\n")
			if strings.HasPrefix(status, "D") {
				return out // 再往前是曾经占用这个路径的另一份文档
			}
			if seen[fields[0]] {
				return out
			}
			seen[fields[0]] = true
			version := versionOf(fields, rel)
			if anchor := restoredFrom(rel, fields[7], fields[8]); anchor != "" {
				version.moved = true
				out = append(out, version)
				rev = anchor
				jumped = true
				break
			}
			if older := movedFrom(rel, fields[4], fields[5]); older != "" && older != rel {
				version.moved = true
				out = append(out, version)
				rev, rel = version.Commit+"^", older
				jumped = true
				break
			}
			out = append(out, version)
			if strings.HasPrefix(status, "A") {
				return out
			}
		}
		if !jumped {
			return out
		}
	}
	return out
}

// restoredFrom 按一次撤销删除记录的锚点和路径，返回 rel 删除前的锚点提交；不匹配时返回空。
func restoredFrom(rel, anchor, path string) string {
	path, err := url.PathUnescape(path)
	if err != nil || path == "" || !commitSHAPattern.MatchString(anchor) {
		return ""
	}
	if rel == path || strings.HasPrefix(rel, path+"/") {
		return anchor
	}
	return ""
}

// movedFrom 按一次移动的新旧位置，算出 rel 原来的路径；和这次移动无关时返回空。
func movedFrom(rel, from, to string) string {
	from, fromErr := url.PathUnescape(from)
	to, toErr := url.PathUnescape(to)
	if fromErr != nil || toErr != nil || from == "" || to == "" {
		return ""
	}
	if rel == to {
		return from
	}
	if rest, ok := strings.CutPrefix(rel, to+"/"); ok {
		return from + "/" + rest
	}
	return ""
}

// find 在一份文档的历史里找一个版本；别的文档的提交不算。
func (s *gitSession) find(rel, commit string) (Version, error) {
	for _, version := range s.history(rel, maxVersionWalk) {
		if version.Commit == commit {
			return version, nil
		}
	}
	if s.err != nil {
		return Version{}, s.err
	}
	return Version{}, fmt.Errorf("%w: version %s", ErrNotFound, commit)
}

func (s *gitSession) record(commit string) *Record {
	if s.err != nil {
		slog.Warn("tree: version not recorded", "error", s.err)
	}
	return &Record{Commit: commit, Err: s.err}
}

func (s *gitSession) fail(err error) {
	if s.err != nil {
		return
	}
	if s.ctx != nil && s.ctx.Err() != nil {
		err = errors.New("记录版本超时")
	}
	if !errors.Is(err, ErrVersions) {
		err = fmt.Errorf("%w: %w", ErrVersions, err)
	}
	s.err = err
}

// git 跑一条命令并返回输出；失败记进 s.err。
func (s *gitSession) git(stdin []byte, args ...string) []byte {
	if !s.open() {
		return nil
	}
	out, err := s.run(stdin, args...)
	if err != nil {
		s.fail(fmt.Errorf("git %s: %w", args[0], err))
		return nil
	}
	return out
}

func (s *gitSession) run(stdin []byte, args ...string) ([]byte, error) {
	return s.exec(stdin, append([]string{
		"--literal-pathspecs", "--git-dir=" + s.v.gitDir, "--work-tree=" + s.v.root, "-c", "core.bare=false",
		// macOS 上 Git 只改写参数里的文件名（合并组合字符），不改标准输入里的，两边会对不上。
		"-c", "core.precomposeunicode=false",
	}, args...)...)
}

// runGit 在已持有锁的情况下使用独立 ctx 执行单条 git 命令，不受前序 s.err / s.ctx 影响。
func (v *Versions) runGit(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	fullArgs := append([]string{
		"--literal-pathspecs", "--git-dir=" + v.gitDir, "--work-tree=" + v.root, "-c", "core.bare=false",
		"-c", "core.precomposeunicode=false",
	}, args...)
	cmd := gitCommand(ctx, fullArgs...)
	cmd.Dir = v.root
	cmd.Stdin = bytes.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if line, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n"); line != "" {
			return nil, fmt.Errorf("%s: %w", line, err)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

func (s *gitSession) exec(stdin []byte, args ...string) ([]byte, error) {
	cmd := gitCommand(s.ctx, args...)
	cmd.Dir = s.v.root
	if s.index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+s.index)
	}
	cmd.Stdin = bytes.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if line, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n"); line != "" {
			return nil, fmt.Errorf("%s: %w", line, err)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

// gitCommand 准备一条不受用户 Git 配置和环境变量影响的命令。
func gitCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(kv), "GIT_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	system := string(actorSystem)
	cmd.Env = append(cmd.Env,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C",
		"GIT_AUTHOR_NAME="+system, "GIT_AUTHOR_EMAIL="+system+"@localhost",
		"GIT_COMMITTER_NAME="+system, "GIT_COMMITTER_EMAIL="+system+"@localhost",
	)
	// 先让 Git 自己退出，它会清掉锁文件；不退再强杀。Windows 不支持 SIGTERM，直接结束。
	cmd.Cancel = func() error {
		if err := cmd.Process.Signal(syscall.SIGTERM); err == nil || errors.Is(err, os.ErrProcessDone) {
			return err
		}
		return cmd.Process.Kill()
	}
	cmd.WaitDelay = time.Second
	return cmd
}

var gitVersionPattern = regexp.MustCompile(`(\d+)\.(\d+)(\.\d+)*`)

// CheckGit 检查本机的 git 能不能用来记版本，返回它的版本号。
func CheckGit(ctx context.Context) (string, error) {
	path, err := exec.LookPath("git")
	if err != nil {
		return "", fmt.Errorf("%w: 没有找到 git，安装 2.38 或更新的版本后才能记录版本", ErrVersions)
	}
	// macOS 自带的 /usr/bin/git 在没装命令行工具时只是占位程序，一运行就弹安装窗口。
	if runtime.GOOS == "darwin" && path == "/usr/bin/git" && exec.CommandContext(ctx, "/usr/bin/xcode-select", "-p").Run() != nil {
		return "", fmt.Errorf("%w: 没有找到 git，在终端运行 xcode-select --install 安装后才能记录版本", ErrVersions)
	}
	out, err := gitCommand(ctx, "version").Output()
	if err != nil {
		return "", fmt.Errorf("%w: git version: %w", ErrVersions, err)
	}
	match := gitVersionPattern.FindStringSubmatch(string(out))
	if match == nil {
		return "", fmt.Errorf("%w: 认不出 git 的版本", ErrVersions)
	}
	major, _ := strconv.Atoi(match[1])
	minor, _ := strconv.Atoi(match[2])
	if major < 2 || (major == 2 && minor < 38) {
		return match[0], fmt.Errorf("%w: git %s 太旧，升级到 2.38 或更新的版本后才能记录版本", ErrVersions, match[0])
	}
	return match[0], nil
}
