package bridge

import (
	"fmt"
	"strings"
	"time"
)

const (
	executionProgressMinInterval = time.Minute
	executionProgressSummaryMax  = 1000
)

type ExternalExecuteProgressRequest struct {
	ItemID     string                `json:"item_id"`
	ExecID     string                `json:"exec_id"`
	SessionID  string                `json:"session_id,omitempty"`
	Sequence   int64                 `json:"sequence,omitempty"`
	Kind       ExecutionProgressKind `json:"kind"`
	Summary    string                `json:"summary"`
	OccurredAt time.Time             `json:"occurred_at,omitempty"`
}

type ExternalExecuteProgressResult struct {
	Status          string `json:"status"`
	CurrentSequence int64  `json:"current_sequence"`
	RoundID         string `json:"round_id,omitempty"`
	Control         string `json:"control,omitempty"`
}

// RecordExternalExecuteProgress persists one structured execution fact. It
// never sends a DingTalk message: a visible event becomes a separate Progress
// Round and must still pass Proxy + Turn decision + send policy.
func (e *Engine) RecordExternalExecuteProgress(request ExternalExecuteProgressRequest) (ExternalExecuteProgressResult, error) {
	request.ItemID = strings.TrimSpace(request.ItemID)
	request.ExecID = strings.TrimSpace(request.ExecID)
	request.SessionID = strings.TrimSpace(request.SessionID)
	request.Summary = strings.TrimSpace(request.Summary)
	if (request.ItemID == "") != (request.ExecID == "") {
		return ExternalExecuteProgressResult{}, fmt.Errorf("item_id and exec_id must be provided together")
	}
	if request.ExecID == "" && request.SessionID == "" {
		return ExternalExecuteProgressResult{}, fmt.Errorf("execution binding or session_id is required")
	}
	if request.Sequence < 0 {
		return ExternalExecuteProgressResult{}, fmt.Errorf("sequence must not be negative")
	}
	if request.Kind != ExecutionProgressMilestone && request.Kind != ExecutionProgressInputRequired {
		return ExternalExecuteProgressResult{}, fmt.Errorf("unsupported execution progress kind %q", request.Kind)
	}
	if request.Summary == "" {
		return ExternalExecuteProgressResult{}, fmt.Errorf("summary is required")
	}
	if len([]rune(request.Summary)) > executionProgressSummaryMax {
		return ExternalExecuteProgressResult{}, fmt.Errorf("summary exceeds %d characters", executionProgressSummaryMax)
	}
	e.executionProgressMu.Lock()
	defer e.executionProgressMu.Unlock()
	if request.ExecID == "" {
		// The existing lease table includes named and ephemeral executions,
		// even before their child PID is registered. Never choose an arbitrary
		// match or fall back from an explicit (possibly stale) execution ID.
		e.mu.Lock()
		candidates := make(map[string]string)
		for execID, proc := range e.executionProcesses {
			if proc.Complete.SessionID == request.SessionID {
				candidates[execID] = proc.ItemID
			}
		}
		e.mu.Unlock()
		for execID, itemID := range candidates {
			origin := e.store.ItemSnapshot(itemID)
			if origin == nil || origin.UserInterrupted || isUserFinalStatus(origin.Status) || !activeExecutionContains(origin.ActiveExecIDs, execID) {
				continue
			}
			if request.ExecID != "" {
				return ExternalExecuteProgressResult{}, fmt.Errorf("session_id matches multiple active executions")
			}
			request.ItemID, request.ExecID = itemID, execID
		}
		if request.ExecID == "" {
			return ExternalExecuteProgressResult{}, fmt.Errorf("session_id has no active execution")
		}
	}
	receivedAt := time.Now()
	e.mu.Lock()
	proc := e.executionProcesses[request.ExecID]
	e.mu.Unlock()
	ephemeral := false
	if proc != nil {
		if proc.ItemID != request.ItemID {
			return ExternalExecuteProgressResult{}, fmt.Errorf("exec_id %q belongs to item %q", request.ExecID, proc.ItemID)
		}
		expectedSessionID := strings.TrimSpace(proc.Complete.SessionID)
		if expectedSessionID != "" && request.SessionID != expectedSessionID {
			return ExternalExecuteProgressResult{}, fmt.Errorf("exec_id %q belongs to session %q", request.ExecID, expectedSessionID)
		}
		ephemeral = proc.Complete.Ephemeral
	}

	origin := e.store.ItemSnapshot(request.ItemID)
	if origin == nil {
		return ExternalExecuteProgressResult{}, fmt.Errorf("inbox item %q not found", request.ItemID)
	}
	stateIndex := executionProgressStateIndex(origin.ExecutionProgressStates, request.ExecID)
	if request.Kind == ExecutionProgressInputRequired && ephemeral {
		current := int64(0)
		if stateIndex >= 0 {
			current = origin.ExecutionProgressStates[stateIndex].LastSequence
		}
		return ExternalExecuteProgressResult{Status: "unsupported", CurrentSequence: current, Control: "stop"}, nil
	}
	if stateIndex >= 0 {
		state := origin.ExecutionProgressStates[stateIndex]
		if state.WaitingInput {
			return ExternalExecuteProgressResult{Status: "waiting_input", CurrentSequence: state.LastSequence, Control: "stop"}, nil
		}
		if request.Sequence == 0 && state.LastEvent.Kind == request.Kind && state.LastEvent.Summary == request.Summary {
			control := ""
			if request.Kind == ExecutionProgressInputRequired {
				control = "stop"
			}
			return ExternalExecuteProgressResult{Status: "duplicate", CurrentSequence: state.LastSequence, Control: control}, nil
		}
		if request.Sequence > 0 && request.Sequence < state.LastSequence {
			return ExternalExecuteProgressResult{Status: "stale", CurrentSequence: state.LastSequence}, nil
		}
		if request.Sequence > 0 && request.Sequence == state.LastSequence {
			status := "stale"
			control := ""
			if state.LastEvent.Kind == request.Kind && state.LastEvent.Summary == request.Summary {
				status = "duplicate"
				if request.Kind == ExecutionProgressInputRequired {
					control = "stop"
				}
			}
			return ExternalExecuteProgressResult{Status: status, CurrentSequence: state.LastSequence, Control: control}, nil
		}
	}
	if origin.UserInterrupted || isUserFinalStatus(origin.Status) || !activeExecutionContains(origin.ActiveExecIDs, request.ExecID) {
		current := int64(0)
		if stateIndex >= 0 {
			current = origin.ExecutionProgressStates[stateIndex].LastSequence
		}
		return ExternalExecuteProgressResult{Status: "finished", CurrentSequence: current}, nil
	}
	sub, ok := e.subscription(origin.SubscriptionID)
	if !ok {
		return ExternalExecuteProgressResult{}, fmt.Errorf("subscription %q not found", origin.SubscriptionID)
	}
	if request.Sequence == 0 {
		request.Sequence = 1
		if stateIndex >= 0 {
			request.Sequence = origin.ExecutionProgressStates[stateIndex].LastSequence + 1
		}
	}

	event := ExecutionProgressEvent{
		ExecID: request.ExecID, ItemID: request.ItemID, SessionID: request.SessionID,
		Sequence: request.Sequence, Kind: request.Kind, Summary: request.Summary, OccurredAt: receivedAt,
	}
	now := receivedAt
	visible := request.Kind == ExecutionProgressInputRequired
	coalesceRoundID := ""
	if request.Kind == ExecutionProgressMilestone {
		if stateIndex >= 0 {
			state := origin.ExecutionProgressStates[stateIndex]
			for index := len(state.RoundIDs) - 1; index >= 0; index-- {
				candidateID := state.RoundIDs[index]
				candidate := e.store.ItemSnapshot(candidateID)
				if previous, ok := executionProgressRoundEvent(candidate); ok && previous.Kind == ExecutionProgressMilestone {
					if candidate.Status == StatusQueued {
						visible = true
						coalesceRoundID = candidateID
					}
					break
				}
			}
		}
		if coalesceRoundID == "" {
			visible = stateIndex < 0 || origin.ExecutionProgressStates[stateIndex].LastVisible.IsZero() ||
				now.Sub(origin.ExecutionProgressStates[stateIndex].LastVisible) >= executionProgressMinInterval
		}
	}
	var round *InboxItem
	if visible {
		w := e.workerFor(sub)
		round = w.newExecutionProgressRound(sub, event, origin)
	}

	committed := false
	actuallyVisible := visible
	updated, createdIDs, err := e.store.MutateItemAndRelated(origin.ID, []string{coalesceRoundID}, []*InboxItem{round}, func(i *InboxItem, related map[string]*InboxItem) bool {
		if i.UserInterrupted || isUserFinalStatus(i.Status) || !activeExecutionContains(i.ActiveExecIDs, request.ExecID) {
			return false
		}
		index := executionProgressStateIndex(i.ExecutionProgressStates, request.ExecID)
		if index < 0 {
			i.ExecutionProgressStates = append(i.ExecutionProgressStates, ExecutionProgressState{ExecID: request.ExecID})
			index = len(i.ExecutionProgressStates) - 1
		}
		state := &i.ExecutionProgressStates[index]
		if request.Sequence <= state.LastSequence {
			return false
		}
		state.LastSequence = request.Sequence
		state.LastEvent = event
		if coalesceRoundID != "" {
			previous := related[coalesceRoundID]
			if previous == nil || previous.Status != StatusQueued {
				actuallyVisible = false
			} else {
				previous.Status = StatusSuperseded
				previous.UpdatedAt = now
			}
		}
		if actuallyVisible {
			if coalesceRoundID == "" {
				state.LastVisible = now
			}
			state.RoundIDs = appendUniqueStrings(state.RoundIDs, round.ID)
		}
		if request.Kind == ExecutionProgressInputRequired {
			state.WaitingInput = true
		}
		i.UpdatedAt = now
		committed = true
		return actuallyVisible
	})
	if err != nil {
		return ExternalExecuteProgressResult{}, fmt.Errorf("persist execution progress: %w", err)
	}
	if !committed {
		latest := e.store.ItemSnapshot(origin.ID)
		current := int64(0)
		if latest != nil {
			if index := executionProgressStateIndex(latest.ExecutionProgressStates, request.ExecID); index >= 0 {
				current = latest.ExecutionProgressStates[index].LastSequence
			}
		}
		return ExternalExecuteProgressResult{Status: "finished", CurrentSequence: current}, nil
	}
	e.emit("inbox_updated", updated)
	if !actuallyVisible {
		return ExternalExecuteProgressResult{Status: "throttled", CurrentSequence: request.Sequence}, nil
	}
	created := len(createdIDs) > 0
	e.workerFor(sub).activateExecutionProgressRound(round, created)
	status := "accepted"
	control := ""
	if coalesceRoundID != "" {
		status = "coalesced"
	}
	if request.Kind == ExecutionProgressInputRequired {
		control = "stop"
	}
	return ExternalExecuteProgressResult{
		Status: status, CurrentSequence: request.Sequence, RoundID: round.ID, Control: control,
	}, nil
}

