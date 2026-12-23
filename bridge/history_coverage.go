package bridge

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

const historyBackfillTimeout = 20 * time.Second
const historyBackfillMaxPages = 4
const historyMaxWindow = 30 * 24 * time.Hour

// HistoryRange is an inclusive millisecond interval proven by the transport.
type HistoryRange struct {
	Start int64 `json:"start_milli"`
	End   int64 `json:"end_milli"`
}

type HistoryQueryResult struct {
	Content           string         `json:"content"`
	Status            string         `json:"status"`
	RequestedRange    HistoryRange   `json:"requested_range"`
	CoverageComplete  bool           `json:"coverage_complete"`
	MissingRanges     []HistoryRange `json:"missing_ranges"`
	MessagesReturned  int            `json:"messages_returned"`
	Truncated         bool           `json:"truncated"`
	BackfillAttempted bool           `json:"backfill_attempted"`
	BackfillReason    string         `json:"backfill_reason,omitempty"`
}

func mergeHistoryRanges(ranges []HistoryRange) []HistoryRange {
	sort.Slice(ranges, func(i, j int) bool { return ranges[i].Start < ranges[j].Start })
	out := make([]HistoryRange, 0, len(ranges))
	for _, r := range ranges {
		if r.Start > r.End {
			continue
		}
		if len(out) > 0 && r.Start <= out[len(out)-1].End+1 {
			if r.End > out[len(out)-1].End {
				out[len(out)-1].End = r.End
			}
		} else {
			out = append(out, r)
		}
	}
	if len(out) > 64 {
		out = out[len(out)-64:]
	}
	return out
}

func missingHistoryRanges(request HistoryRange, covered []HistoryRange) []HistoryRange {
	missing := make([]HistoryRange, 0)
	start := request.Start
	for _, r := range covered {
		if r.End < start {
			continue
		}
		if r.Start > request.End {
			break
		}
		if r.Start > start {
			missing = append(missing, HistoryRange{start, r.Start - 1})
		}
		if r.End >= request.End {
			return missing
		}
		start = r.End + 1
	}
	if start <= request.End {
		missing = append(missing, HistoryRange{start, request.End})
	}
	return missing
}

func historyRoute(cfg *dingconfig.Config, sub dingconfig.SubscriptionConfig) string {
	data, err := json.Marshal(struct {
		Platform string
		Source   platformapi.Source
		Config   dingconfig.PlatformConfig
	}{sub.Platform, sub.Source, cfg.Platforms[sub.Platform]})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// historySnapshot is deliberately strict: unreadable archives are errors, not empty history.
func (s *Store) historySnapshot(ctx context.Context, subID, route string, request HistoryRange, limit int) ([]platformapi.Message, []HistoryRange, bool, error) {
	var page []archiveRow
	var covered []HistoryRange
	err := s.archiveRead(ctx, []string{subID}, func(tx *sql.Tx, refs []archiveRef) error {
		p, err := readProgress(ctx, tx, refs[0])
		if err != nil {
			return err
		}
		if p.route == route {
			covered = p.coverage
		}
		if limit == 0 {
			return nil
		} // evidence only, JSONL fetches its own page of keys
		page, err = timelinePage(ctx, tx, p, request, math.MaxInt64, limit+1)
		return err
	})
	if err != nil {
		return nil, nil, false, err
	}
	truncated := len(page) > limit
	if truncated {
		page = page[1:]
	}
	messages, err := decodeTimeline(ctx, page)
	if err != nil {
		return nil, nil, false, err
	}
	return messages, missingHistoryRanges(request, covered), truncated, nil
}

var errHistoryInvalidRange = errors.New("历史查询范围无效：起点须早于终点，范围最多 30 天")
var errHistorySubscriptionMissing = errors.New("subscription not found")
var errHistoryRouteChanged = errors.New("history subscription route changed")
var errHistoryStorage = errors.New("history storage failure")
var errHistoryPageBudget = errors.New("history page budget reached")

func (e *Engine) persistHistoryPage(ctx context.Context, sub dingconfig.SubscriptionConfig, route string, messages []platformapi.Message, covered *HistoryRange) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Short config lease fences route changes against a local write; no network calls under it.
	e.pollMu.RLock()
	defer e.pollMu.RUnlock()
	current, ok := subscriptionByID(e.cfg.Subscriptions, sub.ID)
	if !ok || route == "" || historyRoute(e.cfg, current) != route {
		return errHistoryRouteChanged
	}
	if err := e.store.mu.LockContext(ctx); err != nil {
		return err
	}
	defer e.store.mu.Unlock()
	if _, err := e.store.persistMessagesLocked(ctx, sub.ID, messages, 0, route, covered); err != nil {
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %w", errHistoryStorage, err)
	}
	return nil
}

