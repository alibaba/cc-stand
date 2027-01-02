package bridge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

func usageCounts(in, out, cache int64) *agentruntime.TokenCounts {
	return &agentruntime.TokenCounts{Input: int64Copy(in), Output: int64Copy(out), CacheRead: int64Copy(cache)}
}
func usageStore(t *testing.T) *Store {
	t.Helper()
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}
func putUsage(t *testing.T, s *Store, item, turn string, at time.Time, total, last *agentruntime.TokenCounts, status string) *UsageRecord {
	t.Helper()
	r, err := s.RecordTokenUsage(context.Background(), item, "sub", "合成订阅", "proxy", &agentruntime.TokenUsageSnapshot{Source: "codex_app_server", SessionID: "session", TurnID: turn, Status: status, Total: total, Last: last, Model: "test"}, at)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func TestUsageBaselineDuplicateRestartAndFailure(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, usageZone)
	putUsage(t, s, "round-1", "t1", now, nil, nil, "running")
	// Existing provider history (900 input) must not enter this ledger.
	r := putUsage(t, s, "round-1", "t1", now, usageCounts(1000, 100, 800), usageCounts(100, 10, 80), "running")
	if *r.Tokens.Input != 100 || r.Partial {
		t.Fatalf("first delta: %+v", r)
	}
	putUsage(t, s, "round-1", "t1", now, usageCounts(1000, 100, 800), usageCounts(100, 10, 80), "running")
	s.Close()
	s, err = NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r = putUsage(t, s, "round-1", "t1", now, usageCounts(1200, 130, 950), usageCounts(200, 30, 150), "failed")
	if *r.Tokens.Input != 300 || *r.Tokens.Output != 40 || !r.Partial || r.Status != "failed" {
		t.Fatalf("restart baseline: %+v", r)
	}
	putUsage(t, s, "round-2", "t2", now, nil, nil, "running")
	putUsage(t, s, "round-2", "t2", now, usageCounts(1250, 135, 990), usageCounts(50, 5, 40), "completed")
	if err = s.Save(); err != nil {
		t.Fatal(err)
	}
	result, err := s.TokenUsage(context.Background(), 1, "", now)
	if err != nil {
		t.Fatal(err)
	}
	if result.Totals.Sessions != 1 || result.Totals.Turns != 2 || *result.Totals.Input.Value != 350 || *result.Totals.Total.Value != 395 || result.Totals.CacheWrite.Value != nil {
		t.Fatalf("aggregate: %+v", result.Totals)
	}
	if result.Totals.Partial != 1 {
		t.Fatalf("partial: %+v", result.Totals)
	}
}
func TestUsageUnknownZeroRegressionConflictAndRollback(t *testing.T) {
	s := usageStore(t)
	now := time.Now()
	putUsage(t, s, "zero", "zero", now, nil, nil, "running")
	zero := usageCounts(0, 0, 0)
	zero.CacheWrite = int64Copy(0)
	putUsage(t, s, "zero", "zero", now, zero, zero, "completed")
	putUsage(t, s, "unknown", "unknown", now, nil, nil, "running")
	putUsage(t, s, "unknown", "unknown", now, nil, nil, "completed")
	result, err := s.TokenUsage(context.Background(), 1, "", now)
	if err != nil {
		t.Fatal(err)
	}
	if result.Totals.Input.Value == nil || *result.Totals.Input.Value != 0 || result.Totals.Input.Missing != 1 || result.Totals.CacheReadPercent != nil {
		t.Fatalf("unknown/zero: %+v", result.Totals)
	}
	putUsage(t, s, "r", "t", now, nil, nil, "running")
	putUsage(t, s, "r", "t", now, usageCounts(100, 20, 60), usageCounts(100, 20, 60), "running")
	r := putUsage(t, s, "r", "t", now, usageCounts(50, 10, 30), usageCounts(50, 10, 30), "completed")
	if *r.Tokens.Input != 100 || !r.Partial {
		t.Fatalf("regression inflated count: %+v", r)
	}
	u := &agentruntime.TokenUsageSnapshot{Source: "codex_app_server", SessionID: "session", TurnID: "t", Status: "completed", Total: usageCounts(200, 40, 120), Last: usageCounts(100, 20, 60)}
	if _, err = s.RecordTokenUsage(context.Background(), "other", "sub", "", "proxy", u, now); err == nil {
		t.Fatal("attribution conflict accepted")
	}
	s.faultPersist = func() error { return errors.New("synthetic persistence failure") }
	if _, err = s.RecordTokenUsage(context.Background(), "r", "sub", "", "proxy", u, now); err == nil {
		t.Fatal("fault not returned")
	}
	s.faultPersist = nil
	result, err = s.TokenUsage(context.Background(), 1, "sub", now)
	if err != nil {
		t.Fatal(err)
	}
	if *result.Totals.Input.Value != 100 {
		t.Fatal("failed transaction changed sum")
	}
	s.Close()
	if _, err = s.TokenUsage(context.Background(), 1, "", now); !errors.Is(err, ErrStoreClosed) {
		t.Fatalf("closed: %v", err)
	}
}
func TestUsageCalendarRecentTenAndConcurrentDedup(t *testing.T) {
	s := usageStore(t)
	now := time.Date(2026, 10, 29, 0, 30, 0, 0, usageZone)
	for i := 0; i < 12; i++ {
		at := now.Add(-time.Duration(i) * time.Minute)
		putUsage(t, s, fmt.Sprint(i), fmt.Sprint(i), at, usageCounts(10, 1, 5), usageCounts(10, 1, 5), "completed")
	}
	yesterday := now.Add(-time.Hour)
	putUsage(t, s, "yesterday", "yesterday", yesterday, usageCounts(10, 1, 5), usageCounts(10, 1, 5), "completed")
	today, err := s.TokenUsage(context.Background(), 1, "", now)
	if err != nil {
		t.Fatal(err)
	}
	if today.Totals.Turns != 12 || len(today.Recent) != 10 || today.Recent[0].ItemID != "0" {
		t.Fatalf("range/order: %+v", today)
	}
	week, err := s.TokenUsage(context.Background(), 7, "", now)
	if err != nil || week.Totals.Turns != 13 {
		t.Fatalf("week: %+v %v", week, err)
	}
	u := &agentruntime.TokenUsageSnapshot{Source: "codex_app_server", SessionID: "session", TurnID: "parallel", Status: "completed", Total: usageCounts(1000, 100, 800), Last: usageCounts(100, 10, 80)}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.RecordTokenUsage(context.Background(), "parallel", "sub", "", "proxy", u, now); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	result, err := s.TokenUsage(context.Background(), 1, "", now)
	if err != nil || *result.Totals.Input.Value != 220 {
		t.Fatalf("duplicate: %+v %v", result, err)
	}
	empty, err := s.TokenUsage(context.Background(), 1, "absent", now)
	if err != nil || empty.Totals.Turns != 0 || len(empty.Recent) != 0 {
		t.Fatal("subscription leaked")
	}
}
func TestUsageMigrationAndAPIValidation(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	removeV12ArchiveForLegacyFixture(t, s)
	if _, err = s.db.db.Exec("DROP TABLE token_usage; UPDATE meta SET value='6' WHERE key='schema_version'"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	v, _, err := s.db.metaGet(metaSchemaVersion)
	if err != nil || v != sqliteSchemaVersion {
		t.Fatal("migration failed", v, err)
	}
	srv := &Server{engine: &Engine{store: s}}
	for _, url := range []string{"/api/usage?days=0", "/api/usage?days=abc", "/api/usage?days=31", "/api/usage?view=unknown", "/api/usage?view=detail", "/api/usage?view=detail&item_id=" + strings.Repeat("x", 257)} {
		w := httptest.NewRecorder()
		srv.json(srv.handleUsage)(w, httptest.NewRequest(http.MethodGet, url, nil))
		if w.Code != 400 {
			t.Fatalf("%s: %d", url, w.Code)
		}
	}
	w := httptest.NewRecorder()
	srv.json(srv.handleUsage)(w, httptest.NewRequest(http.MethodGet, "/api/usage?days=30", nil))
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
}

func TestUsageFinalSnapshotRecoversDroppedProgressAndExecutionIsolation(t *testing.T) {
	s := usageStore(t)
	now := time.Now()
	u := &agentruntime.TokenUsageSnapshot{Source: "codex_app_server", SessionID: "s", TurnID: "a", Status: "completed", Total: usageCounts(1300, 140, 900), Last: usageCounts(300, 40, 200), Baseline: usageCounts(900, 90, 600)}
	r, err := s.RecordTokenUsage(context.Background(), "round", "sub", "", "execution", u, now, "exec-a")
	if err != nil || *r.Tokens.Input != 400 || r.Partial {
		t.Fatalf("terminal recovery: %+v %v", r, err)
	}
	u.TurnID, u.Status = "b", "running"
	if _, err = s.RecordTokenUsage(context.Background(), "round", "sub", "", "execution", u, now, "exec-b"); err != nil {
		t.Fatal(err)
	}
	u.TurnID = "c"
	if _, err = s.RecordTokenUsage(context.Background(), "round", "sub", "", "execution", u, now, "exec-c"); err != nil {
		t.Fatal(err)
	}
	if err = s.finishExecutionTokenUsage("round", "exec-b"); err != nil {
		t.Fatal(err)
	}
	result, err := s.TokenUsage(context.Background(), 1, "", now)
	if err != nil || result.Totals.Running != 1 || result.Totals.Partial != 1 || result.Totals.Turns != 3 {
		t.Fatalf("execution scope: %+v %v", result, err)
	}
}

func TestUsageMigrationRollback(t *testing.T) {
	s := usageStore(t)
	removeV12ArchiveForLegacyFixture(t, s)
	_, err := s.db.db.Exec(`DROP TABLE token_usage; UPDATE meta SET value='6' WHERE key='schema_version';
CREATE TRIGGER reject_usage_upgrade BEFORE UPDATE ON meta WHEN OLD.key='schema_version'
BEGIN SELECT RAISE(ABORT, 'synthetic migration failure'); END;`)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.db.migrateSQLiteV6ToV7(); err == nil {
		t.Fatal("expected migration failure")
	}
	v, _, err := s.db.metaGet(metaSchemaVersion)
	if err != nil || v != "6" {
		t.Fatal("version changed", v, err)
	}
	var n int
	if err = s.db.db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name='token_usage'").Scan(&n); err != nil || n != 0 {
		t.Fatal("DDL escaped rollback", n, err)
	}
}

