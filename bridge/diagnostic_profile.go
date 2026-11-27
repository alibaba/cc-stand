package bridge

import (
	"net/http"
	"runtime"
	"runtime/pprof"
	"strconv"
	"sync"
	"time"
)

// Sampling controls are process-wide. At most one request may own them; a
// canceled client releases sampling immediately. No public default pprof mux.
var diagnosticProfileMu sync.Mutex

func (s *Server) handleDiagnosticProfile(w http.ResponseWriter, r *http.Request) {
	if err := requireLocalOwnerControl(r, s.ownerControlToken); err != nil {
		http.Error(w, "owner-local control required", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	name := r.URL.Query().Get("name")
	if name != "mutex" && name != "block" && name != "goroutine" {
		http.Error(w, "name must be mutex, block or goroutine", http.StatusBadRequest)
		return
	}
	seconds := 10
	if raw := r.URL.Query().Get("seconds"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 30 {
			http.Error(w, "seconds must be 1..30", http.StatusBadRequest)
			return
		}
		seconds = n
	}
	if !diagnosticProfileMu.TryLock() {
		http.Error(w, "profile already running", http.StatusConflict)
		return
	}
	defer diagnosticProfileMu.Unlock()
	switch name {
	case "mutex":
		previous := runtime.SetMutexProfileFraction(1)
		defer runtime.SetMutexProfileFraction(previous)
	case "block":
		runtime.SetBlockProfileRate(1000000)
		defer runtime.SetBlockProfileRate(0)
	}
	if name != "goroutine" {
		timer := time.NewTimer(time.Duration(seconds) * time.Second)
		defer timer.Stop()
		select {
		case <-r.Context().Done():
			return
		case <-timer.C:
		}
	}
	if r.Context().Err() != nil {
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.pprof"`)
	// Standard runtime profiles are cumulative; compare successive captures for
	// an interval. Binary output contains stacks, not message payloads/locals.
	_ = pprof.Lookup(name).WriteTo(w, 0)
}
