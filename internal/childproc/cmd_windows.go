package childproc

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

func prepare(cmd *exec.Cmd) *exec.Cmd {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
	if cmd.Err != nil {
		return cmd
	}
	// Dir may change after preparation. Resolve even dotted names (agent.v1)
	// before Start can apply PATHEXT and implicitly launch a batch file.
	if !filepath.IsAbs(cmd.Path) {
		cmd.Err = errors.New("expected absolute Windows executable path")
		return cmd
	}
	cmd.Path, cmd.Err = exec.LookPath(cmd.Path)
	if cmd.Err != nil {
		return cmd
	}
	switch strings.ToLower(filepath.Ext(cmd.Path)) {
	case ".cmd", ".bat":
		// Never pass prompts, paths or MCP arguments through cmd.exe. Invoke the
		// installed npm entry point directly with the original argument vector.
		exe, script, err := npmEntry(cmd.Path)
		if err != nil {
			cmd.Err = err
			return cmd
		}
		cmd.Path = exe
		cmd.Args[0] = exe
		if script != "" {
			cmd.Args = append([]string{exe, script}, cmd.Args[1:]...)
		}
	}
	if !filepath.IsAbs(cmd.Path) || strings.ToLower(filepath.Ext(cmd.Path)) != ".exe" {
		cmd.Err = errors.New("expected a native Windows .exe launcher")
	}
	return cmd
}

func npmEntry(shim string) (string, string, error) {
	if !filepath.IsAbs(shim) {
		return "", "", errors.New("expected absolute npm shim path")
	}
	dir := filepath.Dir(shim)
	var script string
	switch strings.ToLower(filepath.Base(shim)) {
	case "codex.cmd":
		script = filepath.Join(dir, "node_modules", "@openai", "codex", "bin", "codex.js")
	case "claude.cmd":
		root := filepath.Join(dir, "node_modules", "@anthropic-ai", "claude-code")
		if native := filepath.Join(root, "bin", "claude.exe"); regular(native) {
			return native, "", nil
		}
		script = filepath.Join(root, "cli.js")
	}
	if script == "" || !regular(script) {
		return "", "", errors.New("unsupported Windows batch launcher: use a native executable or an installed Codex/Claude npm package")
	}
	node := filepath.Join(dir, "node.exe")
	if !regular(node) {
		var err error
		node, err = exec.LookPath("node.exe")
		if err != nil {
			return "", "", err
		}
	}
	return node, script, nil
}

func regular(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
