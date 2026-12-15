package agentruntime

import (
	"testing"
	"time"
)

func TestLeakRegistryRecordSnapshotLoad(t *testing.T) {
	r := &LeakRegistry{}

	if got := r.Snapshot(); len(got) != 0 {
		t.Fatalf("fresh registry snapshot = %d entries, want 0", len(got))
	}

	r.Record(ProcessLeak{Owner: "opencode", PID: 123, Command: "opencode", Reason: "abandoned"})
	r.Record(ProcessLeak{Owner: "standalone-test", Command: "synthetic worker", Reason: "wedged", AbandonedAt: time.Now().Add(-time.Hour)})

	snap := r.Snapshot()
	if len(snap) != 2 {
		t.Fatalf("snapshot = %d entries, want 2", len(snap))
	}
	// Newest first.
	if snap[0].Owner != "opencode" {
		t.Fatalf("snapshot order: first entry = %+v, want the newest (opencode)", snap[0])
	}
	if snap[0].AbandonedAt.IsZero() {
		t.Fatal("Record did not stamp AbandonedAt")
	}
	if !snap[1].AbandonedAt.Before(snap[0].AbandonedAt) {
		t.Fatal("snapshot not sorted newest first")
	}

	// Snapshot is a copy: mutating it must not leak back into the registry.
	snap[0].Owner = "mutated"
	if got := r.Snapshot(); got[0].Owner != "opencode" {
		t.Fatalf("registry mutated through snapshot: %+v", got[0])
	}

	// Load replaces contents (restart restore path).
	r.Load([]ProcessLeak{{Owner: "restored", PID: 9}})
	got := r.Snapshot()
	if len(got) != 1 || got[0].Owner != "restored" {
		t.Fatalf("after Load snapshot = %+v, want single restored entry", got)
	}
}
