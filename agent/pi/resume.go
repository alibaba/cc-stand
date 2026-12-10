package pi

import (
	"context"
	"errors"
)

func Resume(ctx context.Context, opts map[string]any, sessionID string) error {
	raw, err := New(opts)
	if err != nil {
		return err
	}
	cfg := raw.(*Agent).snapshot()
	identity, err := prepareIdentity(cfg, sessionID)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := raw.(*Agent).checkRuntime(ctx); err != nil {
		return err
	}
	args := append([]string(nil), cfg.extraArgs...)
	args = append(args, "--session-dir", identity.partition, "--session", identity.file)
	if cfg.model != "" {
		args = append(args, "--model", cfg.model)
	}
	if cfg.thinking != "" {
		args = append(args, "--thinking", cfg.thinking)
	}
	if err := execResume(cfg, identity.cwd, args); err != nil {
		return errors.New("pi: native terminal resume failed")
	}
	return nil
}
