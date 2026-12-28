package bridge

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/dispatch"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

type routeMatcherFunc func(context.Context, MatchEvent, []MatchCondition) (MatchResult, error)

func (f routeMatcherFunc) Match(c context.Context, ev MatchEvent, cs []MatchCondition) (MatchResult, error) {
	return f(c, ev, cs)
}

func routeFixture(t *testing.T) (*Engine, dingconfig.SubscriptionConfig, CCRule) {
	t.Helper()
	s, store, sub, main := consoleTargetFixture(t)
	e := s.engine
	e.SetBatchWindow(time.Hour)
	main.When = CCWhen{TriggerScope: "all", TriggerKeywords: []string{"default-trigger"}}
	main = mustPutCCRule(t, store, main)
	side := CCRule{ID: "cc_review", Folder: "review", StandID: main.StandID, Source: main.Source, When: CCWhen{TriggerScope: "all", TriggerKeywords: []string{"review"}, Semantic: &dingconfig.SemanticTrigger{Description: "review request"}}}
	side = mustPutCCRule(t, store, side)
	e.reloadCCs()
	ctx, cancel := context.WithCancel(context.Background())
	stop := e.recoverSemantic(ctx)
	t.Cleanup(func() {
		cancel()
		stop()
		for _, w := range e.workersOfScope(sub.ID) {
			w.mu.Lock()
			if w.timer != nil {
				w.timer.Stop()
			}
			w.mu.Unlock()
		}
	})
	return e, sub, side
}

func routedWorker(e *Engine, sub dingconfig.SubscriptionConfig, rule CCRule) *subWorker {
	b, _ := e.ccBinding(rule.ID)
	cfg := deriveCCSub(sub, b)
	if !rule.Takeover {
		cfg.Lane = dispatch.CCLane(rule.ID)
	}
	return e.workerFor(cfg)
}
func enqueueRoute(t *testing.T, e *Engine, sub dingconfig.SubscriptionConfig, id, body string) {
	t.Helper()
	msg := platformapi.Message{ID: id, Content: body, CreateTimeUnixMilli: time.Now().UnixMilli(), Sender: "tester"}
	if err := e.submitMessage(context.Background(), sub, msg, false); err != nil {
		t.Fatal(err)
	}
}
func routePending(w *subWorker) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.pendingTriggerIDs...)
}

func TestSemanticAggregationProgress(t *testing.T) {
	s, store, sub, main := consoleTargetFixture(t)
	e := s.engine
	e.SetBatchWindow(time.Hour)
	main.When = CCWhen{TriggerScope: "all"}
	main = mustPutCCRule(t, store, main)
	side := mustPutCCRule(t, store, CCRule{ID: "cc_side", Folder: "side", StandID: main.StandID, Source: main.Source,
		When: CCWhen{TriggerScope: "all", Semantic: &dingconfig.SemanticTrigger{Description: "需要确认时间"}}})
	e.reloadCCs()
	w := e.workerFor(e.applyCCTakeover(sub))
	other := routedWorker(e, sub, side)
	arm := func(worker *subWorker, at time.Time) {
		worker.mu.Lock()
		defer worker.mu.Unlock()
		worker.hasTrigger = true
		worker.pendingTriggerIDs = []string{"trigger"}
		if worker.lane != "" {
			worker.pendingBindings = map[string]routeBinding{"trigger": {At: at}}
		}
		worker.resetTimerLocked()
	}
	defer func() {
		for _, worker := range []*subWorker{w, other} {
			worker.mu.Lock()
			if worker.timer != nil {
				worker.timer.Stop()
			}
			worker.mu.Unlock()
		}
	}()
	deadlines := func() map[string]int64 {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/cc?source_kind=conversation&source_ref="+sub.ID, nil)
		resp, err := s.handleCC(nil, req)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := resp.(map[string]any)["aggregate_until_ms"].(map[string]int64)
		return got
	}
	now := time.Now()
	arm(w, now)
	arm(other, now.Add(-time.Minute))
	got := deadlines()
	if len(got) != 2 || got[main.ID] < now.Add(time.Hour).UnixMilli() || got[side.ID] >= got[main.ID] {
		t.Fatalf("expected independent windows including time spent matching: %v", got)
	}
	w.mu.Lock()
	w.timer.Stop()
	w.timer = nil
	w.mu.Unlock()
	other.mu.Lock()
	other.aggregateUntil = now.Add(-time.Second)
	other.mu.Unlock()
	if got := deadlines(); len(got) != 0 {
		t.Fatalf("stopped or expired windows still counting: %v", got)
	}
}

