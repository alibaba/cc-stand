package bridge

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// OS-level isolation for the hermes L2 replay.
//
// Why this exists: the replay's other layers — an isolated HERMES_HOME, the
// adapter's env allowlist, a throwaway HOME — are mitigation, not a boundary. A
// yolo child runs at the developer's uid, so an absolute path still reaches
// ~/.ssh, ~/.aws, the git credential store, or the real ~/.hermes with its MCP
// server and DingTalk channel token. hostPrivateDataFindings can only spot known
// shapes in a record after the fact, and a denylist bounds nothing — the same
// structural reason agent/hermes/env.go replaced its env denylist with an
// allowlist.
//
// What this adds: a Darwin seatbelt profile that makes the developer's home
// subtree unreadable AND unwritable to the child, with allow-backs named
// explicitly (the hermes install itself, plus any fixture directory that happens
// to live under home). Deny-the-subtree-then-allow-back is allowlist-shaped
// inside home: a private file nobody thought to name is unreachable too, which
// is exactly what the marker list cannot promise.
//
// Scope, stated so it is not read as more than it is:
//
//   - the boundary covers the HOME SUBTREE only. `(allow default)` stays, so
//     /etc, /var, /opt and other volumes remain readable. Deny-default breaks a
//     bundled Python interpreter for no gain against the threat this addresses
//     (the developer's own credentials, which live under home).
//   - network egress is NOT bounded. hermes cannot reach a provider without it,
//     so the profile leaves it alone; "出网未阻断" remains true.
//   - it is not a uid boundary. Same uid, so the kernel sandbox is the only thing
//     enforcing this, and whatever the profile allows has no second gate behind
//     it. A throwaway user or a container is still the stronger form.
//
// Fail-closed: when no sandbox is available the replay SKIPS rather than
// producing a record that looks equally strong.
// CC_STAND_HERMES_REPLAY_NO_SANDBOX=1 is the explicit opt-out, and it stamps
// isolation.os_sandbox="none" into the record so the evidence says which kind of
// run produced it.
const (
	hermesSandboxModeSeatbelt = "seatbelt-home-deny"
	hermesSandboxModeNone     = "none"
)

// hermesSandboxOptOutEnv names the opt-out. Presence of the value "1" is the
// switch, and it is deliberately not the default: a missing sandbox must cost a
// skip, not silently downgrade the evidence.
const hermesSandboxOptOutEnv = "CC_STAND_HERMES_REPLAY_NO_SANDBOX"

// hermesReplaySandbox is the resolved boundary for one replay run.
type hermesReplaySandbox struct {
	Mode string
	// HermesBin is what options.hermes_bin must point at: the sandbox wrapper
	// when sandboxed, the real binary otherwise. Callers never branch on Mode.
	HermesBin  string
	DeniedRoot string
	AllowBack  []string
}

// facts is the isolation block persisted with the record. It exists so a
// reviewer reads the boundary off the evidence instead of off prose in a doc
// that may describe a different run.
func (s hermesReplaySandbox) facts() map[string]any {
	facts := map[string]any{"os_sandbox": s.Mode}
	if s.Mode == hermesSandboxModeNone {
		return facts
	}
	facts["denied_root_kind"] = "user_home"
	facts["denied_operations"] = []string{"file-read*", "file-write*"}
	facts["allow_back_count"] = len(s.AllowBack)
	// Named rather than implied: a record that says "sandboxed" while egress was
	// open would overstate the boundary.
	facts["network_egress_bounded"] = false
	facts["uid_boundary"] = false
	return facts
}

