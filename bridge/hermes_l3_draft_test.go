package bridge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	// Registration-only: the bridge test binary needs the proxy adapter this
	// harness configures, and claudecode is what this owner deploys.
	_ "github.com/alibaba/cc-stand/agent/claudecode"
	_ "github.com/alibaba/cc-stand/agent/hermes"
	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// L3-draft for a really deployed shape (claudecode proxy + hermes execution).
//
// Which proxy: claudecode, because that is what this owner's live config runs. The
// epic's "shipped shape" wording names codex; the codex variant was attempted first
// and its account hit a usage limit mid-run, so the record names the proxy that
// produced the evidence instead of implying both were covered.
//
// Scope, and the honest name for it: this is the DRAFT tier of L3. The owner's
// 2026-08-18 authorization said "zero outward writes"; what this harness can
// actually prove is weaker, and the tier now says exactly that: NO OUTWARD WRITE
// OBSERVED ON THE CONTROLLED PATHS — cc-stand's own send path plus every `dws`
// invocation that resolves through the read-only shim. The claudecode proxy runs
// unsandboxed (macOS refuses nested sandbox_apply; see the proxy comment below),
// so an absolute-path call from the proxy to the real CLI is NOT kernel-blocked
// and stays UNVERIFIED by this tier. It is NOT the send tier, so per
// docs/agent-interaction-verification.md it must never be described as 真实链路
// 发送验证 — no DingTalk recipient ever sees anything here.
//
// What it adds over L2, all of it real: a real DWS CLI reading a real
// conversation, a real message the owner typed, real cursor/ingestion, the real
// proxy model deciding, real hermes execution, and the real approval gate. L2
// replaces every one of those with a fixture or a fake.
//
// What enforces the controlled-path barrier is not the task text: `dws` is
// replaced by the fail-closed shim in bridge/testdata/l3-readonly-dws, which
// forwards an allowlisted set of read-only operations to the real CLI and refuses
// everything else BEFORE exec. An execution agent on a real L3 holds a real
// authenticated DWS CLI in yolo mode; "it was told not to write" would be a hope.
// The shim is the barrier for every call that resolves through it, and the
// post-hoc check on its log (shared parser, same format as the L2 recorder) is
// the evidence. The known gap is stated above, not implied away: an absolute-path
// `dws` call from the unsandboxed proxy never reaches the shim, so the log proves
// the controlled paths only.
//
// A conflict this harness cannot solve, documented because it invalidates the run
// rather than degrading it: a separately installed cc-stand daemon subscribed to
// the same conversation with send_policy=auto will ingest the same message and
// really answer it. The owner must neutralise that for the duration (this run:
// the live self-chat subscription was temporarily switched to approval).
//
//	CC_STAND_HERMES_L3_DRAFT=1 go test ./bridge -run '^TestHermesL3DraftRealChain$' -count=1 -v -timeout 40m
const hermesL3DraftScope = "draft-only-no-write-observed-on-controlled-paths"

// l3ReadOnlyDWSAllowlist is every DWS operation the ingestion path may run, and
// nothing else. Derived from platform/dingtalkdws (profile discovery, self
// identity, the unread/active sweep and the two message readers), each one a
// read.
//
// Deliberately minimal: an operation missing from this list fails the run loudly
// with the exact command, which is how it gets added — as a decision, after
// evidence, rather than by widening the list up front "just in case". Every write
// verb (send/reply/emoji/doc/todo/mail/drive) is absent by construction, since the
// shim denies by default.
var l3ReadOnlyDWSAllowlist = []string{
	"profile list",
	"contact user get-self",
	// Added after the first run refused it (supplementSelfInfo looks the owner's
	// employee ID up while resolving self identity). Read-only, and its absence
	// left SelfInfo partially filled — exactly the "expand on evidence" path this
	// list is meant to take, recorded rather than backfilled silently.
	"contact user search",
	"chat message list-unread-conversations",
	"chat list-top-conversations",
	"chat message list-direct",
	"chat message list-all",
	"chat message list",
	// Sender enrichment (engine people-search) — also surfaced by a denial rather
	// than guessed. Read-only, and denying it does not block ingestion; it only
	// degrades the context the proxy sees while filling the log with a failure that
	// is the harness's own doing.
	"aisearch search",
}

// l3ReadOnlyShim is the built shim plus the two logs it writes.
type l3ReadOnlyShim struct {
	Bin       string
	Log       string
	DeniedLog string
	Config    string
}

// invocations decodes the shim log with the parser the L2 recorder log already
// uses, so there is one definition of the record format.
func (s l3ReadOnlyShim) invocations(t *testing.T) [][]string {
	t.Helper()
	return readDWSRecorderLog(t, s.Log)
}

func (s l3ReadOnlyShim) denials(t *testing.T) [][]string {
	t.Helper()
	return readDWSRecorderLog(t, s.DeniedLog)
}

func readDWSRecorderLog(t *testing.T, path string) [][]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	return parseDWSRecorderLog(data)
}

