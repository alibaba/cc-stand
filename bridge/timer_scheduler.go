package bridge

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alibaba/cc-stand/bridge/heartbeat"
)

// 变更通知可能来自配置锁、CC 加载锁内。只合并通知，由本次 daemon 的协程
// 串行读取最新快照。所有到期（包括过期 Once）都由共享内核在锁外交付。
type timerCCSource struct {
	ctx     context.Context
	changed chan struct{}
	// 仅本次 daemon 有效，每条脚本只留最近一次脱敏诊断，按版本核对后仅向本人展示。
	diagnostics sync.Map // CC ID -> scriptDiagnostic
}

func (e *Engine) syncTimerCCs() {
	if source := e.timerCCs.Load(); source != nil {
		select {
		case source.changed <- struct{}{}:
		default:
		}
	}
}

func (e *Engine) startTimerCCs(ctx context.Context) {
	h := e.heartbeat.Load()
	if h == nil || ctx.Err() != nil {
		return
	}
	source := &timerCCSource{ctx: ctx, changed: make(chan struct{}, 1)}
	e.timerCCs.Store(source)
	go func() {
		defer e.timerCCs.CompareAndSwap(source, nil)
		for ctx.Err() == nil {
			entries := e.timerCCEntries(time.Now())
			if ctx.Err() != nil {
				return
			}
			h.Sync(CCSourceTimer, entries)
			select {
			case <-ctx.Done():
				return
			case <-source.changed:
			}
		}
	}()
}

// 改期时 Sync 不执行 RunAtStart，首次检查提前返回后也可能恰好跨过到期点。
// 仅登记用的 Once 在尚未交付时再给一个检查机会，预览和匹配仍用纯时间规则。
type timerOnceSchedule struct {
	heartbeat.Schedule
	fired atomic.Bool
}

func (s *timerOnceSchedule) Next(after time.Time) time.Time {
	if s.fired.Load() {
		return time.Time{}
	}
	if next := s.Schedule.Next(after); !next.IsZero() {
		return next
	}
	return after.Add(time.Nanosecond)
}

func (e *Engine) timerCCEntries(now time.Time) []heartbeat.Entry {
	var entries []heartbeat.Entry
	for _, rule := range e.activeTimerCCs() {
		schedule, err := timerSchedule(rule)
		if err != nil {
			slog.Warn("timer: invalid schedule", "cc", rule.ID, "error", err)
			continue
		}
		if rule.Source.Kind == CCSourceScript {
			entries = append(entries, e.scriptEntry(rule, schedule))
			continue
		}
		entry := heartbeat.Entry{Key: rule.ID, Schedule: schedule}
		entry.Run = func(ctx context.Context, due time.Time) error {
			return e.submitTimerEvent(ctx, rule, due)
		}
		if rule.When.Schedule.OnceAt != "" {
			at := schedule.Next(time.Time{})
			if now.Sub(at) > eventRetention {
				// 终态事件可能已被清理，不能再推断这次没执行过。
				continue
			}
			plan := &timerOnceSchedule{Schedule: schedule}
			entry.Schedule, entry.RunAtStart = plan, true
			entry.Run = func(ctx context.Context, due time.Time) error {
				if due.Before(at) {
					return nil
				}
				plan.fired.Store(true)
				return e.submitTimerEvent(ctx, rule, at)
			}
		}
		entries = append(entries, entry)
	}
	return entries
}

// 不用 pinned，它是执行中轮次的快照，不能用于登记下一次。
func (e *Engine) activeTimerCCs() []CCRule {
	e.pollMu.RLock()
	defer e.pollMu.RUnlock()
	if e.cfg == nil || !e.cfg.Runtime.ScheduleEnabled {
		return nil
	}
	enabled := make(map[string]bool, len(e.cfg.Subscriptions))
	for _, sub := range e.cfg.Subscriptions {
		if sub.Source.Type == "group" || sub.Source.Type == "user" {
			enabled[sub.ID] = sub.IsEnabled()
		}
	}
	e.ccs.mu.RLock()
	defer e.ccs.mu.RUnlock()
	var rules []CCRule
	for _, binding := range e.ccs.byCC {
		rule := binding.rule
		if rule.Source.Kind == CCSourceScript && scriptStatus(rule) != "watching" {
			continue
		}
		if rule.scheduled() && rule.State == CCStateActive &&
			binding.broken == "" && enabled[rule.Source.Ref] {
			rules = append(rules, rule)
		}
	}
	return rules
}
