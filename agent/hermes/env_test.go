package hermes

import (
	"os"
	"runtime"
	"strings"
	"testing"
)

// envValue reads one NAME=VALUE entry out of a built environment.
func envValue(env []string, name string) (string, bool) {
	for _, entry := range env {
		if key, value, ok := strings.Cut(entry, "="); ok && envNameKey(key) == envNameKey(name) {
			return value, true
		}
	}
	return "", false
}

// TestAllowlistedChildEnvIsDenyByDefault is the boundary assertion: with an
// allowlist configured, a variable that was not named does not reach the child,
// no matter what it is called. A name-based denylist could only remove the
// variables someone thought of; this drops everything unnamed.
func TestAllowlistedChildEnvIsDenyByDefault(t *testing.T) {
	source := []string{
		"PATH=/usr/bin",
		"HOME=/home/agent",
		"HERMES_HOME=/tmp/isolated-hermes",
		"REPLAY_PROVIDER_KEY=inference-secret",
		"DINGTALK_CHANNEL_TOKEN=ding-secret",
		"MCP_SERVER_KEY=mcp-secret",
		// The point of deny-by-default: an innocuous-looking name that no
		// denylist pattern would match still must not pass.
		"COMPANY_INTERNAL_HANDLE=internal-secret",
		"malformed-entry-without-separator",
	}

	env := allowlistedChildEnv(source, []string{"REPLAY_PROVIDER_KEY"})

	for _, name := range []string{"PATH", "HOME", "HERMES_HOME", "REPLAY_PROVIDER_KEY"} {
		if _, ok := envValue(env, name); !ok {
			t.Errorf("%s must survive (floor + allowlist), got env=%v", name, env)
		}
	}
	for _, name := range []string{"DINGTALK_CHANNEL_TOKEN", "MCP_SERVER_KEY", "COMPANY_INTERNAL_HANDLE"} {
		if value, ok := envValue(env, name); ok {
			t.Errorf("%s leaked to the child with value %q", name, value)
		}
	}
	for _, entry := range env {
		if !strings.Contains(entry, "=") {
			t.Errorf("malformed entry %q reached the child", entry)
		}
	}
}

// TestChildEnvFloorCarriesNoCredentialNames keeps the floor honest: it is
// justified as "what a process needs to be a working process", so a credential
// ever appearing in it would quietly reopen the boundary.
func TestChildEnvFloorCarriesNoCredentialNames(t *testing.T) {
	for _, name := range childEnvFloor() {
		upper := strings.ToUpper(name)
		for _, marker := range []string{"TOKEN", "SECRET", "PASSWORD", "CREDENTIAL", "KEY"} {
			if strings.Contains(upper, marker) {
				t.Errorf("floor variable %q looks credential-shaped", name)
			}
		}
	}
	if _, ok := envValue(allowlistedChildEnv([]string{"HERMES_HOME=/tmp/x"}, nil), "HERMES_HOME"); !ok {
		t.Error("HERMES_HOME must stay in the floor: dropping it makes the child fall back to the real ~/.hermes")
	}
}

// TestChildEnvDefaultsToInheritance pins that the boundary is opt-in. Without
// an allowlist the adapter must behave exactly as before, or every existing
// deployment loses its environment on upgrade.
func TestChildEnvDefaultsToInheritance(t *testing.T) {
	t.Setenv("HERMES_TEST_INHERITED", "visible")

	hs := &hermesSessionConfig{}
	if env := hs.childEnv(); env != nil {
		t.Fatalf("no allowlist and no session env must inherit implicitly, got %d entries", len(env))
	}

	hs = &hermesSessionConfig{extraEnv: []string{"CC_STAND_TURN=abc"}}
	env := hs.childEnv()
	if value, ok := envValue(env, "HERMES_TEST_INHERITED"); !ok || value != "visible" {
		t.Errorf("session env must merge onto inheritance, HERMES_TEST_INHERITED=%q ok=%v", value, ok)
	}
	if value, _ := envValue(env, "CC_STAND_TURN"); value != "abc" {
		t.Errorf("session env missing from child env: %v", env)
	}
}

