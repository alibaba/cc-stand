package bridge

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// TestDuplicateOutboundWindowStaysWithinResidencyFloor pins the invariant the
// duplicate gate's resident-only scan depends on: a round the gate may still
// reference must still be resident. dingconfig defines the residency floor for
// terminal rounds as EchoGuardWindow (minInboxTerminalRetention, also the floor of a
// positive runtime.inbox_terminal_retention), so the gate's window must not exceed it.
//
// Nothing enforced this before, and the gap was measured rather than argued: mutating
// duplicateOutboundWindow to 30 minutes left the whole suite green, because the only
// test that references the constant uses a relative offset
// (now.Add(-duplicateOutboundWindow - time.Minute)), which holds for any value. The
// symptom of crossing the floor is exactly what the constant's comment claims to
// prevent — a sibling round evicted early, so a duplicate that should be blocked is
// silently not blocked.
func TestDuplicateOutboundWindowStaysWithinResidencyFloor(t *testing.T) {
	if duplicateOutboundWindow > dingconfig.EchoGuardWindow {
		t.Fatalf("duplicateOutboundWindow = %s exceeds dingconfig.EchoGuardWindow = %s: the gate scans only resident rounds, "+
			"and terminal rounds are retained for at least the echo guard window, so a longer window would cite rounds that eviction may already have dropped",
			duplicateOutboundWindow, dingconfig.EchoGuardWindow)
	}
	// Derivation, not coincidence: the value is declared as dingconfig.EchoGuardWindow.
	// Asserting equality keeps a future independent literal (in either direction) from
	// quietly decoupling the gate window from the residency floor it relies on; if a
	// deliberate decoupling is ever wanted, this assertion and the constant's comment
	// must be updated together with the retention floor in dingconfig.
	if duplicateOutboundWindow != dingconfig.EchoGuardWindow {
		t.Fatalf("duplicateOutboundWindow = %s, want it derived from dingconfig.EchoGuardWindow = %s",
			duplicateOutboundWindow, dingconfig.EchoGuardWindow)
	}
	// The other half of the invariant lives in dingconfig: a positive retention below
	// the floor must be rejected, otherwise an operator could shrink residency under the
	// gate, and a retention exactly AT the floor must be accepted, otherwise the floor is
	// not the boundary it claims to be. Both directions are asserted here so the pair is
	// genuinely visible from the consumer side — the reject direction alone cannot see the
	// floor being decoupled from the window. Measured with minInboxTerminalRetention
	// hardcoded to 20m while the window stays 10m ("window minus one second is rejected"
	// still holds, so the reject assertion is blind to it):
	//   - at db6fc251b, which had only the reject direction, the sole red was
	//     dingconfig's floor_accepted case;
	//   - since 8ccbf4063 added the accept direction below, this file reddens too, and
	//     that assertion is the consumer side's only catch for this mutation.
	// Both rows are stated with their tree because the first one reads as a licence to
	// delete the accept assertion; it is the opposite.
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.InboxTerminalRetention = dingconfig.EchoGuardWindow - time.Second
	if err := cfg.Validate(); err == nil {
		t.Fatalf("a positive inbox_terminal_retention below EchoGuardWindow (%s) must be rejected", dingconfig.EchoGuardWindow)
	}
	cfg = dingconfig.DefaultConfig()
	cfg.Runtime.InboxTerminalRetention = dingconfig.EchoGuardWindow
	if err := cfg.Validate(); err != nil {
		t.Fatalf("inbox_terminal_retention exactly at EchoGuardWindow (%s) must be accepted, got: %v", dingconfig.EchoGuardWindow, err)
	}
	// The accept direction is what makes the pairing visible from this side: if
	// dingconfig's floor were ever decoupled from the window (raised above it), a
	// retention exactly at EchoGuardWindow would be rejected and this assertion would
	// name the mismatch instead of leaving it to the producer package's own case.

	// Absolute anchor, restated on purpose: every assertion above is relational, so on
	// its own this file could not notice the VALUE moving. A deliberate change to this
	// value must land on a failure that names what it is.
	//
	// The measurements behind it, each tagged with the tree it was taken on — the numbers
	// differ per tree and reading one as current is exactly the mistake this comment once
	// made:
	//   - at 25dada363 (anchor added, nothing derived yet) a 10m→30m mutation reddened
	//     TWO side effects elsewhere — this package's log fixture, whose content leg then
	//     reached back 30 minutes, and a hardcoded "9m59s"/"10m" boundary string in
	//     dingconfig — and neither message said "residency floor".
	//   - at 52bb68ab1 (dingconfig's strings derived, fixtures still hardcoded) the same
	//     mutation reddened FOUR tests in ./bridge: this anchor plus three that share
	//     suppressedEchoFixture, all three on "fixture must leave the id leg as the only
	//     evidence".
	//   - at 93611c74d and later (fixtures derived too) it reddens exactly ONE: this
	//     anchor. Re-verified at db6fc251b.
	//
	// Provenance of the FIRST row, recorded because two sources found it independently:
	// the peer instance's incoming note of 2026-09-18 22:35 reported this comment as both
	// miscounted and naming a red source that no longer exists — the "no longer exists"
	// half is precisely the hardcoded dingconfig boundary string in that row — with its own
	// mutation run (EchoGuardWindow -> 30m, ./dingconfig green). We have not seen that note
	// (git ls-tree of docs/reviews at c79529b09 has nothing dated 2026-09-18), so it is
	// cited as relayed by the reviewer on MR 30025996 (comments 246872700, 246873992).
	// The second and third rows — the "FOUR tests" tree breakdown and the "exactly ONE"
	// re-verification — plus the "five production sites" census drift, are the reviewer's
	// own measurements; the peer note did not claim them.
	if dingconfig.EchoGuardWindow != 10*time.Minute {
		t.Fatalf("dingconfig.EchoGuardWindow = %s, want 10m. This value is not just the echo/duplicate window: "+
			"it is also minInboxTerminalRetention, i.e. how long terminal rounds stay resident, and both "+
			"resident-only guards (the echo filter's content leg and the same-turn duplicate gate) read it as "+
			"their reach. Changing it changes eviction retention and what those guards can see; if that is "+
			"intended, update this anchor and the retention floor's docs. The window-chain fixtures no longer "+
			"need updating: every offset that means 'just beyond the window' goes through beyondEchoGuardWindow, "+
			"every offset that means 'inside the window' is a fraction of this constant, and every window "+
			"argument is counted by name in TestEchoGuardWindowIsTheOnlyWindowLiteral — that derivation is why "+
			"this mutation reddens exactly one test instead of four. Minute-literal offsets elsewhere in the "+
			"package are not on this chain and are deliberately untouched.",
			dingconfig.EchoGuardWindow)
	}
}

