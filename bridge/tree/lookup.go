package tree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
)

// Stand 查资料：能查哪些、按关键词搜、读某一份的确切版本。不建索引，搜的和读的都是磁盘上现在的原文。
//
// 能查的是它自己目录底下的知识文档，加上本人指定给它的文档或文件夹（见 knowledge.go）。
// 目录里嵌着别的 Stand 时，那个 Stand 的文档不算。这不是安全边界：Agent 有 Shell 时仍能直接读盘。

const (
	searchTimeout = 5 * time.Second
	// 一次交给 git grep 的路径总长：Windows 的命令行最长约 32K。
	searchArgsBytes = 16 << 10
	hitLines        = 3
	hitLineRunes    = 200
)

// DocScope 是一个 Stand 能查的范围。
type DocScope struct {
	Docs    []string // 能查的文档，按路径排序
	Missing []string // 指定过、现在找不到的路径
	roots   []string // 新文档可以建在哪些目录底下
	stands  []Stand
}

// StandDocs 算出一个 Stand 现在能查哪些文档。stands 是全部 Stand，refs 是指定给它的文档和文件夹。
func (v *Versions) StandDocs(stands []Stand, standID string, refs []string) (DocScope, error) {
	if v == nil {
		return DocScope{}, ErrVersions
	}
	scope := DocScope{stands: stands}
	stand, err := standIn(stands, standID)
	if err != nil {
		return scope, err
	}
	seen := map[string]bool{}
	add := func(root string) {
		for _, doc := range v.docs(root) {
			if !seen[doc] && scope.belongs(doc, root) {
				seen[doc] = true
				scope.Docs = append(scope.Docs, doc)
			}
		}
	}
	own := filepath.ToSlash(stand.Path)
	add(own)
	scope.roots = append(scope.roots, own)
	for _, ref := range refs {
		resolvedRef, err := v.docPath(ref)
		if err != nil || resolvedRef == "" || v.hasSymlinkComponent(ref) {
			scope.Missing = append(scope.Missing, ref)
			continue
		}
		info, err := os.Stat(filepath.Join(v.root, filepath.FromSlash(resolvedRef)))
		if err != nil {
			scope.Missing = append(scope.Missing, ref)
			continue
		}
		if v.excluded(resolvedRef, info.IsDir()) {
			scope.Missing = append(scope.Missing, ref)
			continue
		}
		add(resolvedRef)
		if info.IsDir() {
			scope.roots = append(scope.roots, resolvedRef)
		}
	}
	sort.Strings(scope.Docs)
	return scope, nil
}

// belongs 判断 root 底下的一份文档算不算在 root 里：中间隔着别的 Stand 的不算。
func (s DocScope) belongs(doc, root string) bool {
	for _, stand := range s.stands {
		dir := filepath.ToSlash(stand.Path)
		if dir != root && inDir(dir, root) && inDir(doc, dir) {
			return false
		}
	}
	return true
}

// Has 判断一份文档能不能查。
func (s DocScope) Has(doc string) bool {
	_, found := slices.BinarySearch(s.Docs, doc)
	return found
}

// CanCreate 判断能不能在 doc 这个位置提议新建文档。
func (s DocScope) CanCreate(doc string) bool {
	return slices.ContainsFunc(s.roots, func(root string) bool { return inDir(doc, root) && s.belongs(doc, root) })
}

// inDir 判断 p 是不是 dir 本身或在它底下；dir 为空是根目录。
func inDir(p, dir string) bool {
	return dir == "" || p == dir || strings.HasPrefix(p, dir+"/")
}

// Hit 是搜到的一份文档。
type Hit struct {
	Path  string   `json:"path"`
	Lines []string `json:"lines"` // 命中的几行，「行号: 内容」
	Terms int      `json:"terms"` // 命中了几个词，标题里的也算
}

