package acpsession

import (
	"context"
	"os/exec"
	"time"
)

// CommandOutput runs a short provider control command. Cancellation kills its
// owned process group, including CLI wrappers, and pipe waits are bounded.
// This never owns an already-running provider service such as a Gateway.
func CommandOutput(ctx context.Context, command string, env []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Env = env
	cmd.WaitDelay = 2 * time.Second
	prepareCmdForKill(cmd)
	cmd.Cancel = func() error { return forceKillCmd(cmd) }
	return cmd.Output()
}
