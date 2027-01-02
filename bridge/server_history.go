package bridge

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/bridge/dispatch"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

const (
	HistoryExecItemHeader       = "X-CC-Stand-History-Exec-Item"
	HistoryExecIDHeader         = "X-CC-Stand-History-Exec-ID"
	HistoryExecCapabilityHeader = "X-CC-Stand-History-Exec-Capability"
	maxHistoryConversations     = 32
)

var errHistoryDenied = httpError{status: http.StatusForbidden, msg: "本次调用无权读取该范围的历史消息"}

type historyRequest struct {
	SubscriptionID string   `json:"subscription_id"`
	Also           []string `json:"also"`
	After          int64    `json:"after_milli"`
	Before         int64    `json:"before_milli"`
	Limit          int      `json:"limit"`
	Cursor         string   `json:"cursor"`
	Format         string   `json:"format"`
	LocalOnly      bool     `json:"local_only"`
}

type historyGrant struct {
	principal string
	// A stacked message CC is given its own round's input, not a time-window
	// query which could expose other messages sent in the same millisecond.
	stacked *InboxItem
}

func (e *Engine) validHistoryLease(item, execution, sub, capability string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := e.executionProcesses[execution]
	return capability != "" && p != nil && p.ItemID == item && p.usageSubID == sub &&
		(p.DeadlineAt.IsZero() || time.Now().Before(p.DeadlineAt)) &&
		subtle.ConstantTimeCompare([]byte(capability), []byte(p.historyCapability)) == 1
}

// An Execution must not regain owner authority by omitting its headers.
func (s *Server) historyOwner(r *http.Request, multiple bool) bool {
	f := requestFacts{server: s, request: r}
	if r.Header.Get(HistoryExecItemHeader) != "" || r.Header.Get(HistoryExecIDHeader) != "" || r.Header.Get(HistoryExecCapabilityHeader) != "" || s.checkManagement(r, checkpoint.OpHistoryOwnerRead) != nil {
		return false
	}
	if r.Header.Get(OwnerControlTokenHeader) != "" {
		return f.OwnerCredential()
	}
	s.engine.mu.Lock()
	active := len(s.engine.executionProcesses) > 0
	s.engine.mu.Unlock()
	return (!multiple && !active) || f.SameOriginConsole()
}

func (s *Server) historyGrantForRequest(r *http.Request, ids []string) (historyGrant, error) {
	denied := historyGrant{}
	f := requestFacts{server: s, request: r}
	itemID, execID := r.Header.Get(HistoryExecItemHeader), r.Header.Get(HistoryExecIDHeader)
	execGrant := r.Header.Get(HistoryExecCapabilityHeader)
	var principal string
	switch {
	case f.AgentIdentity() || f.TurnCapability():
		if execID != "" || itemID != "" || execGrant != "" || len(ids) != 1 || proxyBindingScope(f.identity()) != ids[0] || !f.TurnCapability() {
			return denied, errHistoryDenied
		}
		turn, err := s.engine.ResolveProxyTurnContext(f.identity())
		if err != nil || turn.Capability != f.capability() {
			return denied, errHistoryDenied
		}
		itemID = turn.ItemID
		principal = "proxy:" + itemID + ":" + strconv.FormatInt(turn.Revision, 10)
	case itemID != "" || execID != "" || execGrant != "":
		if itemID == "" || execID == "" || len(ids) != 1 || !s.engine.validHistoryLease(itemID, execID, ids[0], execGrant) {
			return denied, errHistoryDenied
		}
		principal = "execution:" + itemID + ":" + execID
	default:
		if !s.historyOwner(r, len(ids) > 1) {
			return denied, errHistoryDenied
		}
		return historyGrant{principal: "owner"}, nil
	}
	item := s.engine.store.ItemSnapshot(itemID)
	if item == nil || item.SubscriptionID != ids[0] || item.ChatSession != "" || item.ControlOnly {
		return denied, errHistoryDenied
	}
	if execID != "" && !activeExecutionContains(item.ActiveExecIDs, execID) {
		return denied, errHistoryDenied
	}
	if execID == "" && dispatch.ProcessingKey(item.SubscriptionID, itemLane(item)) != f.identity() {
		return denied, errHistoryDenied
	}
	lookup := s.engine.rawSubscription
	if item.isTimer() {
		lookup = s.engine.timerSubscription
	}
	sub, ok := lookup(ids[0])
	if !ok || !sub.IsEnabled() || item.Source.Type != "" && !item.sameRoundSource(sub.Source) {
		return denied, errHistoryDenied
	}
	if item.CCID != "" || item.isTimer() {
		rule, found, err := s.engine.store.GetCC(item.CCID)
		if err != nil || !found {
			return denied, errHistoryDenied
		}
		if item.isTimer() {
			// 定时 CC 有独立通道，但可以按所属平台对话查历史。用最新绑定检查
			// Stand 是否仍可用，不能沿用开轮时固定的那份。
			s.engine.ccs.mu.RLock()
			current, loaded := s.engine.ccs.byCC[rule.ID]
			s.engine.ccs.mu.RUnlock()
			if !item.matchesTimer(rule) || !loaded || current.broken != "" || !item.matchesTimer(current.rule) {
				return denied, errHistoryDenied
			}
		} else if rule.State != CCStateActive || rule.Source.Kind != CCSourceConversation || rule.Source.Ref != ids[0] || rule.StandID != item.StandID || rule.Takeover == item.CCStacked || !compatibleTarget(item, rule) {
			return denied, errHistoryDenied
		}
		principal += ":" + rule.ID + ":" + strconv.FormatInt(rule.UpdatedAt, 10)
	}
	grant := historyGrant{principal: principal}
	if item.CCStacked && !item.isTimer() {
		grant.stacked = item
	}
	return grant, nil
}