// TestChildEnvEmptyAllowlistStaysClosed is the fail-open regression: an operator
// who writes `env_allowlist: []` asked for a closed environment, and reading
// that as "not configured" would silently hand the model the whole shell. The
// switch is presence of the option, not the length of the list.
func TestChildEnvEmptyAllowlistStaysClosed(t *testing.T) {
	t.Setenv("HERMES_TEST_SECRET", "leak-me")
	dir := t.TempDir()
	bin := writeFakeHermes(t, dir)

	for name, raw := range map[string]any{
		"[]any":     []any{},
		"[]string":  []string{},
		"nil value": nil, // `env_allowlist:` with nothing after it
	} {
		agent, err := New(map[string]any{"work_dir": dir, "hermes_bin": bin, "env_allowlist": raw})
		if err != nil {
			t.Fatalf("%s: New: %v", name, err)
		}
		hermesAgent := agent.(*Agent)
		if !hermesAgent.envAllowlistSet {
			t.Errorf("%s: envAllowlistSet = false, an explicitly empty list is still configured", name)
		}
		hs := &hermesSessionConfig{envAllowlist: hermesAgent.envAllowlist, envAllowlistSet: hermesAgent.envAllowlistSet}
		env := hs.childEnv()
		if env == nil {
			t.Fatalf("%s: childEnv() = nil (inherit), want floor-only", name)
		}
		if value, ok := envValue(env, "HERMES_TEST_SECRET"); ok {
			t.Errorf("%s: unnamed variable leaked with value %q", name, value)
		}
		if _, ok := envValue(env, "PATH"); !ok {
			t.Errorf("%s: floor is missing PATH, the child cannot run its tools: %v", name, env)
		}
	}

	// Absent from the options map, by contrast, must still inherit: this is what
	// keeps existing deployments from losing their environment on upgrade.
	agent, err := New(map[string]any{"work_dir": dir, "hermes_bin": bin})
	if err != nil {
		t.Fatalf("New without the option: %v", err)
	}
	if agent.(*Agent).envAllowlistSet {
		t.Error("envAllowlistSet = true without the option configured")
	}
}

// TestChildEnvOverridesReplaceInheritedValues covers options.env. An allowlist
// can only keep or drop what the parent already exported, so it cannot point a
// yolo child's HOME at a throwaway directory — overrides are that channel, and
// they must win over the inherited value while still yielding to session env.
func TestChildEnvOverridesReplaceInheritedValues(t *testing.T) {
	t.Setenv("HOME", "/real/home")
	t.Setenv("HERMES_TEST_SECRET", "leak-me")

	hs := &hermesSessionConfig{
		envAllowlist:    []string{},
		envAllowlistSet: true,
		envOverrides:    []string{"HOME=/tmp/jail"},
		extraEnv:        []string{"CC_STAND_PROXY_SUBSCRIPTION=sub_a"},
	}
	env := hs.childEnv()
	if value, _ := envValue(env, "HOME"); value != "/tmp/jail" {
		t.Errorf("HOME = %q, want the override to replace the inherited value", value)
	}
	if count := strings.Count(strings.Join(env, "\n"), "HOME="); count != 1 {
		t.Errorf("HOME appears %d times, the override must replace rather than append: %v", count, env)
	}
	if value, _ := envValue(env, "CC_STAND_PROXY_SUBSCRIPTION"); value != "sub_a" {
		t.Errorf("session env dropped: %v", env)
	}
	if value, ok := envValue(env, "HERMES_TEST_SECRET"); ok {
		t.Errorf("unnamed variable leaked with value %q", value)
	}

	// Overrides also apply without an allowlist: they are explicit values, not a
	// filter, and an operator setting one has named it by definition.
	inheriting := &hermesSessionConfig{envOverrides: []string{"HOME=/tmp/jail"}}
	env = inheriting.childEnv()
	if value, _ := envValue(env, "HOME"); value != "/tmp/jail" {
		t.Errorf("HOME = %q, want the override applied on top of inheritance", value)
	}
	if value, _ := envValue(env, "HERMES_TEST_SECRET"); value != "leak-me" {
		t.Errorf("inheritance must be intact without an allowlist, HERMES_TEST_SECRET=%q", value)
	}
}

// TestNewParsesEnvOverrides covers the YAML shapes options.env arrives in and
// the stringification that makes `env: {PORT: 8080}` behave as it reads.
func TestNewParsesEnvOverrides(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeHermes(t, dir)

	for name, raw := range map[string]any{
		"map[string]any":    map[string]any{"HOME": "/tmp/jail", "PORT": 8080, " SPACED ": "trimmed", "BAD=NAME": "dropped"},
		"map[string]string": map[string]string{"HOME": "/tmp/jail", "PORT": "8080", "SPACED": "trimmed"},
	} {
		agent, err := New(map[string]any{"work_dir": dir, "hermes_bin": bin, "env": raw})
		if err != nil {
			t.Fatalf("%s: New: %v", name, err)
		}
		got := agent.(*Agent).envOverrides
		want := []string{"HOME=/tmp/jail", "PORT=8080", "SPACED=trimmed"}
		if len(got) != len(want) {
			t.Fatalf("%s: envOverrides = %v, want %v", name, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("%s: envOverrides = %v, want %v (sorted, unusable names dropped)", name, got, want)
			}
		}
	}
}

