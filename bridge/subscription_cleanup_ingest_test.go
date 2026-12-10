package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// Reuse the history fake, adding real image bytes and an exact download ledger.
// No DWS binary, discovery, server, or production Agent is involved.
type subscriptionCleanupIngestPlatform struct {
	subscriptionSyncPlatform
	downloads []string
}

func (p *subscriptionCleanupIngestPlatform) DownloadMedia(ctx context.Context, msg platformapi.Message, _, path string) error {
	p.mu.Lock()
	p.downloads = append(p.downloads, msg.ID)
	p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(fakeGIFBytes), 0600)
}

func newSubscriptionCleanupIngestFixture(t *testing.T) (*cleanupFixture, *Engine, *subscriptionCleanupIngestPlatform) {
	t.Helper()
	f := newCleanupFixture(t)
	fake := &subscriptionCleanupIngestPlatform{}
	platforms := platformapi.NewRegistry()
	platforms.MustRegister(platformapi.Definition{Type: "dingtalkdws", New: func(map[string]any) (platformapi.Transport, error) {
		return fake, nil
	}})
	var agentCalls atomic.Int32
	agents := agentruntime.NewRegistry()
	agents.MustRegister(agentruntime.Definition{Type: "cleanup-no-agent", New: func(map[string]any) (agentruntime.Agent, error) {
		agentCalls.Add(1)
		return nil, errors.New("cleanup ingestion must not start an Agent")
	}})
	f.cfg.Runtime.ListenInterval = time.Second
	f.cfg.Runtime.MaxConcurrentSessions = 1
	f.cfg.Platforms = map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws"}}
	f.cfg.Agents = map[string]dingconfig.AgentConfig{
		"subscription_proxy": {Type: "cleanup-no-agent"},
		"execution":          {Type: "cleanup-no-agent"},
	}
	for i := range f.cfg.Subscriptions {
		sub := &f.cfg.Subscriptions[i]
		sub.Source.Target = sub.Source.ConversationID
		sub.TriggerScope = "others"
		sub.TriggerKeywords = []string{"cleanup-trigger-never-matches"}
	}
	f.cfg.ApplyDefaults()
	job := f.queue(SubscriptionCleanupMessages)
	f.reopen(true)
	if result := f.result(); result.Status != "completed" {
		t.Fatalf("cleanup did not complete: %+v", result)
	}
	if cutoff := f.store.SubscriptionCleanupCutoff("target"); cutoff.IsZero() || cutoff.UnixMilli() != job.Cutoff.UnixMilli() {
		t.Fatalf("cleanup cutoff = %v, want %v", cutoff, job.Cutoff)
	}
	f.assertOtherUnchanged()
	e, err := OpenEngine(f.cfg, f.store, "", platforms, agents)
	if err != nil {
		t.Fatal(err)
	}
	e.SetSelfInfo(&platformapi.SelfInfo{UserID: "cleanup-self", OpenID: "cleanup-self-open", Name: "Cleanup Self"})
	e.SetBatchWindow(24 * time.Hour)
	t.Cleanup(func() {
		e.suspendPendingTriggerReactionWorkers()
		if agentCalls.Load() != 0 || fake.sent() != 0 {
			t.Errorf("unexpected side effects: agents=%d sends=%d", agentCalls.Load(), fake.sent())
		}
	})
	return f, e, fake
}

func subscriptionCleanupIngestMessages(sub dingconfig.SubscriptionConfig, cutoff time.Time) []platformapi.Message {
	var messages []platformapi.Message
	for _, spec := range []struct {
		id string
		at int64
	}{
		{"cleanup-old", cutoff.Add(-time.Millisecond).UnixMilli()},
		{"cleanup-equal", cutoff.UnixMilli()},
		{"cleanup-unknown", 0},
		{"cleanup-new", cutoff.Add(time.Millisecond).UnixMilli()},
	} {
		messages = append(messages, platformapi.Message{
			ID: spec.id, OpenMessageID: spec.id, Platform: sub.Platform,
			ConversationID: sub.Source.ConversationID, SenderUserID: "cleanup-peer",
			Content: "synthetic cleanup input", CreateTimeUnixMilli: spec.at,
			Attachments: []platformapi.Attachment{{Kind: "image", Type: "mediaId", ResourceID: "media-" + spec.id}},
		})
	}
	return messages
}

