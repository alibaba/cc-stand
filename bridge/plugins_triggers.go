package bridge

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
)

// 插件一侧的事件源：日历、待办、脚本各实现一个 TriggerSource，只回答「现在有哪些命中」。
// 什么时候检查、去重、入箱和重试由框架负责，见 trigger_scheduler.go 和 docs/plugin-heartbeat-design.md。

const (
	defaultPluginCheckInterval = time.Minute
	builtinTriggerCheckTimeout = 30 * time.Second

	// afterEventGrace：到了「结束后 N 分钟」之后，多久之内还算命中。
	afterEventGrace = 2 * time.Hour
	// overdueMaxAge：逾期超过这么久的待办不再算命中，长时间停机后不为积压的待办各开一轮。
	overdueMaxAge = 24 * time.Hour
	// calendarEventSpan 是往前查日程时为日程本身时长留的余量。
	calendarEventSpan = 4 * time.Hour
)

// newPluginTriggerBinder 返回插件触发器的检查方式：官方日历、待办按插件合成一次检查，
// 其余声明了 command 的按脚本处理，每条 CC 各查各的。
func newPluginTriggerBinder(e *Engine, pm *PluginManager) BindTrigger {
	calendar := &calendarTriggerSource{list: func(ctx context.Context, start, end string) ([]platformapi.CalendarEvent, error) {
		return e.ListCalendarEvents(ctx, "", start, end, 100)
	}}
	todos := &todoTriggerSource{list: func(ctx context.Context) ([]platformapi.TodoTask, error) {
		undone := false
		return e.ListTodos(ctx, "", &undone, 1, 100)
	}}
	return func(manifest PluginManifest, trigger PluginTrigger) (TriggerBinding, bool) {
		binding := TriggerBinding{Interval: defaultPluginCheckInterval, Timeout: builtinTriggerCheckTimeout}
		if sec := manifest.Runtime.IntervalSec; sec > 0 {
			binding.Interval = time.Duration(sec) * time.Second
		}
		switch manifest.ID + ":" + trigger.ID {
		case "calendar:before_event", "calendar:after_event":
			binding.Source = calendar
		case "todos:due_soon", "todos:overdue":
			binding.Source = todos
		default:
			if len(trigger.Command) == 0 {
				return TriggerBinding{}, false
			}
			binding.Source = &scriptTriggerSource{plugins: pm, command: trigger.Command}
			binding.PerCC, binding.Group = true, triggerGroupScript
			binding.Timeout = pluginScriptTimeout(trigger.TimeoutSec, manifest.Runtime.TimeoutSec)
		}
		return binding, true
	}
}

// calendarTriggerSource 查一次日程，回答所有日历 CC。
type calendarTriggerSource struct {
	list func(ctx context.Context, start, end string) ([]platformapi.CalendarEvent, error)
}

func (s *calendarTriggerSource) Check(ctx context.Context, now time.Time, watches []TriggerWatch) ([]TriggerHit, error) {
	start, end := now.Add(-calendarLookback(watches)), now.Add(25*time.Hour)
	events, err := s.list(ctx, start.Format(time.RFC3339), end.Format(time.RFC3339))
	if err != nil {
		return nil, builtinCheckError(ctx, "读取日程失败", err)
	}
	var hits []TriggerHit
	for _, w := range watches {
		keywords := extractStringListParam(w.Params, "title_keywords")
		for _, ev := range events {
			if ev.IsAllDay || !matchesAnyKeyword(ev.Title, keywords) {
				continue
			}
			var at time.Time // 日程的开始或结束时间；改期后它跟着变，会重新触发
			var state string
			switch w.TriggerID {
			case "before_event":
				at, err = time.Parse(time.RFC3339, ev.Start)
				lead := time.Duration(extractIntParam(w.Params, "lead_minutes", 30, 5, 1440)) * time.Minute
				if err != nil || at.Before(now) || at.Sub(now) > lead {
					continue
				}
				state = "日程即将开始"
			case "after_event":
				at, err = time.Parse(time.RFC3339, ev.End)
				if err != nil || at.Before(w.CreatedAt) {
					continue
				}
				delay := time.Duration(extractIntParam(w.Params, "delay_minutes", 5, 0, 240)) * time.Minute
				if since := now.Sub(at.Add(delay)); since < 0 || since > afterEventGrace {
					continue
				}
				state = "日程已结束"
			default:
				continue
			}
			hits = append(hits, TriggerHit{
				CCID: w.CCID, EntityID: ev.ID, Occurrence: at.UTC().Format(time.RFC3339), Title: ev.Title,
				Context: fmt.Sprintf("%s（%s ~ %s）：「%s」%s", state, ev.Start, ev.End, ev.Title, formatOptionalDetail("，地点：", ev.Location)),
			})
		}
	}
	return hits, nil
}

