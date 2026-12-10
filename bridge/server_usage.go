package bridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

// Each metric exposes its coverage so partial sums cannot masquerade as zero.
type UsageMetric struct {
	Value    *int64 `json:"value"`
	Reported int64  `json:"reported"`
	Missing  int64  `json:"missing"`
}
type UsageTotals struct {
	Turns            int64       `json:"turns"`
	Sessions         int64       `json:"sessions"`
	Partial          int64       `json:"partial"`
	Running          int64       `json:"running"`
	Input            UsageMetric `json:"input"`
	Output           UsageMetric `json:"output"`
	CacheRead        UsageMetric `json:"cache_read"`
	CacheWrite       UsageMetric `json:"cache_write"`
	Reasoning        UsageMetric `json:"reasoning"`
	Total            UsageMetric `json:"total"`
	NonCachedInput   UsageMetric `json:"non_cached_input"`
	CacheReadPercent *float64    `json:"cache_read_percent"`
}
type UsageRound struct {
	ItemID         string        `json:"item_id"`
	SubscriptionID string        `json:"subscription_id"`
	Subscription   string        `json:"subscription"`
	At             time.Time     `json:"at"`
	Records        []UsageRecord `json:"records"`
	Truncated      bool          `json:"truncated"`
	Count          int64         `json:"count"`
}
type UsageSubscription struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
type UsageAgentInstance struct {
	Name       string `json:"name"`
	Historical bool   `json:"historical"`
}
type UsageAgentType struct {
	Type      string               `json:"type"`
	Supported bool                 `json:"supported"`
	Reason    string               `json:"reason"`
	Instances []UsageAgentInstance `json:"instances"`
}
type UsageFilter struct {
	View      string
	ItemID    string
	AgentType string
	AgentName *string
}
type UsageResponse struct {
	Collection    UsageCollection     `json:"collection"`
	RetentionDays int                 `json:"retention_days"`
	AgentTypes    []UsageAgentType    `json:"agent_types"`
	Days          int                 `json:"days"`
	Timezone      string              `json:"timezone"`
	From          time.Time           `json:"from"`
	To            time.Time           `json:"to"`
	Totals        UsageTotals         `json:"totals"`
	Recent        []UsageRound        `json:"recent"`
	Subscriptions []UsageSubscription `json:"subscriptions"`
}

var usageZone = time.FixedZone("Asia/Shanghai", 8*60*60)