func assertSubscriptionCleanupIngestMessages(t *testing.T, store *Store, subID string, want []string, downloaded bool) {
	t.Helper()
	ids := []string{"cleanup-old", "cleanup-equal", "cleanup-unknown", "cleanup-new"}
	stored := store.StoredMessages(subID, ids)
	var got []string
	for id, msg := range stored {
		got = append(got, id)
		if msg.Content != "synthetic cleanup input" {
			t.Errorf("%s/%s: persisted content changed", subID, id)
		}
		if downloaded {
			if len(msg.Attachments) != 1 || msg.Attachments[0].LocalPath == "" || msg.Attachments[0].Error != "" {
				t.Fatalf("%s/%s: prepared attachment not persisted: %+v", subID, id, msg.Attachments)
			}
			if _, err := verifiedImageMime(msg.Attachments[0].LocalPath); err != nil {
				t.Fatalf("%s/%s: downloaded image missing: %v", subID, id, err)
			}
		}
	}
	slices.Sort(got)
	want = slices.Clone(want)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%s persisted IDs = %v, want %v", subID, got, want)
	}
}

func assertSubscriptionCleanupIngestPending(t *testing.T, e *Engine, subID string, want []string) {
	t.Helper()
	e.mu.Lock()
	w := e.workers[subID]
	e.mu.Unlock()
	if w == nil {
		if len(want) != 0 {
			t.Fatalf("%s: no worker, want pending %v", subID, want)
		}
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	var got []string
	for _, msg := range w.pendingMsgs {
		got = append(got, msg.ID)
	}
	slices.Sort(got)
	want = slices.Clone(want)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%s pending IDs = %v, want %v", subID, got, want)
	}
	if w.timer != nil || w.hasTrigger || len(w.pendingTriggerIDs) != 0 || w.pendingReactionAdds != 0 || len(w.deferredReactionAdds) != 0 || len(w.running) != 0 {
		t.Fatalf("%s: nonmatching input triggered worker side effects", subID)
	}
}