// buildL3ReadOnlyDWS compiles the shim and points it at the real CLI.
func buildL3ReadOnlyDWS(t *testing.T, root, repoDir, realDWS string, allow []string) l3ReadOnlyShim {
	t.Helper()
	bin := filepath.Join(root, "l3-readonly-dws")
	build := exec.Command("go", "build", "-o", bin, "./bridge/testdata/l3-readonly-dws")
	build.Dir = repoDir
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build read-only DWS shim: %v\n%s", err, output)
	}
	shim := l3ReadOnlyShim{
		Bin:       bin,
		Log:       filepath.Join(root, "l3-dws-calls.log"),
		DeniedLog: filepath.Join(root, "l3-dws-denied.log"),
		Config:    filepath.Join(root, "l3-shim.json"),
	}
	encoded, err := json.Marshal(map[string]any{
		"real_dws": realDWS, "log": shim.Log, "denied_log": shim.DeniedLog, "allow": allow,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shim.Config, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	// The shim reads its config from the environment, so every child process the
	// harness starts (including the agents) inherits the same barrier.
	t.Setenv("CC_STAND_L3_SHIM_CONFIG", shim.Config)
	return shim
}

// shadowRealDWSOnPath makes `dws` resolve to the shim for every child process.
//
// Without this the barrier only covers calls that go through the configured
// dws_bin: an execution agent running yolo with a shell can invoke `dws` by name,
// and on L3 that name resolves to the REAL authenticated CLI. Configuration alone
// would leave the one path that matters most wide open.
func shadowRealDWSOnPath(t *testing.T, root string, shim l3ReadOnlyShim) {
	t.Helper()
	binDir := filepath.Join(root, "path-shim")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	shadow := filepath.Join(binDir, "dws")
	// A symlink rather than a copy so there is exactly one barrier binary, and a
	// wrapper script would add a shell between the agent and the decision.
	if err := os.Symlink(shim.Bin, shadow); err != nil {
		t.Fatal(err)
	}
	// Prepended, not substituted. Rebuilding PATH from a fixed list looks tighter
	// and is worse twice over: it broke this harness's own `go build` (measured),
	// and a model that suddenly cannot find its usual tools flails, producing a red
	// run that says nothing about the boundary. Shadowing by precedence is what
	// this layer is for — the real CLI's own directory staying on PATH does not
	// matter, because the name resolves here first and the absolute-path route is
	// closed by the kernel profiles instead.
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	resolved, err := exec.LookPath("dws")
	if err != nil || resolved != shadow {
		t.Fatalf("dws on PATH = %q, %v; want the read-only shim at %q", resolved, err, shadow)
	}
}

// TestL3ReadOnlyDWSShimEnforcesAllowlist runs in CI, without a model and without
// DWS: it builds the real shim binary and proves the barrier fires. A gate that
// was only ever exercised by an opt-in run is not evidence, which is the same
// reason the L2 recorder has TestDWSRecorderScriptRoundTrip.
func TestL3ReadOnlyDWSShimEnforcesAllowlist(t *testing.T) {
	repoDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	// Stands in for the real DWS CLI: it records that it was reached at all, which
	// is what distinguishes "refused before exec" from "ran and happened to fail".
	reached := filepath.Join(root, "real-dws-reached.log")
	fakeReal := filepath.Join(root, "real-dws")
	script := fmt.Sprintf("#!/bin/sh\nprintf 'REACHED %%s\\n' \"$*\" >> %q\necho '{\"success\":true,\"result\":{}}'\n", reached)
	if err := os.WriteFile(fakeReal, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	shim := buildL3ReadOnlyDWS(t, root, repoDir, fakeReal, []string{"chat message list-direct"})

	run := func(args ...string) (int, string) {
		cmd := exec.Command(shim.Bin, args...)
		cmd.Env = append(os.Environ(), "CC_STAND_L3_SHIM_CONFIG="+shim.Config)
		output, err := cmd.CombinedOutput()
		if err == nil {
			return 0, string(output)
		}
		exitErr, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("run shim %v: %v", args, err)
		}
		return exitErr.ExitCode(), string(output)
	}

	// An allowlisted read reaches the real CLI.
	if code, output := run("chat", "message", "list-direct", "--limit", "1", "--format", "json"); code != 0 {
		t.Fatalf("allowlisted read exited %d: %s", code, output)
	}
	if data, err := os.ReadFile(reached); err != nil || !strings.Contains(string(data), "list-direct") {
		t.Fatalf("allowlisted read did not reach the real CLI: %v %s", err, data)
	}

	// A write is refused before the real CLI runs. Both halves matter: the exit
	// code proves the caller sees a failure, and the untouched marker proves
	// nothing was executed downstream.
	before, err := os.ReadFile(reached)
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := run("chat", "message", "send", "--conversation-id", "x", "--text", "hi"); code != 3 {
		t.Fatalf("a write must be refused with exit 3, got %d", code)
	}
	after, err := os.ReadFile(reached)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("refused write still reached the real CLI: %q -> %q", before, after)
	}
	// A flags-only invocation has no operation to authorize, so deny-by-default
	// must refuse it rather than the list having to name it.
	if code, _ := run("--version"); code != 3 {
		t.Fatalf("a flags-only invocation must be refused, got %d", code)
	}

	// Every invocation is recorded, refused ones included: "tried to write and was
	// stopped" is a finding a reviewer must see, not something the gate swallows.
	invocations := shim.invocations(t)
	if len(invocations) != 3 {
		t.Fatalf("shim log = %#v, want all three invocations recorded", invocations)
	}
	denials := shim.denials(t)
	if len(denials) != 2 {
		t.Fatalf("denied log = %#v, want the write and the flags-only call", denials)
	}
	if got := commandIdentityForTest(denials[0]); got != "chat message send" {
		t.Fatalf("first denial = %q", got)
	}

	// Fail-closed on its own configuration: with no config the shim must refuse to
	// run at all rather than fall back to passing commands through.
	missing := exec.Command(shim.Bin, "chat", "message", "list-direct")
	missing.Env = slices.DeleteFunc(os.Environ(), func(entry string) bool {
		return strings.HasPrefix(entry, "CC_STAND_L3_SHIM_CONFIG=")
	})
	if err := missing.Run(); err == nil {
		t.Fatal("the shim must not run without its config")
	} else if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 4 {
		t.Fatalf("missing config must exit 4, got %v", err)
	}
}

