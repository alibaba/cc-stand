package bridge

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/heartbeat"
	"github.com/robfig/cron/v3"
)

// ccTimerPlan 不记录消费状态。调度器、预览和事件重放可以重复计算同一计划点。
type ccTimerPlan struct {
	at       time.Time
	interval time.Duration
	calendar cron.Schedule
	spec     string
}

func (p ccTimerPlan) String() string { return p.spec }

func (p ccTimerPlan) Next(after time.Time) time.Time {
	if p.calendar != nil {
		return p.calendar.Next(after.In(time.Local))
	}
	if p.interval > 0 {
		// 以创建时刻对齐，读取预览和重启不会推迟下次触发，也能用同一算法复核 due。
		elapsed := max(0, after.Sub(p.at)).Truncate(p.interval)
		return heartbeat.Every(p.interval).Next(p.at.Add(elapsed))
	}
	if p.at.After(after) {
		return p.at
	}
	return time.Time{}
}

func validTimerChoice(at, cron string, seconds int64) bool {
	if seconds != 0 {
		return at == "" && cron == "" && seconds > 0 && seconds <= math.MaxInt64/int64(time.Second)
	}
	return (at != "") != (cron != "")
}

// 过期的 Once 也能解析。新建和改期时另行检查未来时间。
func timerSchedule(rule CCRule) (heartbeat.Schedule, error) {
	s := rule.When.Schedule
	if s == nil || !validTimerChoice(s.OnceAt, s.CronExpr, s.IntervalSeconds) {
		return nil, ccInvalid("when.schedule 请填写 once_at、cron_expr 或 interval_seconds（正整数秒），三选一")
	}
	if s.IntervalSeconds > 0 {
		d := time.Duration(s.IntervalSeconds) * time.Second
		// 脚本启用即检查，下一次从本次检查结束开始计算，不受草案创建时刻干扰。
		if rule.Source.Kind == CCSourceScript || rule.CreatedAt == 0 {
			return heartbeat.Every(d), nil // 新建预览尚无创建时间，从当前时刻起算。
		}
		return ccTimerPlan{at: time.UnixMilli(rule.CreatedAt), interval: d,
			spec: fmt.Sprintf("interval:%d:%d", rule.CreatedAt, s.IntervalSeconds)}, nil
	}
	if s.OnceAt != "" {
		at, err := time.Parse(time.RFC3339, s.OnceAt)
		if err != nil || at.IsZero() {
			return nil, ccInvalid("once_at 需要带时区的 RFC3339 时间")
		}
		return ccTimerPlan{at: at, spec: "once:" + at.UTC().Format(time.RFC3339Nano)}, nil
	}
	fields := strings.Fields(s.CronExpr)
	if len(fields) != 5 || strings.HasPrefix(fields[0], "@") || strings.Contains(fields[0], "=") {
		return nil, ccInvalid("cron_expr 需要标准五字段表达式")
	}
	expr := strings.Join(fields, " ")
	calendar, err := cron.ParseStandard(expr)
	if err != nil {
		return nil, ccInvalid("cron_expr 无效，请检查分、时、日、月和星期")
	}
	return ccTimerPlan{calendar: calendar, spec: "cron:" + expr}, nil
}

func validateTimerCC(c CCRule) error {
	if c.Takeover {
		return ccInvalid("定时 CC 不能接管对话")
	}
	if strings.TrimSpace(c.Prompt) == "" || len(c.Prompt) > maxSchedulePromptBytes {
		return ccInvalid("定时 CC 的要求不能为空，最长 %d 字节", maxSchedulePromptBytes)
	}
	other := c.When
	other.Schedule = nil
	if c.Source.Kind == CCSourceScript {
		if err := validateScriptCC(c); err != nil {
			return err
		}
		other.Script = nil
	}
	if !other.IsZero() {
		return ccInvalid("定时 CC 的 when 只能包含 schedule")
	}
	_, err := timerSchedule(c)
	return err
}
