package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func (f *cleanupFixture) hasArchive(id string) bool {
	f.t.Helper()
	var found bool
	if err := f.store.db.db.QueryRow("SELECT EXISTS(SELECT 1 FROM message_bindings WHERE subscription_id=?)", id).Scan(&found); err != nil {
		f.t.Fatal(err)
	}
	return found
}

func TestSubscriptionCleanupMigrationMessagesOnly(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offset time.Duration
	}{
		{"no_target_cutoff", 0},
		{"older_target_cutoff", -time.Hour},
		{"newer_target_cutoff", time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCleanupFixture(t)
			f.queue(SubscriptionCleanupMessages)
			f.reopen(true)
			original := f.store.Item("target-item")
			oldCutoff := f.store.SubscriptionCleanupCutoff("target")
			if oldCutoff.IsZero() {
				t.Fatalf("messages cleanup did not install cutoff: %+v", f.result())
			}
			wantCutoff := oldCutoff
			if tc.offset != 0 {
				targetCutoff := oldCutoff.Add(tc.offset)
				// Unpadded numeric metadata must still merge by numeric MAX.
				if _, err := f.store.db.db.Exec("INSERT INTO meta(key,value) VALUES(?,?)", cleanupCutoffPrefix+"renamed", strconv.FormatInt(targetCutoff.UnixMilli(), 10)); err != nil {
					t.Fatal(err)
				}
				if targetCutoff.After(wantCutoff) {
					wantCutoff = targetCutoff
				}
				f.reopen(false)
			}
			if len(f.store.inboxSummaries) != 2 {
				t.Fatal("fixture must exercise archived messages-only processing rows")
			}
			if tc.offset == 0 {
				// A retained row may resume processing after messages-only cleanup;
				// its old input must survive an identity-only migration unchanged.
				item, err := f.store.MutateItem(original.ID, func(item *InboxItem) { item.Status = StatusProcessing })
				if err != nil {
					t.Fatal(err)
				}
				original = item
			}
			stats, err := f.store.MigrateSubscriptionID("target", "renamed")
			if err != nil || stats.Migrated != 1 || !stats.MessagesMoved || !stats.WorkdirMoved {
				t.Fatalf("migration stats=%+v err=%v", stats, err)
			}
			original.SubscriptionID = "renamed"
			wantJSON, err := json.Marshal(original)
			if err != nil {
				t.Fatal(err)
			}
			for _, reload := range []bool{false, true} {
				if reload {
					f.reopen(false)
				}
				assertCleanupMigrationCutoff(t, f.store, "target", oldCutoff)
				assertCleanupMigrationCutoff(t, f.store, "renamed", wantCutoff)
				gotJSON, err := json.Marshal(f.store.Item(original.ID))
				if err != nil || string(gotJSON) != string(wantJSON) {
					t.Fatalf("migration changed retained processing body: got=%s want=%s err=%v", gotJSON, wantJSON, err)
				}
				if !f.store.MessageInInbox("renamed", "target-message") || f.store.MessageInInbox("target", "target-message") {
					t.Fatal("retained round dedup did not follow subscription identity")
				}
				if n, err := f.store.PersistMessages("renamed", []platformapi.Message{original.Message}, 0); err != nil || n != 0 {
					t.Fatalf("old message re-imported: added=%d err=%v", n, err)
				}
				if len(f.store.LoadMessages("renamed", 0, 0, 10)) != 0 {
					t.Fatal("messages-only cleanup body returned after migration")
				}
				changed := cloneInboxItem(original)
				changed.Message.Content = "late stale body replacement"
				if err := f.store.UpsertItem(changed); !errors.Is(err, ErrSubscriptionCleanupCutoff) {
					t.Fatalf("ordinary write barrier bypassed: %v", err)
				}
				if err := f.store.Save(); err != nil {
					t.Fatalf("unchanged retained rows must remain writable: %v", err)
				}
				f.assertOtherUnchanged()
			}
		})
	}
}

func TestSubscriptionCleanupMigrationProcessingTombstones(t *testing.T) {
	f := newCleanupFixture(t)
	original := f.store.Item("target-item")
	f.queue(SubscriptionCleanupProcessing)
	f.reopen(true)
	cutoff := f.store.SubscriptionCleanupCutoff("target")
	if f.store.Item(original.ID) != nil || !f.store.MessageInInbox("target", original.Message.ID) {
		t.Fatal("fixture must have deleted Inbox with durable message-ID tombstone")
	}
	stats, err := f.store.MigrateSubscriptionID("target", "renamed")
	if err != nil || stats.Migrated != 0 {
		t.Fatalf("migration stats=%+v err=%v", stats, err)
	}
	for _, reload := range []bool{false, true} {
		if reload {
			f.reopen(false)
		}
		assertCleanupMigrationCutoff(t, f.store, "renamed", cutoff)
		assertCleanupMigrationTombstone(t, f.store, original.ID, "renamed")
		if f.store.Item(original.ID) != nil || !f.store.MessageInInbox("renamed", original.Message.ID) || f.store.MessageInInbox("target", original.Message.ID) {
			t.Fatal("deleted Inbox resurrected or dedup ownership lost")
		}
		if got := f.store.MessagesInInbox("renamed", []string{original.Message.ID, "not-seen"}); !got[original.Message.ID] || got["not-seen"] {
			t.Fatalf("batch dedup after migration=%v", got)
		}
		for _, sid := range []string{"target", "renamed"} {
			// A fresh console timestamp cannot resurrect the deleted item ID.
			item := &InboxItem{ID: original.ID, SubscriptionID: sid, ConsoleOrigin: true, CreatedAt: cutoff.Add(time.Hour)}
			if err := f.store.UpsertItem(item); !errors.Is(err, ErrSubscriptionCleanupCutoff) {
				t.Fatalf("deleted item admitted under %q: %v", sid, err)
			}
			old := original.Message
			old.ID = "old-remote-replay"
			if n, err := f.store.PersistMessages(sid, []platformapi.Message{old}, 0); n != 0 || err != nil {
				t.Fatalf("old message admitted under %q: n=%d err=%v", sid, n, err)
			}
		}
		if err := f.store.Save(); err != nil {
			t.Fatal(err)
		}
		f.assertOtherUnchanged()
	}
}