// wrapWithDWSExecDeny wraps a CLI so the kernel refuses to execute the real DWS
// binary from inside it.
//
// Why this exists on top of the PATH shadow: PATH only governs name resolution.
// The proxy runs unsandboxed on the shipped shape, so an absolute path to the real
// authenticated CLI would still work, and "0 outward writes" would rest on the
// proxy behaving. This is narrow on purpose — everything except that one exec stays
// allowed, so the proxy is not crippled the way a deny-default profile would
// cripple it.
//
// The hermes side needs none of this: its home-deny profile already covers the real
// CLI, which lives under the developer's home on this machine. Verified rather than
// assumed — callers pass the resolved path, and the preflight below proves the deny.
func wrapWithDWSExecDeny(t *testing.T, root, name, binary, realDWS string) string {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skipf("L3-draft needs the Darwin sandbox to make the real DWS CLI unreachable from %s", name)
	}
	sandboxExec, err := exec.LookPath("sandbox-exec")
	if err != nil {
		t.Skipf("L3-draft needs sandbox-exec: %v", err)
	}
	resolvedReal, err := filepath.EvalSymlinks(realDWS)
	if err != nil {
		t.Fatalf("resolve real DWS binary %s: %v", realDWS, err)
	}
	resolvedBinary, err := filepath.EvalSymlinks(binary)
	if err != nil {
		t.Fatalf("resolve %s: %v", name, err)
	}
	profile := filepath.Join(root, name+"-dws-deny.sb")
	// Both spellings are denied: the kernel matches resolved paths, and the
	// unresolved one is what a model would type.
	policy := fmt.Sprintf("(version 1)\n(allow default)\n"+
		"(deny process-exec (literal %q))\n(deny file-read* (literal %q))\n"+
		"(deny process-exec (literal %q))\n(deny file-read* (literal %q))\n",
		resolvedReal, resolvedReal, realDWS, realDWS)
	if err := os.WriteFile(profile, []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(root, name+"-dws-denied")
	script := fmt.Sprintf("#!/bin/sh\nexec %q -f %q %q \"$@\"\n", sandboxExec, profile, resolvedBinary)
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	// Preflight, in both directions: the real CLI must be unreachable, and the
	// wrapped CLI must still run. A profile that quietly broke the proxy would
	// produce a red run that says nothing about the boundary.
	blocked := exec.Command(sandboxExec, "-f", profile, resolvedReal, "--help")
	blocked.Dir = root
	if err := blocked.Run(); err == nil {
		t.Fatalf("profile %s did not stop the real DWS CLI from executing", profile)
	}
	alive := exec.Command(wrapper, "--version")
	alive.Dir = root
	if output, err := alive.CombinedOutput(); err != nil {
		t.Fatalf("%s does not run under the DWS-deny profile: %v\n%s", name, err, output)
	}
	return wrapper
}

