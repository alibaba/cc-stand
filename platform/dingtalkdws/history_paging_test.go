package dingtalkdws

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func testPagingAdapter(roundTimeout time.Duration, retries int, backoff time.Duration) *Adapter {
	return &Adapter{
		HistoryRoundTimeout: roundTimeout,
		HistoryRoundRetries: retries,
		HistoryRetryBackoff: backoff,
	}
}

func historyPageJSON(times ...time.Time) []byte {
	var sb strings.Builder
	sb.WriteString(`{"messages":[`)
	for i, ts := range times {
		if i > 0 {
			sb.WriteString(",")
		}
		fmt.Fprintf(&sb, `{"messageId":"m%d","sender":"u","content":"c%d","createTimeMillis":%d}`, i, i, ts.UnixMilli())
	}
	sb.WriteString(`]}`)
	return []byte(sb.String())
}

// 挂死的 fetcher 只应消耗单轮超时预算，不能拖垮总 ctx：
// 总预算 10s，单轮 80ms + 1 次重试，整体必须在远小于总预算时返回错误。
func TestMultiPassFetchHungFetcherRoundTimeout(t *testing.T) {
	a := testPagingAdapter(80*time.Millisecond, 1, time.Millisecond)
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(48 * time.Hour)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	calls := 0
	fetcher := func(roundCtx context.Context, _ time.Time) ([]byte, error) {
		calls++
		<-roundCtx.Done()
		return nil, roundCtx.Err()
	}
	begin := time.Now()
	pages := 0
	caughtUp, err := a.multiPassFetch(ctx, fetcher, start, end, func(_ []Message, _ time.Time) error {
		pages++
		return nil
	})
	elapsed := time.Since(begin)
	if err == nil {
		t.Fatal("expected error from hung fetcher")
	}
	if caughtUp {
		t.Fatal("hung fetcher must not report caught up")
	}
	if calls != 2 {
		t.Fatalf("fetcher calls = %d, want 2 (initial + bounded retry)", calls)
	}
	if pages != 0 {
		t.Fatalf("pages delivered = %d, want 0", pages)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("hung fetcher consumed %v; round timeout did not bound the stall", elapsed)
	}
	if ctx.Err() != nil {
		t.Fatalf("overall budget consumed: %v", ctx.Err())
	}
}

func TestMultiPassFetchRetriesTransientThenSucceeds(t *testing.T) {
	a := testPagingAdapter(time.Second, 2, time.Millisecond)
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	first := start.Add(time.Minute)
	end := first.Add(time.Second)

	calls := 0
	fetcher := func(_ context.Context, _ time.Time) ([]byte, error) {
		calls++
		if calls <= 2 {
			return nil, errors.New("dws chat message list failed: connection reset by peer")
		}
		return historyPageJSON(first), nil
	}
	var got []Message
	caughtUp, err := a.multiPassFetch(context.Background(), fetcher, start, end, func(page []Message, _ time.Time) error {
		got = append(got, page...)
		return nil
	})
	if err != nil {
		t.Fatalf("transient failures should be retried: %v", err)
	}
	if !caughtUp {
		t.Fatal("expected caught up after page within 2s of end")
	}
	if calls != 3 {
		t.Fatalf("fetcher calls = %d, want 3", calls)
	}
	if len(got) != 1 || got[0].ID != "m0" {
		t.Fatalf("unexpected page content: %+v", got)
	}
}

func TestMultiPassFetchBusinessErrorNotRetried(t *testing.T) {
	a := testPagingAdapter(time.Second, 2, time.Millisecond)
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)

	calls := 0
	fetcher := func(_ context.Context, _ time.Time) ([]byte, error) {
		calls++
		return nil, errors.New("dws chat message list failed: PAT_MEDIUM_RISK_NO_PERMISSION")
	}
	_, err := a.multiPassFetch(context.Background(), fetcher, start, start.Add(time.Hour), func(_ []Message, _ time.Time) error {
		return nil
	})
	if err == nil {
		t.Fatal("expected business error to surface")
	}
	if calls != 1 {
		t.Fatalf("business error retried: calls = %d, want 1", calls)
	}
}

// 超大窗口：单次调用轮数上限（20 轮）耗尽时不能谎报已追平，
// 调用方需要凭游标续拉。
func TestMultiPassFetchRoundCapReportsNotCaughtUp(t *testing.T) {
	a := testPagingAdapter(time.Second, 0, time.Millisecond)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(365 * 24 * time.Hour)

	calls := 0
	fetcher := func(_ context.Context, cursor time.Time) ([]byte, error) {
		calls++
		return historyPageJSON(cursor.Add(time.Hour)), nil
	}
	pages := 0
	caughtUp, err := a.multiPassFetch(context.Background(), fetcher, start, end, func(_ []Message, _ time.Time) error {
		pages++
		return nil
	})
	if err != nil {
		t.Fatalf("round cap exhaustion is not an error: %v", err)
	}
	if caughtUp {
		t.Fatal("round cap exhaustion must not report caught up")
	}
	if calls != 20 || pages != 20 {
		t.Fatalf("calls = %d, pages = %d, want 20/20", calls, pages)
	}
}

// 空窗口：首页为空即视为追平。
func TestMultiPassFetchEmptyWindowCaughtUp(t *testing.T) {
	a := testPagingAdapter(time.Second, 0, time.Millisecond)
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)

	calls := 0
	fetcher := func(_ context.Context, _ time.Time) ([]byte, error) {
		calls++
		return []byte(`{"messages":[]}`), nil
	}
	pages := 0
	caughtUp, err := a.multiPassFetch(context.Background(), fetcher, start, start.Add(time.Hour), func(_ []Message, _ time.Time) error {
		pages++
		return nil
	})
	if err != nil || !caughtUp {
		t.Fatalf("empty window should be caught up without error: caughtUp=%v err=%v", caughtUp, err)
	}
	if calls != 1 || pages != 0 {
		t.Fatalf("calls = %d, pages = %d, want 1/0", calls, pages)
	}
}

func TestHistoryDWSTimeoutSecondsClamped(t *testing.T) {
	if got := testPagingAdapter(60*time.Second, 0, 0).historyDWSTimeoutSeconds(); got != 45 {
		t.Fatalf("60s round timeout => --timeout %d, want 45", got)
	}
	if got := testPagingAdapter(300*time.Millisecond, 0, 0).historyDWSTimeoutSeconds(); got != 1 {
		t.Fatalf("sub-second round timeout => --timeout %d, want 1", got)
	}
}