// L1: all four ingress seams must reject historical payloads before downloads
// or pending context, not merely rely on the Store's later write barrier.
func TestSubscriptionCleanupIngestEntryPoints(t *testing.T) {
	for _, tc := range []struct {
		name     string
		entry    string
		verified bool
		seen     bool
	}{
		{name: "profile", entry: "profile"},
		{name: "verified_mention", entry: "profile", verified: true},
		{name: "verified_mention_already_seen", entry: "profile", verified: true, seen: true},
		{name: "default_last_message", entry: "default"},
		{name: "sync_history", entry: "sync"},
		{name: "worker", entry: "worker"},
		{name: "worker_verified_mention", entry: "worker", verified: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, e, fake := newSubscriptionCleanupIngestFixture(t)
			cutoff := f.store.SubscriptionCleanupCutoff("target")
			persists, queues := tc.entry != "worker", tc.entry != "sync"
			downloads := tc.entry == "profile" || tc.entry == "sync"
			invoke := func(index int, messages []platformapi.Message, want int) {
				t.Helper()
				sub := f.cfg.Subscriptions[index]
				switch tc.entry {
				case "profile":
					n, err := e.ingestProfileConversationForSubscription(t.Context(), e.beginPollCycle(), index, "", fake,
						platformapi.ConversationMessages{ConversationID: sub.Source.ConversationID, Messages: messages}, downloadOpts{dataDir: f.dir}, tc.verified)
					if err != nil || n != want {
						t.Fatalf("profile ingest = %d, %v; want %d", n, err, want)
					}
				case "default":
					var candidates []defaultSubscriptionCandidate
					for _, msg := range messages {
						candidates = append(candidates, defaultSubscriptionCandidate{sub: sub, msg: msg,
							rule: dingconfig.DefaultSubscriptionRule{FirstMatch: dingconfig.FirstMatchCreateAndProcess}})
					}
					if err := e.ingestDefaultSubscriptionLastMessages(t.Context(), candidates); err != nil {
						t.Fatal(err)
					}
				case "sync":
					fake.read = func(_ context.Context, req platformapi.ReadRequest, consume func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
						// Return raw history, including unknown timestamps, so filtering
						// belongs to Engine rather than an accommodating fake transport.
						if req.Source != sub.Source {
							t.Fatalf("history source = %+v, want %+v", req.Source, sub.Source)
						}
						err := consume(platformapi.ReadPage{Messages: messages, CoveredThrough: req.Through})
						return platformapi.ReadResult{Complete: err == nil}, err
					}
					n, err := e.syncMessages(t.Context(), sub, fake, cutoff.Add(time.Hour), downloadOpts{dataDir: f.dir})
					if err != nil || n != want {
						t.Fatalf("history sync = %d, %v; want %d", n, err, want)
					}
				case "worker":
					for _, msg := range messages {
						e.enqueueMessage(sub, msg, tc.verified)
					}
				}
			}

			target := f.cfg.Subscriptions[0]
			old := subscriptionCleanupIngestMessages(target, cutoff)[:3]
			if tc.seen {
				// Cleanup preserves Seen evidence while removing cached bodies.
				for _, msg := range old {
					if err := f.store.MarkSeen(target.ID, msg.ID); err != nil {
						t.Fatal(err)
					}
				}
			}
			invoke(0, old, 0)
			assertSubscriptionCleanupIngestMessages(t, f.store, target.ID, nil, false)
			assertSubscriptionCleanupIngestPending(t, e, target.ID, nil)
			e.mu.Lock()
			workerCount := len(e.workers)
			e.mu.Unlock()
			if workerCount != 0 || len(fake.downloads) != 0 {
				t.Fatalf("historical input created workers/downloads: %d/%v", workerCount, fake.downloads)
			}
			for _, msg := range old {
				if f.store.Seen(target.ID, msg.ID) != tc.seen || f.store.VerifiedMentionSeen(target.ID, msg.ID) {
					t.Fatalf("filtered message %s changed Seen/verified mention evidence", msg.ID)
				}
				if _, err := os.Stat(attachmentPath(f.dir, target.ID, msg, 0)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("filtered message %s acquired an attachment: %v", msg.ID, err)
				}
			}

			// Fresh backing arrays prevent an earlier pass's downloaded metadata
			// from masking a verified-mention re-download regression.
			mixed := subscriptionCleanupIngestMessages(target, cutoff)
			mixed[0], mixed[3] = mixed[3], mixed[0]
			invoke(0, mixed, 1)
			var targetStored, targetPending []string
			if persists {
				targetStored = []string{"cleanup-new"}
			}
			if queues {
				targetPending = []string{"cleanup-new"}
			}
			assertSubscriptionCleanupIngestMessages(t, f.store, target.ID, targetStored, downloads)
			assertSubscriptionCleanupIngestPending(t, e, target.ID, targetPending)
			f.assertOtherUnchanged()

			other := f.cfg.Subscriptions[1]
			all := subscriptionCleanupIngestMessages(other, cutoff)
			invoke(1, all, len(all))
			allIDs := []string{"cleanup-old", "cleanup-equal", "cleanup-unknown", "cleanup-new"}
			var otherStored, otherPending, wantDownloads []string
			if persists {
				otherStored = allIDs
			}
			if queues {
				otherPending = allIDs
			}
			if downloads {
				wantDownloads = append([]string{"cleanup-new"}, allIDs...)
			}
			assertSubscriptionCleanupIngestMessages(t, f.store, other.ID, otherStored, downloads)
			assertSubscriptionCleanupIngestPending(t, e, other.ID, otherPending)
			if !slices.Equal(fake.downloads, wantDownloads) {
				t.Fatalf("downloaded IDs = %v, want %v", fake.downloads, wantDownloads)
			}
			if !f.store.SubscriptionCleanupCutoff(other.ID).IsZero() {
				t.Fatal("cleanup watermark leaked into the other subscription")
			}
			e.suspendPendingTriggerReactionWorkers()
			f.reopen(false)
			assertSubscriptionCleanupIngestMessages(t, f.store, target.ID, targetStored, downloads)
			assertSubscriptionCleanupIngestMessages(t, f.store, other.ID, otherStored, downloads)
		})
	}
}