// Search 在 docs 里搜 terms，命中词多的在前，其次是标题命中的。
func (v *Versions) Search(ctx context.Context, docs, terms []string, limit int) ([]Hit, error) {
	if v == nil {
		return nil, ErrVersions
	}
	terms = slices.DeleteFunc(slices.Clone(terms), func(term string) bool { return strings.TrimSpace(term) == "" })
	if len(terms) == 0 || len(docs) == 0 {
		return nil, nil
	}
	for i, term := range terms {
		terms[i] = unescapeMarkdown(term)
	}
	if _, err := CheckGit(ctx); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()

	type found struct {
		hit   Hit
		title int
		terms map[string]bool
	}
	byPath := map[string]*found{}
	at := func(doc string) *found {
		if byPath[doc] == nil {
			byPath[doc] = &found{hit: Hit{Path: doc, Lines: []string{}}, terms: map[string]bool{}}
		}
		return byPath[doc]
	}
	match := func(f *found, text string) (matched int) {
		text = strings.ToLower(unescapeMarkdown(text))
		for _, term := range terms {
			if strings.Contains(text, strings.ToLower(term)) {
				f.terms[term] = true
				matched++
			}
		}
		return matched
	}
	for _, doc := range docs {
		title := strings.ToLower(strings.TrimSuffix(path.Base(doc), ".md"))
		if slices.ContainsFunc(terms, func(term string) bool { return strings.Contains(title, strings.ToLower(term)) }) {
			f := at(doc)
			f.title = match(f, title)
		}
	}
	for rest := docs; len(rest) > 0; {
		size, count := 0, 0
		for count < len(rest) && (count == 0 || size+len(rest[count]) < searchArgsBytes) {
			size += len(rest[count]) + 1
			count++
		}
		out, err := v.grep(ctx, rest[:count], terms)
		if err != nil {
			return nil, err
		}
		rest = rest[count:]
		for _, line := range strings.Split(out, "\n") {
			doc, text, ok := strings.Cut(line, "\x00")
			if !ok {
				continue
			}
			// 行号后面的分隔符，新旧版本的 Git 不一样
			number, content, ok := strings.Cut(strings.Replace(text, "\x00", ":", 1), ":")
			if !ok {
				continue
			}
			f := at(doc)
			match(f, content)
			if len(f.hit.Lines) < hitLines {
				f.hit.Lines = append(f.hit.Lines, number+": "+clip(strings.TrimSpace(content), hitLineRunes))
			}
		}
	}
	all := make([]*found, 0, len(byPath))
	for _, f := range byPath {
		f.hit.Terms = len(f.terms)
		all = append(all, f)
	}
	sort.Slice(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.hit.Terms != b.hit.Terms {
			return a.hit.Terms > b.hit.Terms
		}
		if a.title != b.title {
			return a.title > b.title
		}
		return a.hit.Path < b.hit.Path
	})
	hits := []Hit{}
	for _, f := range all[:min(len(all), limit)] {
		hits = append(hits, f.hit)
	}
	return hits, nil
}

// 从别处导出的 Markdown 常把正文里的标点转义：cf_order 写成 cf\_order，T+1 写成 T\+1。搜的时候当成同一个词。
var markdownEscape = regexp.MustCompile("\\\\([!-/:-@\\[-`{-~])")

func unescapeMarkdown(text string) string {
	return markdownEscape.ReplaceAllString(text, "$1")
}

// termPattern 把一个词变成 git grep 的表达式：按字面匹配，标点前面可以多一个反斜杠。
func termPattern(term string) string {
	var sb strings.Builder
	for _, r := range term {
		switch {
		case r > unicode.MaxASCII || !unicode.IsPunct(r) && !unicode.IsSymbol(r):
			sb.WriteRune(r)
		case r == '\\':
			sb.WriteString(`\\`)
		case r == '^':
			sb.WriteString(`\\?\^`)
		default:
			sb.WriteString(`\\?[` + string(r) + `]`)
		}
	}
	return sb.String()
}

