//go:build unix

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/internal/cliresolve"
)

func TestAgentListResolvesInstalledCLIs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", filepath.Join(home, "bin"))
	t.Cleanup(cliresolve.EnableHostFallbackForProbe())

	writeExecutable := func(rel, script string) string {
		t.Helper()
		path := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const cli = "#!/bin/sh\nexit 1\n"
	kimi := writeExecutable(".kimi-code/bin/kimi", cli)
	agy := writeExecutable("bin/agy", cli)
	qwen := writeExecutable("login bin/qwen", cli)
	// Emulate a login shell adding a directory before running the lookup script.
	shell := writeExecutable("shell", `#!/bin/sh
[ "$1" = "-lic" ] || exit 2
export PATH="$HOME/login bin:$PATH"
echo 'login banner'
exec /bin/sh -c "$2"
`)
	t.Setenv("SHELL", shell)
	output := captureStdout(t, func() { runAgent([]string{"list"}) })
	rows := make(map[string]string)
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		if fields := strings.Fields(line); len(fields) > 0 {
			rows[fields[0]] = line
		}
	}
	for agent, suffix := range map[string]string{
		"antigravity": "installed (" + agy + ")",
		"kimi":        "installed (" + kimi + ")",
		"qwen":        "installed (" + qwen + ")",
		"qoderclicn":  "not found (qoderclicn)",
		"traecli":     "not found (traecli)",
	} {
		if !strings.HasSuffix(rows[agent], suffix) {
			t.Errorf("%s row = %q, want suffix %q", agent, rows[agent], suffix)
		}
	}
}