func historyQueryError(err error) error {
	switch {
	case errors.Is(err, errHistoryInvalidRange):
		return httpError{status: http.StatusBadRequest, msg: errHistoryInvalidRange.Error()}
	case errors.Is(err, errHistorySubscriptionMissing):
		return httpError{status: http.StatusNotFound, msg: errHistorySubscriptionMissing.Error()}
	case errors.Is(err, errHistoryCursor), errors.Is(err, errHistoryRouteChanged):
		return httpError{status: http.StatusConflict, msg: errHistoryCursor.Error()}
	default:
		return httpError{status: http.StatusInternalServerError, msg: "读取历史失败，请检查本地存储后重试"}
	}
}

func (s *Server) handleInternalHistory(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	w.Header().Set("Cache-Control", "no-store")
	var body historyRequest
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if decodeStrictInternalJSON(r, &body) != nil || body.SubscriptionID == "" || len(body.Also) >= maxHistoryConversations {
		return nil, httpError{status: 400, msg: "历史查询参数无效"}
	}
	if body.Format != "" && body.Format != "text" && body.Format != "jsonl" || body.Format != "jsonl" && (body.Cursor != "" || len(body.Also) > 0) {
		return nil, httpError{status: 400, msg: "跨对话和续页需要 JSONL 格式"}
	}
	if body.Limit <= 0 || body.Limit > 100 {
		body.Limit = 20
	}
	ids := append([]string{body.SubscriptionID}, body.Also...)
	for i, id := range ids {
		if strings.TrimSpace(id) == "" || slices.Contains(ids[:i], id) {
			return nil, httpError{status: 400, msg: "对话不能为空或重复"}
		}
	}
	grant, err := s.historyGrantForRequest(r, ids)
	if err != nil {
		return nil, err
	}
	cfg := s.engine.Config()
	sources := map[string]bool{}
	for _, id := range ids {
		sub, ok := subscriptionByID(cfg.Subscriptions, id)
		if !ok {
			if len(ids) > 1 {
				return nil, errHistoryDenied
			}
			return nil, historyQueryError(errHistorySubscriptionMissing)
		}
		if source := archiveSource(sub); confirmedSource(source) {
			if sources[source] {
				return nil, httpError{status: http.StatusBadRequest, msg: "同一平台对话只能选择一次"}
			}
			sources[source] = true
		}
	}
	now := time.Now()
	span, err := historyWindow(body.After, body.Before, now)
	if err != nil {
		return nil, historyQueryError(err)
	}
	var value any
	if grant.stacked != nil {
		value, err = s.stackedHistory(grant.stacked, span, body)
	} else if body.Format == "jsonl" {
		value, err = s.historyJSONPage(r, cfg, grant, ids, span, body, now)
	} else if body.LocalOnly {
		value, err = s.localTextHistory(r, cfg, span, body)
	} else {
		value, err = s.engine.QueryHistory(r.Context(), ids[0], body.After, body.Before, body.Limit)
	}
	if err != nil {
		return nil, historyQueryError(err)
	}
	current, err := s.historyGrantForRequest(r, ids)
	if err != nil || current.principal != grant.principal {
		return nil, errHistoryDenied
	}
	live := s.engine.Config()
	for _, id := range ids {
		sub, _ := subscriptionByID(cfg.Subscriptions, id)
		current, ok := subscriptionByID(live.Subscriptions, id)
		if !ok || historyRoute(cfg, sub) != historyRoute(live, current) {
			return nil, historyQueryError(errHistoryRouteChanged)
		}
	}
	return value, nil
}