// calendarLookback 是这组 CC 查日程时要往前看多久：盖住最大的「结束后」延迟、补触发时间和日程时长。
func calendarLookback(watches []TriggerWatch) time.Duration {
	lookback := 5 * time.Minute
	for _, w := range watches {
		if w.TriggerID == "after_event" {
			delay := time.Duration(extractIntParam(w.Params, "delay_minutes", 5, 0, 240)) * time.Minute
			lookback = max(lookback, delay+afterEventGrace+calendarEventSpan)
		}
	}
	return lookback
}

// todoTriggerSource 查一次未完成的待办，回答所有待办 CC。
type todoTriggerSource struct {
	list func(ctx context.Context) ([]platformapi.TodoTask, error)
}

func (s *todoTriggerSource) Check(ctx context.Context, now time.Time, watches []TriggerWatch) ([]TriggerHit, error) {
	tasks, err := s.list(ctx)
	if err != nil {
		return nil, builtinCheckError(ctx, "读取待办失败", err)
	}
	var hits []TriggerHit
	for _, w := range watches {
		for _, task := range tasks {
			due, err := time.Parse(time.RFC3339, task.DueAt)
			if err != nil || task.Done {
				continue
			}
			var state string
			switch w.TriggerID {
			case "due_soon":
				lead := time.Duration(extractIntParam(w.Params, "lead_minutes", 60, 5, 1440)) * time.Minute
				if due.Before(now) || due.Sub(now) > lead {
					continue
				}
				state = "待办临近截止"
			case "overdue":
				grace := time.Duration(extractIntParam(w.Params, "grace_minutes", 0, 0, 1440)) * time.Minute
				if since := now.Sub(due.Add(grace)); due.Before(w.CreatedAt) || since < 0 || since > overdueMaxAge {
					continue
				}
				state = "待办已超过截止时间且未完成"
			default:
				continue
			}
			hits = append(hits, TriggerHit{
				CCID: w.CCID, EntityID: task.ID, Occurrence: due.UTC().Format(time.RFC3339), Title: task.Title,
				Context: fmt.Sprintf("%s（%s）：「%s」", state, task.DueAt, task.Title),
			})
		}
	}
	return hits, nil
}

// builtinCheckError：超时交给框架说明，其余换成可以给用户看的说明。
// 原始错误带着 dws 的输出，可能有凭据，不写日志；细节在日历、待办页面上能看到。
func builtinCheckError(ctx context.Context, message string, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return &TriggerError{Message: message, Err: err}
}

func extractIntParam(params map[string]any, key string, fallback, minVal, maxVal int) int {
	var n int
	switch raw := params[key].(type) {
	case int:
		n = raw
	case int64:
		n = int(raw)
	case float64:
		n = int(raw)
	default:
		return fallback
	}
	return min(max(n, minVal), maxVal)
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

// ───────────────────────────── daemon 接入 ─────────────────────────────

// startPluginTriggers 开始按时检查插件触发器，返回的函数等它退出。
// 要在 startHeartbeat 之后、持有 daemonMu 时调用，取到的才是这一次运行的内核。
func (s *Server) startPluginTriggers(ctx context.Context) (wait func()) {
	pm := s.pluginManager()
	t := newTriggerScheduler(s.engine, pm, newPluginTriggerBinder(s.engine, pm))
	s.triggers.Store(t)
	done := make(chan struct{})
	go func() { defer close(done); t.Run(ctx) }()
	return func() {
		<-done // 它自己有时限
		s.triggers.CompareAndSwap(t, nil)
	}
}

// refreshPluginTriggers 在 CC 或插件变化后通知重新核对要检查的条目；daemon 没在跑时什么也不做。
func (s *Server) refreshPluginTriggers() {
	if t := s.triggers.Load(); t != nil {
		t.Refresh()
	}
}

// pluginChanged 在插件安装、改动或卸载后调用。
func (s *Server) pluginChanged(id string) {
	s.refreshPluginTriggers()
	s.Broadcast("plugins_changed", map[string]any{"id": id})
}

// handlePluginWatches 返回每条有效的插件 CC 的检查状态；daemon 没在跑时为空。
func (s *Server) handlePluginWatches(r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	watches := []TriggerStatus{}
	if t := s.triggers.Load(); t != nil {
		watches = t.Status()
	}
	return map[string]any{"watches": watches}, nil
}