func executionProgressStateIndex(states []ExecutionProgressState, execID string) int {
	for index := range states {
		if states[index].ExecID == execID {
			return index
		}
	}
	return -1
}

func executionProgressRoundEvent(item *InboxItem) (ExecutionProgressEvent, bool) {
	if item == nil || len(item.ExecutionProgress) != 1 {
		return ExecutionProgressEvent{}, false
	}
	event := item.ExecutionProgress[0]
	if event.ExecID == "" || event.ItemID == "" || event.Sequence <= 0 {
		return ExecutionProgressEvent{}, false
	}
	return event, true
}

func (e *Engine) executionProgressRoundCurrent(item *InboxItem) bool {
	event, ok := executionProgressRoundEvent(item)
	if !ok {
		return true
	}
	origin := e.store.ItemSnapshot(event.ItemID)
	if origin == nil || origin.UserInterrupted || isUserFinalStatus(origin.Status) {
		return false
	}
	index := executionProgressStateIndex(origin.ExecutionProgressStates, event.ExecID)
	if index < 0 {
		return false
	}
	state := origin.ExecutionProgressStates[index]
	if event.Kind == ExecutionProgressInputRequired && state.WaitingInput {
		for _, roundID := range state.RoundIDs {
			if roundID == item.ID {
				return true
			}
		}
		return false
	}
	if !activeExecutionContains(origin.ActiveExecIDs, event.ExecID) {
		return false
	}
	for _, roundID := range state.RoundIDs {
		if roundID == item.ID {
			return true
		}
	}
	return false
}