func TestSubscriptionCleanupMigrationWithoutStateChanges(t *testing.T) {
	for _, kind := range []string{"cutoff", "item", "message_id"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			store, err := NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			cutoff := time.UnixMilli(1700000000000)
			switch kind {
			case "cutoff":
				_, err = store.db.db.Exec("INSERT INTO meta(key,value) VALUES(?,?)", cleanupCutoffPrefix+"old", fmt.Sprintf("%020d", cutoff.UnixMilli()))
			case "item":
				_, err = store.db.db.Exec("INSERT INTO meta(key,value) VALUES(?,?)", cleanupItemPrefix+"deleted", "old")
			case "message_id":
				_, err = store.db.db.Exec("INSERT INTO round_message_ids(message_id,subscription_id,item_id) VALUES(?,?,?)", "message", "old", "deleted")
			}
			if err != nil {
				t.Fatal(err)
			}
			before := store.Snapshot()
			stats, err := store.MigrateSubscriptionID("old", "new")
			if err != nil || stats.Migrated != 0 || !reflect.DeepEqual(before, store.Snapshot()) {
				t.Fatalf("metadata-only migration: stats=%+v err=%v", stats, err)
			}
			for _, reload := range []bool{false, true} {
				if reload {
					if err := store.Close(); err != nil {
						t.Fatal(err)
					}
					store, err = NewStore(dir)
					if err != nil {
						t.Fatal(err)
					}
				}
				switch kind {
				case "cutoff":
					assertCleanupMigrationCutoff(t, store, "new", cutoff)
				case "item":
					assertCleanupMigrationTombstone(t, store, "deleted", "new")
				case "message_id":
					if !store.MessageInInbox("new", "message") || store.MessageInInbox("old", "message") {
						t.Fatal("metadata-only dedup row was not migrated")
					}
				}
				if store.Item("deleted") != nil {
					t.Fatal("metadata migration resurrected Inbox")
				}
			}
		})
	}
}

func TestSubscriptionCleanupMigrationFailureRollback(t *testing.T) {
	for _, category := range []string{SubscriptionCleanupMessages, SubscriptionCleanupProcessing} {
		for _, failure := range []string{"rename", "migration_save", "full_state_write", "persist"} {
			t.Run(category+"/"+failure, func(t *testing.T) {
				f := newCleanupFixture(t)
				f.queue(category)
				f.reopen(true)
				f.store.mu.Lock()
				err := f.store.rehydrateAllSummariesLocked()
				f.store.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
				before := f.store.Snapshot()
				cutoff := f.store.SubscriptionCleanupCutoff("target")
				injected := errors.New("injected cleanup migration failure")
				hookCalled := false
				switch failure {
				case "rename":
					f.store.migrationRename = func(kind, oldPath, newPath string) error {
						if kind == "workdir" {
							hookCalled = true
							return injected
						}
						return os.Rename(oldPath, newPath)
					}
				case "migration_save":
					f.store.migrationSave = func(*State) error { hookCalled = true; return injected }
				case "full_state_write":
					// This fires after identity, cutoff and dedup updates, proving
					// the full-state writer shares their rollback transaction.
					_, err = f.store.db.db.Exec(`CREATE TRIGGER fail_cleanup_migration BEFORE INSERT ON kv
WHEN NEW.key='sessions' BEGIN SELECT RAISE(ABORT, 'injected full-state write failure'); END`)
					if err != nil {
						t.Fatal(err)
					}
				case "persist":
					f.store.SetFaultPersist(func() error { hookCalled = true; return injected })
				}
				stats, err := f.store.MigrateSubscriptionID("target", "renamed")
				if err == nil || stats.Errors != 1 {
					t.Fatalf("failure not reported: stats=%+v err=%v", stats, err)
				}
				if failure != "full_state_write" && (!hookCalled || !errors.Is(err, injected)) {
					t.Fatalf("migration did not reach injected boundary: %v", err)
				}
				if !reflect.DeepEqual(before, f.store.Snapshot()) {
					t.Fatal("failed migration published candidate state")
				}
				for _, reload := range []bool{false, true} {
					if reload {
						f.reopen(false)
					}
					assertCleanupMigrationCutoff(t, f.store, "target", cutoff)
					assertCleanupMigrationCutoff(t, f.store, "renamed", time.Time{})
					if !f.store.MessageInInbox("target", "target-message") || f.store.MessageInInbox("renamed", "target-message") {
						t.Fatal("failed migration partially moved message dedup")
					}
					item := f.store.Item("target-item")
					if category == SubscriptionCleanupMessages {
						if item == nil || item.SubscriptionID != "target" {
							t.Fatal("failed migration partially moved original Inbox row")
						}
					} else {
						if item != nil {
							t.Fatal("failed migration resurrected cleaned Inbox")
						}
						assertCleanupMigrationTombstone(t, f.store, "target-item", "target")
					}
					if f.store.Session("subscription:target:proxy") != "target-current-proxy" || f.store.Session("subscription:renamed:proxy") != "" {
						t.Fatal("failed migration partially moved persisted session")
					}
					if !f.hasArchive("target") || f.hasArchive("renamed") || !f.exists("subscriptions/target") || f.exists("subscriptions/renamed") {
						t.Fatal("binding or workdir rename not rolled back")
					}
					f.assertOtherUnchanged()
				}
			})
		}
	}
}

