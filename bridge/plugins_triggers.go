package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
)

// PluginTriggerMatch 表示一次由插件触发源对账命中的待派发事件。
// 去重键包含 occurrence_time：日程改期后时间点改变，旧计划自动失效、新时间窗口重新触发。
type PluginTriggerMatch struct {
	DedupKey       string
	CC             CCRule
	PluginID       string
	TriggerID      string
	EntityID       string
	EntityTitle    string
	OccurrenceTime string
	PromptContext  string
}

type PluginTriggerDependencies struct {
	ListTodos          func(ctx context.Context) ([]platformapi.TodoTask, error)
	ListCalendarEvents func(ctx context.Context, start, end string) ([]platformapi.CalendarEvent, error)
}

// PluginWatch 表示 CC 引擎向插件登记的一条有效监听规格（对应 4.0 处理链里的「登记 Watch」）。
// 每次对账和自省都从当前启用中的插件 CC 与已授权插件清单解析得到，确保插件停用、待重审或
// Stand 移出白名单时自动撤销监听而不删用户的 CC 配置。
type PluginWatch struct {
	CCID        string         `json:"cc_id"`
	StandID     string         `json:"stand_id"`
	PluginID    string         `json:"plugin_id"`
	TriggerID   string         `json:"trigger_id"`
	RuntimeKind string         `json:"runtime_kind"`
	Params      map[string]any `json:"params,omitempty"`
	cc          CCRule
	manifest    PluginManifest
	trigger     PluginTrigger
}

// ResolveActivePluginWatches 扫描当前处于 active 的插件 CC，过滤出插件已激活且已授权的监听列表。
func ResolveActivePluginWatches(store *Store, pm *PluginManager) ([]PluginWatch, error) {
	if store == nil || pm == nil {
		return nil, nil
	}
	rules, err := store.ListCC(CCFilter{SourceKind: CCSourcePlugin})
	if err != nil {
		return nil, err
	}
	watches := make([]PluginWatch, 0, len(rules))
	for _, rule := range rules {
		if rule.State != CCStateActive {
			continue
		}
		parts := strings.SplitN(rule.Source.Ref, ":", 2)
		if len(parts) != 2 {
			continue
		}
		pluginID, triggerID := parts[0], parts[1]
		manifest, _, trig, err := pm.AuthorizeTrigger(pluginID, triggerID, rule.StandID)
		if err != nil {
			// 插件停用、待重审或 Stand 不在白名单时静默跳过，不删用户 CC
			continue
		}
		runtimeKind := strings.ToLower(strings.TrimSpace(manifest.Runtime.Kind))
		if runtimeKind == "" {
			runtimeKind = "builtin"
		}
		watches = append(watches, PluginWatch{
			CCID:        rule.ID,
			StandID:     rule.StandID,
			PluginID:    pluginID,
			TriggerID:   triggerID,
			RuntimeKind: runtimeKind,
			Params:      rule.When.PluginParams,
			cc:          rule,
			manifest:    manifest,
			trigger:     trig,
		})
	}
	return watches, nil
}

func (s *Server) handlePluginWatches(_ *http.Request) (any, error) {
	if s.engine == nil || s.engine.Store() == nil {
		return map[string]any{"watches": []PluginWatch{}}, nil
	}
	watches, err := ResolveActivePluginWatches(s.engine.Store(), s.pluginManager())
	if err != nil {
		return nil, httpError{status: http.StatusInternalServerError, msg: err.Error()}
	}
	return map[string]any{"watches": watches}, nil
}

const (
	// afterEventGrace：到了「结束后 N 分钟」之后，多久之内还补触发。
	afterEventGrace = 2 * time.Hour
	// overdueMaxAge：逾期超过这么久的待办不再触发。
	overdueMaxAge = 24 * time.Hour
	// calendarEventSpan 是查询窗口为日程本身时长留的余量。
	calendarEventSpan = 4 * time.Hour
)

