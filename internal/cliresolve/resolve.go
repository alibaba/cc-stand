package cliresolve

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/internal/procgroup"
)

const (
	defaultShellResolveTTL     = 30 * time.Minute
	defaultShellResolveTimeout = 5 * time.Second
	shellResultPrefix          = "__CC_STAND_CLI_PATH__:"
)

var (
	// StandardCommandNames lists the built-in CLI binary names resolved in a
	// single login-shell sweep when bare exec.LookPath misses (for example when
	// cc-stand is started from macOS LaunchAgents or the Desktop app without the
	// user's interactive ~/.zshrc PATH).
	StandardCommandNames = []string{
		"agy",
		"claude",
		"codex",
		"cursor-agent",
		"dsh",
		"hermes",
		"kimi",
		"openclaw",
		"opencode",
		"pi",
		"qodercli",
		"qoderclicn",
		"qwen",
		"traecli",
	}

	shellResolveTTL = defaultShellResolveTTL

	shellMu         sync.Mutex
	shellCache      map[string]string
	shellCacheKey   string
	shellResolvedAt time.Time

	loginShellRunner         = resolveViaLoginShell
	allowHostFallbackInTests bool
)

// EnableHostFallbackForProbe temporarily enables home-directory and login-shell
// fallback inside opt-in L2 probe tests (which run under testing.Testing()).
func EnableHostFallbackForProbe() func() {
	shellMu.Lock()
	prev := allowHostFallbackInTests
	allowHostFallbackInTests = true
	shellMu.Unlock()
	return func() {
		shellMu.Lock()
		allowHostFallbackInTests = prev
		shellMu.Unlock()
	}
}

// ExpandTilde expands a leading "~/" against the current user's home directory.
func ExpandTilde(path string) string {
	if !strings.HasPrefix(path, "~/") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	return filepath.Join(home, path[2:])
}

