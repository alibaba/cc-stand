//go:build !darwin && !linux && !windows

package agentruntime

import (
	"context"
	"fmt"
	"os/exec"
)

const OwnedProcessRegistryEnv = "CC_STAND_PROCESS_REGISTRY"

func StartOwnedCommand(cmd *exec.Cmd) (func(), error) {
	return StartOwnedCommandContext(context.Background(), cmd)
}

func StartOwnedCommandContext(ctx context.Context, cmd *exec.Cmd) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return func() {}, nil
}
func ReapOwnedProcesses(string) error { return nil }

func ProcessIdentity(pid int) (string, error) {
	return "", fmt.Errorf("process creation identity unavailable")
}
