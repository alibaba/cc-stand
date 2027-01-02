// Package childproc is the common launch point for daemon-owned programs.
package childproc

import (
	"context"
	"os/exec"
)

func Command(name string, args ...string) *exec.Cmd {
	return prepare(exec.Command(name, args...))
}

func CommandContext(ctx context.Context, name string, args ...string) *exec.Cmd {
	return prepare(exec.CommandContext(ctx, name, args...))
}