// echoWindowFuncs maps every entry point that takes the echo-guard window to the index
// of that window argument. Keeping the table next to the guard is the point: a new entry
// point joins the census by name instead of by whichever regexp happened to match its
// spelling.
var echoWindowFuncs = map[string]int{
	"outboundEchoFilterFor":   1,
	"outboundEchoEvidenceFor": 1,
	"outboundEchoes":          1,
	"outboundEchoContents":    2,
}

// TestEchoGuardWindowIsTheOnlyWindowLiteral is the derived guard behind the claim in
// duplicateOutboundWindow's comment: the echo filter's content leg, the owner-reply
// guard and the duplicate gate all take the SAME exported constant, so on this window
// chain "10 minutes" exists once instead of six times. Six independent literals is how
// the comment came to assert a relationship the code did not have.
//
// Test files are scanned too, under a narrower rule: they may not take the window from a
// duration LITERAL. A test that hardcodes `10*time.Minute` stays green when production
// moves to another value, so it silently stops testing the shipped window — and a fixture
// whose offset is hardcoded ("sent 11 minutes ago") stops meaning "just beyond the
// window" at the same time, which is how one mutation of EchoGuardWindow used to redden
// four tests, three of them on a precondition that says nothing about the residency
// floor. A test that genuinely needs a different window can name it in a variable; the
// point is that the choice is then explicit.
//
// The scan walks the AST rather than matching source text, for two measured reasons: a
// regexp over `outboundEcho(?:FilterFor|EvidenceFor)\(` missed the plural entry point
// `outboundEchoes(` entirely — 6 of the 11 test call sites, exactly the ones just
// converted, were invisible and reverting one to a literal stayed green; and a regexp
// over "digits * time.Unit" is order-sensitive, so `time.Minute * 10` walked straight
// through a site the guard did cover. Both reproductions are recorded on MR 30025996.
func TestEchoGuardWindowIsTheOnlyWindowLiteral(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	prodSites, testSites := 0, 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") {
			continue
		}
		isTest := strings.HasSuffix(name, "_test.go")
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			fn := calledFuncName(call)
			windowArg, tracked := echoWindowFuncs[fn]
			if !tracked {
				return true
			}
			where := fset.Position(call.Pos()).String()
			if len(call.Args) <= windowArg {
				t.Errorf("%s: %s(...) takes %d argument(s), want at least %d so the window can be inspected",
					where, fn, len(call.Args), windowArg+1)
				return true
			}
			if isTest {
				testSites++
			} else {
				prodSites++
			}
			if durationLiteralIn(fset, call.Args[windowArg]) {
				t.Errorf("%s: %s(...) takes its window from the literal %s — derive it from dingconfig.EchoGuardWindow "+
					"(or name it in a variable if this call deliberately exercises another window), otherwise it keeps "+
					"passing against a window production no longer uses",
					where, fn, renderExpr(fset, call.Args[windowArg]))
				return true
			}
			if isTest {
				return true
			}
			// Production must take the exported constant itself or forward the `window`
			// parameter (the merged helper does); anything else is a second value that
			// decouples the window from the residency floor it depends on.
			if arg := renderExpr(fset, call.Args[windowArg]); arg != "dingconfig.EchoGuardWindow" && arg != "window" {
				t.Errorf("%s: %s(...) window argument is %q, want dingconfig.EchoGuardWindow (or a forwarded `window` "+
					"parameter) — an independent value decouples the echo/guard window from the residency floor that "+
					"keeps resident-only scans sound", where, fn, arg)
			}
			return true
		})
	}
	// Anti-vacuity, per face rather than in total. A single floor of 4 sat far below the
	// sample and therefore could not notice the test face disappearing: losing all six
	// test-only sites still left the production sites above the floor, guard green.
	// Floors are 4 (production) and 8 (test); measured census is 7 and 11 (at db6fc251b,
	// re-measured unchanged at 3a693c185) —
	// an earlier draft of this comment said "5 production sites", which was the count
	// before echoWindowFuncs gained outboundEchoContents, i.e. a number from another tree.
	if prodSites < 4 {
		t.Fatalf("found only %d production window call sites (want at least 4); the AST walk no longer matches the source shape, so this guard would pass vacuously", prodSites)
	}
	if testSites < 8 {
		t.Fatalf("found only %d test window call sites (want at least 8; census was 11); the walk stopped seeing test files, which is the blind spot this guard was extended to close", testSites)
	}
}

