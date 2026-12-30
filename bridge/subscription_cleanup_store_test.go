package bridge

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

type cleanupFixture struct {
	t     *testing.T
	dir   string
	cfg   *dingconfig.Config
	store *Store
}

func newCleanupFixture(t *testing.T) *cleanupFixture {
	t.Helper()
	dir := t.TempDir()
	cfg := &dingconfig.Config{Subscriptions: []dingconfig.SubscriptionConfig{
		{ID: "target", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", ConversationID: "conversation-target"}},
		{ID: "target-other", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", ConversationID: "conversation-other"}},
	}}
	cfg.Runtime.DataDir = dir
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	f := &cleanupFixture{t: t, dir: dir, cfg: cfg, store: s}
	t.Cleanup(func() { _ = f.store.Close() })
	at := time.Now().Add(-48 * time.Hour)
	for _, sid := range []string{"target", "target-other"} {
		message := platformapi.Message{ID: sid + "-message", Content: sid + "-private-body", CreateTimeUnixMilli: at.UnixMilli()}
		if _, err := s.PersistMessages(sid, []platformapi.Message{message}, at.UnixMilli()); err != nil {
			t.Fatal(err)
		}
		if err := s.MarkSeen(sid, message.ID); err != nil {
			t.Fatal(err)
		}
		item := &InboxItem{ID: sid + "-item", SubscriptionID: sid, Status: StatusIgnored, CreatedAt: at, UpdatedAt: at, Message: message,
			Events: []EventRecord{{Role: "proxy", SessionID: sid + "-historical-proxy", Content: "private output"}}}
		if err := s.UpsertItem(item); err != nil {
			t.Fatal(err)
		}
		if err := s.SetSessionWithRuntimeMetadata("subscription:"+sid+":proxy", sid+"-current-proxy", "prompt", "codex", "config"); err != nil {
			t.Fatal(err)
		}
		for _, file := range []string{"memory.md", "profile.md", "style.md", "memory/session-summary.md", "memory/session-handoff.md", "archive/raw.jsonl", "dreams/state.json", "AGENTS.md", "tool-context.json", ".proxy.pid", "custom/code.go"} {
			f.write(filepath.Join("subscriptions", sid, file), []byte(sid+":"+file))
		}
		f.write(filepath.Join("attachments", "dingtalkdws", sid, "photo.png"), []byte(sid+" attachment"))
	}
	return f
}

func (f *cleanupFixture) write(path string, data []byte) {
	f.t.Helper()
	path = filepath.Join(f.dir, path)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		f.t.Fatal(err)
	}
}
func (f *cleanupFixture) exists(path string) bool {
	f.t.Helper()
	_, err := os.Lstat(filepath.Join(f.dir, path))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		f.t.Fatal(err)
	}
	return err == nil
}
func (f *cleanupFixture) queue(categories ...string) SubscriptionCleanupJob {
	f.t.Helper()
	_, err := f.store.QueueSubscriptionCleanup(SubscriptionCleanupJob{ID: "cleanup-1", SubscriptionID: "target", Categories: categories, RequestID: "request-1", SourceFingerprint: SubscriptionCleanupSourceFingerprint(f.cfg.Subscriptions[0])})
	if err != nil {
		f.t.Fatal(err)
	}
	// Successful startup fixtures have no live Engine or Agent. Explicitly seal
	// their synthetic shutdown; Queue itself must never grant this permission.
	if err := f.store.finishSubscriptionCleanupShutdown(true, ""); err != nil {
		f.t.Fatal(err)
	}
	return *f.result()
}
func (f *cleanupFixture) reopen(aware bool) {
	f.t.Helper()
	if err := f.store.Close(); err != nil {
		f.t.Fatal(err)
	}
	var err error
	if aware {
		f.store, err = NewStoreWithSubscriptionCleanup(f.dir, f.cfg, time.Hour)
	} else {
		f.store, err = NewStore(f.dir, time.Hour)
	}
	if err != nil {
		f.t.Fatal(err)
	}
}
func (f *cleanupFixture) result() *SubscriptionCleanupJob {
	f.t.Helper()
	job, err := f.store.SubscriptionCleanupJob("target", "")
	if err != nil || job == nil {
		f.t.Fatalf("job=%+v error=%v", job, err)
	}
	return job
}
func (f *cleanupFixture) assertOtherUnchanged() {
	f.t.Helper()
	if f.store.Item("target-other-item") == nil {
		f.t.Fatal("other inbox deleted")
	}
	if len(f.store.LoadMessages("target-other", 0, 0, 10)) != 1 {
		f.t.Fatal("other messages deleted")
	}
	if f.store.Session("subscription:target-other:proxy") != "target-other-current-proxy" {
		f.t.Fatal("other session changed")
	}
	for _, path := range []string{"subscriptions/target-other/memory.md", "subscriptions/target-other/AGENTS.md", "attachments/dingtalkdws/target-other/photo.png"} {
		if !f.exists(path) {
			f.t.Fatalf("other file removed: %s", path)
		}
	}
}

