package bridge

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"modernc.org/sqlite"
)

// Install once, before any connection can open, to avoid racing the driver's
// hook registry. Only explicitly registered synthetic temp paths are affected.
var cleanupSQLiteOpenHooks sync.Map

func init() {
	sqlite.RegisterConnectionHook(func(_ sqlite.ExecQuerierContext, dsn string) error {
		path, _, _ := strings.Cut(dsn, "?")
		if hook, ok := cleanupSQLiteOpenHooks.LoadAndDelete(path); ok {
			return hook.(func() error)()
		}
		return nil
	})
}

func cleanupSQLiteFileBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestSubscriptionCleanupSQLiteHardlinkRefused(t *testing.T) {
	for _, name := range []string{"state.db", "state.db-wal", "state.db-shm", "state.db-journal"} {
		t.Run(name, func(t *testing.T) {
			f := newCleanupFixture(t)
			f.queue(SubscriptionCleanupProcessing)
			if err := f.store.Close(); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(f.dir, name)
			if name != "state.db" {
				if err := os.WriteFile(path, []byte("synthetic external sidecar"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			external := filepath.Join(t.TempDir(), "external-file")
			if err := os.Link(path, external); err != nil {
				t.Fatal(err)
			}
			before := cleanupSQLiteFileBytes(t, external)
			dbBefore := cleanupSQLiteFileBytes(t, filepath.Join(f.dir, "state.db"))
			assertRefused := func(err error) {
				t.Helper()
				if err == nil || !strings.Contains(err.Error(), "链接数") {
					t.Fatalf("hardlinked %s was not refused: %v", name, err)
				}
			}
			assertRefused(validateCleanupSQLitePaths(f.dir))
			backend, err := openSQLiteBackend(f.dir)
			if backend != nil {
				_ = backend.close()
			}
			assertRefused(err)
			store, err := NewStoreWithSubscriptionCleanup(f.dir, f.cfg)
			if store != nil {
				_ = store.Close()
			}
			assertRefused(err)
			if !bytes.Equal(before, cleanupSQLiteFileBytes(t, external)) || !bytes.Equal(dbBefore, cleanupSQLiteFileBytes(t, filepath.Join(f.dir, "state.db"))) {
				t.Fatal("rejected startup modified an aliased file or the database")
			}
		})
	}
}

func TestSubscriptionCleanupSQLiteOpenIdentityRecheckedBeforeWrites(t *testing.T) {
	for _, change := range []string{"hardlink", "replace", "fresh_hardlink"} {
		t.Run(change, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "state.db")
			var before []byte
			if change != "fresh_hardlink" {
				// Start in DELETE mode: an automatic WAL pragma would change these
				// bytes before the hook, even if post-Ping validation later refused.
				db, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				_, execErr := db.Exec("CREATE TABLE synthetic_fixture (id INTEGER PRIMARY KEY)")
				if err := errors.Join(execErr, db.Close()); err != nil {
					t.Fatal(err)
				}
				before = cleanupSQLiteFileBytes(t, path)
			}
			external := filepath.Join(t.TempDir(), "original-file")
			called := false
			var mutationErr error
			cleanupSQLiteOpenHooks.Store(path, func() error {
				called = true
				current, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				if !bytes.Equal(before, current) {
					return errors.New("database written before post-open identity validation")
				}
				if change == "replace" {
					mutationErr = os.Rename(path, external)
					if mutationErr == nil {
						mutationErr = os.WriteFile(path, before, 0600)
					}
				} else {
					mutationErr = os.Link(path, external)
				}
				return mutationErr
			})
			t.Cleanup(func() { cleanupSQLiteOpenHooks.Delete(path) })
			backend, err := openSQLiteBackend(dir)
			if backend != nil {
				_ = backend.close()
			}
			if runtime.GOOS == "windows" && errors.Is(mutationErr, os.ErrPermission) {
				t.Skip("Windows refused to rename the open SQLite file")
			}
			if mutationErr != nil {
				t.Fatal(mutationErr)
			}
			want := "链接数"
			if change == "replace" {
				want = "身份已变更"
			}
			if !called || err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("post-open %s not rejected by identity check: called=%v err=%v", change, called, err)
			}
			if !bytes.Equal(before, cleanupSQLiteFileBytes(t, external)) || !bytes.Equal(before, cleanupSQLiteFileBytes(t, path)) {
				t.Fatal("SQLite wrote a pragma or schema before refusing the changed identity")
			}
		})
	}
}