func TestSubscriptionCleanupMigrationRejectsStaleCandidate(t *testing.T) {
	for _, category := range []string{SubscriptionCleanupMessages, SubscriptionCleanupProcessing} {
		t.Run(category, func(t *testing.T) {
			f := newCleanupFixture(t)
			stale := f.store.Item("target-item")
			f.queue(category)
			f.reopen(true)
			// Simulate a stale in-memory snapshot: an edited old message or an
			// Inbox row whose body was already deleted by processing cleanup.
			stale.Message.Content = "stale candidate body"
			f.store.mu.Lock()
			err := f.store.rehydrateAllSummariesLocked()
			f.store.state.Inbox[stale.ID] = stale
			f.store.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.MigrateSubscriptionID("target", "renamed"); !errors.Is(err, ErrSubscriptionCleanupCutoff) {
				t.Fatalf("migration bypassed ordinary cleanup barrier: %v", err)
			}
			assertCleanupMigrationCutoff(t, f.store, "renamed", time.Time{})
			f.reopen(false)
			assertCleanupMigrationCutoff(t, f.store, "renamed", time.Time{})
			if got := f.store.Item(stale.ID); category == SubscriptionCleanupProcessing {
				if got != nil {
					t.Fatal("migration resurrected a deleted Inbox row")
				}
			} else if got == nil || got.SubscriptionID != "target" || got.Message.Content != "target-private-body" {
				t.Fatal("migration changed the original persisted row")
			}
			if !f.store.MessageInInbox("target", stale.Message.ID) || f.store.MessageInInbox("renamed", stale.Message.ID) {
				t.Fatal("rejected migration leaked a dedup identity change")
			}
		})
	}
}

func TestSubscriptionCleanupMigrationConfigSaveRollback(t *testing.T) {
	for _, category := range []string{SubscriptionCleanupMessages, SubscriptionCleanupProcessing} {
		for _, targetCutoff := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/target_cutoff=%v", category, targetCutoff), func(t *testing.T) {
				f := newCleanupFixture(t)
				disabled := false
				f.cfg.Subscriptions[1].Enabled = &disabled
				for _, item := range f.store.ListInbox() {
					item.Revision = 1
					if category == SubscriptionCleanupMessages {
						item.ProgramNotification = &ProgramNotificationInfo{Source: "synthetic-source", RequestID: "synthetic-request", BodyHash: "synthetic-body-hash"}
					}
					if err := f.store.UpsertItem(item); err != nil {
						t.Fatal(err)
					}
				}
				f.queue(category)
				f.reopen(true)
				newID := deriveSubscriptionID(f.cfg.Subscriptions[0].Source)
				oldCutoff := f.store.SubscriptionCleanupCutoff("target")
				var previousCutoff time.Time
				if targetCutoff {
					previousCutoff = oldCutoff.Add(time.Hour)
					if _, err := f.store.db.db.Exec("INSERT INTO meta(key,value) VALUES(?,?)", cleanupCutoffPrefix+newID, strconv.FormatInt(previousCutoff.UnixMilli(), 10)); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := f.store.db.db.Exec("INSERT INTO meta(key,value) VALUES(?,?)", cleanupItemPrefix+"preexisting-target-item", newID); err != nil {
					t.Fatal(err)
				}
				if _, err := f.store.db.db.Exec("INSERT INTO round_message_ids VALUES(?,?,?)", "preexisting-target-message", newID, "preexisting-target-item"); err != nil {
					t.Fatal(err)
				}
				f.reopen(false)
				if len(f.store.inboxSummaries) == 0 || len(f.store.state.Inbox) != 0 {
					t.Fatal("rollback fixture must start with archive-only Inbox")
				}
				if err := f.store.Save(); err != nil {
					t.Fatal(err)
				}
				beforeState := cleanupMigrationFullState(t, f.store)
				beforeDB := cleanupMigrationDurableState(t, f.store)
				beforeConfig := f.cfg.Clone()
				beforeConfigBytes := []byte("subscriptions: []\n# synthetic pre-migration config\n")
				f.write("config.yaml", beforeConfigBytes)
				configPath := filepath.Join(f.dir, "config.yaml")
				injected := errors.New("synthetic config save failure")
				calls := 0
				s := &Server{config: f.cfg, configPath: configPath, engine: &Engine{store: f.store}}
				s.configSaver = func(next *dingconfig.Config) error {
					calls++
					if next.Subscriptions[0].ID != newID || !f.store.MessageInInbox(newID, "target-message") || f.store.MessageInInbox("target", "target-message") {
						t.Fatal("config failure must occur after committed store migration")
					}
					if f.store.SubscriptionCleanupCutoff(newID).IsZero() {
						t.Fatal("migration did not publish new cutoff before config save")
					}
					if category == SubscriptionCleanupProcessing {
						assertCleanupMigrationTombstone(t, f.store, "target-item", newID)
					} else if record, found, err := f.store.LookupProgramNotification("synthetic-source", newID, "synthetic-request"); err != nil || !found || record.ItemID != "target-item" {
						t.Fatalf("migration did not exercise the new notification identity: %+v found=%v err=%v", record, found, err)
					}
					if err := os.WriteFile(configPath, []byte("synthetic partial config save"), 0600); err != nil {
						t.Fatal(err)
					}
					return injected
				}
				if err := s.migrateSubscriptionIDs(); !errors.Is(err, injected) || calls != 1 {
					t.Fatalf("config failure not reached: calls=%d err=%v", calls, err)
				}
				if !reflect.DeepEqual(beforeState, f.store.Snapshot()) {
					t.Fatal("config failure did not restore full in-memory State")
				}
				if !reflect.DeepEqual(beforeConfig, f.cfg) {
					t.Fatal("config failure published migrated config")
				}
				if data, err := os.ReadFile(configPath); err != nil || string(data) != string(beforeConfigBytes) {
					t.Fatalf("config bytes not restored: %q err=%v", data, err)
				}
				for _, reload := range []bool{false, true} {
					if reload {
						f.reopen(false)
					}
					assertCleanupMigrationDurableState(t, f.store, beforeDB)
					if !reflect.DeepEqual(beforeState, cleanupMigrationFullState(t, f.store)) {
						t.Fatal("config failure did not restore archived State")
					}
					assertCleanupMigrationCutoff(t, f.store, "target", oldCutoff)
					assertCleanupMigrationCutoff(t, f.store, newID, previousCutoff)
					wantCutoffs := 1
					if targetCutoff {
						wantCutoffs++
					}
					if len(f.store.cleanupCutoffs) != wantCutoffs {
						t.Fatalf("rollback leaked an in-memory cutoff: %v", f.store.cleanupCutoffs)
					}
					if !f.hasArchive("target") || f.hasArchive(newID) {
						t.Fatal("message binding not restored")
					}
					for _, path := range []string{"subscriptions/target/memory.md"} {
						if !f.exists(path) {
							t.Fatalf("original resource not restored: %s", path)
						}
					}
					if f.exists("messages/"+newID+".json") || f.exists("subscriptions/"+newID) {
						t.Fatal("migrated resources survived rollback")
					}
					if err := f.store.Save(); err != nil {
						t.Fatalf("restored State no longer passes cleanup barrier: %v", err)
					}
					f.assertOtherUnchanged()
				}
			})
		}
	}
}