// grep 用 git grep 搜几份文件，不碰版本库，也不用等它的锁。
func (v *Versions) grep(ctx context.Context, docs, terms []string) (string, error) {
	args := []string{
		"--literal-pathspecs", "-c", "core.precomposeunicode=false",
		"grep", "--no-index", "--no-color", "--ignore-case", "--extended-regexp", "--line-number", "--null", "-I",
	}
	for _, term := range terms {
		args = append(args, "-e", termPattern(term))
	}
	cmd := gitCommand(ctx, append(append(args, "--"), docs...)...)
	// 大小写和中文都按 UTF-8 比；gitCommand 里的 LC_ALL=C 是给解析报错用的
	cmd.Env = append(cmd.Env, "LC_ALL=en_US.UTF-8")
	cmd.Dir = v.root
	out, err := cmd.Output()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return string(out), nil
	case ctx.Err() != nil:
		return "", fmt.Errorf("%w: 搜索超时", ErrVersions)
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return "", nil // 没有命中
	}
	return "", fmt.Errorf("%w: git grep: %w", ErrVersions, err)
}

func clip(text string, limit int) string {
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return text
}

// Reading 是读到的一份文档。
type Reading struct {
	Path    string
	Content string
	Commit  string    // 读的是哪一版；为空表示没能记下版本，读的是磁盘上的内容
	Time    time.Time // 那一版的时间
}

// Read 读一份文档现在的内容。先把还没记下的改动记成一版，再从那一版里读，记下的版本和读到的内容必然一致。
func (v *Versions) Read(doc string) (Reading, error) {
	if v == nil {
		return Reading{}, ErrVersions
	}
	rel, err := v.docPath(doc)
	if err != nil {
		return Reading{}, err
	}
	if v.excluded(rel, false) {
		return Reading{}, fmt.Errorf("%w: %s is not a knowledge document", ErrInvalidPath, doc)
	}
	abs := filepath.Join(v.root, filepath.FromSlash(rel))
	info, err := os.Stat(abs)
	if err != nil {
		return Reading{}, pathError(err, doc)
	}
	if info.IsDir() {
		return Reading{}, fmt.Errorf("%w: %s is a directory", ErrInvalidPath, doc)
	}
	s := &gitSession{v: v}
	defer s.close()
	s.commit(actorSystem, "查阅前的内容", []string{rel})
	if versions := s.history(rel, 1); s.err == nil && len(versions) > 0 {
		content := s.git(nil, "cat-file", "blob", versions[0].Commit+":"+rel)
		if s.err == nil {
			return Reading{Path: rel, Content: string(content), Commit: versions[0].Commit, Time: versions[0].Time}, nil
		}
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return Reading{}, pathError(err, doc)
	}
	return Reading{Path: rel, Content: string(data), Time: time.Now()}, nil
}

var commitPattern = regexp.MustCompile(`^[0-9a-f]{40,64}$`)

// At 取一份文档在某一版里的内容。和 Show 不同，它按当时的路径取，文档后来改名、删掉了也能看。
func (v *Versions) At(doc, commit string) (string, error) {
	if v == nil {
		return "", ErrVersions
	}
	rel, err := cleanRel(doc)
	if err != nil {
		return "", err
	}
	rel = filepath.ToSlash(rel)
	if !commitPattern.MatchString(commit) || runtimeFile(rel, false) || path.Ext(rel) != ".md" {
		return "", fmt.Errorf("%w: %s", ErrInvalidPath, doc)
	}
	s := &gitSession{v: v}
	defer s.close()
	if !s.open() {
		return "", s.err
	}
	content, err := s.run(nil, "cat-file", "blob", commit+":"+rel)
	if err != nil {
		return "", fmt.Errorf("%w: %s at %s", ErrNotFound, doc, commit)
	}
	return string(content), nil
}