func usageWindow(days int, now time.Time) (time.Time, time.Time, error) {
	if days != 1 && days != 7 && days != 30 {
		return time.Time{}, time.Time{}, fmt.Errorf("days 只支持 1、7 或 30")
	}
	local := now.In(usageZone)
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, usageZone).AddDate(0, 0, 1-days)
	return start, now, nil
}
func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	days := 1
	if raw := r.URL.Query().Get("days"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: "days 只支持 1、7 或 30"}
		}
		days = n
	}
	if days != 1 && days != 7 && days != 30 {
		return nil, httpError{status: http.StatusBadRequest, msg: "days 只支持 1、7 或 30"}
	}
	filter := UsageFilter{AgentType: r.URL.Query().Get("agent_type")}
	if filter.AgentType == "" {
		filter.AgentType = "codex"
	}
	if filter.AgentType != "codex" {
		return nil, httpError{status: http.StatusBadRequest, msg: "该 Agent 类型暂不支持用量统计"}
	}
	if r.URL.Query().Has("agent_name") {
		name := r.URL.Query().Get("agent_name")
		filter.AgentName = &name
	}
	filter.View = r.URL.Query().Get("view")
	filter.ItemID = r.URL.Query().Get("item_id")
	switch filter.View {
	case "", "full", "config", "instances", "subscriptions", "summary", "recent", "detail":
	default:
		return nil, httpError{status: http.StatusBadRequest, msg: "无效的用量视图"}
	}
	if filter.View == "detail" && (filter.ItemID == "" || len(filter.ItemID) > 256) {
		return nil, httpError{status: http.StatusBadRequest, msg: "需要有效的处理轮次"}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	out, err := s.engine.Store().TokenUsage(ctx, days, r.URL.Query().Get("subscription_id"), time.Now(), filter)
	if err != nil {
		return nil, err
	}
	cfg := s.engine.Config()
	if cfg == nil {
		cfg = &dingconfig.Config{}
	}
	out.RetentionDays = usageRetentionDays(cfg.Runtime)
	if s.engine.store.usageWriter != nil {
		out.Collection = s.engine.store.usageWriter.snapshot()
	}
	if filter.View == "config" {
		for _, sub := range cfg.Subscriptions {
			out.Subscriptions = append(out.Subscriptions, UsageSubscription{ID: sub.ID, Name: sub.Name})
		}
	}
	out.AgentTypes = usageAgentCatalog(cfg, s.engine.agents().Names(), out.AgentTypes)
	return out, nil
}
func (s *Store) TokenUsage(ctx context.Context, days int, subID string, now time.Time, filters ...UsageFilter) (*UsageResponse, error) {
	from, to, err := usageWindow(days, now)
	if err != nil {
		return nil, err
	}
	out := &UsageResponse{Days: days, Timezone: "Asia/Shanghai", From: from, To: to, Recent: []UsageRound{}, Subscriptions: []UsageSubscription{}}
	view := "full"
	itemID := ""
	if len(filters) > 0 {
		if filters[0].View != "" {
			view = filters[0].View
		}
		itemID = filters[0].ItemID
	}
	if view == "config" {
		return out, nil
	}
	if err = s.mu.LockContext(ctx); err != nil {
		return nil, err
	}
	if s.db == nil {
		s.mu.Unlock()
		return nil, ErrStoreClosed
	}
	reader := s.db.readDB
	s.mu.Unlock()
	tx, err := reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	where := "at>=? AND at<=?"
	args := []any{from.UnixMilli(), to.UnixMilli()}
	if subID != "" {
		where += " AND subscription_id=?"
		args = append(args, subID)
	}
	if len(filters) > 0 {
		f := filters[0]
		if f.AgentType != "" {
			where += " AND COALESCE(json_extract(data,'$.agent_type'),'codex')=?"
			args = append(args, f.AgentType)
		}
		if f.AgentName != nil {
			where += " AND COALESCE(json_extract(data,'$.agent_name'),'')=?"
			args = append(args, *f.AgentName)
		}
	}
	if view == "full" || view == "summary" {
		metrics := []*UsageMetric{&out.Totals.Input, &out.Totals.Output, &out.Totals.CacheRead, &out.Totals.CacheWrite, &out.Totals.Reasoning, &out.Totals.Total, &out.Totals.NonCachedInput}
		expressions := []string{"input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens", "reasoning_tokens"}
		for i := range expressions {
			expressions[i] = "json_extract(data,'$.tokens." + expressions[i] + "')"
		}
		expressions = append(expressions, "("+expressions[0]+"+"+expressions[1]+")", "("+expressions[0]+"-"+expressions[2]+")")
		query := "SELECT COUNT(*), COUNT(DISTINCT session_id), COALESCE(SUM(json_extract(data,'$.partial')),0), COALESCE(SUM(json_extract(data,'$.status')='running'),0)"
		values := make([]sql.NullInt64, len(metrics))
		dest := []any{&out.Totals.Turns, &out.Totals.Sessions, &out.Totals.Partial, &out.Totals.Running}
		for i, expr := range expressions {
			query += ",SUM(" + expr + "),COUNT(" + expr + ")"
			dest = append(dest, &values[i], &metrics[i].Reported)
		}
		if err = tx.QueryRowContext(ctx, query+" FROM token_usage WHERE "+where, args...).Scan(dest...); err != nil {
			return nil, err
		}
		for i, m := range metrics {
			m.Missing = out.Totals.Turns - m.Reported
			if values[i].Valid {
				m.Value = int64Copy(values[i].Int64)
			}
		}
		// A ratio is meaningful only with matching, complete denominator coverage.
		if out.Totals.Input.Missing == 0 && out.Totals.CacheRead.Missing == 0 && out.Totals.Input.Value != nil && out.Totals.CacheRead.Value != nil && *out.Totals.Input.Value > 0 {
			pct := float64(*out.Totals.CacheRead.Value) * 100 / float64(*out.Totals.Input.Value)
			out.Totals.CacheReadPercent = &pct
		}
	}
	var rows *sql.Rows
	var ids []string
	if view == "full" {
		rows, err = tx.QueryContext(ctx, "SELECT item_id FROM token_usage WHERE "+where+" GROUP BY item_id ORDER BY MAX(at) DESC,item_id LIMIT 10", args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			ids = append(ids, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	if view == "detail" {
		ids = []string{itemID}
	}
	if view == "recent" {
		rows, err = tx.QueryContext(ctx, "SELECT item_id,subscription_id,COALESCE(MAX(json_extract(data,'$.subscription')),''),MAX(at),COUNT(*) FROM token_usage WHERE "+where+" GROUP BY item_id ORDER BY MAX(at) DESC,item_id LIMIT 10", args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			round := UsageRound{Records: []UsageRecord{}}
			var at int64
			if err = rows.Scan(&round.ItemID, &round.SubscriptionID, &round.Subscription, &at, &round.Count); err != nil {
				rows.Close()
				return nil, err
			}
			round.At = time.UnixMilli(at)
			out.Recent = append(out.Recent, round)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	for _, id := range ids {
		detailArgs := append(append([]any{}, args...), id)
		details, err := tx.QueryContext(ctx, "SELECT data FROM token_usage WHERE "+where+" AND item_id=? ORDER BY at DESC,turn_id LIMIT 1001", detailArgs...)
		if err != nil {
			return nil, err
		}
		round := UsageRound{ItemID: id, Records: []UsageRecord{}}
		for details.Next() {
			var raw string
			if err = details.Scan(&raw); err != nil {
				details.Close()
				return nil, err
			}
			var record UsageRecord
			if err = json.Unmarshal([]byte(raw), &record); err != nil {
				details.Close()
				return nil, err
			}
			if record.AgentType == "" {
				record.AgentType = "codex"
			}
			if len(round.Records) == 1000 {
				round.Truncated = true
				continue
			}
			if len(round.Records) == 0 {
				round.SubscriptionID = record.SubscriptionID
				round.Subscription = record.Subscription
				round.At = record.At
			}
			round.Records = append(round.Records, record)
		}
		err = details.Err()
		details.Close()
		if err != nil {
			return nil, err
		}
		round.Count = int64(len(round.Records))
		out.Recent = append(out.Recent, round)
	}
	if view == "full" || view == "subscriptions" {
		rows, err = tx.QueryContext(ctx, `SELECT subscription_id,COALESCE(MAX(json_extract(data,'$.subscription')),'') FROM token_usage WHERE subscription_id<>'' GROUP BY subscription_id ORDER BY subscription_id`)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var sub UsageSubscription
			if err = rows.Scan(&sub.ID, &sub.Name); err != nil {
				rows.Close()
				return nil, err
			}
			sub.Name = strings.TrimSpace(sub.Name)
			out.Subscriptions = append(out.Subscriptions, sub)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	if view == "full" || view == "instances" {
		rows, err = tx.QueryContext(ctx, `SELECT DISTINCT COALESCE(json_extract(data,'$.agent_name'),'') FROM token_usage ORDER BY 1`)
		if err != nil {
			return nil, err
		}
		history := UsageAgentType{Type: "codex", Supported: true, Instances: []UsageAgentInstance{}}
		for rows.Next() {
			var name string
			if err = rows.Scan(&name); err != nil {
				rows.Close()
				return nil, err
			}
			history.Instances = append(history.Instances, UsageAgentInstance{Name: name, Historical: true})
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		out.AgentTypes = []UsageAgentType{history}
	}
	return out, tx.Commit()
}

// Catalog separates types from configured instances, and keeps removed/renamed
// historical names selectable. Unknown old attribution is never guessed.
func usageAgentCatalog(cfg *dingconfig.Config, registered []string, history []UsageAgentType) []UsageAgentType {
	types := map[string]map[string]bool{"codex": {}}
	for _, typ := range registered {
		if types[typ] == nil {
			types[typ] = map[string]bool{}
		}
	}
	for _, h := range history {
		if types[h.Type] == nil {
			types[h.Type] = map[string]bool{}
		}
		for _, i := range h.Instances {
			types[h.Type][i.Name] = true
		}
	}
	for name, ac := range cfg.Agents {
		if types[ac.Type] == nil {
			types[ac.Type] = map[string]bool{}
		}
		types[ac.Type][name] = false
	}
	var out []UsageAgentType
	for typ, names := range types {
		a := UsageAgentType{Type: typ, Supported: typ == "codex", Instances: []UsageAgentInstance{}}
		if a.Supported {
			a.Reason = "仅 App Server；Desktop IPC 暂不支持"
		} else {
			a.Reason = "暂不支持用量统计"
		}
		for name, historical := range names {
			a.Instances = append(a.Instances, UsageAgentInstance{Name: name, Historical: historical})
		}
		sort.Slice(a.Instances, func(i, j int) bool { return a.Instances[i].Name < a.Instances[j].Name })
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Type == out[j].Type {
			return false
		}
		if out[i].Type == "codex" {
			return true
		}
		if out[j].Type == "codex" {
			return false
		}
		return out[i].Type < out[j].Type
	})
	return out
}
