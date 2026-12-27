package bridge

import (
	"os/exec"
	"testing"
	"time"
)

// 模拟唤醒时收到的旧计划点。超过重放窗口只跳过这次检查，不能停掉监听。
func TestScriptSleepRecovery(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	for _, delay := range []time.Duration{3 * time.Hour, 7 * time.Hour} {
		t.Run(delay.String(), func(t *testing.T) {
			f, draft := scriptFixture(t, `test "$CC_STAND_BASELINE" = before || exit 1
echo '{"status":"succeeded"}'`)
			rule := scriptAction(t, f, draft, "enable")
			now := time.Now().Round(0)
			due := now.Add(-delay)
			_, err := f.store.acceptScriptResult(t.Context(), rule, due.Add(-time.Minute), scriptCheckResult{Status: "waiting", Baseline: "before"})
			if err != nil {
				t.Fatal(err)
			}
			f.engine.reloadCCs()
			entries := f.engine.timerCCEntries(now)
			if len(entries) != 1 {
				t.Fatal("missing watch after reload")
			}
			entry := entries[0]
			if err := entry.Run(t.Context(), due); err != nil {
				t.Fatal(err)
			}
			if delay == 7*time.Hour {
				current := scriptReload(t, f, rule.ID)
				if scriptStatus(current) != "watching" || current.ScriptRun.Baseline != "before" || len(f.store.ListInbox()) != 0 {
					t.Fatal("expired check consumed the watch or its baseline")
				}
				due = entry.Schedule.Next(now)
				if err := entry.Run(t.Context(), due); err != nil {
					t.Fatal(err)
				}
			}
			saved := scriptReload(t, f, rule.ID)
			item := f.store.ItemForEvent(saved.ScriptRun.EventID)
			if scriptStatus(saved) != "succeeded" || item == nil || item.TimerDueAt == nil || !item.TimerDueAt.Equal(due) {
				t.Fatal("expected one hit with the saved baseline at the valid check")
			}
			f.waitItem(t, item.ID, StatusPendingReply)
			if f.agent.promptCount() != 1 || len(f.engine.timerCCEntries(now)) != 0 || f.dwsSends(t) != 0 {
				t.Fatal("expected one private report and no catch-up loop")
			}
		})
	}
}
