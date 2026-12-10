package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// Compare every other table, rather than checking just a few business counters.
func usageOtherTables(t *testing.T, s *Store) map[string][]string {
	t.Helper()
	rows, err := s.db.db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' AND name<>'token_usage'`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	out := map[string][]string{}
	for _, name := range names {
		rows, err = s.db.db.Query(fmt.Sprintf(`SELECT * FROM "%s"`, name))
		if err != nil {
			t.Fatal(err)
		}
		columns, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		out[name] = []string{}
		for rows.Next() {
			values := make([]any, len(columns))
			dest := make([]any, len(columns))
			for i := range values {
				dest[i] = &values[i]
			}
			if err = rows.Scan(dest...); err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(values)
			if err != nil {
				t.Fatal(err)
			}
			out[name] = append(out[name], string(raw))
		}
		if err = rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		sort.Strings(out[name])
	}
	return out
}

func TestUsageRetentionOnlyDeletesExpiredTerminalLedger(t *testing.T) {
	s := usageStore(t)
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, usageZone)
	cutoff := time.Date(2026, 8, 1, 0, 0, 0, 0, usageZone) // 90 days inclusive
	seedEvictionInbox(t, s, now.AddDate(0, 0, -180))
	if err := s.SetSession("subscription:sub:proxy", "synthetic-session"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PersistMessages("sub", []platformapi.Message{{ID: "kept-message", Content: "synthetic message", CreateTimeUnixMilli: now.UnixMilli()}}, 1); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"config.yaml": "subscriptions: [synthetic]\n", "memory/sub/memory.md": "synthetic memory", "sessions/test.json": "synthetic session", "messages/custom.json": "synthetic archive"}
	for path, body := range files {
		p := filepath.Join(s.dataDir, path)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, status := range []string{"completed", "failed", "interrupted", "running"} {
		putUsage(t, s, status, status, cutoff.Add(-time.Millisecond), usageCounts(1, 1, 0), usageCounts(1, 1, 0), status)
	}
	putUsage(t, s, "boundary", "boundary", cutoff, usageCounts(2, 2, 0), usageCounts(2, 2, 0), "completed")
	before := usageOtherTables(t, s)
	e := &Engine{store: s, cfg: &dingconfig.Config{Runtime: dingconfig.RuntimeConfig{UsageRetentionDays: 90}}}
	if err := e.cleanTokenUsage(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.db.QueryRow("SELECT COUNT(*) FROM token_usage").Scan(&n); err != nil || n != 2 {
		t.Fatalf("remaining=%d err=%v", n, err)
	}
	if after := usageOtherTables(t, s); !reflect.DeepEqual(before, after) {
		t.Fatal("usage cleanup changed another business table")
	}
	for path, body := range files {
		got, err := os.ReadFile(filepath.Join(s.dataDir, path))
		if err != nil || string(got) != body {
			t.Fatalf("cleanup changed %s", path)
		}
	}
	if len(s.LoadMessages("sub", 0, 0, 10)) != 1 || s.Session("subscription:sub:proxy") != "synthetic-session" {
		t.Fatal("message/session changed")
	}
	if err := e.cleanTokenUsage(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	// Cancelled cleanup must not continue deleting. Longer retention does not
	// reconstruct already deleted data; the surviving boundary row stays intact.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.PruneTokenUsage(ctx, now.AddDate(0, 0, 1)); err == nil {
		t.Fatal("cancellation ignored")
	}
	e.cfg.Runtime.UsageRetentionDays = 180
	if err := e.cleanTokenUsage(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if err := s.db.db.QueryRow("SELECT COUNT(*) FROM token_usage").Scan(&n); err != nil || n != 2 {
		t.Fatalf("Save resurrected deleted rows: %d %v", n, err)
	}
	dir := s.dataDir
	s.Close()
	reopened, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err = reopened.db.db.QueryRow("SELECT COUNT(*) FROM token_usage").Scan(&n); err != nil || n != 2 {
		t.Fatalf("restart changed rows: %d %v", n, err)
	}
}

func TestUsageRetentionBoundedBatchesAndFailure(t *testing.T) {
	s := usageStore(t)
	now := time.Now()
	tx, err := s.db.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < usageCleanupBatch+5; i++ {
		if _, err = tx.Exec(`INSERT INTO token_usage VALUES('codex_app_server','s',?,'i','sub',?,?)`, fmt.Sprint(i), now.AddDate(0, 0, -200).UnixMilli(), `{"status":"completed"}`); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if n, err := s.PruneTokenUsage(context.Background(), now); err != nil || n != usageCleanupBatch {
		t.Fatalf("batch %d %v", n, err)
	}
	if _, err = s.db.db.Exec(`CREATE TRIGGER deny_usage_delete BEFORE DELETE ON token_usage BEGIN SELECT RAISE(ABORT,'test'); END;`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.PruneTokenUsage(context.Background(), now); err == nil {
		t.Fatal("expected delete failure")
	}
	var n int
	if err = s.db.db.QueryRow("SELECT COUNT(*) FROM token_usage").Scan(&n); err != nil || n != 5 {
		t.Fatalf("rollback: %d %v", n, err)
	}
	if _, err = s.db.db.Exec("DROP TRIGGER deny_usage_delete"); err != nil {
		t.Fatal(err)
	}
	if n, err := s.PruneTokenUsage(context.Background(), now); err != nil || n != 5 {
		t.Fatalf("retry %d %v", n, err)
	}
}

func TestUsageMaintenanceRunsWithoutDaemonAndJoins(t *testing.T) {
	s := usageStore(t)
	putUsage(t, s, "expired", "expired", time.Now().AddDate(0, 0, -200), usageCounts(1, 1, 0), usageCounts(1, 1, 0), "completed")
	e := &Engine{store: s, cfg: &dingconfig.Config{Runtime: dingconfig.RuntimeConfig{UsageRetentionDays: 90}}}
	srv := &Server{engine: e, usageMaintenanceDone: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.runUsageMaintenance(ctx)
	deadline := time.Now().Add(3 * time.Second)
	for {
		var n int
		if err := s.db.db.QueryRow("SELECT COUNT(*) FROM token_usage").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("startup sweep did not run")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case <-srv.usageMaintenanceDone:
	case <-time.After(time.Second):
		t.Fatal("worker did not join")
	}
	if srv.daemonRunning {
		t.Fatal("usage maintenance started daemon")
	}
}

func TestUsageRetentionConcurrentWrites(t *testing.T) {
	s := usageStore(t)
	now := time.Now()
	done := make(chan error, 1)
	go func() {
		for i := 0; i < 30; i++ {
			if _, err := s.PruneTokenUsage(context.Background(), now.AddDate(0, 0, -90)); err != nil && !errors.Is(err, errUsageBusy) {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for i := 0; i < 30; i++ {
		id := fmt.Sprint(i)
		putUsage(t, s, id, id, now, usageCounts(1, 1, 0), usageCounts(1, 1, 0), "completed")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	result, err := s.TokenUsage(context.Background(), 1, "", now)
	if err != nil || result.Totals.Turns != 30 {
		t.Fatalf("concurrent usage %+v %v", result, err)
	}
}