// Resolve locates an agent CLI executable.
//
// Resolution order:
//  1. If explicitPath is non-empty (e.g. options.<agent>_bin or options.bin_path),
//     it is expanded for ~/ and verified via exec.LookPath. A missing explicit
//     override fails closed immediately and never falls back to PATH or shell.
//  2. exec.LookPath(defaultCmd) against the current process PATH.
//  3. On Unix, if defaultCmd is a bare command name, well-known per-user install
//     directories (~/.hermes-bundle/wrapper, ~/.kimi-code/bin, ~/.local/bin) and a
//     cached login-shell sweep resolve paths added only in ~/.zshrc / ~/.bashrc.
func Resolve(explicitPath, defaultCmd string) (string, error) {
	explicit := ExpandTilde(strings.TrimSpace(explicitPath))
	if explicit != "" {
		resolved, err := exec.LookPath(explicit)
		if err != nil {
			return "", fmt.Errorf("configured binary %q is not executable: %w", explicit, err)
		}
		return resolved, nil
	}

	cmd := strings.TrimSpace(defaultCmd)
	if cmd == "" {
		return "", fmt.Errorf("empty CLI command name")
	}
	if resolved, err := exec.LookPath(cmd); err == nil {
		return resolved, nil
	}
	if runtime.GOOS == "windows" || strings.ContainsAny(cmd, `/\`) {
		return "", fmt.Errorf("%q not found in PATH", cmd)
	}
	// Unit tests routinely isolate PATH via t.Setenv("PATH", emptyDir) to assert
	// missing-binary handling. Do not escape an isolated test PATH into the host
	// user's real home directory or ~/.zshrc unless testing cliresolve itself.
	if testing.Testing() && !allowHostFallbackInTests {
		return "", fmt.Errorf("%q not found in PATH", cmd)
	}
	if resolved, ok := lookupWellKnownHomePath(cmd); ok {
		return resolved, nil
	}
	if resolved, ok := lookupViaCachedLoginShell(cmd); ok {
		return resolved, nil
	}
	return "", fmt.Errorf("%q not found in PATH", cmd)
}

func lookupWellKnownHomePath(cmd string) (string, bool) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", false
	}
	var relCandidates []string
	switch cmd {
	case "hermes":
		relCandidates = []string{".hermes-bundle/wrapper/hermes", ".local/bin/hermes"}
	case "kimi":
		relCandidates = []string{".kimi-code/bin/kimi", ".local/bin/kimi"}
	default:
		relCandidates = []string{filepath.Join(".local/bin", cmd)}
	}
	for _, rel := range relCandidates {
		candidate := filepath.Join(home, filepath.FromSlash(rel))
		if isExecutableFile(candidate) {
			return candidate, true
		}
	}
	return "", false
}

// ResolveFromOptions inspects opts for any of the provided option keys (such as
// "kimi_bin", "bin_path", "cmd") before falling back to defaultCmd.
func ResolveFromOptions(opts map[string]any, defaultCmd string, optionKeys ...string) (string, error) {
	for _, key := range optionKeys {
		if opts == nil {
			break
		}
		raw, ok := opts[key].(string)
		if ok && strings.TrimSpace(raw) != "" {
			return Resolve(raw, defaultCmd)
		}
	}
	return Resolve("", defaultCmd)
}

func shellEnvKey() string {
	return strings.Join([]string{
		os.Getenv("PATH"),
		os.Getenv("SHELL"),
		os.Getenv("HOME"),
	}, "\x00")
}

func lookupViaCachedLoginShell(cmd string) (string, bool) {
	shellMu.Lock()
	defer shellMu.Unlock()

	key := shellEnvKey()
	if shellCache == nil || shellCacheKey != key || time.Since(shellResolvedAt) >= shellResolveTTL {
		names := append([]string(nil), StandardCommandNames...)
		found := false
		for _, n := range names {
			if n == cmd {
				found = true
				break
			}
		}
		if !found {
			names = append(names, cmd)
		}
		resolved := loginShellRunner(names)
		if resolved == nil {
			resolved = map[string]string{}
		}
		shellCache = resolved
		shellCacheKey = key
		shellResolvedAt = time.Now()
	}

	path, ok := shellCache[cmd]
	if !ok && shellCache != nil {
		isStandard := false
		for _, n := range StandardCommandNames {
			if n == cmd {
				isStandard = true
				break
			}
		}
		if !isStandard {
			if extra := loginShellRunner([]string{cmd}); extra != nil {
				if p, okExtra := extra[cmd]; okExtra {
					shellCache[cmd] = p
					path, ok = p, true
				}
			}
		}
	}
	if !ok || !isExecutableFile(path) {
		return "", false
	}
	return path, true
}

func isExecutableFile(path string) bool {
	if path == "" || !filepath.IsAbs(path) {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	return info.Mode().Perm()&0o111 != 0
}

func isSafeBareName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			continue
		}
		return false
	}
	return true
}

func resolveViaLoginShell(names []string) map[string]string {
	if runtime.GOOS == "windows" {
		return nil
	}
	shellPath := strings.TrimSpace(os.Getenv("SHELL"))
	if shellPath == "" {
		shellPath = "/bin/zsh"
		if _, err := os.Stat(shellPath); err != nil {
			shellPath = "/bin/sh"
		}
	}
	if !filepath.IsAbs(shellPath) {
		if p, err := exec.LookPath(shellPath); err == nil {
			shellPath = p
		} else {
			return nil
		}
	}
	if !isExecutableFile(shellPath) {
		return nil
	}

	filtered := make([]string, 0, len(names))
	for _, name := range names {
		if isSafeBareName(name) {
			filtered = append(filtered, name)
		}
	}
	if len(filtered) == 0 {
		return nil
	}

	script := "for c in " + strings.Join(filtered, " ") + "; do p=$(which \"$c\" 2>/dev/null || command -v \"$c\" 2>/dev/null); [ -n \"$p\" ] && printf '" + shellResultPrefix + "%s=%s\\n' \"$c\" \"$p\"; done"

	ctx, cancel := context.WithTimeout(context.Background(), defaultShellResolveTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, shellPath, "-lic", script)
	procgroup.Prepare(cmd)
	devNull, err := os.Open(os.DevNull)
	if err == nil {
		defer devNull.Close()
		cmd.Stdin = devNull
	}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = nil

	if err := cmd.Start(); err != nil {
		return nil
	}
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()
	select {
	case <-done:
	case <-ctx.Done():
		_ = procgroup.ForceKill(cmd)
		<-done
		return nil
	}

	out := make(map[string]string, len(filtered))
	for _, rawLine := range strings.Split(stdout.String(), "\n") {
		line := strings.TrimSpace(rawLine)
		if !strings.HasPrefix(line, shellResultPrefix) {
			continue
		}
		kv := strings.TrimPrefix(line, shellResultPrefix)
		name, path, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		path = strings.TrimSpace(path)
		if isExecutableFile(path) {
			out[strings.TrimSpace(name)] = path
		}
	}
	return out
}