func TestSubscriptionCleanupMigrationRestoreIsAtomic(t *testing.T) {
	for _, category := range []string{SubscriptionCleanupMessages, SubscriptionCleanupProcessing} {
		t.Run(category, func(t *testing.T) {
			f := newCleanupFixture(t)
			f.queue(category)
			f.reopen(true)
			snapshot := f.store.subscriptionMigrationSnapshot()
			if snapshot.err != nil {
				t.Fatal(snapshot.err)
			}
			if _, err := f.store.MigrateSubscriptionID("target", "renamed"); err != nil {
				t.Fatal(err)
			}
			beforeDB := cleanupMigrationDurableState(t, f.store)
			beforeState := f.store.Snapshot()
			if _, err := f.store.db.db.Exec(`CREATE TRIGGER fail_cleanup_restore BEFORE INSERT ON round_message_ids
WHEN NEW.subscription_id='target' BEGIN SELECT RAISE(ABORT, 'synthetic rollback write failure'); END`); err != nil {
				t.Fatal(err)
			}
			if err := f.store.restoreSubscriptionMigrationSnapshot(snapshot); err == nil {
				t.Fatal("restore ignored transaction failure")
			}
			if !reflect.DeepEqual(beforeDB, cleanupMigrationDurableState(t, f.store)) || !reflect.DeepEqual(beforeState, f.store.Snapshot()) {
				t.Fatal("failed restore partially rewrote metadata, dedup or State")
			}
			assertCleanupMigrationCutoff(t, f.store, "renamed", snapshot.cleanupCutoffs["target"])
			if _, err := f.store.db.db.Exec("DROP TRIGGER fail_cleanup_restore"); err != nil {
				t.Fatal(err)
			}
			if err := f.store.restoreSubscriptionMigrationSnapshot(snapshot); err != nil {
				t.Fatalf("retry restore: %v", err)
			}
			assertCleanupMigrationCutoff(t, f.store, "renamed", time.Time{})
		})
	}
}

func TestSubscriptionCleanupMigrationRestoreRejectsStaleSnapshot(t *testing.T) {
	for _, category := range []string{SubscriptionCleanupMessages, SubscriptionCleanupProcessing} {
		t.Run(category, func(t *testing.T) {
			f := newCleanupFixture(t)
			stale := f.store.Item("target-item")
			f.queue(category)
			f.reopen(true)
			snapshot := f.store.subscriptionMigrationSnapshot()
			if snapshot.err != nil {
				t.Fatal(snapshot.err)
			}
			if _, err := f.store.MigrateSubscriptionID("target", "renamed"); err != nil {
				t.Fatal(err)
			}
			beforeDB := cleanupMigrationDurableState(t, f.store)
			beforeState := f.store.Snapshot()
			stale.Message.Content = "stale snapshot cannot re-import an old body"
			snapshot.state.Inbox[stale.ID] = stale
			if err := f.store.restoreSubscriptionMigrationSnapshot(snapshot); !errors.Is(err, ErrSubscriptionCleanupCutoff) {
				t.Fatalf("restore bypassed ordinary cleanup barrier: %v", err)
			}
			assertCleanupMigrationDurableState(t, f.store, beforeDB)
			if !reflect.DeepEqual(beforeState, f.store.Snapshot()) {
				t.Fatal("rejected snapshot changed in-memory State")
			}
			assertCleanupMigrationCutoff(t, f.store, "renamed", snapshot.cleanupCutoffs["target"])
		})
	}
}

