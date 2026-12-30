package bridge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func writeLegacyArchive(t *testing.T, dir, id string, mf messageFile) string {
	t.Helper()
	p := filepath.Join(dir, "messages", id+".json")
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(mf)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(p, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func legacyArchive() messageFile {
	return messageFile{NextSequence: 38, MessageSequence: map[string]uint64{"first": 32}, SyncCursor: 701,
		InitCursor: &MemoryInitCursor{Since: "start", NextSince: "next"}, HistoryRoute: "r",
		HistoryCoverage: []HistoryRange{{Start: 1, End: 701}},
		Messages: []platformapi.Message{
			{ID: "first", Content: "one", CreateTimeUnixMilli: 700, OpenMessageID: "remote-first"},
			{ID: "late", Content: "two", CreateTimeUnixMilli: 20},
		}}
}

func TestMessageArchiveLegacyCutover(t *testing.T) {
	for _, start := range []string{"fresh", "v11", "state.json"} {
		t.Run(start, func(t *testing.T) {
			dir := t.TempDir()
			if start == "state.json" {
				writeLegacyStateJSON(t, dir, &State{})
			}
			if start == "v11" {
				b, err := openSQLiteBackend(dir)
				if err != nil {
					t.Fatal(err)
				}
				if err = b.initializeFreshSchema(); err != nil {
					t.Fatal(err)
				}
				if err = b.close(); err != nil {
					t.Fatal(err)
				}
			}
			p := writeLegacyArchive(t, dir, "sub", legacyArchive())
			before, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			s, err := NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer closeArchiveTestResource(t, s)
			after, err := os.ReadFile(p)
			if err != nil || string(before) != string(after) {
				t.Fatal("legacy changed on import")
			}
			meta, err := s.archiveProgress("sub")
			if err != nil || meta.high != 39 || meta.sync != 701 || meta.count != 2 || meta.init == nil || meta.init.NextSince != "next" || meta.route != "r" || len(meta.coverage) != 1 {
				t.Fatal("lost archive metadata", err)
			}
			if batch, _, err := s.LoadMessagesAfterSequence("sub", 38, 1); err != nil || len(batch) != 1 || batch[0].Message.ID != "late" {
				t.Fatal("sequence after import", err)
			}
			if _, _, err := s.LoadMessagesAfterSequence("sub", 31, 2); err == nil {
				t.Fatal("internal sequence gap ignored")
			}
			if s.Seen("sub", "first") || len(s.ListInbox()) != 0 {
				t.Fatal("import marked input consumed")
			}
			eventCounts, err := s.EventInbox().Counts()
			if err != nil || len(eventCounts) != 0 {
				t.Fatal("import submitted events")
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(p, []byte("invalid legacy content"), 0600); err != nil {
				t.Fatal(err)
			}
			s, err = NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer closeArchiveTestResource(t, s)
			if len(s.LoadMessages("sub", 0, 0, 5)) != 2 {
				t.Fatal("read legacy after cutover")
			}
			if _, err = s.db.db.Exec("DROP TABLE messages"); err != nil {
				t.Fatal(err)
			}
			closeArchiveTestResource(t, s)
			if bad, err := NewStore(dir); err == nil {
				closeArchiveTestResource(t, bad)
				t.Fatal("missing archive silently reinitialized")
			}
		})
	}
}

func TestMessageArchiveResumeAndRejectCorruptSource(t *testing.T) {
	dir := t.TempDir()
	a := writeLegacyArchive(t, dir, "a", legacyArchive())
	broken := legacyArchive()
	broken.MessageSequence["late"] = 32
	writeLegacyArchive(t, dir, "b", broken)
	if s, err := NewStore(dir); err == nil {
		closeArchiveTestResource(t, s)
		t.Fatal("conflicting sequence published")
	}
	b, err := openSQLiteBackend(dir)
	if err != nil {
		t.Fatal(err)
	}
	v, _, _ := b.metaGet(metaSchemaVersion)
	mark, _, _ := b.metaGet(archiveMarker)
	var n int
	err = b.db.QueryRow("SELECT count(*) FROM messages").Scan(&n)
	if closeErr := b.close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if v != sqliteV11SchemaVersion || mark != "importing" || n != 2 || err != nil {
		t.Fatalf("cutover=%q marker=%q rows=%d err=%v", v, mark, n, err)
	}
	if err = os.WriteFile(a, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if s, err := NewStore(dir); err == nil || !strings.Contains(err.Error(), "changed") {
		if s != nil {
			closeArchiveTestResource(t, s)
		}
		t.Fatalf("drift accepted: %v", err)
	}
	for _, id := range []string{"a", "b"} {
		writeLegacyArchive(t, dir, id, legacyArchive())
	}
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer closeArchiveTestResource(t, s)
	for _, id := range []string{"a", "b"} {
		if len(s.LoadMessages(id, 0, 0, 8)) != 2 {
			t.Fatal("bad resume", id)
		}
	}
}

func TestMessageArchiveDoesNotFollowLegacyLinks(t *testing.T) {
	for _, link := range []string{"hard", "soft"} {
		t.Run(link, func(t *testing.T) {
			dir := t.TempDir()
			src := writeLegacyArchive(t, dir, "a", legacyArchive())
			alias := filepath.Join(dir, "messages", "b.json")
			fn := os.Link
			if link == "soft" {
				fn = os.Symlink
			}
			if err := fn(src, alias); err != nil {
				t.Skip(err)
			}
			if s, err := NewStore(dir); err == nil {
				closeArchiveTestResource(t, s)
				t.Fatal("alias was imported")
			}
		})
	}
}

func TestMessageArchiveCleanupNoReimport(t *testing.T) {
	dir := t.TempDir()
	writeLegacyArchive(t, dir, "sub", legacyArchive())
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer closeArchiveTestResource(t, s)
	job := SubscriptionCleanupJob{SubscriptionID: "sub", Cutoff: time.UnixMilli(701), Categories: []string{SubscriptionCleanupMessages}}
	if err = s.cleanupDatabase(job, false, false); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer closeArchiveTestResource(t, s)
	if s.HasMessages("sub") {
		t.Fatal("backup resurrected cleared messages")
	}
	if n, err := s.PersistMessages("sub", legacyArchive().Messages, 700); err != nil || n != 0 {
		t.Fatalf("readmitted history %d, %v", n, err)
	}
	if n, err := s.PersistMessages("sub", []platformapi.Message{{ID: "new", CreateTimeUnixMilli: 702}}, 702); err != nil || n != 1 {
		t.Fatal(err)
	}
	if batch, _, err := s.LoadMessagesAfterSequence("sub", 39, 1); err != nil || len(batch) != 1 || batch[0].Sequence != 40 {
		t.Fatal("sequence reused", err)
	}
}

func TestMessageArchiveUpgradeAdmitsOnlyUnprocessedIM(t *testing.T) {
	dir := t.TempDir()
	b, err := openSQLiteBackend(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = b.initializeFreshSchema(); err != nil {
		t.Fatal(err)
	}
	tx, err := b.beginTx()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	messages := []platformapi.Message{{ID: "held"}, {ID: "expired"}, {ID: "seen"}, {ID: "only-in-history"}, {ID: "owner"}}
	writeLegacyArchive(t, dir, "old", messageFile{Messages: messages})
	if err := b.persistCursors(tx, "old", []string{"seen"}); err != nil {
		t.Fatal(err)
	}
	for i, pair := range [][2]string{{"held", "message"}, {"expired", "message"}, {"owner", "proactive"}} {
		msg := platformapi.Message{ID: pair[0]}
		key := messageEventKey("old", msg, false)
		payload, _ := encodeEventPayload(messageEventPayload{SubscriptionID: "old", Message: msg})
		status := "held"
		if i == 1 {
			status = "done"
			payload = nil
		}
		if i == 2 {
			key = "owner-command\x00old\x00owner"
			payload, _ = encodeEventPayload(proactiveEventPayload{SubscriptionID: "old", OwnerCommand: &OwnerCommand{MessageID: "owner"}})
			status = "pending"
		}
		if _, err := tx.Exec(`INSERT INTO events(source,kind,source_key,scope,payload,status,created_at,updated_at)
		 VALUES('im',?,?,'old',?,?,?,?)`, pair[1], key, string(payload), status, time.Now().UnixMilli(), time.Now().UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := b.close(); err != nil {
		t.Fatal(err)
	}
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer closeArchiveTestResource(t, s)
	in := s.EventInbox()
	check := func(sid string) {
		t.Helper()
		evs, err := in.Unfinished()
		if err != nil || len(evs) != 2 {
			t.Fatalf("pending and held count %d err=%v", len(evs), err)
		}
		p, err := s.archiveProgress(sid)
		if err != nil || p.id == 0 {
			t.Fatal("missing stream", err)
		}
		for _, ev := range evs {
			var data struct {
				SubscriptionID string `json:"subscription_id"`
				StreamID       int64  `json:"stream_id"`
			}
			if json.Unmarshal(ev.Payload, &data) != nil || ev.Scope != sid || data.SubscriptionID != sid || data.StreamID != p.id || !strings.Contains(ev.SourceKey, archiveEventScope(p.binding)+"\x00") {
				t.Fatalf("event %d does not resolve to current stream", ev.ID)
			}
		}
	}
	check("old")
	snapshot := s.subscriptionMigrationSnapshot()
	if _, err = s.MigrateSubscriptionID("old", "renamed"); err != nil {
		t.Fatal(err)
	}
	check("renamed")
	if err = s.restoreSubscriptionMigrationSnapshot(snapshot); err != nil {
		t.Fatal(err)
	}
	check("old")
	if _, _, err := in.Prune(time.Now().Add(time.Hour), time.Time{}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.state.Cursors["old"] = nil
	s.mu.Unlock()
	page := liveMessagePage{archive: messages}
	for _, msg := range messages {
		page.inputs = append(page.inputs, profileIngestMessage{message: msg})
	}
	r, err := s.commitLivePage(t.Context(), "old", page, in, true)
	if err != nil || len(r.events) != 1 || r.events[0].msg.ID != "only-in-history" {
		t.Fatalf("history and prior IM confused, admitted=%d err=%v", len(r.events), err)
	}
}

func TestMessageArchiveMissingLegacyRowsField(t *testing.T) {
	dir := t.TempDir()
	name := writeLegacyArchive(t, dir, "sub", legacyArchive())
	if err := os.WriteFile(name, []byte(`{"sync_cursor":200}`), 0600); err != nil {
		t.Fatal(err)
	}
	if s, err := NewStore(dir); err == nil {
		closeArchiveTestResource(t, s)
		t.Fatal("unrecognizable archive accepted")
	}
}

func TestMessageArchiveLegacyBackupCleanupIsExplicitAndScoped(t *testing.T) {
	for _, replaced := range []bool{false, true} {
		dir := t.TempDir()
		name := writeLegacyArchive(t, dir, "old", legacyArchive())
		s, err := NewStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer closeArchiveTestResource(t, s)
		if _, err = s.MigrateSubscriptionID("old", "new"); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer closeArchiveTestResource(t, root)
		sub := dingconfig.SubscriptionConfig{ID: "new"}
		job := SubscriptionCleanupJob{SubscriptionID: sub.ID, Cutoff: time.Now(), Categories: []string{SubscriptionCleanupMessages}}
		if _, err = s.cleanupCategory(root, sub, job, SubscriptionCleanupMessages, nil); err != nil {
			t.Fatal(err)
		}
		if _, err = os.Stat(name); err != nil {
			t.Fatal("normal cleanup removed a backup", err)
		}
		if replaced {
			if err = os.WriteFile(name, []byte("unowned"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		warnings := s.cleanImportedBackups(root, s.archiveRefLocked(sub.ID))
		_, err = os.Stat(name)
		if replaced && (err != nil || len(warnings) == 0) || !replaced && (!os.IsNotExist(err) || len(warnings) != 0) {
			t.Fatalf("unexpected backup outcome replaced=%t err=%v warnings=%v", replaced, err, warnings)
		}
	}
}

func TestMessageArchiveMigrationRequiresStableInputSet(t *testing.T) {
	dir := t.TempDir()
	writeLegacyArchive(t, dir, "a", legacyArchive())
	broken := writeLegacyArchive(t, dir, "b", legacyArchive())
	if err := os.WriteFile(broken, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if s, err := NewStore(dir); err == nil {
		closeArchiveTestResource(t, s)
		t.Fatal("broken input accepted")
	}
	if err := os.Remove(broken); err != nil {
		t.Fatal(err)
	}
	if s, err := NewStore(dir); err == nil {
		closeArchiveTestResource(t, s)
		t.Fatal("lost unimported file was ignored")
	}
	writeLegacyArchive(t, dir, "b", legacyArchive())
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer closeArchiveTestResource(t, s)
	if !s.HasMessages("a") || !s.HasMessages("b") {
		t.Fatal("incomplete resumed archive")
	}
}

func TestMessageArchiveRejectsContradictoryLegacyIdentity(t *testing.T) {
	for _, m := range []platformapi.Message{
		{ID: "first", Profile: "another-account"},
		{ID: "first", Platform: "other-platform"},
		{ID: "first", ConversationID: "wrong-conversation"},
	} {
		dir := t.TempDir()
		sub := dingconfig.SubscriptionConfig{ID: "sub", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", ConversationID: "expected-conversation", Profile: "expected-profile"}}
		cfg := &dingconfig.Config{Subscriptions: []dingconfig.SubscriptionConfig{sub}}
		cfg.Runtime.DataDir = dir
		writeLegacyArchive(t, dir, "sub", messageFile{Messages: []platformapi.Message{m}})
		if s, err := NewStoreWithSubscriptionCleanup(dir, cfg); err == nil {
			closeArchiveTestResource(t, s)
			t.Fatal("legacy identity mismatch was adopted")
		}
	}
}

// Older migration fixtures start with a freshly initialized Store, then
// remove features newer than their target schema. Do not leave a conflicting
// v12 publication marker on a database that claims to predate it.
func removeV12ArchiveForLegacyFixture(t *testing.T, s *Store) {
	t.Helper()
	var n int
	if err := s.db.db.QueryRow("SELECT (SELECT count(*) FROM messages)+(SELECT count(*) FROM im_receipts)").Scan(&n); err != nil || n != 0 {
		t.Fatalf("expected empty test archive, got %d: %v", n, err)
	}
	if _, err := s.db.db.Exec(`DROP TABLE message_imports; DROP TABLE im_receipts; DROP TABLE messages;
 DROP TABLE message_bindings; DROP TABLE message_streams;
 DELETE FROM meta WHERE key='message_archive';`); err != nil {
		t.Fatal(err)
	}
}

func TestMessageArchiveRejectsInconsistentAuthority(t *testing.T) {
	for _, q := range []string{"UPDATE meta SET value='11' WHERE key='schema_version'", "DELETE FROM meta WHERE key='message_archive'", "DROP TABLE message_bindings"} {
		dir := t.TempDir()
		s, err := NewStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.db.Exec(q); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if s, err = NewStore(dir); err == nil {
			closeArchiveTestResource(t, s)
			t.Fatal("inconsistent authority opened", q)
		}
	}
}

func TestMessageArchiveMaintenanceCannotBindForeignLegacyData(t *testing.T) {
	dir := t.TempDir()
	writeLegacyArchive(t, dir, "old", messageFile{Messages: []platformapi.Message{{ID: "m", Profile: "previous"}}})
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	sub := blankDirectSubscription("old", "test")
	sub.Source.Profile = "other"
	cfg := &dingconfig.Config{Subscriptions: []dingconfig.SubscriptionConfig{sub}}
	if opened, err := NewStoreWithSubscriptionCleanup(dir, cfg); err == nil {
		closeArchiveTestResource(t, opened)
		t.Fatal("maintenance import bypassed source verification")
	}
	cfg.Subscriptions[0].Source.Profile = "previous"
	valid, err := NewStoreWithSubscriptionCleanup(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeArchiveTestResource(t, valid)
	if !valid.HasMessages("old") {
		t.Fatal("failed bind consumed the original archive")
	}
}