func pendingExecutionInput(item *InboxItem, execID string) (ExecutionProgressEvent, bool) {
	if item == nil {
		return ExecutionProgressEvent{}, false
	}
	index := executionProgressStateIndex(item.ExecutionProgressStates, execID)
	if index < 0 {
		return ExecutionProgressEvent{}, false
	}
	state := item.ExecutionProgressStates[index]
	return state.LastEvent, state.WaitingInput && state.LastEvent.Kind == ExecutionProgressInputRequired
}

func executionProgressRoundIDs(item *InboxItem, execID string) []string {
	if item == nil {
		return nil
	}
	index := executionProgressStateIndex(item.ExecutionProgressStates, execID)
	if index < 0 {
		return nil
	}
	return append([]string(nil), item.ExecutionProgressStates[index].RoundIDs...)
}

func (e *Engine) waitingExecutionProgressRelatedIDs(sessionID string) []string {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	seen := make(map[string]bool)
	for _, item := range e.store.ListInboxFor(InboxReadPurposeEngineScan) {
		for _, state := range item.ExecutionProgressStates {
			if !state.WaitingInput || strings.TrimSpace(state.LastEvent.SessionID) != sessionID {
				continue
			}
			seen[item.ID] = true
			for _, roundID := range state.RoundIDs {
				seen[roundID] = true
			}
		}
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	return ids
}

func clearWaitingExecutionProgressForSession(item *InboxItem, sessionID string, now time.Time) bool {
	if item == nil || sessionID == "" {
		return false
	}
	changed := false
	for index := range item.ExecutionProgressStates {
		state := &item.ExecutionProgressStates[index]
		if state.WaitingInput && strings.TrimSpace(state.LastEvent.SessionID) == sessionID {
			state.WaitingInput = false
			changed = true
		}
	}
	if event, ok := executionProgressRoundEvent(item); ok &&
		event.Kind == ExecutionProgressInputRequired && strings.TrimSpace(event.SessionID) == sessionID &&
		(item.Status == StatusQueued || item.Status == StatusProcessing || item.Status == StatusDraft) {
		item.Status = StatusSuperseded
		changed = true
	}
	if changed {
		item.UpdatedAt = now
	}
	return changed
}

func supersedeExecutionProgressRounds(related map[string]*InboxItem, keepKind ExecutionProgressKind) {
	now := time.Now()
	for _, round := range related {
		event, ok := executionProgressRoundEvent(round)
		if !ok || (keepKind != "" && event.Kind == keepKind) {
			continue
		}
		if round.Status == StatusQueued || round.Status == StatusProcessing || round.Status == StatusDraft {
			round.Status = StatusSuperseded
			round.UpdatedAt = now
		}
	}
}