func TestSubscriptionCleanupIngestPendingHasNoWorkerSideEffects(t *testing.T) {
	f, e, fake := newSubscriptionCleanupIngestFixture(t)
	cutoff := f.store.SubscriptionCleanupCutoff("target")
	before := f.store.Snapshot()
	e.cleanupPending.Store(true)
	for _, sub := range f.cfg.Subscriptions {
		sub.TriggerKeywords = nil
		for _, verified := range []bool{false, true} {
			e.enqueueMessage(sub, subscriptionCleanupIngestMessages(sub, cutoff)[3], verified)
		}
	}
	e.mu.Lock()
	workerCount := len(e.workers)
	e.mu.Unlock()
	if workerCount != 0 || !reflect.DeepEqual(before, f.store.Snapshot()) || len(fake.downloads) != 0 {
		t.Fatal("cleanupPending created a worker, changed persistent state, or downloaded media")
	}

	// Establish a genuine triggered pending batch without a reaction or Agent
	// execution, then ensure the gate cannot even refresh this worker's config.
	sub := f.cfg.Subscriptions[0]
	sub.TriggerKeywords = nil
	sub.ReactionScope = dingconfig.ReactionScopeMentions
	fresh := subscriptionCleanupIngestMessages(sub, cutoff)[3]
	e.cleanupPending.Store(false)
	e.enqueueMessage(sub, fresh, false)
	e.mu.Lock()
	w := e.workers[sub.ID]
	e.mu.Unlock()
	if w == nil {
		t.Fatal("fresh input did not create a worker when cleanupPending was cleared")
	}
	w.mu.Lock()
	timer := w.timer
	if !w.hasTrigger || timer == nil || len(w.pendingMsgs) != 1 || len(w.pendingTriggerIDs) != 1 || w.pendingReactionAdds != 0 {
		w.mu.Unlock()
		t.Fatal("positive control did not establish a triggered batch without reactions")
	}
	w.mu.Unlock()
	e.cleanupPending.Store(true)
	changedSub := sub
	changedSub.Name = "must not refresh worker config"
	changedSub.ReactionScope = dingconfig.ReactionScopeTriggered
	fresh.ID, fresh.OpenMessageID = "cleanup-pending-new", "cleanup-pending-new"
	e.enqueueMessage(changedSub, fresh, true)
	w.mu.Lock()
	defer w.mu.Unlock()
	if !reflect.DeepEqual(w.sub, sub) || w.timer != timer || !w.hasTrigger ||
		len(w.pendingMsgs) != 1 || w.pendingMsgs[0].ID != "cleanup-new" ||
		!slices.Equal(w.pendingTriggerIDs, []string{"cleanup-new"}) ||
		w.pendingReactionAdds != 0 || len(w.pendingReactions) != 0 || len(w.deferredReactionAdds) != 0 ||
		len(w.inflightReactions) != 0 || len(w.running) != 0 || w.activeProxy != "" {
		t.Fatal("cleanupPending mutated an existing worker or scheduled a reaction/round")
	}
}