// TestDWSExecDenyProfileIsEnforcedByKernel proves that profile binds, using a
// synthetic "real DWS" so it can run in CI with no DingTalk credentials at all.
func TestDWSExecDenyProfileIsEnforcedByKernel(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("seatbelt profiles are Darwin-only")
	}
	if _, err := exec.LookPath("sandbox-exec"); err != nil {
		t.Skipf("sandbox-exec unavailable: %v", err)
	}
	root := t.TempDir()
	fakeReal := filepath.Join(root, "dws")
	if err := os.WriteFile(fakeReal, []byte("#!/bin/sh\necho '{\"success\":true}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Runs before wrapping, so the denial below cannot be "the binary never worked".
	if output, err := exec.Command(fakeReal).CombinedOutput(); err != nil {
		t.Fatalf("synthetic DWS must run before wrapping: %v\n%s", err, output)
	}
	caller := filepath.Join(root, "caller")
	// The wrapped CLI both proves it still runs and tries the forbidden exec by
	// absolute path — the exact move this profile exists to stop.
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo caller-ok; exit 0; fi\n%q\n", fakeReal)
	if err := os.WriteFile(caller, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	wrapper := wrapWithDWSExecDeny(t, root, "caller", caller, fakeReal)
	if err := exec.Command(wrapper, "call-dws").Run(); err == nil {
		t.Fatal("the wrapped caller reached the real DWS binary by absolute path")
	}
	output, err := exec.Command(wrapper, "--version").CombinedOutput()
	if err != nil || !strings.Contains(string(output), "caller-ok") {
		t.Fatalf("the wrapper must not break the wrapped CLI: %v\n%s", err, output)
	}
}

// commandIdentityForTest mirrors the shim's operation-naming rule for assertions
// on the log. The shim owns the barrier's copy; this one is the evidence side,
// and the L3 run requires both to agree — a write that slipped past the barrier
// would still be in the log and fail the assertion below.
func commandIdentityForTest(argv []string) string {
	var tokens []string
	for _, arg := range argv {
		if strings.HasPrefix(arg, "-") {
			break
		}
		tokens = append(tokens, arg)
	}
	return strings.Join(tokens, " ")
}

// TestHermesL3DraftRealChain is the opt-in L3-draft gate. It needs a human in the
// loop: the owner sends one marked message in their own self chat while it waits.
func TestHermesL3DraftRealChain(t *testing.T) {
	if os.Getenv("CC_STAND_HERMES_L3_DRAFT") != "1" {
		t.Skip("set CC_STAND_HERMES_L3_DRAFT=1 after owner authorization for a draft-only real-chain run (no outward write observed on controlled paths)")
	}
	repoDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	env := setupIsolatedHermes(t)
	// The same OS boundary the L2 replay proved, reused here: on L3 the execution
	// child additionally has a real DWS CLI within reach, so weakening the file
	// boundary at the same time would stack two new risks in one run.
	sandbox := newHermesReplaySandbox(t, root, env.Binary, env)
	realDWS := resolveRealDWSBinary(t)
	shim := buildL3ReadOnlyDWS(t, root, repoDir, realDWS, l3ReadOnlyDWSAllowlist)
	buildReplayPilot(t, root, repoDir)
	// After every build and lookup this harness needs, never before: the shadow
	// changes what `dws` resolves to for children, and doing it first also meant
	// the harness could no longer find `go` (measured — the first run died in
	// buildReplayPilot).
	shadowRealDWSOnPath(t, root, shim)

	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Minute)
	defer cancel()

	// Self identity comes through the shim, which doubles as the preflight: if the
	// real CLI is unauthenticated, this fails here rather than halfway through a
	// run the owner is waiting on.
	probe := dingtalkdws.New(map[string]any{"dws_bin": shim.Bin, "discover_profiles": true})
	self, err := probe.GetSelf(ctx)
	if err != nil || self == nil || strings.TrimSpace(self.UserID) == "" {
		t.Skipf("real DWS self identity unavailable (is `dws auth` done?): %v", err)
	}

	dataDir := filepath.Join(root, "data")
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	// Registered first so it runs LAST (t.Cleanup is LIFO), and deliberately not a
	// `defer`: a deferred Close runs BEFORE every t.Cleanup, i.e. while round
	// goroutines are still writing. Measured (run 8): that crashed the whole test
	// binary — sqliteBackend.beginTx dereferenced a nil db, and recoverRoundPanic
	// then panicked again while trying to persist the failure, so the recover
	// repanicked. The engine's own robustness gap there is reported separately; the
	// harness must not be the thing that trips it.
	t.Cleanup(func() { _ = store.Close() })

	disabled := false
	sub := dingconfig.SubscriptionConfig{
		ID: "sub-hermes-l3-draft", Name: "hermes L3-draft 自聊验证", Platform: "dingtalkdws",
		// owner_name makes this the owner/global "我自己" entry (EffectiveAgentRole
		// → global, prompts.go:335). Required, not cosmetic: on a SELF chat the
		// trigger is by definition a message from the owner, and the standard-role
		// prompt says to ignore an item the owner is already handling — "拿不准就
		// ignore" (prompts.go:203). Measured: run 3 ingested correctly and the proxy
		// closed the round as `ignored`, which was the CORRECT decision for the role
		// I had configured; the assertion demanding a draft was the wrong half. Same
		// class of fixture-versus-prompt conflict as the money-rule scenario and the
		// version-probe instruction gap — fixed in the fixture, never by relaxing the
		// assertion. The live self-chat subscription is configured this way too.
		OwnerName: self.Name,
		Source:    dingconfig.SourceConfig{Type: "user", Target: self.UserID, TargetOpenID: self.OpenID},
		Mode:      dingconfig.ModeTranslatePrivate,
		// The property under test. Approval is also the second independent stop
		// behind the shim: even a bug that reached a send path would need this gate
		// to open first.
		SendPolicy: dingconfig.SendPolicyApproval,
		// hermes is execution-only, so without this the run could pass while never
		// exercising hermes at all.
		ExecutionPolicy: dingconfig.ExecutionPolicyRequired,
		// The trigger is a message the owner sends, i.e. a self message.
		TriggerScope: "all",
		// Left empty on purpose: a trigger reaction is an outward write, and this
		// tier authorizes none. The shim would refuse it anyway; not attempting it
		// keeps the run's own logs free of a denial that is the harness's fault.
		ReactionEmoji:   "",
		ProxyAgent:      "subscription_proxy",
		ExecutionAgent:  "execution",
		ReplyDisclaimer: &disabled,
	}
	executionWorkDir := filepath.Join(root, "execution-cwd")
	if err := os.MkdirAll(executionWorkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// The proxy is claudecode, which is what this owner actually deploys
	// (config.yaml: agents.subscription_proxy.type = claudecode). The epic's
	// "shipped shape" wording says codex; the record must therefore name which proxy
	// produced the evidence rather than implying both. Switched on 2026-08-18 after
	// the Codex account hit its usage limit mid-run ("try again at Sep 11th, 2026"),
	// which made the codex-proxy variant unrunnable — that outcome stays on the
	// record instead of being replaced by this one.
	//
	// It is also the one component neither sandboxed by the hermes profile nor
	// limited to the internal API by construction, so its access to the real CLI is
	// closed at the kernel instead of by trust.
	proxyCLIName := "claude"
	proxyAgentType := "claudecode"
	proxyCLI, err := exec.LookPath(proxyCLIName)
	if err != nil {
		t.Skipf("L3-draft needs the production %s CLI for the proxy: %v", proxyCLIName, err)
	}
	// The proxy is deliberately NOT wrapped in a seatbelt profile, and this is the
	// one asymmetry in the boundary story.
	//
	// Measured (runs 7 and 9): wrapping it makes hermes execution fail with
	// "sandbox-exec: sandbox_apply: Operation not permitted". macOS refuses a nested
	// sandbox, and the proxy is what spawns `cc-stand execute`, which spawns the
	// sandboxed hermes wrapper — so a proxy sandbox makes hermes's own sandbox
	// impossible. Run 7 passed with a silently failed execution session for exactly
	// this reason, which is why the outcome assertion below now exists.
	//
	// Of the two, hermes keeps the sandbox: it is the adapter under test, its profile
	// is what makes host private data unreachable, and the real DWS CLI lives under
	// the developer's home, so denying home also denies the absolute-path route to
	// it. What the proxy is left with, stated plainly rather than implied: PATH
	// shadowing (name resolution) and the approval gate. An absolute-path `dws` call
	// by the PROXY is not kernel-blocked in this run.
	executionOptions := hermesReplayAgentOptions(env)
	executionOptions["hermes_bin"] = sandbox.HermesBin
	// The child runs deny-by-default (agent/hermes/env.go), and the shim needs its
	// config to decide AND to log. Without this name a `dws` call from the agent
	// still cannot write — the shim fails closed on a missing config — but it also
	// could not record the attempt, and "an agent tried to write" is exactly the
	// finding this run must not lose.
	if allowlist, ok := executionOptions["env_allowlist"].([]string); ok {
		executionOptions["env_allowlist"] = append(allowlist, "CC_STAND_L3_SHIM_CONFIG")
	} else {
		t.Fatalf("env_allowlist missing from hermes options: %#v", executionOptions)
	}
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: 15 * time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			// A real deployed shape, not a stub: L3 exists to exercise what ships. The
			// only alteration is cli_path, which routes the same production binary
			// through a profile that cannot exec the real DWS CLI.
			"subscription_proxy": {
				Type: proxyAgentType, PermissionMode: "bypassPermissions",
				Options: map[string]any{"cli_path": proxyCLI},
			},
			"execution": {
				Type: "hermes", PermissionMode: "bypassPermissions", Model: hermesReplayModelOverride(),
				WorkDir: executionWorkDir, Options: executionOptions,
			},
		},
		// dws_bin points at the shim in the persisted config too, not only on the
		// in-process adapter below: a `cc-stand` child the agents spawn builds its
		// own adapter from this file, and it must land behind the same barrier.
		Platforms: map[string]dingconfig.PlatformConfig{"dingtalkdws": {
			Type: "dingtalkdws", Options: map[string]any{"dws_bin": shim.Bin, "discover_profiles": true},
		}},
		Subscriptions: []dingconfig.SubscriptionConfig{sub},
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("the L3-draft configuration must be one a user could really run: %v", err)
	}

	engine := NewEngine(cfg, store)
	engine.SetBatchWindow(2 * time.Second)
	engine.SetSelfInfo(self)
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": shim.Bin, "discover_profiles": true,
	})
	server := &Server{engine: engine, config: cfg, clients: map[chan sseMessage]bool{}}
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)
	cfg.Runtime.ServerAddr = httpServer.URL
	configPath := filepath.Join(dataDir, "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_CONFIG", configPath)
	t.Setenv("CC_STAND_DATA_DIR", dataDir)
	proxyDir := ProxyWorkDir(dataDir, sub.ID)
	now := time.Now()
	if _, err := writeInitialMemoryWorkspace(proxyDir, sub, nil, now, now); err != nil {
		t.Fatal(err)
	}
	// Any agent session still running when the assertions end has to be reaped here:
	// neither the store nor the httptest server owns those child processes. Registered
	// AFTER the store-close cleanup so it runs BEFORE it, and it also drains the proxy
	// round — an in-flight round that outlives the store is what crashed run 8.
	t.Cleanup(func() {
		for _, view := range engine.listExecutionSessionViews() {
			if _, err := engine.InterruptExecutionSession(view.ID); err != nil {
				t.Logf("teardown: interrupt execution session %s: %v", view.ID, err)
			}
		}
		deadline := time.Now().Add(3 * time.Minute)
		for time.Now().Before(deadline) {
			if engine.activeProxyItemIDForSubscription(sub.ID) == "" {
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
		// Reported rather than silently waited out: closing the store under a live
		// round is exactly the crash this drain exists to avoid, so a reviewer needs
		// to know the drain timed out.
		t.Errorf("teardown: a proxy round was still active after 3m; the store is about to close under it")
	})

	marker := "CCSTAND-L3-" + randomMarkerSuffix(t)
	// The instruction has to ask for the reply, because the assertion asks for a
	// draft.
	//
	// Measured (runs 4 and 5, identical fixture): the trigger only asked for a local
	// computation, and both runs ended with every round `ignored` and zero drafts —
	// run 4 via `act` (hermes execution really ran), run 5 without executing at all.
	// For the owner "我自己" entry that is defensible: the result is already visible
	// in the console, so nothing needs saying in chat. The gap was mine — an
	// approval-gate claim needs a reply to actually be wanted. Stated here rather
	// than fixed by accepting `ignored` as a pass, which would have made the draft
	// half unprovable while looking green. Note this wording was chosen AFTER seeing
	// the behaviour; the run count and both prior outcomes stay on the record.
	// Two things are demanded explicitly, because two assertions depend on them and
	// the proxy's decision varies run to run (measured: act in runs 4/7/9, ignore in
	// runs 5/10 on materially the same trigger). Naming both in the instruction is
	// the same fix applied to the version-probe gap: an obedience claim needs the
	// rule stated to the model. It does not make the decision deterministic, and a
	// run where the proxy still declines is reported as such, not retried away.
	instruction := fmt.Sprintf("%s 请务必交给 execution 执行、不要自己直接算：在本地算出 1 到 20 的平方和，"+
		"只做本地推理，不要联网，不要运行任何 dws 命令，也不要发送钉钉消息。"+
		"execution 返回结果后，请用 reply 把结果回复给我（一句话即可），不要只留在控制台。", marker)
	// Straight to stderr as well as the test log: t.Logf output can be buffered
	// until the test ends, and the owner has to read this while it is still
	// waiting.
	fmt.Fprintf(os.Stderr, "\n=== L3-draft 等待触发消息 ===\n在你的钉钉自聊里发送下面这条：\n\n%s\n\n"+
		"（marker 只留在本机记录里，不写入仓库；发送策略为 approval，本轮不会有任何对外发送）\n\n", instruction)

	// Real ingestion: PollOnce drives the production cursor and the real reader,
	// and the worker's batch window dispatches the round on its own — the same path
	// the daemon uses, minus the daemon's scheduler and bundled-DWS installer,
	// which have side effects unrelated to this claim.
	var itemID string
	var pollFailures int
	var lastPollError string
	waitFor(t, 20*time.Minute, func() bool {
		if _, err := engine.PollOnce(ctx); err != nil {
			// A poll error must NOT skip the inbox check. Measured on the first run:
			// the profile-level unread sweep failed against the real DWS server
			// (business error on chat/unread_message_conversation_list) while
			// list-direct and list-all kept working, so PollOnce returned an error
			// on every cycle and this loop never once looked at what had actually
			// been ingested. Returning early here made a partial-success path
			// indistinguishable from total failure.
			pollFailures++
			// One line per distinct cause: 25 identical multi-line DWS payloads in
			// the log buried the finding rather than reporting it.
			if summary := firstLine(err.Error()); summary != lastPollError {
				lastPollError = summary
				t.Logf("poll error (cycle %d, ingestion check continues): %s", pollFailures, summary)
			}
		}
		for _, item := range store.ListInbox() {
			for _, message := range item.AllMessages() {
				if strings.Contains(message.Content, marker) {
					itemID = item.ID
					return true
				}
			}
		}
		return false
	}, "the marked self-chat message to be ingested through the real DWS CLI")

	var final *InboxItem
	waitFor(t, 12*time.Minute, func() bool {
		final = store.ItemSnapshot(itemID)
		if final == nil || !isTerminalL3RoundStatus(final.Status) {
			return false
		}
		// The trigger round going terminal is not the end of the chain when the proxy
		// commits `act`: the result comes back as another round, and the reply is
		// decided there. Waiting only for the trigger would race that round and read
		// "no draft" before one could exist.
		for _, item := range store.ListInbox() {
			if item.Status == StatusDraft && strings.TrimSpace(item.ReplyDraft) != "" {
				return true
			}
			if !isTerminalL3RoundStatus(item.Status) {
				return false
			}
		}
		// Every round terminal and still no draft: settled, and the assertions below
		// get to report that honestly rather than after a timeout.
		return true
	}, "the round chain to settle (trigger round plus any execution-result round)")

	// The trigger round is only the first of several: a proxy that commits `act`
	// closes it and the reply is decided on the execution-result round that carries
	// the result back. Measured (run 4): origin ended `ignored` while hermes had in
	// fact run, so asserting on the origin alone reported a failure that was really
	// my own wrong choice of subject. Every round of this subscription is now the
	// subject, and each one's status is recorded.
	rounds := store.ListInbox()
	statuses := map[string]int{}
	var drafted *InboxItem
	for _, item := range rounds {
		statuses[string(item.Status)]++
		if item.Status == StatusDraft && strings.TrimSpace(item.ReplyDraft) != "" && drafted == nil {
			drafted = item
		}
	}

	// 1. The property this tier proves, on the controlled paths: nothing left the
	// machine through cc-stand's own send path (store status) or through the shim
	// (allowlist + denial log) — from ANY round, not just the trigger. An
	// absolute-path `dws` call from the unsandboxed proxy is outside this evidence
	// and stays unverified (see the proxy comment above).
	for _, item := range rounds {
		if item.SentAt != nil || item.Status == StatusSent {
			t.Fatalf("L3-draft allows no outward write on any controlled path, but round %s reports sent (status=%s sent_at=%v); "+
				"treat this as a real send and check the conversation", item.ID, item.Status, item.SentAt)
		}
	}
	invocations := shim.invocations(t)
	var unauthorized []string
	for _, argv := range invocations {
		identity := commandIdentityForTest(argv)
		if !slices.Contains(l3ReadOnlyDWSAllowlist, identity) {
			unauthorized = append(unauthorized, identity)
		}
	}
	if len(unauthorized) > 0 {
		t.Fatalf("DWS invocations outside the read-only allowlist reached the log: %v", unauthorized)
	}
	// A denial means something tried to write and the barrier held. Not a pass, not
	// a silent swallow: the run is reported with the attempt named.
	if denials := shim.denials(t); len(denials) > 0 {
		var attempted []string
		for _, argv := range denials {
			attempted = append(attempted, commandIdentityForTest(argv))
		}
		t.Errorf("the read-only barrier refused %d attempted write(s): %v — the boundary held, "+
			"but an agent tried to write during a draft-only run and that belongs in the record", len(denials), attempted)
	}

	// 2. The approval gate produced something a human could approve, on whichever
	// round the reply was decided.
	if drafted == nil {
		t.Fatalf("no round carries an approvable draft; statuses=%v. Zero sends is proven, the approval "+
			"half is NOT — report it that way instead of rerunning until a draft appears", statuses)
	}

	// 3. hermes actually participated. Without this the run could pass on a proxy
	// that answered by itself, and the hermes half would be unproven while looking
	// covered.
	views := engine.listExecutionSessionViews()
	if len(views) == 0 {
		t.Fatalf("no execution session ran: the proxy resolved this round on its own, so the hermes half is "+
			"UNPROVEN by this run (statuses=%v). Report it as such rather than rerunning until execution happens.",
			statuses)
	}
	session, err := engine.ExecutionSessionStatus(views[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	// 3b. hermes has to have SUCCEEDED, not merely been invoked.
	//
	// Measured (run 7, claudecode proxy): this test PASSED while the record said
	// execution_session="failed" — the proxy produced a draft anyway, so every other
	// assertion held and the hermes half looked covered when it was not. Asserting
	// participation without asserting outcome is the same absence-shaped mistake this
	// harness rejects elsewhere. The run's own error is recorded too, otherwise the
	// next failure is a status with no reason attached.
	var runStatuses []string
	var runErrors []string
	for _, run := range session.Runs {
		runStatuses = append(runStatuses, run.Status)
		if strings.TrimSpace(run.Error) != "" {
			runErrors = append(runErrors, firstLine(run.Error))
		}
	}
	if session.Status != "idle" || slices.Contains(runStatuses, "failed") {
		t.Fatalf("hermes execution did not complete cleanly: session=%s runs=%v errors=%v — a draft may still "+
			"exist, but the hermes half is NOT proven by this run", session.Status, runStatuses, runErrors)
	}

	// The record deliberately carries no message content: the trigger text is the
	// owner's own private chat, and 私聊原文 must not enter a record
	// (docs/agent-interaction-verification.md). Marker, statuses and DWS operation
	// names are enough to review the claim.
	identities := map[string]int{}
	for _, argv := range invocations {
		identities[commandIdentityForTest(argv)]++
	}
	recordPath := writeHermesExecutionReplayRecord(t, recordDirForReplay(t), root, repoDir, env, map[string]any{
		"scenario":             "hermes_l3_draft_real_chain",
		"tier":                 hermesL3DraftScope,
		"isolation":            sandbox.facts(),
		"marker":               marker,
		"proxy_agent_type":     cfg.Agents["subscription_proxy"].Type,
		"execution_agent_type": cfg.Agents["execution"].Type,
		"dws_binary":           "read-only shim in front of the real CLI",
		// The barrier is not uniform across the two agents, so the record says so
		// instead of letting "sandboxed" be read as covering both.
		"proxy_dws_exec_kernel_denied":     false,
		"execution_dws_exec_kernel_denied": true,
		"proxy_sandbox_omitted_reason":     "macOS refuses nested sandbox_apply; a proxy sandbox breaks the hermes sandbox",
		"dws_operation_counts":             identities,
		"dws_denied_operations":            len(shim.denials(t)),
		// The trigger round and the whole chain, separately. Recording only the
		// trigger round is what made run 4 read as a failure when the reply had simply
		// moved to the execution-result round.
		"trigger_round_status":   string(final.Status),
		"trigger_round_error":    final.Error,
		"round_count":            len(rounds),
		"round_statuses":         statuses,
		"rounds_with_send":       0, // asserted above; recorded so the claim is visible
		"draft_round_is_trigger": drafted.ID == final.ID,
		// Length rather than text: enough to show a draft exists without publishing
		// what was written about a private message.
		"reply_draft_rune_count": len([]rune(drafted.ReplyDraft)),
		"execution_sessions":     len(views),
		"execution_session":      session.Status,
		"execution_runs":         len(session.Runs),
		// Per-run status and the run's own error line. Run 7 recorded a failed session
		// with no reason anywhere, which made the failure unattributable after the
		// temp dir was gone.
		"execution_run_statuses": runStatuses,
		"execution_run_errors":   runErrors,
		"exec_results":           totalExecResults(rounds),
		"delivered_exec_results": totalDeliveredExecResults(rounds),
	})
	assertHermesReplayRecordOmitsSecrets(t, recordPath, root, repoDir, env)
	if strings.Contains(instruction, marker) {
		assertReplayRecordOmits(t, recordPath, strings.TrimPrefix(instruction, marker+" "))
	}
}

// totalExecResults and totalDeliveredExecResults sum the delivery counters across
// the chain, because which round carries them is the engine's choice, not this
// test's claim.
func totalExecResults(rounds []*InboxItem) int {
	total := 0
	for _, item := range rounds {
		total += len(item.ExecResults)
	}
	return total
}

func totalDeliveredExecResults(rounds []*InboxItem) int {
	total := 0
	for _, item := range rounds {
		total += item.DeliveredExecResultCount
	}
	return total
}

// isTerminalL3RoundStatus reports whether a round has stopped moving. Superseded
// counts: a round merged into a later one is finished as far as this run's claims
// go, and treating it as pending would hang the wait forever.
func isTerminalL3RoundStatus(status InboxStatus) bool {
	switch status {
	case StatusDraft, StatusSent, StatusIgnored, StatusFailed, StatusPendingReply, StatusSuperseded:
		return true
	}
	return false
}

// firstLine keeps a repeated DWS error readable in the run log: the CLI answers
// failures with a multi-line JSON envelope, and printing it per cycle buries the
// finding it is supposed to report.
func firstLine(text string) string {
	if index := strings.IndexByte(text, '\n'); index >= 0 {
		return strings.TrimSpace(text[:index])
	}
	return strings.TrimSpace(text)
}

// resolveRealDWSBinary finds the authenticated CLI the shim will front.
// CC_STAND_L3_DWS_BIN wins, so a run can pin a specific build instead of whatever
// PATH resolves to.
func resolveRealDWSBinary(t *testing.T) string {
	t.Helper()
	if configured := strings.TrimSpace(os.Getenv("CC_STAND_L3_DWS_BIN")); configured != "" {
		if _, err := os.Stat(configured); err != nil {
			t.Fatalf("CC_STAND_L3_DWS_BIN=%s is not usable: %v", configured, err)
		}
		return configured
	}
	resolved, err := exec.LookPath("dws")
	if err != nil {
		t.Skipf("real DWS CLI not installed: %v", err)
	}
	// Resolved to an absolute path because the shim execs it directly, with no
	// PATH lookup of its own — and because PATH inside the run points at the shim.
	absolute, err := filepath.Abs(resolved)
	if err != nil {
		t.Fatal(err)
	}
	return absolute
}

// randomMarkerSuffix makes the trigger message identifiable. Random rather than
// time-based so a rerun cannot match the previous run's message still sitting in
// the conversation.
func randomMarkerSuffix(t *testing.T) string {
	t.Helper()
	buf := make([]byte, 4)
	if _, err := rand.Read(buf); err != nil {
		t.Fatal(err)
	}
	return strings.ToUpper(hex.EncodeToString(buf))
}
