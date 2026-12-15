//go:build !windows

package pi

import (
	"os"
	"syscall"
)

func execResume(cfg sessionConfig, cwd string, args []string) error {
	if err := os.Chdir(cwd); err != nil {
		return err
	}
	return syscall.Exec(cfg.command, append([]string{cfg.command}, args...), cfg.env)
}