// calendarLookback 是这组 Watch 查日程时要往前看多久：盖住最大的「结束后」延迟、补触发时间和日程时长。
func calendarLookback(watches []PluginWatch) time.Duration {
	lookback := calendarEventSpan
	for _, w := range watches {
		if w.cc.Source.Ref != "calendar:after_event" {
			continue
		}
		delay := time.Duration(extractIntParam(w.cc.When.PluginParams, "delay_minutes", 5, 0, 240)) * time.Minute
		lookback = max(lookback, delay+afterEventGrace+calendarEventSpan)
	}
	return lookback
}

// matchPluginWatches 检查一组 Watch，返回还没触发过的命中项。这里只读 plugin_trigger_runs：
// 事件写进收件箱之后才记「已触发」（见 dispatchPluginTriggerMatches），中途退出不会丢掉这次触发。
func matchPluginWatches(
	ctx context.Context,
	store *Store,
	pm *PluginManager,
	deps PluginTriggerDependencies,
	watches []PluginWatch,
	now time.Time,
) ([]PluginTriggerMatch, error) {
	var (
		cachedEvents []platformapi.CalendarEvent
		eventsLoaded bool
		cachedTodos  []platformapi.TodoTask
		todosLoaded  bool
		matches      []PluginTriggerMatch
	)

	for _, watch := range watches {
		rule := watch.cc
		pluginID, triggerID := watch.PluginID, watch.TriggerID
		manifest, trig := watch.manifest, watch.trigger

		switch rule.Source.Ref {
		case "calendar:before_event":
			if deps.ListCalendarEvents == nil {
				continue
			}
			if !eventsLoaded {
				windowStart := now.Add(-calendarLookback(watches)).Format(time.RFC3339)
				windowEnd := now.Add(25 * time.Hour).Format(time.RFC3339)
				evs, err := deps.ListCalendarEvents(ctx, windowStart, windowEnd)
				if err != nil {
					return matches, err
				}
				cachedEvents = evs
				eventsLoaded = true
			}
			lead := extractIntParam(rule.When.PluginParams, "lead_minutes", 30, 5, 1440)
			keywords := extractStringListParam(rule.When.PluginParams, "title_keywords")
			for _, ev := range cachedEvents {
				if ev.IsAllDay || strings.TrimSpace(ev.ID) == "" || strings.TrimSpace(ev.Start) == "" {
					continue
				}
				startTime, err := time.Parse(time.RFC3339, ev.Start)
				if err != nil {
					continue
				}
				if !matchesAnyKeyword(ev.Title, keywords) {
					continue
				}
				delta := startTime.Sub(now)
				if delta < 0 || delta > time.Duration(lead)*time.Minute {
					continue
				}
				occ := startTime.UTC().Format(time.RFC3339)
				dedupKey := fmt.Sprintf("%s|calendar:before_event|%s|%s", rule.ID, ev.ID, occ)
				if fired, err := store.HasPluginTriggerFired(dedupKey); err != nil || fired {
					continue
				}
				matches = append(matches, PluginTriggerMatch{
					DedupKey:       dedupKey,
					CC:             rule,
					PluginID:       pluginID,
					TriggerID:      triggerID,
					EntityID:       ev.ID,
					EntityTitle:    ev.Title,
					OccurrenceTime: occ,
					PromptContext: fmt.Sprintf(
						"[插件触发 · 日历 / 日程开始前]\n日程即将开始（%s ~ %s）：「%s」%s",
						ev.Start, ev.End, ev.Title, formatOptionalDetail("，地点：", ev.Location),
					),
				})
			}

		case "calendar:after_event":
			if deps.ListCalendarEvents == nil {
				continue
			}
			if !eventsLoaded {
				windowStart := now.Add(-calendarLookback(watches)).Format(time.RFC3339)
				windowEnd := now.Add(25 * time.Hour).Format(time.RFC3339)
				evs, err := deps.ListCalendarEvents(ctx, windowStart, windowEnd)
				if err != nil {
					return matches, err
				}
				cachedEvents = evs
				eventsLoaded = true
			}
			delay := extractIntParam(rule.When.PluginParams, "delay_minutes", 5, 0, 240)
			keywords := extractStringListParam(rule.When.PluginParams, "title_keywords")
			for _, ev := range cachedEvents {
				if ev.IsAllDay || strings.TrimSpace(ev.ID) == "" || strings.TrimSpace(ev.End) == "" {
					continue
				}
				endTime, err := time.Parse(time.RFC3339, ev.End)
				if err != nil {
					continue
				}
				if !matchesAnyKeyword(ev.Title, keywords) {
					continue
				}
				elapsed := now.Sub(endTime)
				minElapsed := time.Duration(delay) * time.Minute
				// 在结束后 delay ~ delay+2h 窗口内触发一次；若会议改期则 occ 变化自动重算
				if elapsed < minElapsed || elapsed > minElapsed+afterEventGrace {
					continue
				}
				occ := endTime.UTC().Format(time.RFC3339)
				dedupKey := fmt.Sprintf("%s|calendar:after_event|%s|%s", rule.ID, ev.ID, occ)
				if fired, err := store.HasPluginTriggerFired(dedupKey); err != nil || fired {
					continue
				}
				matches = append(matches, PluginTriggerMatch{
					DedupKey:       dedupKey,
					CC:             rule,
					PluginID:       pluginID,
					TriggerID:      triggerID,
					EntityID:       ev.ID,
					EntityTitle:    ev.Title,
					OccurrenceTime: occ,
					PromptContext: fmt.Sprintf(
						"[插件触发 · 日历 / 日程结束后]\n日程已结束（%s ~ %s）：「%s」%s",
						ev.Start, ev.End, ev.Title, formatOptionalDetail("，地点：", ev.Location),
					),
				})
			}

		case "todos:due_soon":
			if deps.ListTodos == nil {
				continue
			}
			if !todosLoaded {
				tasks, err := deps.ListTodos(ctx)
				if err != nil {
					return matches, err
				}
				cachedTodos = tasks
				todosLoaded = true
			}
			lead := extractIntParam(rule.When.PluginParams, "lead_minutes", 60, 5, 1440)
			for _, task := range cachedTodos {
				if task.Done || strings.TrimSpace(task.ID) == "" || strings.TrimSpace(task.DueAt) == "" {
					continue
				}
				dueTime, err := time.Parse(time.RFC3339, task.DueAt)
				if err != nil {
					continue
				}
				delta := dueTime.Sub(now)
				if delta < 0 || delta > time.Duration(lead)*time.Minute {
					continue
				}
				occ := dueTime.UTC().Format(time.RFC3339)
				dedupKey := fmt.Sprintf("%s|todos:due_soon|%s|%s", rule.ID, task.ID, occ)
				if fired, err := store.HasPluginTriggerFired(dedupKey); err != nil || fired {
					continue
				}
				matches = append(matches, PluginTriggerMatch{
					DedupKey:       dedupKey,
					CC:             rule,
					PluginID:       pluginID,
					TriggerID:      triggerID,
					EntityID:       task.ID,
					EntityTitle:    task.Title,
					OccurrenceTime: occ,
					PromptContext:  fmt.Sprintf("[插件触发 · 待办 / 待办快到期时]\n待办临近截止（%s）：「%s」", task.DueAt, task.Title),
				})
			}

		case "todos:overdue":
			if deps.ListTodos == nil {
				continue
			}
			if !todosLoaded {
				tasks, err := deps.ListTodos(ctx)
				if err != nil {
					return matches, err
				}
				cachedTodos = tasks
				todosLoaded = true
			}
			grace := extractIntParam(rule.When.PluginParams, "grace_minutes", 0, 0, 1440)
			for _, task := range cachedTodos {
				if task.Done || strings.TrimSpace(task.ID) == "" || strings.TrimSpace(task.DueAt) == "" {
					continue
				}
				dueTime, err := time.Parse(time.RFC3339, task.DueAt)
				if err != nil {
					continue
				}
				// 只管这条 CC 建立之后才逾期的，且逾期不超过一天：第一次启用或长时间停机后，
				// 不为积压的历史待办各开一轮。
				overdueAt := dueTime.Add(time.Duration(grace) * time.Minute)
				if overdue := now.Sub(overdueAt); overdue < 0 || overdue > overdueMaxAge || overdueAt.UnixMilli() < rule.CreatedAt {
					continue
				}
				occ := dueTime.UTC().Format(time.RFC3339)
				dedupKey := fmt.Sprintf("%s|todos:overdue|%s|%s", rule.ID, task.ID, occ)
				if fired, err := store.HasPluginTriggerFired(dedupKey); err != nil || fired {
					continue
				}
				matches = append(matches, PluginTriggerMatch{
					DedupKey:       dedupKey,
					CC:             rule,
					PluginID:       pluginID,
					TriggerID:      triggerID,
					EntityID:       task.ID,
					EntityTitle:    task.Title,
					OccurrenceTime: occ,
					PromptContext:  fmt.Sprintf("[插件触发 · 待办 / 待办已逾期时]\n待办已超过截止时间（%s）且未完成：「%s」", task.DueAt, task.Title),
				})
			}

		default:
			if len(trig.Command) == 0 {
				continue
			}
			events, err := runCLIPluginTriggerProbe(ctx, pm, manifest, trig, rule, now)
			if err != nil {
				slog.Warn("cli plugin trigger probe failed",
					"plugin", pluginID,
					"trigger", triggerID,
					"cc_id", rule.ID,
					"error", err,
				)
				continue
			}
			for _, ev := range events {
				entityID := strings.TrimSpace(ev.EntityID)
				if entityID == "" {
					continue
				}
				// 脚本没给发生时间时留空：同一个对象只触发一次。用当前时间代替会让每次检查都算新的一次。
				occ := strings.TrimSpace(ev.OccurrenceTime)
				dedupKey := fmt.Sprintf("%s|%s:%s|%s|%s", rule.ID, pluginID, triggerID, entityID, occ)
				if fired, err := store.HasPluginTriggerFired(dedupKey); err != nil || fired {
					continue
				}
				ctxText := strings.TrimSpace(ev.Context)
				if ctxText == "" {
					ctxText = firstNonEmpty(strings.TrimSpace(ev.Title), entityID)
				}
				matches = append(matches, PluginTriggerMatch{
					DedupKey:       dedupKey,
					CC:             rule,
					PluginID:       pluginID,
					TriggerID:      triggerID,
					EntityID:       entityID,
					EntityTitle:    firstNonEmpty(strings.TrimSpace(ev.Title), entityID),
					OccurrenceTime: occ,
					PromptContext:  fmt.Sprintf("[插件触发 · %s / %s]\n%s", firstNonEmpty(manifest.Name, pluginID), firstNonEmpty(trig.Name, triggerID), ctxText),
				})
			}
		}
	}

	return matches, nil
}