// calledFuncName returns the bare function or method name of a call expression.
func calledFuncName(call *ast.CallExpr) string {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		return fn.Name
	case *ast.SelectorExpr:
		return fn.Sel.Name
	}
	return ""
}

// durationLiteralIn reports whether expr contains a numeric literal, rendering the whole
// expression when it does. Any literal means the value is not derived: `10*time.Minute`
// and `time.Minute * 10` both contain one; a named constant or variable does not.
func durationLiteralIn(fset *token.FileSet, expr ast.Expr) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if found {
			return false
		}
		if lit, ok := n.(*ast.BasicLit); ok && (lit.Kind == token.INT || lit.Kind == token.FLOAT) {
			found = true
			return false
		}
		return true
	})
	return found
}

func renderExpr(fset *token.FileSet, expr ast.Expr) string {
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, fset, expr); err != nil {
		return fmt.Sprintf("%T", expr)
	}
	return buf.String()
}

// beyondEchoGuardWindow returns a timestamp just outside the production echo window: the
// shape every "our reply is old enough that only the id leg can recognise it" fixture
// needs. Deriving it keeps the premise true for any EchoGuardWindow. A hardcoded offset
// does not — and because such a fixture's content usually does not match the fingerprint
// anyway, the test keeps passing while the claim in its own comment goes false: measured
// with the window at 31m, `-30 * time.Minute` fell back inside the content leg and the
// two owner-reply tests asserting "the echo window has closed" stayed green.
func beyondEchoGuardWindow(now time.Time) time.Time {
	return now.Add(-dingconfig.EchoGuardWindow - time.Minute)
}

