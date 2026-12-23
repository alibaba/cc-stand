package bridge

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

type historyTestTransport struct {
	platformapi.Transport
	read  func(context.Context, platformapi.ReadRequest, func(platformapi.ReadPage) error) (platformapi.ReadResult, error)
	calls atomic.Int32
}

func (p *historyTestTransport) Read(ctx context.Context, req platformapi.ReadRequest, consume func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
	p.calls.Add(1)
	return p.read(ctx, req, consume)
}

func historyFixture(t *testing.T) (*Engine, dingconfig.SubscriptionConfig, time.Time) {
	t.Helper()
	e, sub, _ := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
	return e, sub, time.UnixMilli(2000000000000)
}
func historyQuestion(now time.Time) platformapi.Message {
	return platformapi.Message{ID: "question", Content: "这些材料的来源是什么？", CreateTimeUnixMilli: now.Add(-time.Minute).UnixMilli()}
}
func historyContext(now time.Time) platformapi.Message {
	return platformapi.Message{ID: "context", Content: "前文材料说明：材料来自公开档案。", CreateTimeUnixMilli: now.Add(-time.Hour).UnixMilli()}
}
func completeHistoryTransport(messages []platformapi.Message) *historyTestTransport {
	return &historyTestTransport{read: func(ctx context.Context, req platformapi.ReadRequest, consume func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
		var page []platformapi.Message
		for _, m := range messages {
			if m.CreateTimeUnixMilli >= req.From.UnixMilli() && m.CreateTimeUnixMilli <= req.Through.UnixMilli() {
				page = append(page, m)
			}
		}
		err := consume(platformapi.ReadPage{Messages: page, CoveredThrough: req.Through})
		return platformapi.ReadResult{Complete: err == nil}, err
	}}
}