func (s *Server) localTextHistory(r *http.Request, cfg *dingconfig.Config, span HistoryRange, b historyRequest) (HistoryQueryResult, error) {
	sub, _ := subscriptionByID(cfg.Subscriptions, b.SubscriptionID)
	rows, gaps, trunc, err := s.engine.store.historySnapshot(r.Context(), sub.ID, historyRoute(cfg, sub), span, b.Limit)
	if err != nil {
		return HistoryQueryResult{}, err
	}
	result := HistoryQueryResult{RequestedRange: span, MissingRanges: gaps, Truncated: trunc, MessagesReturned: len(rows), CoverageComplete: len(gaps) == 0, Status: "complete"}
	if len(gaps) > 0 {
		result.Status = "partial"
		result.BackfillReason = "local_only"
	}
	return s.engine.renderHistoryResult(sub.ID, result, rows), nil
}

func (s *Server) stackedHistory(item *InboxItem, span HistoryRange, b historyRequest) (any, error) {
	if b.Cursor != "" {
		return nil, errHistoryCursor
	}
	var rows []platformapi.Message
	for _, m := range item.AllMessages() {
		if at := archiveMillis(m); m.ID != "" && at >= span.Start && at <= span.End {
			rows = append(rows, m)
		}
	}
	truncated := len(rows) > b.Limit
	if truncated {
		rows = rows[len(rows)-b.Limit:]
	}
	missing := []HistoryRange{span}
	if b.Format == "jsonl" {
		p := HistoryPage{Format: "jsonl", Status: "partial", Range: span, Truncated: truncated,
			Scopes: []HistoryScope{{SubscriptionID: item.SubscriptionID, Missing: missing, Reason: "restricted"}}}
		for i := len(rows) - 1; i >= 0; i-- {
			p.Records = append(p.Records, archiveRecord(item.SubscriptionID, rows[i]))
		}
		return p, nil
	}
	info := HistoryQueryResult{Status: "partial", BackfillReason: "restricted", MissingRanges: missing, RequestedRange: span, Truncated: truncated, MessagesReturned: len(rows)}
	return s.engine.renderHistoryResult(item.SubscriptionID, info, rows), nil
}

func (s *Server) historyJSONPage(r *http.Request, cfg *dingconfig.Config, grant historyGrant, ids []string, span HistoryRange, b historyRequest, now time.Time) (HistoryPage, error) {
	var empty HistoryPage
	snap := historySnapshotPage{owner: grant.principal, ids: ids, after: b.After, before: b.Before, local: b.LocalOnly, span: span, epoch: s.engine.store.historyEpoch()}
	if b.Cursor != "" {
		var err error
		snap, err = s.historyPages.get(b.Cursor)
		if err != nil || !slices.Equal(ids, snap.ids) || snap.owner != grant.principal || snap.local != b.LocalOnly || snap.after != b.After || snap.before != b.Before {
			return empty, errHistoryCursor
		}
	}
	pages := 0
	for i, id := range ids {
		sub, _ := subscriptionByID(cfg.Subscriptions, id)
		route := historyRoute(cfg, sub)
		if route == "" {
			return empty, errHistoryRouteChanged
		}
		if b.Cursor != "" {
			if snap.bounds[i].route != route {
				return empty, errHistoryCursor
			}
			continue
		}
		bound := historyBound{route: route, reason: "local_only"}
		if !b.LocalOnly {
			info, err := s.engine.historyForWindow(r.Context(), id, span, 1, now, historyBackfillTimeout-time.Since(now), &pages, true)
			if err != nil {
				return empty, err
			}
			bound.reason = info.BackfillReason
		}
		snap.bounds = append(snap.bounds, bound)
	}
	page, err := s.engine.store.historyPage(r.Context(), &snap, b.Limit)
	if err != nil {
		return empty, err
	}
	if page.Truncated {
		page.Next = s.historyPages.put(snap)
	}
	return page, nil
}