// TestSuppressedEchoIsLoggedOnceAtInfo covers the reachability of the attribution
// log: a suppressed message never enters the store, so this line is the only trace it
// existed — which is worthless at Debug, because nothing in non-test code raises the
// level (no slog.SetDefault, no LevelVar, no level config), so the default Info
// handler drops it. The capture handler here is deliberately at Info: if the line ever
// goes back to Debug this test fails, which is the point.
//
// It also pins the dedupe. syncMessages advances sync_cursor only when it persists
// something, so a suppressed echo that is also the newest message is re-fetched and
// re-dropped on every tick; without dedupe an Info line would repeat once per tick per
// subscription (measured: three calls, three drops, cursor still 0).
func TestSuppressedEchoIsLoggedOnceAtInfo(t *testing.T) {
	engine, sub, store, calls := suppressedEchoFixture(t)
	var buf lockedLogBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	defer slog.SetDefault(prev)

	for i := 0; i < 3; i++ {
		if _, err := engine.syncMessages(context.Background(), engine.Config().Subscriptions[0],
			engine.dwsAdapterFor("dingtalkdws"), time.Now().Add(time.Duration(i)*time.Second), downloadOpts{}); err != nil {
			t.Fatalf("syncMessages call %d: %v", i, err)
		}
	}

	// Observed precondition for the dedupe half: the platform really was asked on every
	// tick and really did hand back the same message each time. Without this the "one
	// line" assertion would also hold for a test that only ran a single tick — i.e. it
	// would keep passing after losing the property it claims to pin (reviewer
	// 246844421: mutating the loop to one iteration left it green).
	if fetches := historyFetches(t, calls); fetches < 3 {
		t.Fatalf("only %d platform history fetches happened; this test needs the suppressed echo to come back at least 3 times, otherwise the single log line proves nothing about dedupe", fetches)
	}

	lines := suppressedEchoLines(buf.String())
	if len(lines) != 1 {
		t.Fatalf("got %d \"skipping outbound echo\" lines at Info for one repeatedly suppressed message, want exactly 1:\n%s",
			len(lines), buf.String())
	}
	line := lines[0]
	for _, want := range []string{"level=INFO", "evidence=remote_id", "path=sync", "msg_id=" + suppressedEchoMessageID} {
		if !strings.Contains(line, want) {
			t.Fatalf("log line is missing %q: %s", want, line)
		}
	}
	for _, absent := range []string{"改写", "原始正文", "content="} {
		if strings.Contains(line, absent) {
			t.Fatalf("log line must carry identifiers and the evidence leg only, found %q: %s", absent, line)
		}
	}
	// The message really was suppressed every time, not merely logged once because it
	// stopped arriving: nothing was persisted and the cursor never advanced.
	if store.Seen(sub.ID, suppressedEchoMessageID) {
		t.Fatal("the suppressed echo was persisted")
	}
	if got := store.SyncCursor(sub.ID); got != 0 {
		t.Fatalf("sync_cursor = %d, want 0: the drop is what keeps the message coming back each tick", got)
	}

	// Self-proving precondition for the "only one line" half. Both assertions above
	// hold after a SINGLE call too, so without this step a mutation that stops
	// re-delivering the message (or that merely loops once) would leave the test green
	// while the dedupe half silently lost its subject — which is exactly what would
	// happen if sync_cursor ever starts advancing past suppressed echoes. Clearing the
	// dedupe set and calling once more must produce exactly one more line: that proves
	// the message is still coming back AND that the set, not the absence of repeats,
	// is what kept the first three calls to one line.
	engine.echoSuppressLogMu.Lock()
	engine.echoSuppressLogged = nil
	engine.echoSuppressLogMu.Unlock()
	if _, err := engine.syncMessages(context.Background(), engine.Config().Subscriptions[0],
		engine.dwsAdapterFor("dingtalkdws"), time.Now().Add(time.Hour), downloadOpts{}); err != nil {
		t.Fatalf("syncMessages after clearing the dedupe set: %v", err)
	}
	if got := len(suppressedEchoLines(buf.String())); got != 2 {
		t.Fatalf("after clearing the dedupe set one more call produced %d lines in total, want 2: "+
			"the suppressed echo must still be re-delivered (sync_cursor does not advance past a drop), "+
			"otherwise this test no longer says anything about dedupe", got)
	}
	if fetches := historyFetches(t, calls); fetches < 4 {
		t.Fatalf("only %d history fetches after the extra call, want at least 4", fetches)
	}
	if store.Seen(sub.ID, suppressedEchoMessageID) {
		t.Fatal("the fourth call persisted the echo; the fixture state changed mid-test")
	}
}