func TestUsageExternalEventsPersistAfterBusinessInterrupt(t *testing.T) {
	e, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	initialEvents := len(e.store.Item(itemID).Events)
	u := &agentruntime.TokenUsageSnapshot{Source: "codex_app_server", SessionID: "s", TurnID: "t", Status: "running"}
	opts := ExternalExecuteCompleteOptions{ExecID: "exec-usage"}
	if err := e.RecordExternalExecuteEvent(itemID, agentruntime.Event{Type: agentruntime.EventUsage, Usage: u}, opts); err != nil {
		t.Fatal(err)
	}
	if len(e.store.Item(itemID).Events) != initialEvents {
		t.Fatal("usage polluted business timeline")
	}
	e.updateItem(itemID, func(i *InboxItem) { i.UserInterrupted = true })
	u.Status, u.Total, u.Last, u.Baseline = "interrupted", usageCounts(100, 10, 50), usageCounts(100, 10, 50), usageCounts(0, 0, 0)
	if err := e.RecordExternalExecuteEvent(itemID, agentruntime.Event{Type: agentruntime.EventError, Usage: u}, opts); err != nil {
		t.Fatal(err)
	}
	waitUsageIdle(t, e.store)
	result, err := e.store.TokenUsage(context.Background(), 1, "", time.Now())
	if err != nil || result.Totals.Turns != 1 || *result.Totals.Total.Value != 110 || result.Totals.Partial != 1 {
		t.Fatalf("interrupted usage lost: %+v %v", result, err)
	}
	if len(e.store.Item(itemID).Events) != initialEvents {
		t.Fatal("late event changed interrupted business state")
	}
}

