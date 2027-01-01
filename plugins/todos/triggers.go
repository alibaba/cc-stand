package todos

import (
	"context"
	"fmt"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/plugins/runtime"
)

// overdueMaxAge：逾期超过这么久的待办不再算命中，长时间停机后不为积压的待办各开一轮。
const overdueMaxAge = 24 * time.Hour

func triggers(env pluginruntime.EnvFunc) map[string]pluginruntime.TriggerSource {
	source := &triggerSource{list: func(ctx context.Context) ([]platformapi.TodoTask, error) {
		current := env(ctx)
		if current.Tasks == nil {
			return nil, errUnsupported
		}
		undone := false
		return current.Tasks.ListTodos(ctx, current.Profile, &undone, 1, 100)
	}}
	return map[string]pluginruntime.TriggerSource{"due_soon": source, "overdue": source}
}

// triggerSource 查一次未完成的待办，回答所有待办 CC。
type triggerSource struct {
	list func(ctx context.Context) ([]platformapi.TodoTask, error)
}

func (s *triggerSource) Check(ctx context.Context, now time.Time, watches []pluginruntime.TriggerWatch) ([]pluginruntime.TriggerHit, error) {
	tasks, err := s.list(ctx)
	if err != nil {
		return nil, pluginruntime.CheckFailed(ctx, "读取待办失败", err)
	}
	var hits []pluginruntime.TriggerHit
	for _, w := range watches {
		for _, task := range tasks {
			due, err := time.Parse(time.RFC3339, task.DueAt)
			if err != nil || task.Done {
				continue
			}
			var state string
			switch w.TriggerID {
			case "due_soon":
				lead := time.Duration(min(max(pluginruntime.Int(w.Params, "lead_minutes", 60), 5), 1440)) * time.Minute
				if due.Before(now) || due.Sub(now) > lead {
					continue
				}
				state = "待办临近截止"
			case "overdue":
				grace := time.Duration(min(max(pluginruntime.Int(w.Params, "grace_minutes", 0), 0), 1440)) * time.Minute
				if since := now.Sub(due.Add(grace)); due.Before(w.CreatedAt) || since < 0 || since > overdueMaxAge {
					continue
				}
				state = "待办已超过截止时间且未完成"
			default:
				continue
			}
			hits = append(hits, pluginruntime.TriggerHit{
				CCID: w.CCID, EntityID: task.ID, Occurrence: due.UTC().Format(time.RFC3339), Title: task.Title,
				Context: fmt.Sprintf("%s（%s）：「%s」", state, task.DueAt, task.Title),
			})
		}
	}
	return hits, nil
}
