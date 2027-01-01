//go:build !windows

package pluginrpc

import "os/exec"

func pluginCommand(path string, args []string) (*exec.Cmd, error) {
	return exec.Command(path, args...), nil
}
