package agentruntime

import (
	"sort"
	"sync"
	"time"
)

// ProcessLeak records an agent process (or its abandoned teardown goroutines)
// that a session Close gave up on after its bounded budget expired. Entries
// are kept in memory and persisted by the harness so doctor and status
// surfaces can report them across restarts.
type ProcessLeak struct {
	// Owner identifies the adapter that recorded the leak (e.g. "opencode").
	Owner string `json:"owner"`
	// PID is the abandoned process id, or 0 when no process was owned
	// (e.g. an HTTP-stream session whose worker goroutines were abandoned).
	PID int `json:"pid"`
	// Command is the spawned binary, or a short descriptor for process-less
	// sessions. Arguments are never recorded: they can carry prompts, keys
	// and other private payloads.
	Command string `json:"command"`
	// AbandonedAt is the time the Close budget expired.
	AbandonedAt time.Time `json:"abandoned_at"`
	// Reason describes why the teardown gave up.
	Reason string `json:"reason"`
}

// LeakRegistry is the process-wide registry of abandoned agent teardowns.
// Adapters record into it from their bounded Close paths; diagnostics
// (doctor, /api/status) read from it.
type LeakRegistry struct {
	mu      sync.Mutex
	entries []ProcessLeak
}

var defaultLeakRegistry = &LeakRegistry{}

// DefaultLeakRegistry returns the process-wide leak registry.
func DefaultLeakRegistry() *LeakRegistry { return defaultLeakRegistry }

// Record adds a leak entry.
func (r *LeakRegistry) Record(entry ProcessLeak) {
	if entry.AbandonedAt.IsZero() {
		entry.AbandonedAt = time.Now()
	}
	r.mu.Lock()
	r.entries = append(r.entries, entry)
	r.mu.Unlock()
}

// Load replaces the registry contents with previously persisted entries.
// Used by the harness at startup to restore leaks across restarts.
func (r *LeakRegistry) Load(entries []ProcessLeak) {
	r.mu.Lock()
	r.entries = append([]ProcessLeak(nil), entries...)
	r.mu.Unlock()
}

// Snapshot returns a copy of all entries, newest first.
func (r *LeakRegistry) Snapshot() []ProcessLeak {
	r.mu.Lock()
	out := append([]ProcessLeak(nil), r.entries...)
	r.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		return out[i].AbandonedAt.After(out[j].AbandonedAt)
	})
	return out
}