func extractIntParam(params map[string]any, key string, fallback, minVal, maxVal int) int {
	if params == nil {
		return fallback
	}
	v, ok := params[key]
	if !ok || v == nil {
		return fallback
	}
	var n int
	switch raw := v.(type) {
	case int:
		n = raw
	case int64:
		n = int(raw)
	case float64:
		n = int(raw)
	default:
		return fallback
	}
	if n < minVal {
		return minVal
	}
	if n > maxVal {
		return maxVal
	}
	return n
}

func extractStringListParam(params map[string]any, key string) []string {
	if params == nil {
		return nil
	}
	v, ok := params[key]
	if !ok || v == nil {
		return nil
	}
	var out []string
	switch raw := v.(type) {
	case []string:
		out = raw
	case []any:
		for _, item := range raw {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
	case string:
		for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '，' || r == '、' }) {
			if s := strings.TrimSpace(part); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func matchesAnyKeyword(text string, keywords []string) bool {
	if len(keywords) == 0 {
		return true
	}
	lower := strings.ToLower(text)
	for _, kw := range keywords {
		if kw != "" && strings.Contains(lower, strings.ToLower(kw)) {
			return true
		}
	}
	return false
}

func formatOptionalDetail(prefix, value string) string {
	v := strings.TrimSpace(value)
	if v == "" {
		return ""
	}
	return prefix + v
}

// validatePluginWhenParams 按触发器声明的 when_schema 校验 CC 的 plugin_params。
func validatePluginWhenParams(schema map[string]PluginWhenField, params map[string]any) error {
	if len(params) == 0 {
		return nil
	}
	for k, v := range params {
		if len(schema) == 0 {
			continue
		}
		field, ok := schema[k]
		if !ok {
			return fmt.Errorf("plugin_params has unknown key %q", k)
		}
		switch field.Type {
		case "integer":
			var n int
			switch raw := v.(type) {
			case int:
				n = raw
			case int64:
				n = int(raw)
			case float64:
				n = int(raw)
			default:
				return fmt.Errorf("plugin_params.%s must be integer", k)
			}
			if field.Min != nil && n < *field.Min {
				return fmt.Errorf("plugin_params.%s must be >= %d", k, *field.Min)
			}
			if field.Max != nil && n > *field.Max {
				return fmt.Errorf("plugin_params.%s must be <= %d", k, *field.Max)
			}
		case "string":
			if _, ok := v.(string); !ok {
				return fmt.Errorf("plugin_params.%s must be string", k)
			}
		case "boolean":
			if _, ok := v.(bool); !ok {
				return fmt.Errorf("plugin_params.%s must be boolean", k)
			}
		case "string_list":
			switch v.(type) {
			case []string, []any, string:
			default:
				return fmt.Errorf("plugin_params.%s must be string list", k)
			}
		}
	}
	return nil
}

// checkPluginWatches 检查一组 Watch，并将命中的触发事件投递给对应 Stand。由 pluginTriggerRunner 调度。
func (s *Server) checkPluginWatches(ctx context.Context, watches []PluginWatch, now time.Time) {
	deps := PluginTriggerDependencies{
		ListTodos: func(c context.Context) ([]platformapi.TodoTask, error) {
			undone := false
			return s.engine.ListTodos(c, "", &undone, 1, 100)
		},
		ListCalendarEvents: func(c context.Context, start, end string) ([]platformapi.CalendarEvent, error) {
			return s.engine.ListCalendarEvents(c, "", start, end, 100)
		},
	}
	matches, err := matchPluginWatches(ctx, s.engine.Store(), s.pluginManager(), deps, watches, now)
	if err != nil {
		slog.Warn("check plugin triggers failed", "check", pluginCheckKey(watches[0]), "error", err)
	}
	s.dispatchPluginTriggerMatches(ctx, matches)
}

// dispatchPluginTriggerMatches 把命中的触发逐条提交事件收件箱（plugin/proactive，见 events.go），
// 由派发器在对应 Stand 的对话范围上开主动发起轮次；先落库再交付，同一个去重键只开一轮。
// 收件箱接收之后才记「已触发」；没收下的（例如状态库暂时写不进）留到下次检查重试。
func (s *Server) dispatchPluginTriggerMatches(ctx context.Context, matches []PluginTriggerMatch) {
	for _, m := range matches {
		prompt := m.PromptContext
		if instr := strings.TrimSpace(m.CC.Prompt); instr != "" {
			prompt = fmt.Sprintf("%s\n\n触发要求：%s", prompt, instr)
		}
		_, err := s.engine.submitPluginTrigger(ctx, m, prompt)
		alreadySubmitted := errors.Is(err, errProactiveAlreadySubmitted)
		if err != nil && !alreadySubmitted {
			slog.Warn("dispatch plugin trigger to stand failed",
				"cc_id", m.CC.ID,
				"stand_id", m.CC.StandID,
				"plugin", m.PluginID,
				"trigger", m.TriggerID,
				"error", err,
			)
			continue
		}
		if _, err := s.engine.Store().MarkPluginTriggerFired(m.DedupKey, m.CC.ID, m.PluginID, m.TriggerID, m.EntityID, m.OccurrenceTime, time.Now()); err != nil {
			// 没记上时，下次检查会再提交一次，由收件箱的去重键挡住。
			slog.Warn("record plugin trigger run failed", "cc_id", m.CC.ID, "plugin", m.PluginID, "trigger", m.TriggerID, "error", err)
		}
		if alreadySubmitted {
			continue
		}
		slog.Info("dispatched plugin trigger to stand",
			"cc_id", m.CC.ID,
			"stand_id", m.CC.StandID,
			"plugin", m.PluginID,
			"trigger", m.TriggerID,
		)
	}
}