// QueryHistory reads only: it never enters ingress dispatch or changes processing cursors.
func (e *Engine) QueryHistory(ctx context.Context, subID string, after, before int64, limit int) (HistoryQueryResult, error) {
	return e.queryHistory(ctx, subID, after, before, limit, time.Now(), historyBackfillTimeout)
}

func historyWindow(after, before int64, now time.Time) (HistoryRange, error) {
	if after < 0 || before < 0 || after >= now.UnixMilli() {
		return HistoryRange{}, errHistoryInvalidRange
	}
	end := now.UnixMilli()
	if before > 0 && before <= end {
		end = before - 1
	}
	start := end - (24 * time.Hour).Milliseconds() + 1
	if after > 0 {
		start = after + 1
	}
	if after < 0 || before < 0 || start > end || end-start >= historyMaxWindow.Milliseconds() {
		return HistoryRange{}, errHistoryInvalidRange
	}
	return HistoryRange{start, end}, nil
}

func (e *Engine) queryHistory(ctx context.Context, subID string, after, before int64, limit int, now time.Time, budget time.Duration) (HistoryQueryResult, error) {
	req, err := historyWindow(after, before, now)
	if err != nil {
		return HistoryQueryResult{}, err
	}
	pages := 0
	return e.historyForWindow(ctx, subID, req, limit, now, budget, &pages, false)
}