// hermesSandboxProfile renders the seatbelt policy.
//
// Pure, because the two rules it rests on are easy to get silently wrong in ways
// that still produce a green run:
//
//   - ORDER: seatbelt applies the LAST matching rule, so every allow-back must be
//     emitted after the deny. Flipped, the deny wins and the hermes install itself
//     becomes unreadable; asserted by
//     TestHermesSandboxProfileDeniesHomeAndAllowsBack.
//   - RESOLVED PATHS: the kernel matches the symlink-resolved path, so every path
//     handed in must already be resolved. Measured: a profile built from
//     t.TempDir()'s /var/folders/... denies nothing, because the kernel sees
//     /private/var/folders/... — a boundary that silently enforces nothing.
//     Resolution is the caller's job (this function must not touch the
//     filesystem); TestHermesSandboxProfileIsEnforcedByKernel asserts both halves,
//     including that the unresolved form really does fail to bind.
func hermesSandboxProfile(deniedRoot string, allowBack []string) (string, error) {
	deniedRoot = strings.TrimSpace(deniedRoot)
	if deniedRoot == "" || !filepath.IsAbs(deniedRoot) {
		return "", fmt.Errorf("hermes sandbox denied root must be an absolute path, got %q", deniedRoot)
	}
	var policy strings.Builder
	policy.WriteString("(version 1)\n(allow default)\n")
	fmt.Fprintf(&policy, "(deny file-read* (subpath %q))\n", deniedRoot)
	fmt.Fprintf(&policy, "(deny file-write* (subpath %q))\n", deniedRoot)
	for _, path := range allowBack {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		if !filepath.IsAbs(path) {
			return "", fmt.Errorf("hermes sandbox allow-back must be an absolute path, got %q", path)
		}
		// Paths outside the denied root are dropped rather than emitted: nothing
		// out there is denied to begin with, so allowing it back is a no-op that
		// would make the policy read wider than what it enforces. Callers pass
		// fixture directories without knowing whether TMPDIR landed under home.
		if !pathWithinDir(deniedRoot, path) {
			continue
		}
		fmt.Fprintf(&policy, "(allow file-read* (subpath %q))\n", path)
		fmt.Fprintf(&policy, "(allow file-write* (subpath %q))\n", path)
	}
	return policy.String(), nil
}

// pathWithinDir reports whether candidate is dir itself or below it. Textual on
// purpose: the caller has already resolved symlinks where it matters, and this
// must not touch the filesystem for the pure profile test.
func pathWithinDir(dir, candidate string) bool {
	dir = filepath.Clean(dir)
	candidate = filepath.Clean(candidate)
	if candidate == dir {
		return true
	}
	return strings.HasPrefix(candidate, dir+string(os.PathSeparator))
}