func TestSubscriptionCleanupMigrationNotificationRestoreIsAtomic(t *testing.T) {
	f := newCleanupFixture(t)
	for _, item := range f.store.ListInbox() {
		item.Revision = 1
		if item.ID == "target-item" {
			item.ProgramNotification = &ProgramNotificationInfo{Source: "synthetic-source", RequestID: "synthetic-request", BodyHash: "synthetic-body-hash"}
		}
		if err := f.store.UpsertItem(item); err != nil {
			t.Fatal(err)
		}
	}
	f.queue(SubscriptionCleanupMessages)
	f.reopen(true)
	if _, err := f.store.db.db.Exec("INSERT INTO program_notifications VALUES(?,?,?,?,?,?,?)", "detached-key", "detached-source", "target-other", "detached-request", "detached-hash", "detached-item", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Save(); err != nil {
		t.Fatal(err)
	}
	snapshot := f.store.subscriptionMigrationSnapshot()
	if snapshot.err != nil {
		t.Fatal(snapshot.err)
	}
	originalDB := cleanupMigrationDurableState(t, f.store)
	if _, err := f.store.MigrateSubscriptionID("target", "renamed"); err != nil {
		t.Fatal(err)
	}
	migratedDB := cleanupMigrationDurableState(t, f.store)
	migratedState := f.store.Snapshot()
	if _, err := f.store.db.db.Exec(`CREATE TRIGGER fail_notification_restore BEFORE DELETE ON program_notifications
BEGIN SELECT RAISE(ABORT, 'synthetic notification restore failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := f.store.restoreSubscriptionMigrationSnapshot(snapshot); err == nil {
		t.Fatal("notification restore ignored failure")
	}
	assertCleanupMigrationDurableState(t, f.store, migratedDB)
	if !reflect.DeepEqual(migratedState, f.store.Snapshot()) {
		t.Fatal("failed notification restore published candidate State")
	}
	assertCleanupMigrationCutoff(t, f.store, "renamed", snapshot.cleanupCutoffs["target"])
	if _, err := f.store.db.db.Exec("DROP TRIGGER fail_notification_restore"); err != nil {
		t.Fatal(err)
	}
	if err := f.store.restoreSubscriptionMigrationSnapshot(snapshot); err != nil {
		t.Fatal(err)
	}
	assertCleanupMigrationDurableState(t, f.store, originalDB)
	assertCleanupMigrationCutoff(t, f.store, "renamed", time.Time{})
}

func TestSubscriptionCleanupMigrationSnapshotReadFailure(t *testing.T) {
	f := newCleanupFixture(t)
	f.queue(SubscriptionCleanupMessages)
	f.reopen(true)
	beforeDB := cleanupMigrationDurableState(t, f.store)
	if _, err := f.store.db.db.Exec("ALTER TABLE round_message_ids RENAME TO unavailable_round_message_ids"); err != nil {
		t.Fatal(err)
	}
	snapshot := f.store.subscriptionMigrationSnapshot()
	if snapshot.err == nil {
		t.Fatal("snapshot hid metadata read failure")
	}
	if err := f.store.restoreSubscriptionMigrationSnapshot(snapshot); err == nil {
		t.Fatal("restore accepted incomplete snapshot")
	}
	f.write("config.yaml", []byte("subscriptions: []\n"))
	f.store.migrationRename = func(string, string, string) error { t.Fatal("failed snapshot allowed resource migration"); return nil }
	s := &Server{config: f.cfg, configPath: filepath.Join(f.dir, "config.yaml"), engine: &Engine{store: f.store}}
	s.configSaver = func(*dingconfig.Config) error { t.Fatal("failed snapshot allowed config save"); return nil }
	if err := s.migrateSubscriptionIDs(); err == nil {
		t.Fatal("server migrated without a complete rollback snapshot")
	}
	if _, err := f.store.db.db.Exec("ALTER TABLE unavailable_round_message_ids RENAME TO round_message_ids"); err != nil {
		t.Fatal(err)
	}
	assertCleanupMigrationDurableState(t, f.store, beforeDB)
	if f.cfg.Subscriptions[0].ID != "target" || !f.hasArchive("target") || !f.exists("subscriptions/target/memory.md") {
		t.Fatal("snapshot failure changed subscription resources or config")
	}
}

func TestSubscriptionCleanupMigrationRetainsOpaqueOwnerID(t *testing.T) {
	for _, kind := range []string{"todo", "notification"} {
		t.Run(kind, func(t *testing.T) {
			f := newCleanupFixture(t)
			disabled := false
			f.cfg.Subscriptions[1].Enabled = &disabled
			var todoAction Action
			for _, sid := range []string{"target", "target-other"} {
				item := f.store.Item(sid + "-item")
				item.Revision = 1
				if kind == "todo" {
					todo := todoPlanFixtureItem(item.ID, sid, sid+"-plan", "", item.CreatedAt)
					item.ActionPlan, item.ActionAttempts = todo.ActionPlan, todo.ActionAttempts
					item.ActionAttempts[0].SentAt = &item.CreatedAt
					action := &item.ActionPlan.Actions[0]
					action.Title = "synthetic todo title"
					action.ResolvedExecutorUserID = "synthetic-executor"
					action.TodoIntentKey = todoIntentKey(sid, item.Message.ID, action.ResolvedExecutorUserID, action.Title)
					if sid == "target" {
						todoAction = *action
					}
				} else {
					item.ProgramNotification = &ProgramNotificationInfo{Source: "source", RequestID: "request", BodyHash: "synthetic-body-hash"}
				}
				if err := f.store.UpsertItem(item); err != nil {
					t.Fatal(err)
				}
			}
			f.queue(SubscriptionCleanupProcessing)
			f.reopen(true)
			if f.result().Status != "completed" {
				t.Fatalf("opaque cleanup failed: %+v", f.result())
			}
			if err := f.store.Save(); err != nil {
				t.Fatal(err)
			}
			newID := deriveSubscriptionID(f.cfg.Subscriptions[0].Source)
			beforeDB := cleanupMigrationDurableState(t, f.store)
			beforeState := cleanupMigrationFullState(t, f.store)
			f.write("config.yaml", []byte("subscriptions: []\n"))
			for _, reload := range []bool{false, true} {
				if reload {
					f.reopen(false)
				}
				if value, exists, err := f.store.db.metaGet(cleanupIdentityBoundPrefix + "target"); err != nil || !exists || value != "1" {
					t.Fatalf("opaque owner marker: value=%q exists=%v err=%v", value, exists, err)
				}
				if _, exists, err := f.store.db.metaGet(cleanupIdentityBoundPrefix + "target-other"); err != nil || exists {
					t.Fatalf("unselected owner was marked: exists=%v err=%v", exists, err)
				}
				resident := f.store.Snapshot()
				f.store.migrationRename = func(string, string, string) error { t.Fatal("identity-bound migration touched resources"); return nil }
				f.store.migrationSave = func(*State) error { t.Fatal("identity-bound migration persisted State"); return nil }
				for _, pair := range [][2]string{{"target", newID}, {"target-other", "target"}} {
					stats, err := f.store.MigrateSubscriptionID(pair[0], pair[1])
					if !errors.Is(err, errSubscriptionMigrationIdentityBound) || stats.Migrated != 0 || stats.MessagesMoved || stats.WorkdirMoved {
						t.Fatalf("opaque migration not refused before mutation: stats=%+v err=%v", stats, err)
					}
				}
				if !reflect.DeepEqual(resident, f.store.Snapshot()) {
					t.Fatal("identity gate changed resident State")
				}
				f.store.migrationRename, f.store.migrationSave = nil, nil
				s := &Server{config: f.cfg, configPath: filepath.Join(f.dir, "config.yaml"), engine: &Engine{store: f.store}}
				s.configSaver = func(*dingconfig.Config) error { t.Fatal("skipped migration tried to rewrite config"); return nil }
				if err := s.migrateSubscriptionIDs(); err != nil || f.cfg.Subscriptions[0].ID != "target" {
					t.Fatalf("server failed to retain opaque owner ID: %v", err)
				}
				if kind == "todo" {
					entries, err := f.store.TodoIntentEntries(todoAction.TodoIntentKey)
					if err != nil || len(entries) != 1 {
						t.Fatalf("lost todo tombstone: %+v err=%v", entries, err)
					}
					if resource, conflict := resolveTodoIntentReuse(entries, "new-round", todoPayloadHash(todoAction)); resource != "todo-123" || conflict {
						t.Fatal("retained owner lost identical Todo reuse")
					}
					changed := todoAction
					changed.Background = "different payload"
					if resource, conflict := resolveTodoIntentReuse(entries, "new-round", todoPayloadHash(changed)); resource != "" || !conflict {
						t.Fatal("retained owner lost Todo payload conflict")
					}
				} else {
					item := &InboxItem{ID: "replay", SubscriptionID: f.cfg.Subscriptions[0].ID, CreatedAt: time.Now(), ProgramNotification: &ProgramNotificationInfo{Source: "source", RequestID: "request", BodyHash: "synthetic-body-hash"}}
					if created, err := f.store.CreateProgramNotificationItem(item); created || !errors.Is(err, ErrSubscriptionCleanupCutoff) {
						t.Fatalf("retained owner admitted notification replay: created=%v err=%v", created, err)
					}
				}
				if err := f.store.Save(); err != nil {
					t.Fatal(err)
				}
				assertCleanupMigrationDurableState(t, f.store, beforeDB)
				if !reflect.DeepEqual(beforeState, cleanupMigrationFullState(t, f.store)) {
					t.Fatal("skipped opaque migration changed State")
				}
				if !f.hasArchive("target") || !f.exists("subscriptions/target/memory.md") || f.hasArchive(newID) || f.exists("subscriptions/"+newID) {
					t.Fatal("skipped opaque migration moved resources")
				}
				f.assertOtherUnchanged()
			}
		})
	}
}

func TestSubscriptionCleanupMergeRetainsOpaqueOwnerID(t *testing.T) {
	for _, kind := range []string{"todo", "notification"} {
		for _, role := range []string{"keeper", "loser"} {
			t.Run(kind+"/"+role, func(t *testing.T) {
				f := newCleanupFixture(t)
				item := f.store.Item("target-item")
				item.Revision = 1
				var todoAction Action
				if kind == "todo" {
					todo := todoPlanFixtureItem(item.ID, item.SubscriptionID, "cleanup-plan", "", item.CreatedAt)
					item.ActionPlan, item.ActionAttempts = todo.ActionPlan, todo.ActionAttempts
					item.ActionAttempts[0].SentAt = &item.CreatedAt
					action := &item.ActionPlan.Actions[0]
					action.Title = "synthetic todo title"
					action.ResolvedExecutorUserID = "synthetic-executor"
					action.TodoIntentKey = todoIntentKey(item.SubscriptionID, item.Message.ID, action.ResolvedExecutorUserID, action.Title)
					todoAction = *action
				} else {
					item.ProgramNotification = &ProgramNotificationInfo{Source: "source", RequestID: "request", BodyHash: "synthetic-body-hash"}
				}
				if err := f.store.UpsertItem(item); err != nil {
					t.Fatal(err)
				}
				f.queue(SubscriptionCleanupProcessing)
				f.reopen(true)
				if f.result().Status != "completed" {
					t.Fatalf("cleanup failed: %+v", f.result())
				}
				f.cfg.Subscriptions[1].Source = f.cfg.Subscriptions[0].Source
				keeper, loser := 0, 1
				if role == "loser" {
					keeper, loser = 1, 0
				}
				f.cfg.Subscriptions[keeper].SendPolicy = "always"
				f.cfg.Subscriptions[loser].SendPolicy = "approval"
				f.write("config.yaml", []byte("synthetic unchanged config\n"))
				for _, reload := range []bool{false, true} {
					if reload {
						f.reopen(false)
					}
					assertUnchanged := cleanupMergeUnchanged(t, f)
					if err := f.store.MergeSubscriptionState(f.cfg.Subscriptions[loser].ID, f.cfg.Subscriptions[keeper].ID); !errors.Is(err, errSubscriptionMergeCleanupProtected) {
						t.Fatalf("merge did not classify identity-bound cleanup rejection: %v", err)
					}
					assertUnchanged()
					engine := &Engine{cfg: f.cfg, store: f.store}
					engine.SetConfigSaver(func(*dingconfig.Config) error { t.Fatal("rejected merge saved config"); return nil })
					ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					merged, err := engine.MergeDuplicateConversationSubscriptions(ctx, "test")
					cancel()
					if err != nil || merged != 0 {
						t.Fatalf("protected pair must terminate without a merge: merged=%d err=%v", merged, err)
					}
					assertUnchanged()
					if kind == "todo" {
						entries, err := f.store.TodoIntentEntries(todoAction.TodoIntentKey)
						if err != nil || len(entries) != 1 {
							t.Fatalf("lost todo tombstone: entries=%+v err=%v", entries, err)
						}
						if resource, conflict := resolveTodoIntentReuse(entries, "new-round", todoPayloadHash(todoAction)); resource != "todo-123" || conflict {
							t.Fatal("rejected merge lost Todo reuse")
						}
						changed := todoAction
						changed.Background = "different payload"
						if resource, conflict := resolveTodoIntentReuse(entries, "new-round", todoPayloadHash(changed)); resource != "" || !conflict {
							t.Fatal("rejected merge lost Todo payload conflict")
						}
					} else {
						for _, body := range []string{"synthetic-body-hash", "different-body-hash"} {
							replay := &InboxItem{ID: "replay", SubscriptionID: "target", CreatedAt: time.Now(), ProgramNotification: &ProgramNotificationInfo{Source: "source", RequestID: "request", BodyHash: body}}
							if created, err := f.store.CreateProgramNotificationItem(replay); created || !errors.Is(err, ErrSubscriptionCleanupCutoff) {
								t.Fatalf("rejected merge admitted notification replay: created=%v err=%v", created, err)
							}
						}
					}
					assertUnchanged()
				}
			})
		}
	}
}

func TestSubscriptionCleanupMergeMetadataGate(t *testing.T) {
	for _, kind := range []string{"messages", "identity_only", "cutoff_only", "item_only"} {
		for _, protectedID := range []string{"target", "target-other"} {
			t.Run(kind+"/"+protectedID, func(t *testing.T) {
				f := newCleanupFixture(t)
				if kind == "messages" {
					f.queue(SubscriptionCleanupMessages)
					f.reopen(true)
				} else {
					key, value := cleanupIdentityBoundPrefix+protectedID, "1"
					switch kind {
					case "cutoff_only":
						key, value = cleanupCutoffPrefix+protectedID, strconv.FormatInt(time.Now().UnixMilli(), 10)
					case "item_only":
						key, value = cleanupItemPrefix+"deleted-unrelated-item-id", protectedID
					}
					if _, err := f.store.db.db.Exec("INSERT INTO meta(key,value) VALUES(?,?)", key, value); err != nil {
						t.Fatal(err)
					}
					f.reopen(false)
				}
				assertUnchanged := cleanupMergeUnchanged(t, f)
				loser, keeper := "target", "target-other"
				if kind == "messages" && protectedID == "target-other" {
					loser, keeper = keeper, loser
				}
				if err := f.store.MergeSubscriptionState(loser, keeper); !errors.Is(err, errSubscriptionMergeCleanupProtected) {
					t.Fatalf("merge did not classify cleanup safety metadata: %v", err)
				}
				assertUnchanged()
			})
		}
	}
}

func TestSubscriptionCleanupMergeStorageFailure(t *testing.T) {
	for _, failure := range []string{"closed_store", "closed_database", "metadata_read"} {
		t.Run(failure, func(t *testing.T) {
			f := newCleanupFixture(t)
			if failure == "metadata_read" {
				f.reopen(false)
			}
			assertUnchanged := cleanupMergeUnchanged(t, f)
			beforeDB := cleanupMigrationDurableState(t, f.store)
			db := f.store.db
			switch failure {
			case "closed_store":
				if err := f.store.Close(); err != nil {
					t.Fatal(err)
				}
			case "closed_database":
				if err := db.db.Close(); err != nil {
					t.Fatal(err)
				}
			case "metadata_read":
				if _, err := db.db.Exec("ALTER TABLE meta RENAME TO unavailable_meta"); err != nil {
					t.Fatal(err)
				}
			}
			before := f.store.Snapshot()
			files := cleanupMergeFiles(t, f.dir)
			err := f.store.MergeSubscriptionState("target", "target-other")
			if err == nil || errors.Is(err, errSubscriptionMergeCleanupProtected) {
				t.Fatalf("unavailable metadata must not be a skippable rejection: %v", err)
			}
			if failure == "closed_store" && !errors.Is(err, ErrStoreClosed) {
				t.Fatalf("closed store error not preserved: %v", err)
			}
			if !reflect.DeepEqual(before, f.store.Snapshot()) || !reflect.DeepEqual(files, cleanupMergeFiles(t, f.dir)) {
				t.Fatal("storage failure changed memory or resources")
			}
			if failure == "metadata_read" {
				if _, err := db.db.Exec("ALTER TABLE unavailable_meta RENAME TO meta"); err != nil {
					t.Fatal(err)
				}
				assertUnchanged()
			} else {
				f.reopen(false)
				// Startup normalizes in-memory State; compare its underlying rows.
				assertCleanupMigrationDurableState(t, f.store, beforeDB)
				if !reflect.DeepEqual(files, cleanupMergeFiles(t, f.dir)) {
					t.Fatal("storage failure changed durable resources")
				}
			}
		})
	}
}

// Compare logical rows, not WAL bytes, without rehydrating archived state.
func cleanupMergeUnchanged(t *testing.T, f *cleanupFixture) func() {
	t.Helper()
	durable := cleanupMigrationDurableState(t, f.store)
	full, resident := cleanupMigrationFullState(t, f.store), f.store.Snapshot()
	summaries := maps.Clone(f.store.inboxSummaries)
	cutoffs, lastTimes := maps.Clone(f.store.cleanupCutoffs), maps.Clone(f.store.messageSources)
	files := cleanupMergeFiles(t, f.dir)
	config, err := json.Marshal(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		assertCleanupMigrationDurableState(t, f.store, durable)
		if !reflect.DeepEqual(resident, f.store.Snapshot()) || !reflect.DeepEqual(full, cleanupMigrationFullState(t, f.store)) || !reflect.DeepEqual(summaries, f.store.inboxSummaries) {
			t.Fatal("rejected merge changed resident/archive state")
		}
		if !reflect.DeepEqual(cutoffs, f.store.cleanupCutoffs) || !reflect.DeepEqual(lastTimes, f.store.messageSources) {
			t.Fatal("rejected merge changed memory watermarks")
		}
		gotConfig, err := json.Marshal(f.cfg)
		if err != nil || string(gotConfig) != string(config) || !reflect.DeepEqual(files, cleanupMergeFiles(t, f.dir)) {
			t.Fatal("rejected merge changed config or files")
		}
	}
}

func cleanupMergeFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	if err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		switch rel {
		case "state.db", "state.db-wal", "state.db-shm", "state.db-journal":
			return nil
		}
		if entry.IsDir() {
			files[rel] = "directory"
			return nil
		}
		data, err := os.ReadFile(path)
		if err == nil {
			files[rel] = string(data)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

func cleanupMigrationFullState(t *testing.T, store *Store) State {
	t.Helper()
	store.mu.Lock()
	defer store.mu.Unlock()
	state := cloneState(store.state)
	for id := range store.inboxSummaries {
		item, err := store.readArchivedItemLocked(id)
		if err != nil || item == nil {
			t.Fatalf("read archived migration fixture: id=%s err=%v", id, err)
		}
		state.Inbox[id] = item
	}
	return *state
}

func cleanupMigrationDurableState(t *testing.T, store *Store) map[string][][]string {
	t.Helper()
	result := map[string][][]string{}
	for _, table := range []string{"meta", "round_message_ids", "inbox", "kv", "cursors", "todo_intent_index", "program_notifications"} {
		rows, err := store.db.db.Query("SELECT * FROM " + table + " ORDER BY 1,2")
		if err != nil {
			t.Fatal(err)
		}
		columns, err := rows.Columns()
		if err != nil {
			rows.Close()
			t.Fatal(err)
		}
		for rows.Next() {
			values := make([]string, len(columns))
			pointers := make([]any, len(columns))
			for i := range values {
				pointers[i] = &values[i]
			}
			if err := rows.Scan(pointers...); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			result[table] = append(result[table], values)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	return result
}

func assertCleanupMigrationDurableState(t *testing.T, store *Store, want map[string][][]string) {
	t.Helper()
	got := cleanupMigrationDurableState(t, store)
	for _, table := range []string{"meta", "round_message_ids", "inbox", "kv", "cursors", "todo_intent_index", "program_notifications"} {
		if !reflect.DeepEqual(want[table], got[table]) {
			t.Fatalf("migration changed %s: want=%v got=%v", table, want[table], got[table])
		}
	}
}

func assertCleanupMigrationCutoff(t *testing.T, store *Store, sid string, want time.Time) {
	t.Helper()
	if got := store.SubscriptionCleanupCutoff(sid); !got.Equal(want) {
		t.Fatalf("in-memory cutoff[%s]=%v want=%v", sid, got, want)
	}
	value, exists, err := store.db.metaGet(cleanupCutoffPrefix + sid)
	if err != nil || exists != !want.IsZero() {
		t.Fatalf("durable cutoff[%s]: exists=%v err=%v", sid, exists, err)
	}
	if exists {
		millis, err := strconv.ParseInt(value, 10, 64)
		if err != nil || millis != want.UnixMilli() {
			t.Fatalf("durable cutoff[%s]=%q want=%v err=%v", sid, value, want, err)
		}
	}
}

func assertCleanupMigrationTombstone(t *testing.T, store *Store, itemID, sid string) {
	t.Helper()
	value, exists, err := store.db.metaGet(cleanupItemPrefix + itemID)
	if err != nil || !exists || value != sid {
		t.Fatalf("item tombstone[%s]=%q exists=%v want=%s err=%v", itemID, value, exists, sid, err)
	}
}
