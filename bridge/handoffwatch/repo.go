package handoffwatch

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	repoStatusLines = 200
	repoTimeout     = 5 * time.Second
)

// RepoState 取启动目录所在仓库现在的样子。取不到就不带，不影响命令本身。
func RepoState(ctx context.Context, dir string) []Repo {
	ctx, cancel := context.WithTimeout(ctx, repoTimeout)
	defer cancel()
	git := func(args ...string) (string, bool) {
		out, err := exec.CommandContext(ctx, "git", append([]string{"--no-optional-locks", "-C", dir}, args...)...).Output() //nolint:gosec // 固定的只读子命令
		return strings.TrimRight(string(out), "\n"), err == nil
	}
	root, ok := git("rev-parse", "--show-toplevel")
	if !ok || root == "" {
		return nil
	}
	repo := Repo{Root: filepath.Clean(root)}
	repo.Branch, _ = git("symbolic-ref", "--short", "-q", "HEAD")
	repo.Head, _ = git("rev-parse", "-q", "--verify", "HEAD")
	status, ok := git("status", "--porcelain")
	if ok && status != "" {
		repo.Status = strings.Split(status, "\n")
		if len(repo.Status) > repoStatusLines {
			repo.More, repo.Status = len(repo.Status)-repoStatusLines, repo.Status[:repoStatusLines]
		}
	}
	return []Repo{repo}
}