func TestHistoryQueryBackfillsOlderContextWithoutDispatch(t *testing.T) {
	e, sub, now := historyFixture(t)
	e.store.AppendMessages(sub.ID, []platformapi.Message{historyQuestion(now)})
	p := completeHistoryTransport([]platformapi.Message{historyContext(now), historyQuestion(now)})
	e.platforms[sub.Platform] = p
	before := e.store.Snapshot()
	syncCursor := e.store.SyncCursor(sub.ID)
	scan := e.store.ConversationScanCursor(sub.ID)
	poll := e.store.PollCursor(sub.ID)
	result, err := e.queryHistory(context.Background(), sub.ID, 0, 0, 20, now, time.Second)
	if err != nil || !result.CoverageComplete || result.MessagesReturned != 2 || !strings.Contains(result.Content, "前文材料说明") {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if len(e.store.ListInbox()) != len(before.Inbox) || e.store.MessageInInbox(sub.ID, "context") || e.store.Seen(sub.ID, "context") {
		t.Fatal("historical read dispatched or consumed old message")
	}
	if e.store.SyncCursor(sub.ID) != syncCursor || e.store.ConversationScanCursor(sub.ID) != scan || e.store.PollCursor(sub.ID) != poll {
		t.Fatal("history changed ingress cursors")
	}
	_, err = e.queryHistory(context.Background(), sub.ID, 0, 0, 20, now, time.Second)
	if err != nil || p.calls.Load() != 1 {
		t.Fatalf("covered query fetched twice: %d %v", p.calls.Load(), err)
	}
	// Reopen storage: proof must survive a process restart.
	if err := e.store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(e.cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	_, missing, _, err := reopened.historySnapshot(context.Background(), sub.ID, historyRoute(e.Config(), sub), result.RequestedRange, 20)
	if err != nil || len(missing) != 0 {
		t.Fatalf("coverage lost on restart: %v %v", missing, err)
	}
}

func TestHistoryQueryPartialKeepsDurablePrefix(t *testing.T) {
	e, sub, now := historyFixture(t)
	p := &historyTestTransport{read: func(ctx context.Context, req platformapi.ReadRequest, consume func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
		if err := consume(platformapi.ReadPage{Messages: []platformapi.Message{historyContext(now)}, CoveredThrough: now.Add(-time.Hour)}); err != nil {
			return platformapi.ReadResult{}, err
		}
		return platformapi.ReadResult{}, errors.New("private adapter error must not leak")
	}}
	e.platforms[sub.Platform] = p
	r, err := e.queryHistory(context.Background(), sub.ID, 0, 0, 20, now, time.Second)
	if err != nil || r.CoverageComplete || len(r.MissingRanges) != 1 || r.MissingRanges[0].Start != now.Add(-time.Hour).UnixMilli()+1 || !strings.Contains(r.Content, "不能据此判断") || strings.Contains(r.Content, "private") {
		t.Fatalf("result=%+v err=%v", r, err)
	}
	p.read = func(ctx context.Context, req platformapi.ReadRequest, consume func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
		if req.From.UnixMilli() != r.MissingRanges[0].Start {
			t.Fatal("retry did not resume from durable prefix")
		}
		return platformapi.ReadResult{Complete: true}, nil
	}
	r, err = e.queryHistory(context.Background(), sub.ID, 0, 0, 20, now, time.Second)
	if err != nil || !r.CoverageComplete {
		t.Fatalf("retry=%+v %v", r, err)
	}
}

func TestHistoryQueryPageBudgetAndTimeout(t *testing.T) {
	t.Run("pages", func(t *testing.T) {
		e, sub, now := historyFixture(t)
		consumed := 0
		e.platforms[sub.Platform] = &historyTestTransport{read: func(ctx context.Context, req platformapi.ReadRequest, consume func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
			for i := 0; i < 10; i++ {
				consumed++
				if err := consume(platformapi.ReadPage{CoveredThrough: req.From.Add(time.Duration(i+1) * time.Minute)}); err != nil {
					return platformapi.ReadResult{}, err
				}
			}
			return platformapi.ReadResult{Complete: true}, nil
		}}
		r, err := e.queryHistory(context.Background(), sub.ID, 0, 0, 20, now, time.Second)
		if err != nil || r.BackfillReason != "page_budget" || consumed != 4 || r.CoverageComplete {
			t.Fatalf("%+v consumed=%d %v", r, consumed, err)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		e, sub, now := historyFixture(t)
		e.platforms[sub.Platform] = &historyTestTransport{read: func(ctx context.Context, _ platformapi.ReadRequest, _ func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
			<-ctx.Done()
			return platformapi.ReadResult{}, ctx.Err()
		}}
		r, err := e.queryHistory(context.Background(), sub.ID, 0, 0, 20, now, 10*time.Millisecond)
		if err != nil || r.BackfillReason != "timeout" || r.CoverageComplete {
			t.Fatalf("%+v %v", r, err)
		}
	})
}

func TestHistoryQueryConcurrentAdmissionAndCancellation(t *testing.T) {
	e, sub, now := historyFixture(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	p := completeHistoryTransport(nil)
	read := p.read
	p.read = func(ctx context.Context, req platformapi.ReadRequest, consume func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
		close(entered)
		<-release
		return read(ctx, req, consume)
	}
	e.platforms[sub.Platform] = p
	done := make(chan error, 1)
	go func() {
		_, err := e.queryHistory(context.Background(), sub.ID, 0, 0, 20, now, time.Second)
		done <- err
	}()
	<-entered
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := e.queryHistory(ctx, sub.ID, 0, 0, 20, now, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled wait=%v", err)
	}
	second := make(chan error, 1)
	go func() {
		_, err := e.queryHistory(context.Background(), sub.ID, 0, 0, 20, now, time.Second)
		second <- err
	}()
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if p.calls.Load() != 1 {
		t.Fatalf("concurrent queries fetched %d times", p.calls.Load())
	}
}

func TestHistoryQueryEmptyTruncatedAndRouteChange(t *testing.T) {
	e, sub, now := historyFixture(t)
	p := completeHistoryTransport(nil)
	e.platforms[sub.Platform] = p
	r, err := e.queryHistory(context.Background(), sub.ID, 0, 0, 20, now, time.Second)
	if err != nil || !r.CoverageComplete || r.MessagesReturned != 0 {
		t.Fatalf("empty=%+v %v", r, err)
	}
	e.store.AppendMessages(sub.ID, []platformapi.Message{historyContext(now), historyQuestion(now)})
	r, err = e.queryHistory(context.Background(), sub.ID, 0, 0, 1, now, time.Second)
	if err != nil || !r.Truncated || r.MessagesReturned != 1 || !strings.Contains(r.Content, "展示已截断") {
		t.Fatalf("truncated=%+v %v", r, err)
	}
	e.cfg.Subscriptions[0].Source.Profile = "another-account"
	_, err = e.queryHistory(context.Background(), sub.ID, 0, 0, 20, now, time.Second)
	if err != nil || p.calls.Load() != 2 {
		t.Fatalf("route reused old coverage: %d %v", p.calls.Load(), err)
	}
}

func TestHistoryQueryRejectsStorageFailureAndStaleRoute(t *testing.T) {
	t.Run("corrupt", func(t *testing.T) {
		e, sub, now := historyFixture(t)
		if _, err := e.store.PersistMessages(sub.ID, []platformapi.Message{historyContext(now)}, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := e.store.db.db.Exec("UPDATE messages SET payload='invalid json'"); err != nil {
			t.Fatal(err)
		}
		if _, err := e.queryHistory(context.Background(), sub.ID, 0, 0, 20, now, time.Second); err == nil {
			t.Fatal("corruption became empty successful history")
		}
	})
	t.Run("stale-route", func(t *testing.T) {
		e, sub, now := historyFixture(t)
		e.platforms[sub.Platform] = &historyTestTransport{read: func(ctx context.Context, req platformapi.ReadRequest, consume func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
			e.pollMu.Lock()
			e.cfg.Subscriptions[0].Source.Profile = "changed"
			e.pollMu.Unlock()
			err := consume(platformapi.ReadPage{Messages: []platformapi.Message{historyContext(now)}, CoveredThrough: req.Through})
			return platformapi.ReadResult{Complete: true}, err
		}}
		if _, err := e.queryHistory(context.Background(), sub.ID, 0, 0, 20, now, time.Second); !errors.Is(err, errHistoryRouteChanged) {
			t.Fatalf("stale route=%v", err)
		}
		if e.store.HasMessages(sub.ID) {
			t.Fatal("stale route wrote messages")
		}
	})
}

func TestHistoryCoverageSurvivesLargePage(t *testing.T) {
	e, sub, now := historyFixture(t)
	messages := make([]platformapi.Message, 5001)
	for i := range messages {
		messages[i] = platformapi.Message{ID: time.UnixMilli(int64(i)).String(), CreateTimeUnixMilli: now.Add(-time.Hour).UnixMilli()}
	}
	e.platforms[sub.Platform] = completeHistoryTransport(messages)
	// This is a retention test. Use the production page budget, including
	// under the race detector. Deadlines are exercised independently above.
	r, err := e.queryHistory(context.Background(), sub.ID, 0, 0, 20, now, historyBackfillTimeout)
	if err != nil || !r.CoverageComplete || !r.Truncated || r.MessagesReturned != 20 || len(e.store.LoadMessages(sub.ID, 0, 0, 6000)) != 5001 {
		t.Fatalf("retention=%+v %v", r, err)
	}
}

func TestHistoryQueryKeepsOldHumanMessageMatchingRecentReply(t *testing.T) {
	e, sub, _ := historyFixture(t)
	now := time.Now()
	e.recordOutboundEcho(sub.ID, "相同文本")
	old := platformapi.Message{ID: "old-human", Content: "相同文本", CreateTimeUnixMilli: now.Add(-time.Hour).UnixMilli()}
	recent := platformapi.Message{ID: "recent-echo", Content: "相同文本", CreateTimeUnixMilli: now.Add(-time.Second).UnixMilli()}
	e.platforms[sub.Platform] = completeHistoryTransport([]platformapi.Message{old, recent})
	r, err := e.queryHistory(context.Background(), sub.ID, 0, 0, 20, now, time.Second)
	if err != nil || !r.CoverageComplete || r.MessagesReturned != 1 || !strings.Contains(r.Content, "old-human") {
		t.Fatalf("old human message mistaken for recent echo: %+v %v", r, err)
	}
}

func TestHistorySnapshotCanceledStoreAdmission(t *testing.T) {
	e, sub, now := historyFixture(t)
	e.store.mu.Lock()
	defer e.store.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, _, err := e.store.historySnapshot(ctx, sub.ID, "route", HistoryRange{now.Add(-time.Hour).UnixMilli(), now.UnixMilli()}, 20); !errors.Is(err, context.Canceled) {
		t.Fatalf("store admission cancellation=%v", err)
	}
}

func TestHistoryQueryExplicitRangeAndAPI(t *testing.T) {
	e, sub, now := historyFixture(t)
	p := completeHistoryTransport([]platformapi.Message{historyContext(now), historyQuestion(now)})
	e.platforms[sub.Platform] = p
	start := now.Add(-time.Hour).UnixMilli()
	end := now.Add(-time.Minute).UnixMilli()
	r, err := e.queryHistory(context.Background(), sub.ID, start, end, 20, now, time.Second)
	if err != nil || r.MessagesReturned != 0 || !r.CoverageComplete || r.RequestedRange.Start != start+1 || r.RequestedRange.End != end-1 {
		t.Fatalf("exclusive range=%+v %v", r, err)
	}
	for _, bounds := range [][2]int64{{-1, 0}, {0, -1}, {now.UnixMilli(), 0}, {1<<63 - 1, 0}, {now.Add(-31 * 24 * time.Hour).UnixMilli(), 0}} {
		if _, err := e.queryHistory(context.Background(), sub.ID, bounds[0], bounds[1], 20, now, time.Second); !errors.Is(err, errHistoryInvalidRange) {
			t.Fatalf("invalid range accepted %v: %v", bounds, err)
		}
	}
	server := &Server{engine: e, config: e.cfg}
	apiStart := time.Now().Add(-time.Hour).UnixMilli()
	apiEnd := time.Now().Add(-time.Minute).UnixMilli()
	req := httptest.NewRequest("POST", "/api/internal/history", strings.NewReader(fmt.Sprintf(`{"subscription_id":%q,"after_milli":%d,"before_milli":%d,"limit":20}`, sub.ID, apiStart, apiEnd)))
	value, err := server.handleInternalHistory(httptest.NewRecorder(), req)
	if err != nil {
		t.Fatal(err)
	}
	result, ok := value.(HistoryQueryResult)
	if !ok || !result.CoverageComplete || result.RequestedRange.Start != apiStart+1 {
		t.Fatalf("API=%+v", value)
	}
	req = httptest.NewRequest("POST", "/api/internal/history", strings.NewReader(`{"subscription_id":"missing"}`))
	if _, err := server.handleInternalHistory(httptest.NewRecorder(), req); err == nil {
		t.Fatal("missing subscription accepted")
	} else if httpErr, ok := err.(httpError); !ok || httpErr.status != 404 {
		t.Fatalf("missing subscription=%v", err)
	}
	req = httptest.NewRequest("POST", "/api/internal/history", strings.NewReader(fmt.Sprintf(`{"subscription_id":%q,"after_milli":-1}`, sub.ID)))
	if _, err := server.handleInternalHistory(httptest.NewRecorder(), req); err == nil {
		t.Fatal("bad range accepted")
	} else if httpErr, ok := err.(httpError); !ok || httpErr.status != 400 {
		t.Fatalf("bad range=%v", err)
	}
}

func TestHistoryQueryIncompleteAndFailedPersistence(t *testing.T) {
	t.Run("incomplete", func(t *testing.T) {
		e, sub, now := historyFixture(t)
		e.platforms[sub.Platform] = &historyTestTransport{read: func(ctx context.Context, req platformapi.ReadRequest, consume func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
			err := consume(platformapi.ReadPage{Messages: []platformapi.Message{historyQuestion(now)}})
			return platformapi.ReadResult{Complete: false}, err
		}}
		r, err := e.queryHistory(context.Background(), sub.ID, 0, 0, 20, now, time.Second)
		if err != nil || r.CoverageComplete || r.BackfillReason != "pagination_incomplete" || r.MessagesReturned != 1 || len(r.MissingRanges) != 1 {
			t.Fatalf("incomplete=%+v %v", r, err)
		}
	})
	t.Run("write-failure", func(t *testing.T) {
		e, sub, now := historyFixture(t)
		e.platforms[sub.Platform] = completeHistoryTransport([]platformapi.Message{historyContext(now)})
		e.store.SetFaultPersist(func() error { return errors.New("forced archive failure") })
		if _, err := e.queryHistory(context.Background(), sub.ID, 0, 0, 20, now, time.Second); !errors.Is(err, errHistoryStorage) {
			t.Fatalf("write failure=%v", err)
		}
		_, missing, _, err := e.store.historySnapshot(context.Background(), sub.ID, historyRoute(e.Config(), sub), HistoryRange{now.Add(-24 * time.Hour).UnixMilli(), now.UnixMilli()}, 20)
		if err != nil || len(missing) != 1 {
			t.Fatalf("failed write published coverage: %v %v", missing, err)
		}
	})
}

func TestHistoryCoverageMergedGapsRemainUnproven(t *testing.T) {
	covered := mergeHistoryRanges([]HistoryRange{{20, 30}, {1, 5}, {4, 10}, {31, 40}})
	missing := missingHistoryRanges(HistoryRange{0, 50}, covered)
	want := []HistoryRange{{0, 0}, {11, 19}, {41, 50}}
	if !reflect.DeepEqual(missing, want) {
		t.Fatalf("gaps=%v want=%v", missing, want)
	}
}

func TestHistoryQueryRespectsCleanupBoundaryBeforePlatformRead(t *testing.T) {
	e, sub, now := historyFixture(t)
	cutoff := now.Add(-30 * time.Minute)
	e.store.mu.Lock()
	e.store.cleanupCutoffs[sub.ID] = cutoff
	e.store.mu.Unlock()
	p := &historyTestTransport{read: func(ctx context.Context, req platformapi.ReadRequest, consume func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
		if !req.From.After(cutoff) {
			t.Fatalf("read through cleanup cutoff: %v", req.From)
		}
		err := consume(platformapi.ReadPage{Messages: []platformapi.Message{historyQuestion(now)}, CoveredThrough: req.Through})
		return platformapi.ReadResult{Complete: err == nil}, err
	}}
	e.platforms[sub.Platform] = p
	res, err := e.queryHistory(t.Context(), sub.ID, cutoff.Add(-time.Hour).UnixMilli(), cutoff.UnixMilli(), 10, now, time.Second)
	if err != nil || p.calls.Load() != 0 || res.BackfillAttempted || res.CoverageComplete || res.BackfillReason != "cleanup_cutoff" {
		t.Fatalf("queried a removed interval err=%v calls=%d reason=%q", err, p.calls.Load(), res.BackfillReason)
	}
	res, err = e.queryHistory(t.Context(), sub.ID, 0, 0, 10, now, time.Second)
	if err != nil || p.calls.Load() != 1 || res.MessagesReturned != 1 || res.CoverageComplete || res.BackfillReason != "cleanup_cutoff" || len(res.MissingRanges) != 1 || res.MissingRanges[0].End != cutoff.UnixMilli() {
		t.Fatalf("incorrect partial evidence err=%v calls=%d reason=%q gaps=%v", err, p.calls.Load(), res.BackfillReason, res.MissingRanges)
	}
}