// TestChildEnvAllowlistKeepsSessionEnv covers the one thing the allowlist must
// never filter: bridge's per-turn CC_STAND_* capability values are generated by
// the harness, not inherited from a shell, and the Turn protocol does not work
// without them.
func TestChildEnvAllowlistKeepsSessionEnv(t *testing.T) {
	t.Setenv("HERMES_TEST_SECRET", "leak-me")
	t.Setenv("HERMES_TEST_ALLOWED", "keep-me")

	hs := &hermesSessionConfig{
		extraEnv:     []string{"CC_STAND_PROXY_SUBSCRIPTION=sub_a"},
		envAllowlist: []string{"HERMES_TEST_ALLOWED"},
	}
	env := hs.childEnv()

	if value, _ := envValue(env, "CC_STAND_PROXY_SUBSCRIPTION"); value != "sub_a" {
		t.Errorf("session env dropped by the allowlist: %v", env)
	}
	if value, _ := envValue(env, "HERMES_TEST_ALLOWED"); value != "keep-me" {
		t.Errorf("allowlisted variable missing: %v", env)
	}
	if value, ok := envValue(env, "HERMES_TEST_SECRET"); ok {
		t.Errorf("unnamed variable leaked with value %q", value)
	}
}

// TestNewParsesEnvAllowlist covers both YAML decode shapes: a generic decode
// yields []any, programmatic construction yields []string.
func TestNewParsesEnvAllowlist(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeHermes(t, dir)

	for name, raw := range map[string]any{
		"[]any":    []any{"KEY_A", 42, "KEY_B"},
		"[]string": []string{"KEY_A", "KEY_B"},
	} {
		agent, err := New(map[string]any{"work_dir": dir, "hermes_bin": bin, "env_allowlist": raw})
		if err != nil {
			t.Fatalf("%s: New: %v", name, err)
		}
		got := agent.(*Agent).envAllowlist
		if len(got) != 2 || got[0] != "KEY_A" || got[1] != "KEY_B" {
			t.Errorf("%s: envAllowlist = %v, want [KEY_A KEY_B]", name, got)
		}
	}
}

func TestEnvNameKeyIsCaseInsensitiveOnWindowsOnly(t *testing.T) {
	same := envNameKey("Path") == envNameKey("PATH")
	if runtime.GOOS == "windows" && !same {
		t.Error("Windows environment names are case-insensitive")
	}
	if runtime.GOOS != "windows" && same {
		t.Error("POSIX environment names are case-sensitive")
	}
}

// TestSend_AllowlistReachesTheChildProcess is the end-to-end half: the builder
// being right is worthless if Send does not use it. The fake hermes dumps its
// own environment, so this asserts what the OS actually handed the child.
func TestSend_AllowlistReachesTheChildProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake hermes CLI is a POSIX shell script; the builder itself is covered portably above")
	}
	workDir := t.TempDir()
	binPath := writeFakeHermes(t, workDir)
	envFile := workDir + "/child-env.txt"
	t.Setenv("HERMES_ENV_FILE", envFile)
	t.Setenv("HERMES_TEST_SECRET", "leak-me")

	hs, err := newHermesSession(nil, hermesSessionConfig{
		binPath: binPath, workDir: workDir,
		// HERMES_ENV_FILE has to be allowlisted for the probe to know where to
		// write; HERMES_TEST_SECRET deliberately is not.
		envAllowlist: []string{"HERMES_ENV_FILE"},
	})
	if err != nil {
		t.Fatalf("newHermesSession: %v", err)
	}
	defer hs.Close()

	if err := hs.Send("hello", nil, nil); err != nil {
		t.Fatalf("Send: %v", err)
	}
	waitForResult(t, hs)

	dumped, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("read child env dump: %v", err)
	}
	if strings.Contains(string(dumped), "HERMES_TEST_SECRET") {
		t.Error("child process inherited a variable that was not allowlisted")
	}
	if !strings.Contains(string(dumped), "HERMES_ENV_FILE=") {
		t.Errorf("child env dump looks empty or unrelated:\n%s", dumped)
	}
}