func TestUsageEveryManagedEventLoopKeepsKnownConsumption(t *testing.T) {
	for _, role := range []string{"proxy", "execution", "memory", "a2a"} {
		t.Run(role, func(t *testing.T) {
			e, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
			u := &agentruntime.TokenUsageSnapshot{Source: "codex_app_server", SessionID: "s", TurnID: "t", Status: "running", Total: usageCounts(100, 10, 50), Last: usageCounts(100, 10, 50), Baseline: usageCounts(0, 0, 0)}
			a := &stubAgent{behaviors: []stubBehavior{{events: []agentruntime.Event{{Type: agentruntime.EventUsage, Usage: u}}, terminalError: errors.New("synthetic terminal failure")}}}
			name := fmt.Sprintf("stub-usage-%s-%d", role, time.Now().UnixNano())
			registerTestAgent(t, name, func(map[string]any) (agentruntime.Agent, error) { return a, nil })
			e.cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{Type: name}
			e.cfg.Agents["execution"] = dingconfig.AgentConfig{Type: name}
			switch role {
			case "memory":
				_, _ = e.runMemoryAgent(context.Background(), sub, t.TempDir(), "synthetic task", &memoryRunTrace{itemID: itemID, kind: "dream"})
			case "a2a":
				sess, err := a.StartSession(context.Background(), "")
				if err != nil {
					t.Fatal(err)
				}
				ex := &agentExecutor{sess: sess, agent: a, usageEngine: e, agentName: "a2a-instance"}
				_, _ = ex.Execute(context.Background(), "synthetic task")
			default:
				_, _ = e.runAgentTurn(context.Background(), sub, itemID, role, buildDirectiveOnlyProxyTurnInput(sub, "test_usage", "synthetic task"), nil)
			}
			waitUsageIdle(t, e.store)
			result, err := e.store.TokenUsage(context.Background(), 1, "", time.Now())
			if err != nil || result.Totals.Turns != 1 || result.Totals.Total.Value == nil || *result.Totals.Total.Value != 110 || result.Totals.Partial != 1 || result.Totals.Running != 0 {
				t.Fatalf("%s: %+v %v", role, result, err)
			}
			expectedName := "subscription_proxy"
			if role == "execution" {
				expectedName = "execution"
			}
			if role == "a2a" {
				expectedName = "a2a-instance"
			}
			if result.Recent[0].Records[0].AgentName != expectedName {
				t.Fatalf("%s instance: %q", role, result.Recent[0].Records[0].AgentName)
			}

		})
	}
}