// TestSuppressedEchoLogKeySeparatesMessagesAndPaths pins the dedupe key's two
// non-obvious components. A bare m.ID would collapse every id-less message of a
// subscription into a single line — and the content leg needs no id at all, so the log
// whose purpose is attribution would go silent for exactly the messages whose id is
// missing (measured before the fix: three distinct id-less content-leg echoes produced
// ONE line carrying msg_id="" open_message_id=""). Leaving path out of the key would
// attribute a drop seen by both ingestion paths to whichever fired first.
func TestSuppressedEchoLogKeySeparatesMessagesAndPaths(t *testing.T) {
	engine, _, _, _ := suppressedEchoFixture(t)
	var buf lockedLogBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	defer slog.SetDefault(prev)

	count := func() int { return len(suppressedEchoLines(buf.String())) }

	// Three distinct messages that carry only OpenMessageID (ID empty), content leg.
	for i, openID := range []string{"open-a", "open-b", "open-c"} {
		engine.logSuppressedEcho("sub-key", platformapi.Message{OpenMessageID: openID}, outboundEchoLegContent, "sync")
		if got, want := count(), i+1; got != want {
			t.Fatalf("after %d distinct id-less messages got %d lines, want %d: the key must not collapse them", i+1, got, want)
		}
	}
	// A repeat of one of them is still deduped.
	engine.logSuppressedEcho("sub-key", platformapi.Message{OpenMessageID: "open-b"}, outboundEchoLegContent, "sync")
	if got := count(); got != 3 {
		t.Fatalf("got %d lines, want 3: a repeat of the same message must not log again", got)
	}
	// The same message dropped by the other ingestion path is a separate fact.
	engine.logSuppressedEcho("sub-key", platformapi.Message{OpenMessageID: "open-b"}, outboundEchoLegContent, "profile_ingest")
	if got := count(); got != 4 {
		t.Fatalf("got %d lines, want 4: path must be part of the key so `path=` attributes the drop correctly", got)
	}
	// And a different evidence leg for the same message is a separate fact too.
	engine.logSuppressedEcho("sub-key", platformapi.Message{ID: "open-b", OpenMessageID: "open-b"}, outboundEchoLegRemoteID, "profile_ingest")
	if got := count(); got != 5 {
		t.Fatalf("got %d lines, want 5: the evidence leg must be part of the key", got)
	}
	lines := suppressedEchoLines(buf.String())
	if !strings.Contains(lines[0], `msg_id=""`) || !strings.Contains(lines[0], "open_message_id=open-a") {
		t.Fatalf("an id-less drop must still carry the open id it does have: %s", lines[0])
	}
}