// Multiple requested conversations share one remote-read page and time budget.
func (e *Engine) historyForWindow(ctx context.Context, subID string, req HistoryRange, limit int, now time.Time, budget time.Duration, pages *int, keysOnly bool) (HistoryQueryResult, error) {
	result := HistoryQueryResult{RequestedRange: req}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	if _, ok := subscriptionByID(e.Config().Subscriptions, subID); !ok {
		return result, errHistorySubscriptionMissing
	}
	deadline, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	value, _ := e.historyLocks.LoadOrStore(subID, &contextMutex{})
	gate := value.(*contextMutex)
	lockErr := gate.LockContext(deadline)
	if lockErr == nil {
		defer gate.Unlock()
	}
	cfg := e.Config()
	sub, ok := subscriptionByID(cfg.Subscriptions, subID)
	if !ok {
		return result, errHistorySubscriptionMissing
	}
	route := historyRoute(cfg, sub)
	if route == "" {
		return result, errHistoryRouteChanged
	}
	if keysOnly {
		limit = 0
	}
	messages, missing, truncated, err := e.store.historySnapshot(ctx, subID, route, result.RequestedRange, limit)
	if err != nil {
		return result, err
	}
	reason := ""
	// Keep the original request and its full gaps in the response. Only
	// fetch the portion of a gap that can legally return to the archive.
	cutoff := e.store.SubscriptionCleanupCutoff(subID)
	gaps := trimCoverage(append([]HistoryRange(nil), missing...), cutoff)
	if len(gaps) > 0 {
		if *pages >= historyBackfillMaxPages {
			reason = "page_budget"
		} else if lockErr != nil || budget <= 0 {
			reason = "timeout"
		} else {
			adapter := e.platformFor(sub.Platform)
			if adapter == nil {
				reason = "platform_unavailable"
			} else {
				result.BackfillAttempted = true
				// Compute echo evidence once; do not bind deliveries or trigger old rounds.
				echo := e.outboundEchoFilterFor(sub, dingconfig.EchoGuardWindow, true, e.runtimeConfigSnapshot())
				for _, gap := range gaps {
					from := gap.Start
					complete, readErr := readPlatformHistory(deadline, adapter, sub.Source, time.UnixMilli(gap.Start), time.UnixMilli(gap.End), func(page []platformapi.Message, through time.Time) error {
						if *pages >= historyBackfillMaxPages {
							return errHistoryPageBudget
						}
						(*pages)++
						filtered := make([]platformapi.Message, 0, len(page))
						for _, m := range page {
							if m.CreateTimeUnixMilli < gap.Start || m.CreateTimeUnixMilli > gap.End {
								continue
							}
							m.Platform = sub.Platform
							leg := echo.matchLeg(m)
							if leg == outboundEchoLegRemoteID || (leg == outboundEchoLegContent && m.CreateTimeUnixMilli >= now.Add(-dingconfig.EchoGuardWindow).UnixMilli()) {
								continue
							}
							filtered = append(filtered, m)
						}
						e.markSelfMessages(filtered)
						var coverage *HistoryRange
						if !through.IsZero() && through.UnixMilli() >= from {
							coverage = &HistoryRange{from, min(through.UnixMilli(), gap.End)}
						}
						if err := e.persistHistoryPage(deadline, sub, route, filtered, coverage); err != nil {
							return err
						}
						if coverage != nil {
							from = coverage.End + 1
						}
						if *pages >= historyBackfillMaxPages && from <= gap.End {
							return errHistoryPageBudget
						}
						return nil
					})
					if readErr != nil {
						if errors.Is(readErr, errHistoryStorage) || errors.Is(readErr, errHistoryRouteChanged) {
							return result, readErr
						}
						switch {
						case errors.Is(readErr, errHistoryPageBudget):
							reason = "page_budget"
						case errors.Is(readErr, context.DeadlineExceeded), errors.Is(readErr, context.Canceled):
							reason = "timeout"
						default:
							reason = "platform_read_failed"
						}
						break
					}
					if !complete {
						reason = "pagination_incomplete"
						break
					}
					if err := e.persistHistoryPage(deadline, sub, route, nil, &gap); err != nil {
						if errors.Is(err, context.DeadlineExceeded) {
							reason = "timeout"
							break
						}
						return result, err
					}
					if *pages >= historyBackfillMaxPages {
						reason = "page_budget"
						break
					}
				}
			}
		}
		messages, missing, truncated, err = e.store.historySnapshot(ctx, subID, route, result.RequestedRange, limit)
		if err != nil {
			return result, err
		}
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	// A changed binding invalidates the result as well as any subsequent write.
	currentCfg := e.Config()
	current, ok := subscriptionByID(currentCfg.Subscriptions, subID)
	if !ok || historyRoute(currentCfg, current) != route {
		return result, errHistoryRouteChanged
	}
	result.MissingRanges = missing
	result.CoverageComplete = len(missing) == 0
	result.MessagesReturned = len(messages)
	result.Truncated = truncated
	result.Status = "partial"
	if result.CoverageComplete {
		result.Status = "complete"
		reason = ""
	}
	if reason == "" && !result.CoverageComplete {
		if !cutoff.IsZero() && req.Start <= cutoff.UnixMilli() {
			reason = "cleanup_cutoff"
		} else {
			reason = "retention_limit"
		}
	}
	result.BackfillReason = reason
	if keysOnly {
		return result, nil
	}
	return e.renderHistoryResult(subID, result, messages), nil
}

func (e *Engine) renderHistoryResult(subID string, result HistoryQueryResult, messages []platformapi.Message) HistoryQueryResult {
	start, end := result.RequestedRange.Start, result.RequestedRange.End
	reason, missing, truncated := result.BackfillReason, result.MissingRanges, result.Truncated
	var text strings.Builder
	fmt.Fprintf(&text, "历史查询范围：%s 至 %s；本地返回 %d 条。\n", time.UnixMilli(start).Format(time.RFC3339), time.UnixMilli(end).Format(time.RFC3339), len(messages))
	if result.CoverageComplete {
		text.WriteString("覆盖状态：complete（已按平台历史接口契约完成扫描）。\n")
	} else {
		fmt.Fprintf(&text, "覆盖状态：partial（%s；%s）。不能据此判断会话只有这些消息，或此前没有附件、文档。\n", historyBackfillReasonText(reason), reason)
		for _, gap := range missing {
			fmt.Fprintf(&text, "未确认覆盖：%s 至 %s。\n", time.UnixMilli(gap.Start).Format(time.RFC3339), time.UnixMilli(gap.End).Format(time.RFC3339))
		}
	}
	if truncated {
		fmt.Fprintf(&text, "展示已截断：仅列出查询范围内最近 %d 条，可用 --before 继续查询。\n", len(messages))
	}
	text.WriteString(e.formatHistoryMessages(subID, messages))
	result.Content = text.String()
	return result
}

func historyBackfillReasonText(reason string) string {
	switch reason {
	case "timeout":
		return "补拉或等待超时"
	case "page_budget":
		return "已达到补拉页数上限"
	case "pagination_incomplete":
		return "平台分页尚未完成"
	case "platform_unavailable":
		return "消息平台不可用"
	case "platform_read_failed":
		return "平台历史读取失败"
	case "local_only":
		return "仅查询本地记录"
	case "restricted":
		return "仅限本轮获准的消息"
	case "cleanup_cutoff":
		return "清理截止时间之前的历史不再补回"
	case "retention_limit":
		return "本地保留范围不足"
	default:
		return "覆盖尚未确认"
	}
}
