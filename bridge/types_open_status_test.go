package bridge

import (
	"os"
	"regexp"
	"testing"
)

// declaredInboxStatusRE matches the constant declarations in types.go, e.g.
//
//	StatusPendingReply InboxStatus = "pending_reply"
//
// It is anchored on the InboxStatus type so unrelated string constants in the
// same block are not picked up.
var declaredInboxStatusRE = regexp.MustCompile(`(?m)^\t(Status\w+)\s+InboxStatus\s+=\s+"([^"]+)"`)

// declaredInboxStatuses scans the source for every declared InboxStatus. The
// point is that the list is derived rather than restated: a hand-written slice
// would drift the moment someone adds a status, which is exactly the failure
// this guard exists to catch.
func declaredInboxStatuses(t *testing.T) map[string]InboxStatus {
	t.Helper()
	data, err := os.ReadFile("types.go")
	if err != nil {
		t.Fatalf("read types.go: %v", err)
	}
	matches := declaredInboxStatusRE.FindAllStringSubmatch(string(data), -1)
	if len(matches) < 8 {
		t.Fatalf("found only %d InboxStatus declarations; the regexp no longer matches the source shape", len(matches))
	}
	out := make(map[string]InboxStatus, len(matches))
	for _, m := range matches {
		out[m[1]] = InboxStatus(m[2])
	}
	return out
}

// TestInboxStatusOpenClassIsExhaustive forces every declared status to take a
// position on the operator-todo question. Without it a new status falls into the
// conservative default on the Go side while the TypeScript mirror keeps its own
// list, and `inbox list -open` and the console badge silently disagree from the
// day the status ships — the drift P9 was filed about, reintroduced.
func TestInboxStatusOpenClassIsExhaustive(t *testing.T) {
	declared := declaredInboxStatuses(t)
	for name, status := range declared {
		open, classified := status.openClass()
		if !classified {
			t.Errorf("%s (%q) is not classified in openClass(); add it to an explicit case so the CLI and the web console cannot drift", name, status)
			continue
		}
		if open != status.IsOpen() {
			t.Errorf("%s: openClass()=%v but IsOpen()=%v", name, open, status.IsOpen())
		}
	}
}

// TestInboxStatusOpenClassification pins the current semantics, so a change to
// any single status is a deliberate, reviewed decision rather than a side effect.
func TestInboxStatusOpenClassification(t *testing.T) {
	open := []InboxStatus{StatusDraft, StatusFailed}
	notOpen := []InboxStatus{
		StatusQueued, StatusProcessing, StatusSent, StatusIgnored,
		StatusSuperseded, StatusPendingReply,
	}
	for _, s := range open {
		if !s.IsOpen() {
			t.Errorf("%q must be open (waiting on the operator)", s)
		}
	}
	for _, s := range notOpen {
		if s.IsOpen() {
			t.Errorf("%q must not be open", s)
		}
	}
	// pending_reply deserves an explicit assertion: it is the Agent talking to the
	// operator ("对你说"), not a todo, and misclassifying it is the exact bug
	// reported from the field.
	if StatusPendingReply.IsOpen() {
		t.Error("pending_reply must not count as an operator todo")
	}
	// Unknown statuses are conservatively not open, and are reported as
	// unclassified so the exhaustiveness guard above can see them.
	if open, classified := InboxStatus("brand_new_status").openClass(); open || classified {
		t.Errorf("unknown status: open=%v classified=%v, want false/false", open, classified)
	}
	if InboxStatus("brand_new_status").IsOpen() {
		t.Error("an unknown status must not be invented into a todo")
	}
}

// TestDeclaredStatusesCoverOpenClassification is the inverse guard: every status
// openClass() names must actually be declared, so the switch cannot keep a stale
// entry for a status that was renamed or removed.
func TestDeclaredStatusesCoverOpenClassification(t *testing.T) {
	declared := declaredInboxStatuses(t)
	declaredValues := make(map[InboxStatus]string, len(declared))
	for name, status := range declared {
		declaredValues[status] = name
	}
	classified := []InboxStatus{
		StatusDraft, StatusFailed,
		StatusQueued, StatusProcessing, StatusSent, StatusIgnored,
		StatusSuperseded, StatusPendingReply,
	}
	if len(classified) != len(declared) {
		t.Errorf("openClass handles %d statuses but types.go declares %d", len(classified), len(declared))
	}
	seen := map[InboxStatus]bool{}
	for _, s := range classified {
		if seen[s] {
			t.Errorf("status %q listed twice", s)
		}
		seen[s] = true
		if _, ok := declaredValues[s]; !ok {
			t.Errorf("openClass handles %q but no such status is declared in types.go", s)
		}
	}
}