// TestSuppressedEchoLogDedupeIsBounded keeps the dedupe set from becoming an
// unbounded per-message leak: past the limit it resets instead of growing, which costs
// at most one extra line per message.
func TestSuppressedEchoLogDedupeIsBounded(t *testing.T) {
	engine, _, _, _ := suppressedEchoFixture(t)
	var buf lockedLogBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	defer slog.SetDefault(prev)

	msg := func(id string) platformapi.Message {
		return platformapi.Message{ID: id, OpenMessageID: id}
	}
	for i := 0; i < echoSuppressLogLimit+10; i++ {
		engine.logSuppressedEcho("sub-x", msg(fmt.Sprintf("m-%d", i)), outboundEchoLegRemoteID, "sync")
	}
	engine.echoSuppressLogMu.Lock()
	size := len(engine.echoSuppressLogged)
	engine.echoSuppressLogMu.Unlock()
	if size > echoSuppressLogLimit {
		t.Fatalf("dedupe set holds %d entries, want at most %d", size, echoSuppressLogLimit)
	}
	// Dedupe must still work after a reset: a key inserted post-reset logs once, not
	// once per call. (Keys dropped by the reset may log again — that is the documented
	// cost of bounding the set, at most one extra line per message.)
	fresh := "m-never-logged-before"
	before := len(suppressedEchoLines(buf.String()))
	engine.logSuppressedEcho("sub-x", msg(fresh), outboundEchoLegRemoteID, "sync")
	engine.logSuppressedEcho("sub-x", msg(fresh), outboundEchoLegRemoteID, "sync")
	engine.logSuppressedEcho("sub-x", msg(fresh), outboundEchoLegRemoteID, "sync")
	after := len(suppressedEchoLines(buf.String()))
	if after-before != 1 {
		t.Fatalf("three calls for one post-reset key produced %d extra lines, want 1 (dedupe must survive the reset)", after-before)
	}
}

const suppressedEchoMessageID = "remote-echo-1"

// suppressedEchoFixture builds the state in which the id leg is the only evidence: our
// own reply was sent just beyond the content window (beyondEchoGuardWindow) with its remote id
// bound, and the platform hands that same message back with a rewritten body.
func suppressedEchoFixture(t *testing.T) (*Engine, dingconfig.SubscriptionConfig, *Store, string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls.log")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"chat message list"*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":%q,"openConversationId":"cid-sync","content":"1. 平台改写过的正文（来自小数）","timestamp":%d}]}}'
    ;;
  *) echo '{"success":true,"result":[]}' ;;
esac
`, calls, suppressedEchoMessageID, time.Now().UnixMilli())
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := dingconfig.SubscriptionConfig{
		ID: "sync-sub", Platform: "dingtalkdws", TriggerScope: "none",
		Source: dingconfig.SourceConfig{Type: "user", Target: "peer", ConversationID: "cid-sync"},
	}
	engine, store := newConversationScanTestEngine(t, bin, sub)
	// beyondEchoGuardWindow, not "11 minutes": the fixture's whole point is "sent just
	// beyond the production window", so a hardcoded offset stops being true the moment
	// EchoGuardWindow moves (measured: with the window at 30m the seeded text falls back
	// inside the content leg and three tests sharing this fixture fail on a precondition
	// that says nothing about the residency floor).
	sentAt := beyondEchoGuardWindow(time.Now())
	seed := newRoundItem(sub, nil, nil)
	seed.ID = sub.ID + "-rdl-echo"
	seed.Status = StatusSent
	seed.SentAt = &sentAt
	seed.ActionPlan = &ActionPlan{PlanID: "plan-echo", Actions: []Action{{
		ActionID: "action-echo", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "1) 原始正文"},
	}}}
	seed.ActionAttempts = []ActionAttempt{{
		PlanID: "plan-echo", ActionID: "action-echo", Type: ActionTypeReply,
		Status: ActionDeliverySent, SentAt: &sentAt, StartedAt: &sentAt,
		RemoteConversationID: "cid-sync", RemoteMessageID: suppressedEchoMessageID,
	}}
	if err := store.UpsertItem(seed); err != nil {
		t.Fatal(err)
	}

	filter := engine.outboundEchoFilterFor(sub, dingconfig.EchoGuardWindow, true, engine.runtimeConfigSnapshot())
	if len(filter.contents) != 0 || len(filter.remoteIDs) != 1 {
		t.Fatalf("fixture must leave the id leg as the only evidence: contents=%v remoteIDs=%v", filter.contents, filter.remoteIDs)
	}
	return engine, sub, store, calls
}

// historyFetches counts the platform history calls the fake dws actually served, so
// "the same message came back on every tick" is an observation rather than an
// assumption about the loop bound.
func historyFetches(t *testing.T, callsPath string) int {
	t.Helper()
	data, err := os.ReadFile(callsPath)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, "chat message list") {
			n++
		}
	}
	return n
}

func suppressedEchoLines(output string) []string {
	var out []string
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, "skipping outbound echo") {
			out = append(out, line)
		}
	}
	return out
}