func TestSubscriptionCleanupIngestTodoTombstoneSurvivesSaveAndRestart(t *testing.T) {
	f := newCleanupFixture(t)
	at := time.Now().Add(-48 * time.Hour)
	item := todoPlanFixtureItem("cleanup-todo-item", "target", "cleanup-todo-plan", "", at)
	item.Message.Content = "synthetic processing body to delete"
	item.Message.CreateTimeUnixMilli = at.UnixMilli()
	item.SentAt = &at
	item.ActionAttempts[0].SentAt = &at
	action := &item.ActionPlan.Actions[0]
	action.Title = "synthetic todo title to delete"
	action.Background = "synthetic todo background to delete"
	action.ResolvedExecutorUserID = "cleanup-todo-executor"
	action.TodoIntentKey = todoIntentKey(item.SubscriptionID, item.Message.ID, action.ResolvedExecutorUserID, action.Title)
	insertEvictionFixture(t, f.store, item)
	entries, err := f.store.TodoIntentEntries(action.TodoIntentKey)
	if err != nil || len(entries) != 1 {
		t.Fatalf("initial todo intent = %+v, %v", entries, err)
	}
	want := entries[0]
	changed := *action
	changed.Background = "changed payload must conflict"
	if todoPayloadHash(changed) == want.PayloadHash {
		t.Fatal("changed payload fixture retained the original hash")
	}
	f.queue(SubscriptionCleanupProcessing)
	f.reopen(true)
	if result := f.result(); result.Status != "completed" {
		t.Fatalf("processing cleanup failed: %+v", result)
	}
	assertTombstone := func() {
		t.Helper()
		if f.store.Item(item.ID) != nil || f.store.ItemByPlanID(item.ActionPlan.PlanID) != nil {
			t.Fatal("deleted processing body or plan is still readable")
		}
		for _, query := range []string{
			"SELECT count(*) FROM inbox WHERE id=?",
			"SELECT count(*) FROM todo_intent_index WHERE item_id=?",
			"SELECT count(*) FROM action_plan_index WHERE item_id=?",
		} {
			var count int
			if err := f.store.db.db.QueryRow(query, item.ID).Scan(&count); err != nil || count != 0 {
				t.Fatalf("deleted record/index survived: count=%d err=%v query=%s", count, err, query)
			}
		}
		var raw string
		key := "subscription_cleanup_todo:" + action.TodoIntentKey + ":" + item.ID + ":" + action.ActionID
		if err := f.store.db.db.QueryRow("SELECT value FROM meta WHERE key=?", key).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var metadata map[string]string
		if err := json.Unmarshal([]byte(raw), &metadata); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(metadata, map[string]string{
			"item_id": want.ItemID, "action_id": want.ActionID, "payload_hash": want.PayloadHash,
			"attempt_status": string(want.Status), "resource_id": want.ResourceID,
		}) {
			t.Fatalf("todo tombstone is not minimal ID/hash/status evidence: %+v", metadata)
		}
		got, err := f.store.TodoIntentEntries(action.TodoIntentKey)
		if err != nil || len(got) != 1 || got[0] != want {
			t.Fatalf("todo tombstone lookup = %+v, %v; want %+v", got, err, want)
		}
		if resource, conflict := resolveTodoIntentReuse(got, "new-round", todoPayloadHash(*action)); resource != "todo-123" || conflict {
			t.Fatalf("identical todo not reused: resource=%q conflict=%v", resource, conflict)
		}
		if resource, conflict := resolveTodoIntentReuse(got, "new-round", todoPayloadHash(changed)); resource != "" || !conflict {
			t.Fatalf("changed todo payload not rejected: resource=%q conflict=%v", resource, conflict)
		}
		f.assertOtherUnchanged()
	}
	assertTombstone()
	if err := f.store.Save(); err != nil {
		t.Fatal(err)
	}
	assertTombstone()
	f.reopen(false)
	assertTombstone()
}
