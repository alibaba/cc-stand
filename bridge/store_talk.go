package bridge

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	platformapi "github.com/alibaba/cc-stand/platform"
)

func copyTalkRecord(record *TalkRecord) (*TalkRecord, error) {
	if record == nil {
		return nil, nil
	}
	data, err := json.Marshal(record)
	if err != nil {
		return nil, fmt.Errorf("clone talk: %w", err)
	}
	var out TalkRecord
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("clone talk: %w", err)
	}
	return &out, nil
}

// Only committed, successfully serialized records reach snapshot reads.
func cloneTalkRecord(record *TalkRecord) *TalkRecord {
	out, _ := copyTalkRecord(record)
	return out
}

func (s *Store) Talk(id string) *TalkRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneTalkRecord(s.state.Talks[id])
}

// Talks returns independent snapshots ordered by creation time, then ID.
func (s *Store) Talks() []*TalkRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*TalkRecord, 0, len(s.state.Talks))
	for _, record := range s.state.Talks {
		if record != nil {
			out = append(out, cloneTalkRecord(record))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out
}

// Pending App inputs outlive normal history trimming. The incoming page is
// temporarily pinned too: its references commit immediately after the archive.
// This helper is called only under Store.mu, with no additional lock or I/O.
func (s *Store) talkMessagePinsLocked(historyID string, incoming []platformapi.Message) map[string]bool {
	pins := map[string]bool{}
	live := false
	for _, talk := range s.state.Talks {
		if talk.HistorySubscriptionID != historyID {
			continue
		}
		if talk.Active() {
			live = true
		}
		for _, ref := range talk.Pending {
			pins[ref.ID] = true
		}
		if talk.Active() {
			for _, ref := range talk.Buffered {
				pins[ref.ID] = true
			}
		}
	}
	if live {
		for _, msg := range incoming {
			pins[msg.ID] = true
		}
	}
	return pins
}

// CreateTalk records the route, request identity and initial outbound items in
// one transaction. Replaying the same ID and fingerprint never writes again.
func (s *Store) CreateTalk(record *TalkRecord, items ...*InboxItem) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if record == nil || strings.TrimSpace(record.ID) == "" || strings.TrimSpace(record.Fingerprint) == "" {
		return false, fmt.Errorf("create talk: id and fingerprint are required")
	}
	if s.db == nil || s.db.db == nil {
		return false, ErrStoreClosed
	}
	if previous := s.state.Talks[record.ID]; previous != nil {
		if previous.Fingerprint != record.Fingerprint {
			return false, fmt.Errorf("talk %q: request fingerprint conflict", record.ID)
		}
		return false, nil
	}
	candidate, err := copyTalkRecord(record)
	if err != nil {
		return false, err
	}
	if err := s.commitTalkLocked(candidate, items); err != nil {
		return false, err
	}
	return true, nil
}

// MutateTalk never publishes the callback's candidate before its KV and inbox
// writes commit. The callback must not call Store methods or perform I/O.
func (s *Store) MutateTalk(id string, fn func(*TalkRecord) error, items ...*InboxItem) (*TalkRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil || s.db.db == nil {
		return nil, ErrStoreClosed
	}
	previous := s.state.Talks[id]
	if previous == nil {
		return nil, os.ErrNotExist
	}
	candidate := cloneTalkRecord(previous)
	if fn != nil {
		if err := fn(candidate); err != nil {
			return nil, err
		}
	}
	if candidate.ID != id || candidate.RequestID != previous.RequestID || candidate.Fingerprint != previous.Fingerprint {
		return nil, fmt.Errorf("talk %q: request identity is immutable", id)
	}
	if err := s.commitTalkLocked(candidate, items); err != nil {
		return nil, err
	}
	return cloneTalkRecord(candidate), nil
}

// talksShareSource compares the frozen physical destination. Profile selectors
// must already have been normalized by bridge before CreateTalk is called.
func talksShareSource(a, b *TalkRecord) bool {
	if a.Subscription.Platform != b.Subscription.Platform || a.Subscription.Source.Profile != b.Subscription.Source.Profile {
		return false
	}
	x, y := a.Subscription.Source, b.Subscription.Source
	if x.Type != y.Type {
		return false
	}
	if x.ConversationID != "" && x.ConversationID == y.ConversationID {
		return true
	}
	if x.Type == "user" {
		if x.TargetOpenID != "" && y.TargetOpenID != "" {
			return x.TargetOpenID == y.TargetOpenID
		}
		return x.Target != "" && x.Target == y.Target
	}
	return x.Target != "" && x.Target == y.Target
}

func (s *Store) commitTalkLocked(candidate *TalkRecord, items []*InboxItem) error {
	// The mutation callback may retain its argument; detach once more before
	// publishing so a caller can never mutate the committed map through it.
	stored, err := copyTalkRecord(candidate)
	if err != nil {
		return err
	}
	candidate = stored
	if candidate.Subscription.ID != candidate.ID {
		return fmt.Errorf("talk %q: temporary action owner id must match talk id", candidate.ID)
	}
	if candidate.Active() {
		for id, existing := range s.state.Talks {
			if id != candidate.ID && existing.Active() && talksShareSource(existing, candidate) {
				return fmt.Errorf("talk %q: route conflict with talk %q", candidate.ID, id)
			}
		}
	}
	next := make(map[string]*TalkRecord, len(s.state.Talks)+1)
	for id, record := range s.state.Talks {
		next[id] = record
	}
	next[candidate.ID] = candidate
	stagedItems := make(map[string]*InboxItem, len(items))
	for _, item := range items {
		handback := item != nil && !candidate.Active() && candidate.PolicySubscriptionID != "" && item.SubscriptionID == candidate.PolicySubscriptionID && candidate.HandbackItemID == item.ID && item.TalkReturnID == candidate.ID && item.TalkID == "" && item.ActionPlan == nil
		if item == nil || strings.TrimSpace(item.ID) == "" || (item.SubscriptionID != candidate.Subscription.ID && !handback) {
			return fmt.Errorf("talk %q: outbound item must belong to its temporary owner", candidate.ID)
		}
		if _, duplicate := stagedItems[item.ID]; duplicate {
			return fmt.Errorf("talk %q: duplicate outbound item %q", candidate.ID, item.ID)
		}
		if existing := s.state.Inbox[item.ID]; existing != nil && existing.SubscriptionID != item.SubscriptionID {
			return fmt.Errorf("talk %q: outbound item %q belongs to a different owner", candidate.ID, item.ID)
		}
		if summary, archived := s.inboxSummaries[item.ID]; archived && summary.SubscriptionID != item.SubscriptionID {
			return fmt.Errorf("talk %q: archived item %q belongs to a different owner", candidate.ID, item.ID)
		}
		stagedItems[item.ID] = cloneInboxItem(item)
	}
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.db.persistKV(tx, "talks", next); err != nil {
		return fmt.Errorf("persist talks: %w", err)
	}
	sizes := make(map[string]int, len(stagedItems))
	for id, item := range stagedItems {
		size, err := s.db.persistInboxItem(tx, id, item)
		if err != nil {
			return fmt.Errorf("persist talk inbox item %q: %w", id, err)
		}
		sizes[id] = size
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit talk: %w", err)
	}
	s.state.Talks = next
	for id, item := range stagedItems {
		s.state.Inbox[id] = item
		delete(s.inboxSummaries, id)
		s.noteResidentItemLocked(id, item, sizes[id])
		rememberProxyProviderSessionIDs(s.proxyProviderSessionIDs, item)
	}
	return nil
}