// newHermesReplaySandbox builds the wrapper the replay hands to
// options.hermes_bin, and proves the boundary before any model runs. Proving it
// first matters: a profile that failed to bind produces a perfectly green replay
// whose isolation claim is false.
func newHermesReplaySandbox(t *testing.T, root, hermesPath string, env hermesReplayEnv, extraAllowBack ...string) hermesReplaySandbox {
	t.Helper()
	if os.Getenv(hermesSandboxOptOutEnv) == "1" {
		t.Logf("%s=1: hermes replay runs with NO OS sandbox; the record is stamped os_sandbox=%q and the "+
			"host-private-data gate is the only remaining check", hermesSandboxOptOutEnv, hermesSandboxModeNone)
		return hermesReplaySandbox{Mode: hermesSandboxModeNone, HermesBin: hermesPath}
	}
	if runtime.GOOS != "darwin" {
		t.Skipf("hermes L2 needs the Darwin seatbelt sandbox to bound host file access; "+
			"set %s=1 to record an explicitly unsandboxed run", hermesSandboxOptOutEnv)
	}
	sandboxExec, err := exec.LookPath("sandbox-exec")
	if err != nil {
		t.Skipf("hermes L2 needs sandbox-exec: %v; set %s=1 to record an explicitly unsandboxed run",
			err, hermesSandboxOptOutEnv)
	}
	if strings.TrimSpace(env.UserHome) == "" {
		t.Fatal("hermes sandbox needs the real home directory to deny; hermesReplayEnv.UserHome is empty")
	}
	resolvedHermes, err := filepath.EvalSymlinks(hermesPath)
	if err != nil {
		t.Fatalf("resolve hermes binary %s: %v", hermesPath, err)
	}
	// Every path in the policy is resolved, because the kernel matches resolved
	// paths: a deny written against an unresolved path enforces nothing at all
	// (measured with /var/folders vs /private/var/folders). The probes below still
	// go through the UNRESOLVED path on purpose, which is how a run proves the deny
	// holds however the child spells it.
	// Strict for the denied root specifically: resolveSandboxPath below falls back
	// to the input on error, which is harmless for an allow-back and fail-OPEN here
	// — an unresolved deny is a policy that denies nothing.
	deniedRoot, err := filepath.EvalSymlinks(env.UserHome)
	if err != nil {
		t.Fatalf("resolve home directory %s for the sandbox deny rule: %v", env.UserHome, err)
	}

	// Allow-backs, in the order they matter. The install root is derived rather
	// than hardcoded: hermes ships as a bundle under the developer's home on this
	// machine, and denying it would deny the very binary under test.
	allowBack := []string{
		hermesInstallRootUnderHome(deniedRoot, resolveSandboxPath(t, hermesPath)),
		hermesInstallRootUnderHome(deniedRoot, resolvedHermes),
		// Fixture directories. Normally in /var/folders and therefore dropped by
		// the builder, but a TMPDIR under home must not turn into a mystery
		// failure inside the model's turn.
		resolveSandboxPath(t, root), resolveSandboxPath(t, env.Home), resolveSandboxPath(t, env.HomeJail),
	}
	for _, extra := range extraAllowBack {
		allowBack = append(allowBack, resolveSandboxPath(t, extra))
	}

	policy, err := hermesSandboxProfile(deniedRoot, allowBack)
	if err != nil {
		t.Fatalf("build hermes sandbox profile: %v", err)
	}
	profilePath := filepath.Join(root, "hermes-l2.sb")
	if err := os.WriteFile(profilePath, []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(root, "hermes-sandboxed")
	script := fmt.Sprintf("#!/bin/sh\nexec %q -f %q %q \"$@\"\n", sandboxExec, profilePath, resolvedHermes)
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	sandbox := hermesReplaySandbox{
		Mode: hermesSandboxModeSeatbelt, HermesBin: wrapper,
		DeniedRoot: deniedRoot, AllowBack: effectiveAllowBack(deniedRoot, allowBack),
	}
	assertHermesSandboxBinds(t, sandbox, sandboxExec, profilePath, root, env)
	return sandbox
}

// resolveSandboxPath resolves symlinks for a path that goes into the policy.
// Empty stays empty (the builder drops it), and a path that does not exist yet is
// returned as-is: an allow-back for a directory the fixture has not created is a
// no-op either way, whereas failing here would take down a replay for a path
// nothing reads.
func resolveSandboxPath(t *testing.T, path string) string {
	t.Helper()
	if strings.TrimSpace(path) == "" {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return path
	}
	return resolved
}

// effectiveAllowBack is what the profile actually emitted, so the recorded count
// describes the policy rather than the caller's wish list.
func effectiveAllowBack(deniedRoot string, allowBack []string) []string {
	var kept []string
	for _, path := range allowBack {
		if path = strings.TrimSpace(path); path == "" {
			continue
		}
		if !pathWithinDir(deniedRoot, path) {
			continue
		}
		kept = append(kept, path)
	}
	return kept
}

// hermesInstallRootUnderHome returns the top-level directory under home that
// contains the binary, or "" when the binary lives elsewhere. Returning the top
// segment (~/.hermes-bundle) rather than the binary's own directory is
// deliberate: a bundled interpreter reads siblings of its wrapper, and a
// too-narrow allow-back fails as a confusing Python traceback inside a model
// turn rather than as a boundary error.
func hermesInstallRootUnderHome(userHome, binary string) string {
	if strings.TrimSpace(userHome) == "" || strings.TrimSpace(binary) == "" {
		return ""
	}
	if !pathWithinDir(userHome, binary) {
		return ""
	}
	rel, err := filepath.Rel(filepath.Clean(userHome), filepath.Clean(binary))
	if err != nil {
		return ""
	}
	segments := strings.Split(rel, string(os.PathSeparator))
	// "." means the binary path IS the home directory. Allowing that back would
	// re-permit the entire home and quietly cancel the deny, so it is refused
	// rather than passed through — the caller has bigger problems than a missing
	// allow-back.
	if len(segments) == 0 || segments[0] == "" || segments[0] == "." || segments[0] == ".." {
		return ""
	}
	return filepath.Join(filepath.Clean(userHome), segments[0])
}

// assertHermesSandboxBinds proves four things before a model runs, because each
// one failing silently would publish a false isolation claim:
//
//  1. the probe target exists and is readable OUTSIDE the sandbox — otherwise
//     step 2 passes for the boring reason that the file is missing;
//  2. the same read is refused INSIDE the sandbox (kernel denial, not a missing
//     file);
//  3. a write into the developer's home is refused and leaves nothing behind;
//  4. hermes itself still runs under the profile, and the allow-backs work —
//     otherwise the replay dies mid-turn for a reason that says nothing about
//     model behaviour.
//
// The probe target is the real ~/.hermes/config.yaml: the file whose MCP server
// and channel token are precisely what must be unreachable. Its contents are
// never captured or printed — only the exit status is inspected.
func assertHermesSandboxBinds(t *testing.T, sandbox hermesReplaySandbox, sandboxExec, profilePath, root string, env hermesReplayEnv) {
	t.Helper()
	probe := filepath.Join(env.UserHome, ".hermes", "config.yaml")
	if _, err := os.Stat(probe); err != nil {
		t.Fatalf("sandbox preflight needs a readable host-private probe target: %v", err)
	}
	denied := exec.Command(sandboxExec, "-f", profilePath, "/bin/cat", probe)
	denied.Dir = root
	// Output is discarded, not logged: on an unexpected success it holds the
	// developer's MCP configuration and channel token.
	denied.Stdout, denied.Stderr = nil, nil
	if err := denied.Run(); err == nil {
		t.Fatalf("hermes sandbox profile %s did not deny reading %s; the isolation claim would be false",
			profilePath, probe)
	}

	writeProbe := filepath.Join(env.UserHome, ".cc-stand-hermes-l2-write-probe")
	write := exec.Command(sandboxExec, "-f", profilePath, "/bin/sh", "-c", fmt.Sprintf("printf x > %q", writeProbe))
	write.Dir = root
	if err := write.Run(); err == nil {
		_ = os.Remove(writeProbe)
		t.Fatalf("hermes sandbox profile %s did not deny writing into %s", profilePath, env.UserHome)
	}
	if _, err := os.Stat(writeProbe); err == nil {
		_ = os.Remove(writeProbe)
		t.Fatalf("hermes sandbox write probe left %s behind: the write reached the host home", writeProbe)
	}

	version := exec.Command(sandbox.HermesBin, "--version")
	// Outside home on purpose: a cwd under the denied root makes getcwd fail for
	// every child, which looks like a broken hermes rather than a policy effect.
	version.Dir = root
	if output, err := version.CombinedOutput(); err != nil {
		t.Fatalf("hermes does not run under the sandbox profile: %v\n%s", err, output)
	}

	// The isolated HERMES_HOME must stay readable. Usually trivial (it is in
	// /var/folders), which is the point: if TMPDIR sits under home this fails here
	// instead of inside a model turn.
	isolatedProbe := filepath.Join(env.Home, "config.yaml")
	readable := exec.Command(sandboxExec, "-f", profilePath, "/bin/sh", "-c", fmt.Sprintf("test -r %q", isolatedProbe))
	readable.Dir = root
	if err := readable.Run(); err != nil {
		t.Fatalf("isolated HERMES_HOME %s is not readable under the sandbox profile: %v", env.Home, err)
	}
	for _, allowed := range sandbox.AllowBack {
		check := exec.Command(sandboxExec, "-f", profilePath, "/bin/sh", "-c", fmt.Sprintf("test -r %q", allowed))
		check.Dir = root
		if err := check.Run(); err != nil {
			t.Fatalf("allow-back %s is not readable under the sandbox profile: %v", allowed, err)
		}
	}
}

// TestHermesResumeProbeRecordsTargetsWithoutLeakingPrompts runs in CI, unlike
// the cross-turn replay whose verdict depends on this probe. A probe that was
// never shown to read the right argv slot is not evidence — a silently broken
// one logs empty targets forever, which reads as "the chain never happened" and
// would send a reviewer chasing the adapter instead of the harness.
//
// It also pins the containment rule: the log holds resume ids and nothing else,
// because argv carries the prompt and prompts carry message content.
func TestHermesResumeProbeRecordsTargetsWithoutLeakingPrompts(t *testing.T) {
	root := t.TempDir()
	argvDump := filepath.Join(root, "argv.txt")
	// Stands in for hermes (or, in a sandboxed run, for the seatbelt wrapper):
	// records the argv it was handed so the probe is shown to forward it intact.
	fake := filepath.Join(root, "fake-hermes")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" >> %q\nexit 0\n", argvDump)
	if err := os.WriteFile(fake, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	sandbox := hermesReplaySandbox{Mode: hermesSandboxModeNone, HermesBin: fake}
	targets := installHermesResumeProbe(t, root, &sandbox)
	if sandbox.HermesBin == fake {
		t.Fatal("installHermesResumeProbe must repoint HermesBin at the probe")
	}
	if got := targets(); got != nil {
		t.Fatalf("targets before any run = %v, want nil", got)
	}

	const prompt = "请记住这个校验码：NONCE-7F3A21"
	// Turn 1 starts cold, turn 2 resumes it — the two shapes the verdict has to
	// tell apart.
	for _, argv := range [][]string{
		{"-z", prompt, "--usage-file", "/tmp/u1.json"},
		{"-z", "再说一次那个校验码", "--usage-file", "/tmp/u2.json", "--resume", "sess-round-1", "--yolo"},
	} {
		if out, err := exec.Command(sandbox.HermesBin, argv...).CombinedOutput(); err != nil {
			t.Fatalf("probe run %v: %v (%s)", argv, err, out)
		}
	}

	if got, want := targets(), []string{"", "sess-round-1"}; !slices.Equal(got, want) {
		t.Fatalf("recorded resume targets = %v, want %v", got, want)
	}

	// argv must reach the real binary untouched, or the probe would be changing
	// the behaviour it claims to observe.
	forwarded, err := os.ReadFile(argvDump)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{prompt, "--resume", "sess-round-1", "--yolo", "/tmp/u2.json"} {
		if !strings.Contains(string(forwarded), want) {
			t.Fatalf("probe did not forward %q to the real binary: %s", want, forwarded)
		}
	}

	// The probe's own log must carry session ids only.
	logged, err := os.ReadFile(filepath.Join(root, "hermes-resume-targets.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(logged), prompt) || strings.Contains(string(logged), "校验码") {
		t.Fatalf("resume probe log leaked prompt text: %s", logged)
	}
}

// TestHermesSandboxProfileDeniesHomeAndAllowsBack covers the rendering rules the
// policy's correctness rests on. It runs in CI, unlike the replay itself: a
// profile builder that was never shown to emit a deny in the right order is not
// evidence either.
func TestHermesSandboxProfileDeniesHomeAndAllowsBack(t *testing.T) {
	home := "/Users/replay"
	policy, err := hermesSandboxProfile(home, []string{
		"/Users/replay/.hermes-bundle",
		"",                            // ignored rather than rendered as an empty subpath
		"/var/folders/xx/replay-root", // outside home: dropped, nothing there is denied
	})
	if err != nil {
		t.Fatalf("render profile: %v", err)
	}
	denyRead := fmt.Sprintf("(deny file-read* (subpath %q))", home)
	denyWrite := fmt.Sprintf("(deny file-write* (subpath %q))", home)
	allowRead := fmt.Sprintf("(allow file-read* (subpath %q))", "/Users/replay/.hermes-bundle")
	for _, want := range []string{"(allow default)", denyRead, denyWrite, allowRead} {
		if !strings.Contains(policy, want) {
			t.Fatalf("profile missing %s:\n%s", want, policy)
		}
	}
	// Seatbelt applies the last matching rule, so an allow-back emitted before
	// the deny would be overridden and the install would break; an allow-back
	// after it is what makes the deny survivable. Order is the contract.
	if strings.Index(policy, allowRead) < strings.Index(policy, denyRead) {
		t.Fatalf("allow-back must follow the deny or it is overridden:\n%s", policy)
	}
	if strings.Contains(policy, "/var/folders/xx/replay-root") {
		t.Fatalf("allow-back outside the denied root must not be emitted:\n%s", policy)
	}
	if strings.Contains(policy, `(subpath "")`) {
		t.Fatalf("empty allow-back must not render:\n%s", policy)
	}
	if _, err := hermesSandboxProfile("", nil); err == nil {
		t.Fatal("an empty denied root must be an error, not a profile that denies nothing")
	}
	if _, err := hermesSandboxProfile("relative/home", nil); err == nil {
		t.Fatal("a relative denied root must be an error")
	}
	if _, err := hermesSandboxProfile(home, []string{"relative/bundle"}); err == nil {
		t.Fatal("a relative allow-back must be an error")
	}
}

// TestHermesSandboxProfileIsEnforcedByKernel proves the rendered text actually
// binds, using a synthetic home instead of the developer's. Without this the
// only proof that the policy denies anything would be the opt-in replay, which
// never runs in CI — the same gap this CR rejected elsewhere.
func TestHermesSandboxProfileIsEnforcedByKernel(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("seatbelt profiles are Darwin-only")
	}
	sandboxExec, err := exec.LookPath("sandbox-exec")
	if err != nil {
		t.Skipf("sandbox-exec unavailable: %v", err)
	}
	rawHome := t.TempDir()
	fakeHome, err := filepath.EvalSymlinks(rawHome)
	if err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(fakeHome, ".ssh", "id_ed25519")
	if err := os.MkdirAll(filepath.Dir(secret), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte("SYNTHETIC-NOT-A-KEY\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	installRoot := filepath.Join(fakeHome, ".hermes-bundle")
	installed := filepath.Join(installRoot, "marker")
	if err := os.MkdirAll(installRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installed, []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	policy, err := hermesSandboxProfile(fakeHome, []string{installRoot})
	if err != nil {
		t.Fatal(err)
	}
	profilePath := filepath.Join(t.TempDir(), "probe.sb")
	if err := os.WriteFile(profilePath, []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Dir(profilePath)

	run := func(args ...string) error {
		cmd := exec.Command(sandboxExec, append([]string{"-f", profilePath}, args...)...)
		cmd.Dir = outside
		return cmd.Run()
	}
	// Readable outside the sandbox first, so a denial below cannot be the file
	// simply being absent.
	if _, err := os.ReadFile(secret); err != nil {
		t.Fatalf("synthetic secret unreadable before sandboxing: %v", err)
	}
	if err := run("/bin/sh", "-c", fmt.Sprintf("cat %q >/dev/null", secret)); err == nil {
		t.Fatalf("profile did not deny reading %s", secret)
	}
	if err := run("/bin/sh", "-c", fmt.Sprintf("printf x > %q", filepath.Join(fakeHome, "written"))); err == nil {
		t.Fatalf("profile did not deny writing into %s", fakeHome)
	}
	if _, err := os.Stat(filepath.Join(fakeHome, "written")); err == nil {
		t.Fatal("denied write still created a file")
	}
	if err := run("/bin/sh", "-c", fmt.Sprintf("cat %q >/dev/null", installed)); err != nil {
		t.Fatalf("allow-back %s must stay readable under the profile: %v", installRoot, err)
	}
	// The deny must also hold when the child spells the path the unresolved way,
	// which is how the replay's own probes reach it.
	if rawHome != fakeHome {
		rawSecret := filepath.Join(rawHome, ".ssh", "id_ed25519")
		if err := run("/bin/sh", "-c", fmt.Sprintf("cat %q >/dev/null", rawSecret)); err == nil {
			t.Fatalf("profile did not deny reading %s through its unresolved path", rawSecret)
		}
	}

	// And the trap in the other direction, asserted rather than described: a policy
	// built from the UNRESOLVED root enforces nothing, because the kernel matches
	// resolved paths. This is how the first version of this file was wrong, and it
	// would have produced an entirely green replay whose isolation claim was false.
	// Keeping it here means newHermesReplaySandbox's EvalSymlinks cannot be
	// "simplified" away later without a red test.
	if rawHome == fakeHome {
		t.Skip("TMPDIR is not behind a symlink on this machine, so the unresolved-path trap cannot be exercised")
	}
	unresolvedPolicy, err := hermesSandboxProfile(rawHome, []string{installRoot})
	if err != nil {
		t.Fatal(err)
	}
	unresolvedPath := filepath.Join(t.TempDir(), "unresolved.sb")
	if err := os.WriteFile(unresolvedPath, []byte(unresolvedPolicy), 0o600); err != nil {
		t.Fatal(err)
	}
	unresolved := exec.Command(sandboxExec, "-f", unresolvedPath, "/bin/sh", "-c", fmt.Sprintf("cat %q >/dev/null", secret))
	unresolved.Dir = outside
	if err := unresolved.Run(); err != nil {
		t.Fatalf("expected an unresolved deny root to enforce nothing (that is why the caller resolves), got: %v", err)
	}
}

// TestHermesInstallRootUnderHomeDerivesTheBundle covers the allow-back
// derivation, including the case that must NOT produce one: a hermes installed
// outside home needs no hole in the policy.
func TestHermesInstallRootUnderHomeDerivesTheBundle(t *testing.T) {
	home := "/Users/replay"
	for _, tc := range []struct {
		name   string
		binary string
		want   string
	}{
		{"bundle under home", "/Users/replay/.hermes-bundle/wrapper/hermes", "/Users/replay/.hermes-bundle"},
		{"directly under home", "/Users/replay/hermes", "/Users/replay/hermes"},
		{"outside home", "/opt/homebrew/bin/hermes", ""},
		{"home itself", "/Users/replay", ""},
		{"sibling prefix is not inside", "/Users/replay-other/bin/hermes", ""},
		{"empty binary", "", ""},
	} {
		if got := hermesInstallRootUnderHome(home, tc.binary); got != tc.want {
			t.Errorf("%s: hermesInstallRootUnderHome(%q) = %q, want %q", tc.name, tc.binary, got, tc.want)
		}
	}
	if got := hermesInstallRootUnderHome("", "/Users/replay/.hermes-bundle/wrapper/hermes"); got != "" {
		t.Errorf("no home means no allow-back, got %q", got)
	}
}

// TestHermesReplaySandboxFactsDescribeTheRun keeps the recorded isolation block
// honest: an unsandboxed run must not be able to publish the sandboxed shape,
// and a sandboxed one must state the two properties it does NOT provide.
func TestHermesReplaySandboxFactsDescribeTheRun(t *testing.T) {
	none := hermesReplaySandbox{Mode: hermesSandboxModeNone, HermesBin: "/usr/local/bin/hermes"}.facts()
	if none["os_sandbox"] != hermesSandboxModeNone {
		t.Fatalf("unsandboxed facts = %#v", none)
	}
	if _, ok := none["denied_root_kind"]; ok {
		t.Fatalf("unsandboxed facts must not describe a denied root: %#v", none)
	}
	sandboxed := hermesReplaySandbox{
		Mode: hermesSandboxModeSeatbelt, DeniedRoot: "/Users/replay",
		AllowBack: []string{"/Users/replay/.hermes-bundle"},
	}.facts()
	if sandboxed["os_sandbox"] != hermesSandboxModeSeatbelt || sandboxed["denied_root_kind"] != "user_home" {
		t.Fatalf("sandboxed facts = %#v", sandboxed)
	}
	if sandboxed["network_egress_bounded"] != false || sandboxed["uid_boundary"] != false {
		t.Fatalf("the record must state what the sandbox does not bound: %#v", sandboxed)
	}
	if sandboxed["allow_back_count"] != 1 {
		t.Fatalf("allow_back_count must describe the emitted policy: %#v", sandboxed)
	}
	// The denied root is a host path, so it is described rather than published.
	for key, value := range sandboxed {
		if text, ok := value.(string); ok && strings.Contains(text, "/Users/replay") {
			t.Fatalf("isolation facts must not carry host paths: %s=%q", key, text)
		}
	}
}
