package calendar

import (
	"context"
	"fmt"
	"strings"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/plugins/runtime"
)

const (
	// afterEventGrace：到了「结束后 N 分钟」之后，多久之内还算命中。
	afterEventGrace = 2 * time.Hour
	// eventSpan 是往前查日程时为日程本身时长留的余量。
	eventSpan = 4 * time.Hour
)

func triggers(env pluginruntime.EnvFunc) map[string]pluginruntime.TriggerSource {
	source := &triggerSource{list: func(ctx context.Context, start, end string) ([]platformapi.CalendarEvent, error) {
		current := env(ctx)
		if current.Calendar == nil {
			return nil, errUnsupported
		}
		return current.Calendar.ListCalendarEvents(ctx, current.Profile, start, end, 100)
	}}
	return map[string]pluginruntime.TriggerSource{"before_event": source, "after_event": source}
}

// triggerSource 查一次日程，回答所有日历 CC。
type triggerSource struct {
	list func(ctx context.Context, start, end string) ([]platformapi.CalendarEvent, error)
}

func (s *triggerSource) Check(ctx context.Context, now time.Time, watches []pluginruntime.TriggerWatch) ([]pluginruntime.TriggerHit, error) {
	start, end := now.Add(-lookback(watches)), now.Add(25*time.Hour)
	events, err := s.list(ctx, start.Format(time.RFC3339), end.Format(time.RFC3339))
	if err != nil {
		return nil, pluginruntime.CheckFailed(ctx, "读取日程失败", err)
	}
	var hits []pluginruntime.TriggerHit
	for _, w := range watches {
		keywords := pluginruntime.Strings(w.Params, "title_keywords")
		for _, ev := range events {
			if ev.IsAllDay || !matchesAnyKeyword(ev.Title, keywords) {
				continue
			}
			var at time.Time // 日程的开始或结束时间；改期后它跟着变，会重新触发
			var state string
			switch w.TriggerID {
			case "before_event":
				at, err = time.Parse(time.RFC3339, ev.Start)
				lead := time.Duration(min(max(pluginruntime.Int(w.Params, "lead_minutes", 30), 5), 1440)) * time.Minute
				if err != nil || at.Before(now) || at.Sub(now) > lead {
					continue
				}
				state = "日程即将开始"
			case "after_event":
				at, err = time.Parse(time.RFC3339, ev.End)
				if err != nil || at.Before(w.CreatedAt) {
					continue
				}
				if since := now.Sub(at.Add(afterDelay(w))); since < 0 || since > afterEventGrace {
					continue
				}
				state = "日程已结束"
			default:
				continue
			}
			location := ""
			if v := strings.TrimSpace(ev.Location); v != "" {
				location = "，地点：" + v
			}
			hits = append(hits, pluginruntime.TriggerHit{
				CCID: w.CCID, EntityID: ev.ID, Occurrence: at.UTC().Format(time.RFC3339), Title: ev.Title,
				Context: fmt.Sprintf("%s（%s ~ %s）：「%s」%s", state, ev.Start, ev.End, ev.Title, location),
			})
		}
	}
	return hits, nil
}

func afterDelay(w pluginruntime.TriggerWatch) time.Duration {
	return time.Duration(min(max(pluginruntime.Int(w.Params, "delay_minutes", 5), 0), 240)) * time.Minute
}

// lookback 是这组 CC 查日程时要往前看多久：盖住最大的「结束后」延迟、补触发时间和日程时长。
func lookback(watches []pluginruntime.TriggerWatch) time.Duration {
	out := 5 * time.Minute
	for _, w := range watches {
		if w.TriggerID == "after_event" {
			out = max(out, afterDelay(w)+afterEventGrace+eventSpan)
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