func (f *cleanupFixture) assertTargetUnchanged() {
	f.t.Helper()
	if item := f.store.Item("target-item"); item == nil || item.Message.Content != "target-private-body" {
		f.t.Fatal("target processing record changed")
	}
	if messages := f.store.LoadMessages("target", 0, 0, 10); len(messages) != 1 || messages[0].Content != "target-private-body" {
		f.t.Fatal("target messages changed")
	}
	if f.store.Session("subscription:target:proxy") != "target-current-proxy" {
		f.t.Fatal("target session changed")
	}
	if !f.store.SubscriptionCleanupCutoff("target").IsZero() {
		f.t.Fatal("refused cleanup installed a cutoff")
	}
	for _, file := range []string{"memory.md", "profile.md", "style.md", "memory/session-summary.md", "memory/session-handoff.md", "archive/raw.jsonl", "dreams/state.json", "AGENTS.md", "tool-context.json", ".proxy.pid", "custom/code.go"} {
		if data, err := os.ReadFile(filepath.Join(f.dir, "subscriptions", "target", file)); err != nil || string(data) != "target:"+file {
			f.t.Fatalf("target file changed: %s: %v", file, err)
		}
	}
	if data, err := os.ReadFile(filepath.Join(f.dir, "attachments", "dingtalkdws", "target", "photo.png")); err != nil || string(data) != "target attachment" {
		f.t.Fatalf("target attachment changed: %v", err)
	}
}

