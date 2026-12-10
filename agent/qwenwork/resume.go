package qwenwork

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
)

// Resume replaces the launcher with the original CLI. It inherits the terminal,
// and only the provider-owned access token enters the native process environment.
// No prompt is submitted and no bridge turn or session is created here.
func Resume(ctx context.Context, opts map[string]any, sessionID string) error {
	if sessionID == "" || strings.HasPrefix(sessionID, "-") || strings.ContainsAny(sessionID, "\x00\r\n/\\") {
		return errors.New("qwenwork: 请指定有效的原生会话 ID")
	}
	if dir := option(opts, "work_dir", ""); !filepath.IsAbs(expandPath(dir)) {
		return errors.New("qwenwork: 恢复会话需要绝对工作目录")
	}
	raw, err := New(opts)
	if err != nil {
		return err
	}
	a := raw.(*Agent)
	cfg, err := prepareResume(ctx, a.auth, a.config())
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return execResume(cfg, sessionID)
}

func prepareResume(ctx context.Context, auth *AuthManager, cfg nativeConfig) (nativeConfig, error) {
	cwd, err := canonicalDir(cfg.WorkDir)
	if err != nil {
		return cfg, err
	}
	cfg.WorkDir = cwd
	return authenticatedConfig(ctx, auth, cfg, cfg.ConfigDir)
}

func (c nativeConfig) resumeArgs(id string) []string {
	args := []string{"--resume", id, "--cwd", c.WorkDir, "--config-dir", c.ConfigDir,
		"--permission-mode", c.permissionMode(), "--max-model-request-retries", "0"}
	if c.Model != "" && c.Model != "auto" {
		args = append(args, "--model", c.Model)
	}
	return args
}
