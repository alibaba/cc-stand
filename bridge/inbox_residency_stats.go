package bridge

// Inbox residency observability (P51 audit, docs/inbox-residency-audit-20260820.md).
//
// These counters are observation-only: they never gate or alter read/write
// behavior, so later residency refactors keep the instrumentation even when
// the access paths move. All fields are maintained under Store.mu.

import (
	"encoding/json"
)

// Read-purpose tags classify why a caller touched the inbox, mirroring the
// audit's reader classes (recovery / engine scan / UI list / routing /
// delivery guard / dedup / aggregate / point / merged archive listing).
const (
	InboxReadPurposeRecovery    = "recovery"
	InboxReadPurposeEngineScan  = "engine_scan"
	InboxReadPurposeUIList      = "ui_list"
	InboxReadPurposeRouting     = "routing"
	InboxReadPurposeGuard       = "guard"
	InboxReadPurposeDedup       = "dedup"
	InboxReadPurposeAggregate   = "aggregate"
	InboxReadPurposePoint       = "point"
	InboxReadPurposeMerged      = "merged"
	InboxReadPurposeUnspecified = "unspecified"
)

// InboxResidencyStats is the health-view projection of inbox residency:
// resident population, estimated footprint, cold-archive read traffic and
// per-purpose read counts.
type InboxResidencyStats struct {
	ResidentRounds     int64            `json:"resident_rounds"`
	ArchivedSummaries  int64            `json:"archived_summaries"`
	EstimatedBytes     int64            `json:"estimated_resident_bytes"`
	StartupRowsLoaded  int64            `json:"startup_rows_loaded"`
	ArchivedReads      int64            `json:"archived_point_reads"`
	Rehydrations       int64            `json:"cold_rehydrations"`
	Evictions          int64            `json:"terminal_evictions"`
	RoundsReadTerminal int64            `json:"rounds_read_terminal"`
	RoundsReadOpen     int64            `json:"rounds_read_non_terminal"`
	ReadsByPurpose     map[string]int64 `json:"reads_by_purpose"`
}

// inboxReadStats holds the mutable counters. Zero value is usable.
type inboxReadStats struct {
	readsByPurpose     map[string]int64
	roundsReadTerminal int64
	roundsReadOpen     int64
	archivedReads      int64
	rehydrations       int64
	evictions          int64
	startupRowsLoaded  int64
}

func newInboxReadStats() *inboxReadStats {
	return &inboxReadStats{readsByPurpose: map[string]int64{}}
}

// countListReadLocked records one list-shaped read and the status classes of
// the rounds it returned. Callers must hold s.mu.
func (s *Store) countListReadLocked(purpose string, items []*InboxItem) {
	if s.readStats == nil {
		return
	}
	if purpose == "" {
		purpose = InboxReadPurposeUnspecified
	}
	s.readStats.readsByPurpose[purpose]++
	for _, item := range items {
		if item == nil {
			continue
		}
		if isTerminalStatus(item.Status) {
			s.readStats.roundsReadTerminal++
		} else {
			s.readStats.roundsReadOpen++
		}
	}
}

// countPurposeReadLocked records one non-list read (point lookup, dedup
// probe, aggregate scan). Callers must hold s.mu.
func (s *Store) countPurposeReadLocked(purpose string) {
	if s.readStats == nil {
		return
	}
	if purpose == "" {
		purpose = InboxReadPurposeUnspecified
	}
	s.readStats.readsByPurpose[purpose]++
}

// noteResidentItemLocked keeps the estimated resident footprint in sync with
// state.Inbox. size is the persisted row size when the caller just persisted
// the item; a non-positive size falls back to marshaling the item. Callers
// must hold s.mu.
func (s *Store) noteResidentItemLocked(id string, item *InboxItem, size int) {
	if s.residentSizes == nil {
		s.residentSizes = map[string]int{}
	}
	if prev, ok := s.residentSizes[id]; ok {
		s.residentBytes -= int64(prev)
		delete(s.residentSizes, id)
	}
	if item == nil {
		return
	}
	if size <= 0 {
		if encoded, err := json.Marshal(item); err == nil {
			size = len(encoded)
		}
	}
	if size <= 0 {
		return
	}
	s.residentSizes[id] = size
	s.residentBytes += int64(size)
}

// syncResidentSizesLocked rebuilds the footprint estimate from the current
// resident set; used after full-state writes where per-item hooks are
// impractical. Callers must hold s.mu.
func (s *Store) syncResidentSizesLocked() {
	s.residentSizes = map[string]int{}
	s.residentBytes = 0
	for id, item := range s.state.Inbox {
		s.noteResidentItemLocked(id, item, 0)
	}
}

// ResidencyStats returns a snapshot of the residency counters for health
// endpoints and diagnostics.
func (s *Store) ResidencyStats() InboxResidencyStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.residencyStatsLocked()
}

func (s *Store) residencyStatsLocked() InboxResidencyStats {
	if s.readStats == nil || s.state == nil {
		return InboxResidencyStats{}
	}
	stats := InboxResidencyStats{
		ResidentRounds:     int64(len(s.state.Inbox)),
		ArchivedSummaries:  int64(len(s.inboxSummaries)),
		EstimatedBytes:     s.residentBytes,
		StartupRowsLoaded:  s.readStats.startupRowsLoaded,
		ArchivedReads:      s.readStats.archivedReads,
		Rehydrations:       s.readStats.rehydrations,
		Evictions:          s.readStats.evictions,
		RoundsReadTerminal: s.readStats.roundsReadTerminal,
		RoundsReadOpen:     s.readStats.roundsReadOpen,
		ReadsByPurpose:     make(map[string]int64, len(s.readStats.readsByPurpose)),
	}
	for purpose, count := range s.readStats.readsByPurpose {
		stats.ReadsByPurpose[purpose] = count
	}
	return stats
}

// Snapshot is observation-only and never waits for a writer or a database.
func (s *Store) ResidencyStatsSnapshot() InboxResidencyStats {
	p := s.healthSnapshot.Load()
	if p == nil {
		return InboxResidencyStats{}
	}
	out := *p
	out.ReadsByPurpose = make(map[string]int64, len(p.ReadsByPurpose))
	for k, v := range p.ReadsByPurpose {
		out.ReadsByPurpose[k] = v
	}
	return out
}
func (s *Store) publishResidencyStatsLocked() {
	stats := s.residencyStatsLocked()
	s.healthSnapshot.Store(&stats)
}