func TestRoutedCCOrdersWithinLaneAndRetriesOnlyFailure(t *testing.T) {
	e, sub, rule := routeFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	e.semantic.matcher = routeMatcherFunc(func(ctx context.Context, ev MatchEvent, cs []MatchCondition) (MatchResult, error) {
		if calls.Add(1) == 1 {
			close(entered)
			select {
			case <-ctx.Done():
				return MatchResult{}, ctx.Err()
			case <-release:
			}
			return MatchResult{}, context.DeadlineExceeded
		}
		return MatchResult{Matches: []MatchHit{{Ref: "r1"}}}, nil
	})
	enqueueRoute(t, e, sub, "a", "default-trigger")
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("not evaluating")
	}
	if len(routePending(e.workerFor(e.applyCCTakeover(sub)))) != 1 {
		t.Fatal("slow side route blocked main")
	}
	enqueueRoute(t, e, sub, "b", "review")
	w := routedWorker(e, sub, rule)
	if len(routePending(w)) != 0 {
		t.Fatal("later rule overtook earlier pending input")
	}
	close(release)
	e.semantic.wg.Wait()
	if !reflect.DeepEqual(routePending(w), []string{"b"}) {
		t.Fatal("timeout failed to unblock rule")
	}
	history := e.routeSnapshot([]ccChoice{e.consoleCCChoice(rule)})[rule.ID]
	if len(history) != 1 || !history[0].Retryable || history[0].Status != "timeout" {
		t.Fatalf("unexpected history %+v", history)
	}
	if err := e.retryRoute(rule.ID, history[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := e.retryRoute(rule.ID, history[0].ID); err == nil {
		t.Fatal("duplicate retry accepted")
	}
	e.semantic.wg.Wait()
	if !reflect.DeepEqual(routePending(w), []string{"b", "a"}) || calls.Load() != 2 {
		t.Fatal("retry wasn't independent")
	}
}

func TestRoutedCCRecoveryAndRebind(t *testing.T) {
	e, sub, rule := routeFixture(t)
	enqueueRoute(t, e, sub, "m", "review")
	w := routedWorker(e, sub, rule)
	w.mu.Lock()
	w.clearPendingEpisodeLocked()
	w.mu.Unlock()
	e.replayRoutes(context.Background())
	if len(routePending(w)) != 1 {
		t.Fatal("lost aggregation after restart")
	}
	w.mu.Lock()
	w.clearPendingEpisodeLocked()
	w.mu.Unlock()
	rule.When.Semantic = nil
	mustPutCCRule(t, e.store, rule)
	e.reloadCCs()
	e.replayRoutes(context.Background())
	if len(routePending(w)) != 0 {
		t.Fatal("disabled CC recovered stale input")
	}
}

func TestRoutedCCMainAndSideShareDecision(t *testing.T) {
	e, sub, side := routeFixture(t)
	main := mustTakeoverCC(t, e.store, sub.ID)
	main.When = CCWhen{TriggerScope: "all", Semantic: &dingconfig.SemanticTrigger{Description: "check"}}
	main = mustPutCCRule(t, e.store, main)
	e.reloadCCs()
	var calls atomic.Int32
	e.semantic.matcher = routeMatcherFunc(func(_ context.Context, ev MatchEvent, cs []MatchCondition) (MatchResult, error) {
		calls.Add(1)
		if len(cs) != 2 {
			t.Errorf("candidates %d", len(cs))
		}
		return MatchResult{Matches: []MatchHit{{Ref: "r1"}, {Ref: "r2"}}}, nil
	})
	enqueueRoute(t, e, sub, "m", "check")
	e.semantic.wg.Wait()
	if calls.Load() != 1 || len(routePending(routedWorker(e, sub, side))) != 1 || len(routePending(routedWorker(e, sub, main))) != 1 {
		t.Fatal("batch missed channel")
	}
}

func TestRoutedCCDispatchSelectsAmongHits(t *testing.T) {
	e, sub, side := routeFixture(t)
	main := mustTakeoverCC(t, e.store, sub.ID)
	plain := mustPutCCRule(t, e.store, CCRule{ID: "cc_plain", Folder: "plain", StandID: side.StandID,
		Source: side.Source, When: CCWhen{TriggerScope: "all", TriggerKeywords: []string{"default-trigger"}}})
	e.reloadCCs()
	// Keep pure rule rounds queued so this test never starts an agent.
	if !routedWorker(e, sub, plain).beginRound("busy") {
		t.Fatal("cannot reserve rule-only lane")
	}
	var calls atomic.Int32
	e.semantic.matcher = routeMatcherFunc(func(context.Context, MatchEvent, []MatchCondition) (MatchResult, error) {
		calls.Add(1)
		return MatchResult{Matches: []MatchHit{{Ref: "r1"}}}, nil
	})
	// All three CCs share a Stand. Select a different CC for each message.
	e.ccPolicy = func(c ccCandidate) bool {
		return c.subID == sub.ID && c.ccID == c.messageID && c.takeover == (c.ccID == main.ID)
	}
	for _, id := range []string{main.ID, plain.ID, side.ID} {
		body := "default-trigger"
		if id == plain.ID {
			body += " review" // rule hit on a semantic lane, no model call
		}
		enqueueRoute(t, e, sub, id, body)
		e.semantic.wg.Wait()
		if got := e.store.ItemSnapshot(stackedRoundID(plain.ID, sub.ID, id)); (got != nil) != (id == plain.ID) {
			t.Fatalf("unexpected rule-only dispatch for %q", id)
		}
	}
	for _, rule := range []CCRule{main, side} {
		if got := routePending(routedWorker(e, sub, rule)); !slices.Equal(got, []string{rule.ID}) {
			t.Fatalf("cc %s got triggers %v", rule.ID, got)
		}
	}
	rows, err := e.store.routes("sub_id=? AND cc_id=? ORDER BY seq", sub.ID, side.ID)
	if err != nil || len(rows) != 3 || calls.Load() != 2 {
		t.Fatalf("receipts=%d calls=%d err=%v", len(rows), calls.Load(), err)
	}
	for _, r := range rows {
		if !r.Hit || r.Error != "" || r.ByRule != (r.MessageID == plain.ID) || (r.Stage == "aggregating") != (r.MessageID == side.ID) {
			t.Fatalf("message %q: hit=%t byRule=%t stage=%s error=%s", r.MessageID, r.Hit, r.ByRule, r.Stage, r.Error)
		}
	}
}

func TestRoutedCCReplaysOnlyTakeoverContext(t *testing.T) {
	e, sub, side := routeFixture(t)
	main := mustTakeoverCC(t, e.store, sub.ID)
	main.When = CCWhen{TriggerScope: "all", Semantic: &dingconfig.SemanticTrigger{Description: "check"}}
	main = mustPutCCRule(t, e.store, main)
	e.reloadCCs()
	var calls atomic.Int32
	e.ccPolicy = func(ccCandidate) bool { return false }
	e.semantic.matcher = routeMatcherFunc(func(_ context.Context, ev MatchEvent, cs []MatchCondition) (MatchResult, error) {
		calls.Add(1)
		if ev.Text == "matched" {
			var result MatchResult
			for _, c := range cs {
				result.Matches = append(result.Matches, MatchHit{Ref: c.Ref})
			}
			return result, nil
		}
		return MatchResult{}, nil
	})
	enqueueRoute(t, e, sub, "m", "background")
	e.semantic.wg.Wait()
	enqueueRoute(t, e, sub, "n", "matched")
	e.semantic.wg.Wait()
	w := routedWorker(e, sub, main)
	check := func(w *subWorker, want int) {
		t.Helper()
		w.mu.Lock()
		defer w.mu.Unlock()
		if len(w.pendingMsgs) != want || w.hasTrigger || len(w.pendingTriggerIDs) != 0 || w.timer != nil {
			t.Fatalf("lane %q: messages=%d triggers=%v timer=%v", w.lane, len(w.pendingMsgs), w.pendingTriggerIDs, w.timer != nil)
		}
	}
	check(w, 2)
	check(routedWorker(e, sub, side), 0)
	// Simulate losing the in-memory context before the held IM event is replayed.
	w.mu.Lock()
	w.clearPendingEpisodeLocked()
	w.mu.Unlock()
	if n := e.RecoverEvents(context.Background()); n != 2 {
		t.Fatalf("replayed %d events, want two held messages", n)
	}
	e.semantic.wg.Wait()
	check(w, 2)
	check(routedWorker(e, sub, side), 0)
	if calls.Load() != 2 || len(nonDirectRounds(e)) != 0 {
		t.Fatalf("calls=%d, want one evaluation per message and no rounds", calls.Load())
	}
}

func TestRoutedCCContextBounds(t *testing.T) {
	e, sub, _ := routeFixture(t)
	at := time.Now().UnixMilli()
	var history []platformapi.Message
	for i := 0; i < 13; i++ {
		history = append(history, platformapi.Message{ID: fmt.Sprint(i), Content: fmt.Sprint(i), CreateTimeUnixMilli: at - 12 + int64(i)})
	}
	history[11].Content = "quoted"
	history = append(history, platformapi.Message{ID: "expired", Content: "expired", CreateTimeUnixMilli: at - 301000})
	current := platformapi.Message{ID: "current", Content: "question", CreateTimeUnixMilli: at, QuotedMessage: &platformapi.QuotedMessage{ID: "11", Content: "quoted"}}
	history = append(history, current, platformapi.Message{ID: "later", Content: "later", CreateTimeUnixMilli: at})
	e.store.AppendMessages(sub.ID, history)
	r := routeRecord{SubID: sub.ID, MessageID: current.ID, Stage: "evaluating"}
	if err := e.freezeContext(&r, current, sub); err != nil {
		t.Fatal(err)
	}
	_, input, ok := e.routeInput(r)
	if !ok || len(input.Context) != 10 || input.Context[0].Text != "2" || input.Context[9].Text != "12" || input.Quote != "quoted" {
		t.Fatalf("unexpected projection %+v", input)
	}
	current.Content = strings.Repeat("字", 4100)
	ev, left := newMatchEvent(current, false)
	if left != 0 || len([]rune(ev.Text)) != routeTextLimit || ev.Quote != "" {
		t.Fatal("text budget exceeded")
	}
}

func TestRoutedCCRuleFirstAndLaterVerifiedMention(t *testing.T) {
	e, sub, side := routeFixture(t)
	side.When.TriggerKeywords = []string{"{me}"}
	side = mustPutCCRule(t, e.store, side)
	e.reloadCCs()
	var calls atomic.Int32
	e.semantic.matcher = routeMatcherFunc(func(context.Context, MatchEvent, []MatchCondition) (MatchResult, error) {
		calls.Add(1)
		return MatchResult{}, nil
	})
	m := platformapi.Message{ID: "m", Content: "question", CreateTimeUnixMilli: time.Now().UnixMilli()}
	for _, verified := range []bool{false, true, true} {
		if err := e.submitMessage(context.Background(), sub, m, verified); err != nil {
			t.Fatal(err)
		}
		e.semantic.wg.Wait()
	}
	w := routedWorker(e, sub, side)
	if calls.Load() != 1 || len(routePending(w)) != 1 {
		t.Fatal("mention did not upgrade exactly once")
	}
	side.When.Semantic = nil
	mustPutCCRule(t, e.store, side)
	e.reloadCCs()
	if len(routePending(w)) != 0 {
		t.Fatal("old timer survived disabling semantic processing")
	}
}

func TestRouteSchemaMigrationFence(t *testing.T) {
	for _, version := range []string{"9", "10", "11", "12", "13"} {
		t.Run(version, func(t *testing.T) {
			dir := t.TempDir()
			s, err := NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			kept := platformapi.Message{ID: "kept", Content: "升级前的消息", CreateTimeUnixMilli: 1}
			archived := version == "12" || version == "13"
			if archived {
				if _, err = s.PersistMessages("g1", []platformapi.Message{kept}, 0); err != nil {
					t.Fatal(err)
				}
			} else {
				removeV12ArchiveForLegacyFixture(t, s)
			}
			if version != "13" {
				if _, err = s.db.db.Exec("DROP INDEX idx_events_due; ALTER TABLE events DROP COLUMN request_hash; ALTER TABLE events DROP COLUMN not_before_ms"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = s.db.db.Exec("DROP TABLE cc_routes; UPDATE meta SET value='" + version + "' WHERE key='schema_version'"); err != nil {
				t.Fatal(err)
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			if _, err = s.routes("1"); err != nil {
				t.Fatal(err)
			}
			if v, _, err := s.db.metaGet(metaSchemaVersion); err != nil || v != sqliteSchemaVersion {
				t.Fatalf("schema version %q, %v", v, err)
			}
			if _, err = s.db.db.Exec("SELECT request_hash, not_before_ms FROM events LIMIT 0"); err != nil {
				t.Fatal(err)
			}
			if archived && s.StoredMessages("g1", []string{kept.ID})[kept.ID].Content != kept.Content {
				t.Fatal("upgrade lost an archived message")
			}
			if err = s.db.migrateSQLiteV13ToV14(); err == nil {
				t.Fatal("migration bypassed the version fence")
			}
		})
	}
}

func TestRouteSchemaUpgradeFailureKeepsV13(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.db.Exec(`DROP TABLE cc_routes; UPDATE meta SET value='13' WHERE key='schema_version';
CREATE TRIGGER reject_route_upgrade BEFORE UPDATE ON meta WHEN NEW.value='14'
BEGIN SELECT RAISE(ABORT,'reject route upgrade'); END;`); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if next, err := NewStore(dir); err == nil {
		_ = next.Close()
		t.Fatal("version change unexpectedly succeeded")
	}
	db, err := openSQLiteBackend(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.close() }()
	var tables int
	if err = db.db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name='cc_routes'").Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("partial route schema: %d, %v", tables, err)
	}
	if v, _, err := db.metaGet(metaSchemaVersion); err != nil || v != sqliteV13SchemaVersion {
		t.Fatalf("schema version %q, %v", v, err)
	}
}

func TestRoutedCCRetryAndRecoveryBudget(t *testing.T) {
	e, sub, rule := routeFixture(t)
	var calls atomic.Int32
	e.semantic.matcher = routeMatcherFunc(func(ctx context.Context, ev MatchEvent, cs []MatchCondition) (MatchResult, error) {
		if calls.Add(1) == 1 {
			return MatchResult{}, &matchFailure{kind: "service"}
		}
		return MatchResult{Matches: []MatchHit{{Ref: cs[0].Ref}}}, nil
	})
	enqueueRoute(t, e, sub, "retry", "please check")
	e.semantic.wg.Wait()
	rows, err := e.store.routes("cc_id=?", rule.ID)
	if err != nil || len(rows) != 1 || rows[0].Calls != 2 || rows[0].RetryCount != 1 || rows[0].Stage != "aggregating" {
		t.Fatalf("retry not accounted for: %+v %v", rows, err)
	}
	e.replayRoutes(context.Background())
	e.semantic.wg.Wait()
	if calls.Load() != 2 || len(routePending(routedWorker(e, sub, rule))) != 1 {
		t.Fatal("duplicate after recovery")
	}
}

func TestRoutedCCResultWriteRecoversInOrder(t *testing.T) {
	e, sub, side := routeFixture(t)
	db := e.store.db.db
	if _, err := db.Exec(`CREATE TRIGGER fail_result BEFORE UPDATE ON cc_routes
 WHEN NEW.stage='ready' AND NEW.msg_id='m1' BEGIN SELECT RAISE(ABORT,'write failure'); END`); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	e.semantic.matcher = routeMatcherFunc(func(_ context.Context, _ MatchEvent, cs []MatchCondition) (MatchResult, error) {
		calls.Add(1)
		return MatchResult{Matches: []MatchHit{{Ref: cs[0].Ref}}}, nil
	})
	enqueueRoute(t, e, sub, "m1", "question")
	e.semantic.wg.Wait()
	enqueueRoute(t, e, sub, "m2", "review")
	enqueueRoute(t, e, sub, "m3", "another question")
	e.semantic.wg.Wait()
	w := routedWorker(e, sub, side)
	if ids := routePending(w); len(ids) != 0 {
		t.Fatalf("overtook unsaved decision: %v", ids)
	}
	if _, err := db.Exec("DROP TRIGGER fail_result"); err != nil {
		t.Fatal(err)
	}
	// No more events or restart. The daemon must finish the original handoff.
	deadline := time.Now().Add(4 * time.Second)
	for len(routePending(w)) < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if ids := routePending(w); !slices.Equal(ids, []string{"m1", "m2", "m3"}) || calls.Load() != 2 {
		t.Fatalf("recovered inputs=%v model calls=%d", ids, calls.Load())
	}
}

func TestRoutedCCOrphanTimeoutReleasesLane(t *testing.T) {
	e, sub, side := routeFixture(t)
	e.semantic.matcher = routeMatcherFunc(func(context.Context, MatchEvent, []MatchCondition) (MatchResult, error) {
		return MatchResult{}, nil
	})
	enqueueRoute(t, e, sub, "first", "question")
	e.semantic.wg.Wait()
	// Simulate a missing job with an already-settled wake. Recovery needs
	// a fresh wake key, but the original request and retry budget must survive.
	if _, err := e.store.db.db.Exec("UPDATE cc_routes SET stage='retry_wait' WHERE msg_id='first'"); err != nil {
		t.Fatal(err)
	}
	enqueueRoute(t, e, sub, "next", "review")
	w := routedWorker(e, sub, side)
	if len(routePending(w)) != 0 {
		t.Fatal("later input passed the pending request")
	}
	e.expireOrphanRoutes(context.Background(), time.Now().Add(time.Minute))
	deadline := time.Now().Add(4 * time.Second)
	for len(routePending(w)) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	rr, err := e.store.routes("msg_id='first'")
	if err != nil || len(rr) != 1 || rr[0].Calls != 1 || rr[0].Stage != "failed" || rr[0].Error != "timeout" || !rr[0].decision(time.Now()).Retryable {
		t.Fatalf("expected retryable timeout: %v", err)
	}
	if ids := routePending(w); !slices.Equal(ids, []string{"next"}) {
		t.Fatalf("inputs=%v", ids)
	}
}

func TestRoutedCCRuleOnlyStorageFailureDefers(t *testing.T) {
	for _, tc := range []struct{ name, fail, restore string }{
		{"dedup", "ALTER TABLE cc_routes RENAME TO unavailable", "ALTER TABLE unavailable RENAME TO cc_routes"},
		{"insert", `CREATE TRIGGER fail_insert BEFORE INSERT ON inbox WHEN NEW.id='%s' BEGIN SELECT RAISE(ABORT,'write failure'); END`, "DROP TRIGGER fail_insert"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, sub, side := routeFixture(t)
			side.When.Semantic = nil
			side = mustPutCCRule(t, e.store, side)
			other := side
			other.ID, other.Folder = "cc_other", "other"
			other = mustPutCCRule(t, e.store, other)
			e.reloadCCs()
			// Keep the lane busy so we can inspect queued rounds without running an agent.
			w := routedWorker(e, sub, side)
			sibling := routedWorker(e, sub, other)
			if !w.beginRound("busy") || !sibling.beginRound("busy") || e.hasSemanticCC(sub.ID) {
				t.Fatal("expected a busy rule-only lane")
			}
			db := e.store.db.db
			m := platformapi.Message{ID: "m", Content: "review default-trigger", CreateTimeUnixMilli: time.Now().UnixMilli()}
			id := stackedRoundID(side.ID, sub.ID, m.ID)
			otherID := stackedRoundID(other.ID, sub.ID, m.ID)
			if _, err := db.Exec(strings.Replace(tc.fail, "%s", id, 1)); err != nil {
				t.Fatal(err)
			}
			err := e.submitMessage(context.Background(), sub, m, false)
			if _, restoreErr := db.Exec(tc.restore); restoreErr != nil {
				t.Fatal(restoreErr)
			}
			if tc.name == "insert" && e.store.ItemSnapshot(otherID) == nil {
				t.Fatal("failed insert suppressed sibling rule")
			}
			if !errors.Is(err, dispatch.ErrDeferred) || e.store.ItemSnapshot(id) != nil {
				t.Fatalf("expected pending event, got %v", err)
			}
			if n := e.RecoverEvents(context.Background()); n != 1 {
				t.Fatalf("recovered %d", n)
			}
			if err := e.submitMessage(context.Background(), sub, m, false); err != nil {
				t.Fatal(err)
			}
			if item := e.store.ItemSnapshot(id); item == nil || !item.CCStacked || len(item.RouteIDs) != 0 {
				t.Fatal("missing original rule-only round")
			}
			if ids := routePending(e.workerFor(e.applyCCTakeover(sub))); !slices.Equal(ids, []string{"m"}) {
				t.Fatalf("main inputs: %v", ids)
			}
			sibling.mu.Lock()
			defer sibling.mu.Unlock()
			if !slices.Equal(sibling.waiting, []string{otherID}) {
				t.Fatalf("sibling queue=%v", sibling.waiting)
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			if !slices.Equal(w.waiting, []string{id}) || len(w.pendingTriggerIDs) != 0 {
				t.Fatalf("expected one separate round, queue=%v", w.waiting)
			}
		})
	}
}

func TestRoutedCCSemanticMentionUpgrade(t *testing.T) {
	for _, phase := range []string{"miss", "inflight", "hit", "consumed"} {
		t.Run(phase, func(t *testing.T) {
			e, sub, side := routeFixture(t)
			side.When = CCWhen{TriggerScope: "all", Semantic: &dingconfig.SemanticTrigger{Description: "有人 @ 我并提问"}}
			side = mustPutCCRule(t, e.store, side)
			e.reloadCCs()
			var calls, verified atomic.Int32
			entered, release := make(chan struct{}), make(chan struct{})
			e.semantic.matcher = routeMatcherFunc(func(ctx context.Context, ev MatchEvent, cs []MatchCondition) (MatchResult, error) {
				calls.Add(1)
				if ev.Mentioned {
					verified.Add(1)
				} else if phase == "inflight" {
					close(entered)
					select {
					case <-ctx.Done():
						return MatchResult{}, ctx.Err()
					case <-release:
					}
				}
				if ev.Mentioned || phase == "hit" {
					return MatchResult{Matches: []MatchHit{{Ref: cs[0].Ref}}}, nil
				}
				return MatchResult{}, nil
			})
			m := platformapi.Message{ID: "m", Content: "question", SenderUserID: "peer", CreateTimeUnixMilli: time.Now().UnixMilli()}
			submit := func(mention bool) {
				t.Helper()
				if err := e.submitMessage(context.Background(), sub, m, mention); err != nil {
					t.Fatal(err)
				}
			}
			submit(false)
			if phase == "inflight" {
				select {
				case <-entered:
				case <-time.After(time.Second):
					t.Fatal("matcher did not start")
				}
			} else {
				e.semantic.wg.Wait()
			}
			if phase == "consumed" {
				if err := e.store.UpsertItem(newRoundItem(sub, []platformapi.Message{m}, nil)); err != nil {
					t.Fatal(err)
				}
			}
			submit(true)
			close(release)
			e.semantic.wg.Wait()
			submit(true)
			e.semantic.wg.Wait()
			want := int32(1)
			if phase == "hit" {
				want = 0
			}
			rr, err := e.store.routes("cc_id=?", side.ID)
			if err != nil || len(rr) != 1 || rr[0].Stage != "aggregating" || rr[0].ByRule || rr[0].Attempt != 1+int(want) {
				t.Fatalf("expected one aggregating semantic decision on attempt %d, count=%d err=%v", 1+want, len(rr), err)
			}
			if ids := routePending(routedWorker(e, sub, side)); !slices.Equal(ids, []string{"m"}) || calls.Load() != 1+want || verified.Load() != want {
				t.Fatalf("inputs=%v model calls=%d verified=%d", ids, calls.Load(), verified.Load())
			}
		})
	}
}

func TestRoutedCCRegistrationFailureLeavesRecoverableEvent(t *testing.T) {
	e, sub, rule := routeFixture(t)
	db := e.store.db.db
	if _, err := db.Exec(`CREATE TRIGGER fail_register BEFORE INSERT ON cc_routes
 BEGIN SELECT RAISE(ABORT,'registration failure'); END`); err != nil {
		t.Fatal(err)
	}
	m := platformapi.Message{ID: "m", Content: "review", CreateTimeUnixMilli: time.Now().UnixMilli()}
	if err := e.submitMessage(context.Background(), sub, m, false); !errors.Is(err, dispatch.ErrDeferred) {
		t.Fatalf("expected recoverable error, got %v", err)
	}
	if _, err := db.Exec("DROP TRIGGER fail_register"); err != nil {
		t.Fatal(err)
	}
	if n := e.RecoverEvents(context.Background()); n != 1 {
		t.Fatalf("recovered %d events", n)
	}
	if ids := routePending(routedWorker(e, sub, rule)); !slices.Equal(ids, []string{"m"}) {
		t.Fatalf("trigger recovery: %v", ids)
	}
}

func TestRoutedCCDeliveryFailureReplaysDecisionOnly(t *testing.T) {
	e, sub, rule := routeFixture(t)
	db := e.store.db.db
	if _, err := db.Exec(`CREATE TRIGGER fail_resume BEFORE INSERT ON events
 WHEN NEW.kind='cc_resume' BEGIN SELECT RAISE(ABORT,'delivery failure'); END`); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	release := make(chan struct{})
	e.semantic.matcher = routeMatcherFunc(func(ctx context.Context, _ MatchEvent, cs []MatchCondition) (MatchResult, error) {
		calls.Add(1)
		select {
		case <-ctx.Done():
			return MatchResult{}, ctx.Err()
		case <-release:
		}
		return MatchResult{Matches: []MatchHit{{Ref: cs[0].Ref}}}, nil
	})
	enqueueRoute(t, e, sub, "m", "please check")
	close(release)
	e.semantic.wg.Wait()
	history := e.routeSnapshot([]ccChoice{e.consoleCCChoice(rule)})[rule.ID]
	if len(history) != 1 || history[0].ErrorKind != "delivery" || history[0].Retryable {
		t.Fatalf("bad delivery status: %+v", history)
	}
	if _, err := db.Exec("DROP TRIGGER fail_resume"); err != nil {
		t.Fatal(err)
	}
	e.replayRoutes(context.Background())
	e.semantic.wg.Wait()
	if ids := routePending(routedWorker(e, sub, rule)); !slices.Equal(ids, []string{"m"}) || calls.Load() != 1 {
		t.Fatalf("replayed inputs=%v calls=%d", ids, calls.Load())
	}
}

func TestRoutedCCLateMentionAfterMainConsumption(t *testing.T) {
	e, sub, side := routeFixture(t)
	side.When.TriggerKeywords = []string{"{me}"}
	side = mustPutCCRule(t, e.store, side)
	e.reloadCCs()
	var calls atomic.Int32
	e.semantic.matcher = routeMatcherFunc(func(context.Context, MatchEvent, []MatchCondition) (MatchResult, error) {
		calls.Add(1)
		return MatchResult{}, nil
	})
	m := platformapi.Message{ID: "m", Content: "default-trigger", ConversationID: sub.Source.Target, SenderUserID: "peer", CreateTimeUnixMilli: time.Now().UnixMilli()}
	adapter := dingtalkdws.New(map[string]any{"discover_profiles": false})
	batch := []platformapi.ConversationMessages{{ConversationID: m.ConversationID, Messages: []platformapi.Message{m}}}
	ingest := func(verified bool) {
		t.Helper()
		if _, err := e.ingestProfileConversationsWithMention(context.Background(), e.beginPollCycle(), sub.Platform, "", adapter, batch, downloadOpts{}, verified); err != nil {
			t.Fatal(err)
		}
		e.semantic.wg.Wait()
	}
	ingest(false)
	if err := e.store.UpsertItem(newRoundItem(sub, []platformapi.Message{m}, nil)); err != nil {
		t.Fatal(err)
	}
	if !e.store.MessageInInbox(sub.ID, m.ID) {
		t.Fatal("missing main receipt")
	}
	ingest(true)
	ingest(true)
	if ids := routePending(routedWorker(e, sub, side)); !slices.Equal(ids, []string{"m"}) || calls.Load() != 1 {
		t.Fatalf("side inputs=%v model calls=%d", ids, calls.Load())
	}
}

func TestRoutedCCReplayAfterTriggerModeChange(t *testing.T) {
	e, sub, side := routeFixture(t)
	enqueueRoute(t, e, sub, "m", "review")
	original := side.When
	side.When.Semantic = nil
	side = mustPutCCRule(t, e.store, side)
	e.reloadCCs()
	enqueueRoute(t, e, sub, "m", "review")
	if item := e.store.ItemSnapshot(stackedRoundID(side.ID, sub.ID, "m")); item != nil {
		t.Fatal("replayed an existing route as a rule-only round")
	}
	m := platformapi.Message{ID: "m2", Content: "review", CreateTimeUnixMilli: time.Now().UnixMilli()}
	item := newRoundItem(sub, []platformapi.Message{m}, nil)
	item.CCID, item.CCStacked, item.ID = side.ID, true, stackedRoundID(side.ID, sub.ID, m.ID)
	if err := e.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	side.When = original
	mustPutCCRule(t, e.store, side)
	e.reloadCCs()
	enqueueRoute(t, e, sub, "m2", "review")
	if rows, err := e.store.routes("cc_id=? AND msg_id=?", side.ID, "m2"); err != nil || len(rows) != 0 {
		t.Fatalf("replayed a rule-only round as a route: %+v %v", rows, err)
	}
}