func TestSubscriptionCleanupSQLiteSidecarIdentityRechecked(t *testing.T) {
	// Inactive sidecars can be removed by SQLite itself during Ping/Close.
	// Exercise replacement of each prevalidated identity without such native I/O.
	for _, name := range []string{"state.db-wal", "state.db-shm", "state.db-journal"} {
		for _, change := range []string{"replace", "remove"} {
			t.Run(name+"/"+change, func(t *testing.T) {
				dir := t.TempDir()
				path := filepath.Join(dir, name)
				if err := os.WriteFile(path, []byte("synthetic sidecar"), 0600); err != nil {
					t.Fatal(err)
				}
				identities := make(map[string]os.FileInfo)
				if err := validateCleanupSQLitePaths(dir, identities); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(path, path+".original"); err != nil {
					t.Fatal(err)
				}
				if change == "replace" {
					if err := os.WriteFile(path, []byte("synthetic sidecar"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				if err := validateCleanupSQLitePaths(dir, identities); err == nil {
					t.Fatal("changed sidecar identity was accepted")
				}
			})
		}
	}
}

func TestSubscriptionCleanupSQLiteHardlinkAfterOpenRefusesCleanup(t *testing.T) {
	for _, name := range []string{"state.db", "state.db-wal", "state.db-shm", "state.db-journal"} {
		t.Run(name, func(t *testing.T) {
			f := newCleanupFixture(t)
			job := f.queue(SubscriptionCleanupProcessing)
			path := filepath.Join(f.dir, name)
			if name == "state.db-journal" {
				if err := os.WriteFile(path, []byte("synthetic sidecar"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			external := filepath.Join(t.TempDir(), "external-file")
			if err := os.Link(path, external); err != nil {
				t.Fatal(err)
			}
			before := cleanupSQLiteFileBytes(t, external)
			for _, stage := range [][2]bool{{false, false}, {true, false}, {false, true}} {
				if err := f.store.cleanupDatabase(job, stage[0], stage[1]); err == nil || !strings.Contains(err.Error(), "链接数") {
					t.Fatalf("cleanup accepted hardlink created after open: %v", err)
				}
			}
			if !bytes.Equal(before, cleanupSQLiteFileBytes(t, external)) {
				t.Fatal("refused cleanup modified the external alias")
			}
			if err := os.Remove(external); err != nil {
				t.Fatal(err)
			}
			if name == "state.db-journal" {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			var count int
			if err := f.store.db.db.QueryRow("SELECT count(*) FROM inbox WHERE id='target-item'").Scan(&count); err != nil || count != 1 {
				t.Fatalf("refused cleanup changed original records: count=%d err=%v", count, err)
			}
			if err := f.store.db.db.QueryRow("SELECT count(*) FROM meta WHERE key=?", cleanupCutoffPrefix+job.SubscriptionID).Scan(&count); err != nil || count != 0 {
				t.Fatalf("refused cleanup wrote a cutoff: count=%d err=%v", count, err)
			}
		})
	}
}

func TestSubscriptionCleanupSQLiteIdentityAfterOpenRefusesCleanup(t *testing.T) {
	f := newCleanupFixture(t)
	job := f.queue(SubscriptionCleanupProcessing)
	if _, err := f.store.db.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.dir, "state.db")
	before := cleanupSQLiteFileBytes(t, path)
	original := filepath.Join(f.dir, "original.db")
	if err := os.Rename(path, original); err != nil {
		if runtime.GOOS == "windows" && errors.Is(err, os.ErrPermission) {
			t.Skip("Windows refused to rename the open SQLite file")
		}
		t.Fatal(err)
	}
	// Restore the pathname before closing SQLite, even if an assertion fails.
	restored := false
	restore := func() {
		t.Helper()
		if restored {
			return
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if err := os.Rename(original, path); err != nil {
			t.Fatal(err)
		}
		restored = true
	}
	t.Cleanup(restore)
	if err := os.WriteFile(path, before, 0600); err != nil {
		t.Fatal(err)
	}
	// Both files are unique and byte-identical: neither link count nor payload
	// comparisons alone can distinguish the backend's original database.
	for _, stage := range [][2]bool{{false, false}, {true, false}, {false, true}} {
		if err := f.store.cleanupDatabase(job, stage[0], stage[1]); err == nil || !strings.Contains(err.Error(), "身份已变更") {
			t.Fatalf("cleanup accepted a replacement database: %v", err)
		}
	}
	if !bytes.Equal(before, cleanupSQLiteFileBytes(t, original)) || !bytes.Equal(before, cleanupSQLiteFileBytes(t, path)) {
		t.Fatal("refused cleanup modified the original or replacement database")
	}
	restore()
	f.reopen(true)
	if f.result().Status != "completed" || f.store.Item("target-item") != nil {
		t.Fatal("cleanup could not resume after restoring the original identity")
	}
	f.assertOtherUnchanged()
}

func TestSubscriptionCleanupSQLiteStartupRestartIdentity(t *testing.T) {
	f := newCleanupFixture(t)
	for phase := 0; phase < 3; phase++ {
		if phase == 1 {
			f.queue(SubscriptionCleanupMessages, SubscriptionCleanupProcessing, SubscriptionCleanupAgentSessions)
		}
		if phase > 0 {
			f.reopen(true)
			job := f.result()
			// agent_sessions reports partial because external provider history is
			// deliberately retained; every selected local database stage must run.
			if (job.Status != "completed" && job.Status != "partial") || len(job.Results) != 3 || f.store.Item("target-item") != nil || f.store.Session("subscription:target:proxy") != "" || len(f.store.LoadMessages("target", 0, 0, 10)) != 0 {
				t.Fatalf("normal cleanup startup/restart failed: %+v", job)
			}
			for _, result := range job.Results {
				if result.Status == "failed" {
					t.Fatalf("normal cleanup stage failed: %+v", result)
				}
			}
			f.assertOtherUnchanged()
		}
		backend := f.store.db
		if backend.fileIdentity == nil {
			t.Fatal("backend did not retain the database identity")
		}
		if err := validateCleanupSQLitePaths(f.dir, map[string]os.FileInfo{"state.db": backend.fileIdentity}); err != nil {
			t.Fatal(err)
		}
		if backend.db.Stats().MaxOpenConnections != 1 {
			t.Fatal("writer no longer has a single connection")
		}
		for pragma, want := range map[string]string{"journal_mode": "wal", "synchronous": "2", "busy_timeout": "5000", "foreign_keys": "0"} {
			var got string
			if err := backend.db.QueryRow("PRAGMA " + pragma).Scan(&got); err != nil || got != want {
				t.Fatalf("phase %d PRAGMA %s=%q want %q: %v", phase, pragma, got, want, err)
			}
		}
		var queryOnly int
		if err := backend.readDB.QueryRow("PRAGMA query_only").Scan(&queryOnly); err != nil || queryOnly != 1 {
			t.Fatalf("archive reader not query-only: %d %v", queryOnly, err)
		}
		if _, err := backend.readDB.Exec("UPDATE meta SET value=value"); err == nil {
			t.Fatal("archive reader accepted a write")
		}
	}
}