func TestSubscriptionCleanupUnconfirmedShutdownFailsWithoutDeletion(t *testing.T) {
	for _, status := range []string{"queued", "running"} {
		t.Run(status, func(t *testing.T) {
			f := newCleanupFixture(t)
			// Even a forged seal on a direct Queue call cannot authorize cleanup.
			job, err := f.store.QueueSubscriptionCleanup(SubscriptionCleanupJob{
				ID: "cleanup-1", SubscriptionID: "target", RequestID: "request-1",
				Categories:        []string{SubscriptionCleanupMessages, SubscriptionCleanupProcessing, SubscriptionCleanupMemory, SubscriptionCleanupAttachments, SubscriptionCleanupAgentSessions},
				SourceFingerprint: SubscriptionCleanupSourceFingerprint(f.cfg.Subscriptions[0]),
				ShutdownConfirmed: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if job.ShutdownConfirmed || f.result().ShutdownConfirmed || job.Status != "queued" || !job.RequiresRestart {
				t.Fatalf("queue accepted a caller-provided shutdown seal: %+v", job)
			}
			job.ShutdownConfirmed = true
			if repeated, err := f.store.QueueSubscriptionCleanup(job); err != nil || repeated.ShutdownConfirmed {
				t.Fatalf("idempotent retry installed a shutdown seal: %+v err=%v", repeated, err)
			}
			if status == "running" {
				// An old/incomplete ledger claiming to be running is not a seal.
				root, err := os.OpenRoot(f.dir)
				if err != nil {
					t.Fatal(err)
				}
				defer root.Close()
				ledger, err := readCleanupLedger(root)
				if err != nil {
					t.Fatal(err)
				}
				ledger.Jobs[0].Status = status
				if err := writeCleanupLedger(root, ledger); err != nil {
					t.Fatal(err)
				}
			}
			f.reopen(true)
			if got := f.result(); got.Status != "failed" || got.ShutdownConfirmed || got.RequiresRestart || got.Error == "" || len(got.Results) != 0 {
				t.Fatalf("unconfirmed cleanup was not rejected before execution: %+v", got)
			}
			f.assertTargetUnchanged()
			f.assertOtherUnchanged()
			f.reopen(false)
			if got := f.result(); got.Status != "failed" || got.ShutdownConfirmed {
				t.Fatalf("failed shutdown changed after restart: %+v", got)
			}
			f.assertTargetUnchanged()
		})
	}
}

func TestSubscriptionCleanupSealedShutdownWithLeakedProcessFailsWithoutDeletion(t *testing.T) {
	f := newCleanupFixture(t)
	f.queue(SubscriptionCleanupMessages, SubscriptionCleanupProcessing, SubscriptionCleanupMemory, SubscriptionCleanupAttachments, SubscriptionCleanupAgentSessions)
	f.write(leakedProcessesFile, []byte(`[{"owner":"synthetic-agent","pid":4242,"reason":"synthetic abandoned teardown"}]`))
	if len(LoadLeakedProcesses(f.dir)) != 1 {
		t.Fatal("fixture did not persist a leaked process")
	}
	f.reopen(true)
	if got := f.result(); got.Status != "failed" || !got.ShutdownConfirmed || got.RequiresRestart || got.Error == "" || len(got.Results) != 0 {
		t.Fatalf("shutdown seal bypassed leaked process check: %+v", got)
	}
	f.assertTargetUnchanged()
	f.assertOtherUnchanged()
	if err := os.Remove(filepath.Join(f.dir, leakedProcessesFile)); err != nil {
		t.Fatal(err)
	}
	f.reopen(true)
	if got := f.result(); got.Status != "failed" {
		t.Fatalf("failed cleanup automatically retried after leak removal: %+v", got)
	}
	f.assertTargetUnchanged()
}

func TestSubscriptionCleanupMessagesIndependentAndWatermark(t *testing.T) {
	f := newCleanupFixture(t)
	s := f.store
	if err := s.SetInitCursor("target", &MemoryInitCursor{Since: "since", NextSince: "next"}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	_, err := s.persistMessagesLocked(t.Context(), "target", nil, 0, "route", &HistoryRange{Start: 1, End: 500})
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	meta, err := s.archiveProgress("target")
	if err != nil || len(meta.coverage) != 1 {
		t.Fatal("missing coverage fixture", err)
	}
	originalCursor, sequence := meta.sync, meta.high
	job := f.queue(SubscriptionCleanupMessages)
	if len(s.LoadMessages("target", 0, 0, 10)) != 1 {
		t.Fatal("queue deleted messages")
	}
	f.reopen(true)
	if got := f.result(); got.Status != "completed" || got.RequiresRestart {
		t.Fatalf("%+v", got)
	}
	cleaned, err := f.store.archiveProgress("target")
	if err != nil || cleaned.count != 0 || cleaned.bytes != 0 || cleaned.sync != originalCursor || cleaned.high != sequence || cleaned.route != "route" || len(cleaned.coverage) != 0 || cleaned.init == nil {
		t.Fatalf("progress lost: %+v err=%v", cleaned, err)
	}
	if f.store.Item("target-item") == nil || f.store.Session("subscription:target:proxy") == "" || !f.exists("subscriptions/target/memory.md") || !f.exists("attachments/dingtalkdws/target/photo.png") {
		t.Fatal("unselected data removed")
	}
	old := platformapi.Message{ID: "late-old", Content: "old", CreateTimeUnixMilli: job.Cutoff.UnixMilli()}
	unknown := platformapi.Message{ID: "unknown-time", Content: "unknown"}
	fresh := platformapi.Message{ID: "fresh", Content: "new", CreateTimeUnixMilli: job.Cutoff.Add(time.Second).UnixMilli()}
	if n, err := f.store.PersistMessages("target", []platformapi.Message{old, unknown, fresh}, originalCursor); err != nil || n != 1 {
		t.Fatalf("added=%d err=%v", n, err)
	}
	if f.store.SubscriptionCleanupAllowsMessage("target", old) || f.store.SubscriptionCleanupAllowsMessage("target", unknown) || !f.store.SubscriptionCleanupAllowsMessage("target", fresh) {
		t.Fatal("incorrect engine admission predicate")
	}
	if ok, err := f.store.InsertItem(&InboxItem{ID: "old-round", SubscriptionID: "target", Message: old, CreatedAt: time.Now()}); ok || !errors.Is(err, ErrSubscriptionCleanupCutoff) {
		t.Fatalf("old round accepted: %v %v", ok, err)
	}
	if ok, err := f.store.InsertItem(&InboxItem{ID: "new-console", SubscriptionID: "target", ConsoleOrigin: true, CreatedAt: time.Now(), Status: StatusQueued}); !ok || err != nil {
		t.Fatalf("console rejected: %v %v", ok, err)
	}
	// Existing, unselected processing rows may still be modified, but may not
	// admit an additional historical trigger through an update/related path.
	if _, err := f.store.MutateItem("target-item", func(i *InboxItem) { i.Error = "new diagnostic" }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.MutateItem("target-item", func(i *InboxItem) { i.Messages = append(i.AllMessages(), old) }); !errors.Is(err, ErrSubscriptionCleanupCutoff) {
		t.Fatalf("existing item accepted old trigger: %v", err)
	}
	if len(f.store.Item("target-item").AllMessages()) != 1 {
		t.Fatal("failed trigger update leaked into memory")
	}
	f.assertOtherUnchanged()
	f.reopen(false)
	if f.store.SubscriptionCleanupCutoff("target").IsZero() {
		t.Fatal("watermark lost on restart")
	}
	if n, err := f.store.AppendMessagesPersisted("target", []platformapi.Message{old}); n != 0 || err != nil {
		t.Fatalf("refill: %d %v", n, err)
	}
}

func TestSubscriptionCleanupProcessingArchiveIndexesAndNoResurrection(t *testing.T) {
	f := newCleanupFixture(t)
	for _, sid := range []string{"target", "target-other"} {
		for _, statement := range []string{
			"INSERT INTO action_plan_index(plan_id,item_id) VALUES(?,?)",
			"INSERT INTO reaction_pending_index(item_id) SELECT ? WHERE ? != ''",
		} {
			a, b := sid+"-plan", sid+"-item"
			if strings.Contains(statement, "reaction") {
				a = sid + "-item"
			}
			if _, err := f.store.db.db.Exec(statement, a, b); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := f.store.db.db.Exec("INSERT INTO todo_intent_index VALUES(?,?,?,?,?,?)", sid+"-item", "a", sid+"-intent", "hash", "sent", "resource"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.db.db.Exec("INSERT INTO token_usage VALUES(?,?,?,?,?,?,?)", "test", "session", sid, sid+"-item", sid, 1, `{"status":"completed"}`); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.db.db.Exec("INSERT INTO program_notifications VALUES(?,?,?,?,?,?,?)", programNotificationDedupKey("source", sid, "request"), "source", sid, "request", "hash", sid+"-item", time.Now().Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	f.reopen(false)
	if len(f.store.inboxSummaries) != 2 || len(f.store.state.Inbox) != 0 {
		t.Fatal("fixture did not load archive-only")
	}
	f.queue(SubscriptionCleanupProcessing)
	f.reopen(true)
	if got := f.result(); got.Status != "completed" {
		t.Fatalf("%+v", got)
	}
	if f.store.Item("target-item") != nil {
		t.Fatal("archive not deleted")
	}
	if _, ok := f.store.inboxSummaries["target-item"]; ok {
		t.Fatal("stale summary")
	}
	if len(f.store.LastActiveAtBySubscription()) != 1 {
		t.Fatal("stale activity projection")
	}
	for _, table := range []string{"todo_intent_index", "action_plan_index", "reaction_pending_index", "program_notifications", "token_usage"} {
		var n int
		if err := f.store.db.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s count=%d err=%v", table, n, err)
		}
	}
	if !f.store.MessageInInbox("target", "target-message") {
		t.Fatal("dedup tombstone deleted")
	}
	if !f.store.ProxyProviderSessionIDs()["target-historical-proxy"] {
		t.Fatal("negative identity lost")
	}
	if len(f.store.LoadMessages("target", 0, 0, 10)) != 1 || f.store.Session("subscription:target:proxy") == "" || !f.exists("subscriptions/target/memory.md") {
		t.Fatal("processing deleted unselected data")
	}
	for _, candidate := range []*InboxItem{
		{ID: "target-item", SubscriptionID: "target", ConsoleOrigin: true, CreatedAt: time.Now()},
		{ID: "new-old-trigger", SubscriptionID: "target", Message: platformapi.Message{ID: "unknown-old", Content: "old", CreateTimeUnixMilli: 1}},
		{ID: "new-notify", SubscriptionID: "target", CreatedAt: time.Now(), ProgramNotification: &ProgramNotificationInfo{Source: "source", RequestID: "request", BodyHash: "hash"}},
	} {
		if err := f.store.UpsertItem(candidate); !errors.Is(err, ErrSubscriptionCleanupCutoff) {
			t.Fatalf("resurrection allowed: %s %v", candidate.ID, err)
		}
		if f.store.Item(candidate.ID) != nil {
			t.Fatal("failed write leaked into memory")
		}
	}
	// Unselected cached bodies are retained, but updates cannot refill them with
	// old remote responses after a processing-only cleanup.
	before := f.store.LoadMessages("target", 0, 0, 10)[0]
	changed := before
	changed.Content = "refilled old body"
	if err := f.store.UpdateMessages("target", []platformapi.Message{changed}); err != nil {
		t.Fatal(err)
	}
	if got := f.store.LoadMessages("target", 0, 0, 10)[0].Content; got != before.Content {
		t.Fatal("old update passed watermark")
	}
	if err := f.store.Save(); err != nil {
		t.Fatal(err)
	}
	f.reopen(false)
	if f.store.Item("target-item") != nil || !f.store.ProxyProviderSessionIDs()["target-historical-proxy"] || !f.store.MessageInInbox("target", "target-message") {
		t.Fatal("restart/full-state Save violated tombstones")
	}
	f.assertOtherUnchanged()
}

func TestSubscriptionCleanupSessionKVPreciseAndMemoryIndependent(t *testing.T) {
	f := newCleanupFixture(t)
	for _, key := range []string{"subscription:target:execution", "execution:/shared/workspace", "subscription:target-other:execution"} {
		if err := f.store.SetSessionWithRuntimeMetadata(key, "provider", "prompt", "codex", "config"); err != nil {
			t.Fatal(err)
		}
	}
	f.queue(SubscriptionCleanupAgentSessions)
	f.reopen(true)
	for _, category := range []map[string]string{f.store.state.Sessions, f.store.state.SessionAgents, f.store.state.PromptHashes, f.store.state.SessionConfigHashes} {
		if _, ok := category["subscription:target:proxy"]; ok {
			t.Fatal("target KV retained")
		}
		if _, ok := category["subscription:target:execution"]; ok {
			t.Fatal("legacy execution KV retained")
		}
		if _, ok := category["subscription:target-other:proxy"]; !ok {
			t.Fatal("neighbor KV deleted")
		}
		if _, ok := category["execution:/shared/workspace"]; !ok {
			t.Fatal("shared KV deleted")
		}
	}
	if !f.store.ProxyProviderSessionIDs()["target-current-proxy"] {
		t.Fatal("removed current proxy identity lost")
	}
	if !f.store.SubscriptionCleanupCutoff("target").IsZero() {
		t.Fatal("session-only cutoff installed")
	}
	if f.exists("subscriptions/target/tool-context.json") || f.exists("subscriptions/target/.proxy.pid") {
		t.Fatal("runtime files retained")
	}
	if !f.exists("subscriptions/target/memory/session-handoff.md") || f.store.Item("target-item") == nil || len(f.store.LoadMessages("target", 0, 0, 10)) != 1 {
		t.Fatal("session-only removed other data")
	}
	if f.result().Status != "partial" {
		t.Fatal("provider retention not reported")
	}
	f.assertOtherUnchanged()
}

func TestSubscriptionCleanupMemoryAndAttachmentsIndependent(t *testing.T) {
	for _, category := range []string{SubscriptionCleanupMemory, SubscriptionCleanupAttachments} {
		t.Run(category, func(t *testing.T) {
			f := newCleanupFixture(t)
			f.write("attachments/console/upload-shared/image.png", []byte("shared"))
			f.queue(category)
			f.reopen(true)
			if f.exists("subscriptions/target/memory.md") != (category != SubscriptionCleanupMemory) {
				t.Fatal("memory selection violated")
			}
			if f.exists("attachments/dingtalkdws/target/photo.png") != (category != SubscriptionCleanupAttachments) {
				t.Fatal("attachment selection violated")
			}
			if !f.exists("subscriptions/target/AGENTS.md") || !f.exists("subscriptions/target/custom/code.go") || !f.exists("subscriptions/target/tool-context.json") || !f.exists("attachments/console/upload-shared/image.png") {
				t.Fatal("unowned files removed")
			}
			if !f.store.SubscriptionCleanupCutoff("target").IsZero() || f.store.Item("target-item") == nil || f.store.Session("subscription:target:proxy") == "" {
				t.Fatal("unselected data affected")
			}
			if category == SubscriptionCleanupMemory && !strings.Contains(strings.Join(f.result().Warnings, " "), "上下文") {
				t.Fatal("session context retention not reported")
			}
			if category == SubscriptionCleanupAttachments && f.result().Status != "partial" {
				t.Fatal("shared console ownership not reported")
			}
			f.assertOtherUnchanged()
		})
	}
}

func TestSubscriptionCleanupIdempotencyValidationAndPendingStartup(t *testing.T) {
	f := newCleanupFixture(t)
	first := f.queue(SubscriptionCleanupMessages)
	repeat := first
	repeat.ID = "another-id"
	repeat.Cutoff = time.Time{}
	got, err := f.store.QueueSubscriptionCleanup(repeat)
	if err != nil || got.ID != first.ID || !got.Cutoff.Equal(first.Cutoff) {
		t.Fatalf("not idempotent: %+v %v", got, err)
	}
	repeat.Categories = []string{SubscriptionCleanupMemory}
	if _, err := f.store.QueueSubscriptionCleanup(repeat); err == nil {
		t.Fatal("scope conflict accepted")
	}
	repeat.RequestID = "second-request"
	if _, err := f.store.QueueSubscriptionCleanup(repeat); err == nil {
		t.Fatal("second queued job accepted")
	}
	for _, id := range []string{"../target", "/tmp/target", "a/b", "a\\b", ".", "..", ""} {
		invalid := first
		invalid.ID = id
		if _, err := f.store.QueueSubscriptionCleanup(invalid); err == nil {
			t.Fatalf("unsafe id accepted: %q", id)
		}
	}
	invalid := first
	invalid.Categories = []string{"messages", "messages"}
	if _, err := f.store.QueueSubscriptionCleanup(invalid); err == nil {
		t.Fatal("duplicate category accepted")
	}
	invalid.Categories = []string{"everything"}
	if _, err := f.store.QueueSubscriptionCleanup(invalid); err == nil {
		t.Fatal("unknown category accepted")
	}
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	if unexpected, err := NewStore(f.dir); err == nil {
		unexpected.Close()
		t.Fatal("plain startup executed pending work")
	}
	checkDB, err := openSQLiteBackend(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	err = checkDB.db.QueryRow("SELECT EXISTS(SELECT 1 FROM messages WHERE payload LIKE '%target-private-body%')").Scan(&found)
	_ = checkDB.close()
	if err != nil || !found {
		t.Fatal("plain startup deleted data")
	}
	var openErr error
	f.store, openErr = NewStoreWithSubscriptionCleanup(f.dir, f.cfg)
	if openErr != nil {
		t.Fatal(openErr)
	}
	if got, err := f.store.QueueSubscriptionCleanup(first); err != nil || got.Status != "completed" {
		t.Fatalf("completed request not idempotent: %+v %v", got, err)
	}
	if job, err := f.store.SubscriptionCleanupJob("target-other", first.ID); err != nil || job != nil {
		t.Fatal("cross-subscription job exposed")
	}
}

func TestSubscriptionCleanupSourceChangedFailsWithoutDeletion(t *testing.T) {
	f := newCleanupFixture(t)
	f.queue(SubscriptionCleanupMessages, SubscriptionCleanupProcessing)
	f.cfg.Subscriptions[0].Source.ConversationID = "different-source"
	f.reopen(true)
	if got := f.result(); got.Status != "failed" || got.Error == "" {
		t.Fatalf("%+v", got)
	}
	if f.store.Item("target-item") == nil || len(f.store.LoadMessages("target", 0, 0, 10)) != 1 || !f.store.SubscriptionCleanupCutoff("target").IsZero() {
		t.Fatal("source mismatch deleted data")
	}
}

func TestSubscriptionCleanupAllArchiveSafetyBlockers(t *testing.T) {
	tests := map[string]func(*InboxItem){
		"historical_unknown": func(i *InboxItem) {
			i.ActionPlanHistory = []ActionPlanRecord{{Attempts: []ActionAttempt{{Status: ActionDeliveryUnknown}}}}
		},
		"sending":   func(i *InboxItem) { i.ActionAttempts = []ActionAttempt{{Status: ActionDeliverySending}} },
		"recalling": func(i *InboxItem) { i.ActionAttempts = []ActionAttempt{{RecallStatus: ActionDeliveryRecalling}} },
		"uncertain": func(i *InboxItem) {
			i.ActionAttempts = []ActionAttempt{{Status: ActionDeliveryFailed, DeliveryUncertain: true}}
		},
		"todo_unknown": func(i *InboxItem) {
			i.ActionAttempts = []ActionAttempt{{Todo: &TodoActionProgress{Reminder: TodoActionSubstep{Status: ActionSubstepUnknown}}}}
		},
		"trigger_reaction":   func(i *InboxItem) { i.TriggerReactions = []TriggerReaction{{MessageID: "m"}} },
		"processing":         func(i *InboxItem) { i.Status = StatusProcessing },
		"detached_execution": func(i *InboxItem) { i.ActiveExecIDs = []string{"exec"} },
		"recent_send":        func(i *InboxItem) { now := time.Now(); i.SentAt = &now },
		"unknown_send_time":  func(i *InboxItem) { i.Status = StatusSent },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			f := newCleanupFixture(t)
			if _, err := f.store.MutateItem("target-item", mutate); err != nil {
				t.Fatal(err)
			}
			// Force archive-only regardless of residency's safety pins: the blocker
			// must not rely on a resident-only list even under old/corrupt summaries.
			f.store.mu.Lock()
			delete(f.store.state.Inbox, "target-item")
			f.store.mu.Unlock()
			if len(f.store.SubscriptionCleanupBlockers("target")) == 0 {
				t.Fatal("unsafe archive accepted")
			}
			if len(f.store.SubscriptionCleanupBlockers("target-other")) != 0 {
				t.Fatal("unrelated subscription blocked")
			}
			f.queue(SubscriptionCleanupMessages, SubscriptionCleanupProcessing)
			f.reopen(true)
			if f.result().Status != "failed" || f.store.Item("target-item") == nil || len(f.store.LoadMessages("target", 0, 0, 10)) != 1 {
				t.Fatal("startup failed open")
			}
		})
	}
	t.Run("active_talk", func(t *testing.T) {
		f := newCleanupFixture(t)
		raw, _ := json.Marshal(map[string]*TalkRecord{"talk": {ID: "talk", State: "active", PolicySubscriptionID: "target"}})
		if _, err := f.store.db.db.Exec("INSERT INTO kv(key,value) VALUES('talks',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", string(raw)); err != nil {
			t.Fatal(err)
		}
		if len(f.store.SubscriptionCleanupBlockers("target")) == 0 {
			t.Fatal("active talk accepted")
		}
	})
	t.Run("database_error", func(t *testing.T) {
		f := newCleanupFixture(t)
		if _, err := f.store.db.db.Exec("DROP TABLE inbox"); err != nil {
			t.Fatal(err)
		}
		if len(f.store.SubscriptionCleanupBlockers("target")) == 0 {
			t.Fatal("DB failure accepted")
		}
	})
}

func TestSubscriptionCleanupRootBoundaries(t *testing.T) {
	t.Run("symlink_ancestor", func(t *testing.T) {
		f := newCleanupFixture(t)
		original := filepath.Join(f.dir, "subscriptions", "target")
		if err := os.Rename(original, original+"-saved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(f.dir, "subscriptions", "target-other"), original); err != nil {
			t.Fatal(err)
		}
		f.queue(SubscriptionCleanupMemory)
		f.reopen(true)
		if f.result().Status != "partial" || !f.exists("subscriptions/target-other/memory.md") || !f.exists("subscriptions/target-saved/memory.md") {
			t.Fatal("followed subscription symlink")
		}
	})
	t.Run("symlink_leaf_and_traversal", func(t *testing.T) {
		dir, outside := t.TempDir(), t.TempDir()
		sentinel := filepath.Join(outside, "sentinel")
		if err := os.WriteFile(sentinel, []byte("safe"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(sentinel, filepath.Join(dir, "link")); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		for _, path := range []string{"link", "../sentinel", sentinel, "a/../sentinel", "."} {
			if err := cleanupRemove(root, path); err == nil {
				t.Fatalf("unsafe removal accepted: %s", path)
			}
			if err := cleanupAtomicWrite(root, path, []byte("changed")); err == nil {
				t.Fatalf("unsafe overwrite accepted: %s", path)
			}
		}
		if got, err := os.ReadFile(sentinel); err != nil || string(got) != "safe" {
			t.Fatal("escaped root")
		}
	})
	t.Run("configured_shared_workdir", func(t *testing.T) {
		f := newCleanupFixture(t)
		f.cfg.Subscriptions[1].Execution.WorkDir = filepath.Join(f.dir, "subscriptions", "target")
		f.queue(SubscriptionCleanupMemory)
		f.reopen(true)
		if f.result().Status != "partial" || !f.exists("subscriptions/target/memory.md") {
			t.Fatal("deleted custom shared workspace")
		}
	})
}

// 升级前留下的 schema 13 备份没有 cc_routes 表，清理时不能因此失败。
func TestSubscriptionCleanupHandlesBackupWithoutRoutes(t *testing.T) {
	f := newCleanupFixture(t)
	backup := newCleanupFixture(t)
	if err := backup.store.bindArchiveSources(backup.cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.store.db.db.Exec("DROP TABLE cc_routes; UPDATE meta SET value='13' WHERE key='schema_version'"); err != nil {
		t.Fatal(err)
	}
	if err := backup.store.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(backup.dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	f.write("state.db.snapshot.bak", data)
	f.queue(SubscriptionCleanupBackups)
	f.reopen(true)
	db, err := sql.Open("sqlite", filepath.Join(f.dir, "state.db.snapshot.bak"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for sid, want := range map[string]int{"target": 0, "target-other": 1} {
		var count int
		if err := db.QueryRow("SELECT count(*) FROM inbox WHERE json_extract(data,'$.subscription_id')=?", sid).Scan(&count); err != nil || count != want {
			t.Fatalf("%s: %d rows left, want %d: %v (%+v)", sid, count, want, err, f.result())
		}
	}
}

func TestSubscriptionCleanupStructuredBackupsAndCorruptPartial(t *testing.T) {
	f := newCleanupFixture(t)
	// Produce a standalone schema-current backup using a second synthetic store.
	backup := newCleanupFixture(t)
	if err := backup.store.bindArchiveSources(backup.cfg); err != nil {
		t.Fatal(err)
	}
	if err := backup.store.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(backup.dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	f.write("state.db.snapshot.bak", data)
	f.write("backups/broken.db/state.db", []byte("corrupt database"))
	f.write("backups/archive.zip", []byte("unknown compressed archive"))
	f.write("backups/snapshot/messages/target.json", []byte(`{"sync_cursor":123,"messages":[{"id":"x","content":"secret"}],"message_sequence":{"x":1}}`))
	f.write("backups/snapshot/messages/target-other.json", []byte(`{"sync_cursor":456,"messages":[{"id":"y","content":"other-secret"}]}`))
	snapshot := f.store.Snapshot()
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	f.write("state.json.pre-sqlite-migration.bak", raw)
	f.write("backups/snapshot/subscriptions/target/memory.md", []byte("memory body"))
	f.write("backups/snapshot/subscriptions/target/AGENTS.md", []byte("rules"))
	f.queue(SubscriptionCleanupBackups)
	f.reopen(true)
	if got := f.result(); got.Status != "partial" || !strings.Contains(got.Results[0].Message, "保留") {
		t.Fatalf("bad backup not reported: %+v", got)
	}
	if f.store.Item("target-item") == nil || len(f.store.LoadMessages("target", 0, 0, 10)) != 1 || !f.store.SubscriptionCleanupCutoff("target").IsZero() {
		t.Fatal("backup-only touched live data")
	}
	db, err := sql.Open("sqlite", filepath.Join(f.dir, "state.db.snapshot.bak"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err := db.QueryRow("SELECT count(*) FROM messages JOIN message_bindings USING(stream_id) WHERE subscription_id='target'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("backup archive target retained %d %v", count, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM messages JOIN message_bindings USING(stream_id) WHERE subscription_id='target-other'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("backup archive other changed %d %v", count, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM inbox WHERE json_extract(data,'$.subscription_id')='target'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("backup target retained %d %v", count, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM inbox WHERE json_extract(data,'$.subscription_id')='target-other'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("backup other changed %d %v", count, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM round_message_ids WHERE subscription_id='target'").Scan(&count); err != nil || count != 1 {
		t.Fatal("backup tombstone removed")
	}
	data, err = os.ReadFile(filepath.Join(f.dir, "state.json.pre-sqlite-migration.bak"))
	if err != nil {
		t.Fatal(err)
	}
	var cleaned State
	if err := json.Unmarshal(data, &cleaned); err != nil {
		t.Fatal(err)
	}
	if cleaned.Inbox["target-item"] != nil || cleaned.Inbox["target-other-item"] == nil || cleaned.Sessions["subscription:target:proxy"] != "" || cleaned.Sessions["subscription:target-other:proxy"] == "" {
		t.Fatal("JSON backup scoping incorrect")
	}
	data, err = os.ReadFile(filepath.Join(f.dir, "backups/snapshot/messages/target.json"))
	if err != nil || strings.Contains(string(data), "secret") || !strings.Contains(string(data), "123") {
		t.Fatal("backup message cleanup incorrect")
	}
	data, err = os.ReadFile(filepath.Join(f.dir, "backups/snapshot/messages/target-other.json"))
	if err != nil || !strings.Contains(string(data), "other-secret") {
		t.Fatal("other backup changed")
	}
	if f.exists("backups/snapshot/subscriptions/target/memory.md") || !f.exists("backups/snapshot/subscriptions/target/AGENTS.md") || !f.exists("backups/archive.zip") {
		t.Fatal("backup files scoped incorrectly")
	}
	f.assertOtherUnchanged()
}

func TestSubscriptionCleanupSQLiteSymlinkRefused(t *testing.T) {
	outside := newCleanupFixture(t)
	if err := outside.store.Close(); err != nil {
		t.Fatal(err)
	}
	inside := t.TempDir()
	if err := os.Symlink(filepath.Join(outside.dir, "state.db"), filepath.Join(inside, "state.db")); err != nil {
		t.Fatal(err)
	}
	if store, err := NewStoreWithSubscriptionCleanup(inside, outside.cfg); err == nil {
		store.Close()
		t.Fatal("symlinked SQLite database accepted")
	}
	outside.reopen(false)
	if outside.store.Item("target-item") == nil {
		t.Fatal("external DB modified")
	}
}

func TestSubscriptionCleanupNestedRulesPreserved(t *testing.T) {
	f := newCleanupFixture(t)
	f.write("subscriptions/target/memory/AGENTS.md", []byte("custom nested rules"))
	f.queue(SubscriptionCleanupMemory)
	f.reopen(true)
	if !f.exists("subscriptions/target/memory/AGENTS.md") || f.exists("subscriptions/target/memory/session-summary.md") || f.result().Status != "partial" {
		t.Fatal("nested rules were removed or not reported")
	}
}

func TestSubscriptionCleanupCrashRecoveryAndDatabaseFailure(t *testing.T) {
	t.Run("committed_db_before_result", func(t *testing.T) {
		f := newCleanupFixture(t)
		job := f.queue(SubscriptionCleanupProcessing)
		root, err := os.OpenRoot(f.dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		ledger, err := readCleanupLedger(root)
		if err != nil {
			t.Fatal(err)
		}
		if !ledger.Jobs[0].ShutdownConfirmed {
			t.Fatal("crash recovery fixture lacks a durable shutdown seal")
		}
		ledger.Jobs[0].Status = "running"
		if err := writeCleanupLedger(root, ledger); err != nil {
			t.Fatal(err)
		}
		if err := f.store.cleanupDatabase(job, true, false); err != nil {
			t.Fatal(err)
		}
		// Simulate process death after commit but before result publication. Do not
		// call Save: its old resident state is deliberately still stale here.
		f.reopen(true)
		if f.result().Status != "completed" || f.store.Item("target-item") != nil || !f.store.ProxyProviderSessionIDs()["target-historical-proxy"] {
			t.Fatal("interrupted DB stage did not resume")
		}
		f.assertOtherUnchanged()
	})
	t.Run("completed_stage_not_repeated", func(t *testing.T) {
		f := newCleanupFixture(t)
		job := f.queue(SubscriptionCleanupMemory, SubscriptionCleanupMessages)
		root, err := os.OpenRoot(f.dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		ledger, err := readCleanupLedger(root)
		if err != nil {
			t.Fatal(err)
		}
		if !ledger.Jobs[0].ShutdownConfirmed {
			t.Fatal("crash recovery fixture lacks a durable shutdown seal")
		}
		if _, err := f.store.cleanupCategory(root, f.cfg.Subscriptions[0], job, SubscriptionCleanupMemory, f.cfg); err != nil {
			t.Fatal(err)
		}
		ledger.Jobs[0].Status = "running"
		ledger.Jobs[0].Results = []SubscriptionCleanupResult{{Category: SubscriptionCleanupMemory, Status: "completed"}}
		if err := writeCleanupLedger(root, ledger); err != nil {
			t.Fatal(err)
		}
		f.write("subscriptions/target/memory.md", []byte("created after completed stage"))
		f.reopen(true)
		if f.result().Status != "completed" || !f.exists("subscriptions/target/memory.md") || len(f.store.LoadMessages("target", 0, 0, 10)) != 0 {
			t.Fatal("completed stage repeated or next stage skipped")
		}
	})
	t.Run("transaction_rollback", func(t *testing.T) {
		f := newCleanupFixture(t)
		if _, err := f.store.db.db.Exec("CREATE TRIGGER cleanup_abort BEFORE DELETE ON inbox BEGIN SELECT RAISE(ABORT,'injected cleanup failure'); END"); err != nil {
			t.Fatal(err)
		}
		f.queue(SubscriptionCleanupProcessing)
		f.reopen(true)
		if got := f.result(); got.Status != "failed" || got.Results[0].Status != "failed" {
			t.Fatalf("DB error declared complete: %+v", got)
		}
		if f.store.Item("target-item") == nil || !f.store.SubscriptionCleanupCutoff("target").IsZero() {
			t.Fatal("failed transaction partly committed")
		}
		f.assertOtherUnchanged()
	})
}
