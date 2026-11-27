package bridge

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The "still needs the operator" predicate exists twice on purpose: once in Go
// (InboxStatus.openClass, next to the status constants, used by `inbox list -open`)
// and once in TypeScript (`isOpenItem` in web/src/lib/labels.ts, used by the console
// badge, sidebar counts and timeline navigation). P9 was exactly those two copies
// disagreeing about `pending_reply`.
//
// web/scripts/inbox-status-parity.test.mjs already pins the pair, but it only runs
// where node runs — and the Aone gate that decides whether an MR can merge is the
// golang-ut pipeline, whose runner has neither node nor pnpm, so that guard is a loud
// skip there (docs/testing.md §AoneCI). This file is the same assertion in Go, which
// means it rides `./bridge` and is therefore actually enforced. The .mjs stays as the
// fast local feedback; what is shared between the two is the assertion, not an
// implementation.
//
// Both sides are DERIVED, never restated: the Go set comes from calling openClass()
// for every status declared in types.go (scanned by declaredInboxStatuses), and the
// TS set comes from the string literals isOpenItem compares against. A hand-written
// list here would drift the same way the two predicates did.

// tsOpenItemRE captures the body of `export function isOpenItem(...)`.
var tsOpenItemRE = regexp.MustCompile(`(?s)export function isOpenItem\([^)]*\)[^{]*\{(.*?)\n\}`)

// tsOpenStatusRE captures one whitelist entry: `item.status === "draft"`.
var tsOpenStatusRE = regexp.MustCompile(`\.status\s*===\s*"([^"]+)"`)

const webLabelsRelPath = "../web/src/lib/labels.ts"

func TestWebIsOpenItemMatchesGoOpenClass(t *testing.T) {
	tsOpen := webOpenStatuses(t)
	goOpen := goOpenStatusSet(t)

	if len(tsOpen) == 0 {
		t.Fatal("isOpenItem() exposes no status whitelist; an exclusion chain would silently make every unknown status a todo (the pre-P9 shape). Update this guard to the new form instead of deleting it")
	}
	if len(goOpen) == 0 {
		t.Fatal("openClass() classifies nothing as open; this guard would pass vacuously")
	}

	missing := make([]string, 0, len(goOpen))
	for status, name := range goOpen {
		if _, ok := tsOpen[string(status)]; !ok {
			missing = append(missing, name+" ("+string(status)+")")
		}
	}
	extra := make([]string, 0, len(tsOpen))
	for status := range tsOpen {
		if !goConsidersOpen(status, goOpen) {
			extra = append(extra, status)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 || len(extra) > 0 {
		t.Fatalf("the operator-todo predicate drifted between the two languages:\n"+
			"  open in Go (bridge/types.go openClass) but not in web/src/lib/labels.ts isOpenItem: %v\n"+
			"  open in TS but not in Go: %v\n"+
			"P9 was filed about exactly this pair disagreeing; `inbox list -open` and the console badge must answer the same question",
			missing, extra)
	}
}

// TestWebIsOpenItemStaysAWhitelist pins the SHAPE of the TS predicate, not just its
// current contents. `!==` chains are how the pre-P9 bug worked: every inequality is
// true for an unknown status, so the function returned true and any new backend
// status became a console todo by default. If the TS side is ever rewritten, this
// fails and the author has to decide the new shape deliberately — and update both
// guards.
func TestWebIsOpenItemStaysAWhitelist(t *testing.T) {
	body := webOpenItemBody(t)
	if strings.Contains(body, "!==") {
		t.Fatalf("isOpenItem() contains a `!==` exclusion: unknown statuses would default to \"todo\", which is the pre-P9 failure. Use an explicit whitelist:\n%s", body)
	}
	if !tsOpenStatusRE.MatchString(body) {
		t.Fatalf("isOpenItem() has no derivable status whitelist; update this guard to the new form instead of deleting it:\n%s", body)
	}
}

// TestWebParityGuardFailsLoudlyWithoutWebTree documents the deliberate choice not to
// skip: a guard that silently does not run is the same false promise as a guard that
// does not exist (the rule the Makefile's test-web-ci already follows). If the web
// tree is genuinely absent from a checkout, this test must be updated, not muted.
func TestWebParityGuardFailsLoudlyWithoutWebTree(t *testing.T) {
	if _, err := os.Stat(webLabelsRelPath); err != nil {
		t.Fatalf("%s is not readable from the bridge package directory: %v. "+
			"The parity guard must fail loudly rather than skip, because ./bridge is the only package the Aone gate runs",
			webLabelsRelPath, err)
	}
}

// webOpenStatuses derives the TS whitelist from source.
func webOpenStatuses(t *testing.T) map[string]bool {
	t.Helper()
	body := webOpenItemBody(t)
	out := map[string]bool{}
	for _, m := range tsOpenStatusRE.FindAllStringSubmatch(body, -1) {
		out[m[1]] = true
	}
	return out
}

func webOpenItemBody(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(webLabelsRelPath)
	if err != nil {
		t.Fatalf("read %s: %v (the parity guard fails loudly instead of skipping: see docs/testing.md §AoneCI)", webLabelsRelPath, err)
	}
	m := tsOpenItemRE.FindStringSubmatch(string(data))
	if m == nil {
		t.Fatalf("cannot find `export function isOpenItem(...)` in %s; update this guard instead of deleting it", webLabelsRelPath)
	}
	return m[1]
}

// goOpenStatusSet derives the Go open set by calling the production predicate for
// every declared status, so this guard cannot drift from openClass() itself.
func goOpenStatusSet(t *testing.T) map[InboxStatus]string {
	t.Helper()
	out := map[InboxStatus]string{}
	for name, status := range declaredInboxStatuses(t) {
		open, classified := status.openClass()
		if !classified {
			// TestInboxStatusOpenClassIsExhaustive owns this failure; report it here
			// too, because an unclassified status means the two languages cannot be
			// compared at all.
			t.Errorf("%s (%q) is not classified in openClass(); the parity comparison is meaningless until it takes a position", name, status)
			continue
		}
		if open {
			out[status] = name
		}
	}
	return out
}

// goConsidersOpen reports whether the Go predicate puts this status in the
// operator-todo set. A status the TS side calls open but Go does not is a drift
// whether Go classifies it closed or does not declare it at all; the declaration side
// is covered by declaredInboxStatuses and TestDeclaredStatusesCoverOpenClassification.
func goConsidersOpen(status string, goOpen map[InboxStatus]string) bool {
	for declared := range goOpen {
		if string(declared) == status {
			return true
		}
	}
	return false
}
