package bridge

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/alibaba/cc-stand/bridge/eventinbox"
	"github.com/alibaba/cc-stand/bridge/heartbeat"
)

type scriptDiagnostic struct {
	version string
	text    string
}

func (s *timerCCSource) recordDiagnostic(rule CCRule, text string) {
	if s == nil {
		return
	}
	if text == "" {
		s.diagnostics.Delete(rule.ID)
		return
	}
	s.diagnostics.Store(rule.ID, scriptDiagnostic{ccVersion(rule), text})
}

// 复用 timer 的计划点和 #82 的脚本槽。等待名额不占用脚本执行时限。
func (e *Engine) scriptEntry(rule CCRule, schedule heartbeat.Schedule) heartbeat.Entry {
	source := e.timerCCs.Load()
	version := ccVersion(rule)
	return heartbeat.Entry{
		// 本人确认后立即取基准。命中后由 Stand 恢复时遵守原检查间隔。
		Key: rule.ID, Schedule: schedule, Rev: version, RunAtStart: !rule.ScriptRun.AfterHit,
		Group: triggerGroupScript, MaxBackoff: maxTriggerBackoff,
		Run: func(ctx context.Context, due time.Time) error {
			if ctx.Err() != nil || time.Since(due) > eventReplayWindow {
				return nil
			}
			// 等脚本槽时用户可能已暂停。Rev 只控制降频，执行前仍要重读规则。
			current, found, err := e.store.GetCC(rule.ID)
			if err != nil {
				return err
			}
			if !found || scriptStatus(current) != "watching" || ccVersion(current) != version {
				return nil
			}
			if _, ok := e.timerSubscription(rule.Source.Ref); !ok {
				return nil
			}
			result, err := runScriptCheck(ctx, *current.When.Script, current.ScriptRun.Baseline)
			if err != nil {
				return err
			}
			// 临时故障由同一条心跳退避重试，保留基准，不写停止结果或唤醒事件。
			if result.Status == "blocked" && (result.Reason == "unavailable" || result.Reason == "timeout") {
				source.recordDiagnostic(current, result.Diagnostic)
				return errors.New(scriptBlockDetail(result.Reason))
			}
			if result.Status == "waiting" && result.Baseline == "" {
				source.recordDiagnostic(current, "")
				return nil
			}
			// 检查在锁外运行。写入前复核对话和定时总开关，避免暂停期间消耗唯一一次命中。
			e.pollMu.RLock()
			if _, reason := e.timerEligibilityLocked(current.Source.Ref); reason != "" {
				e.pollMu.RUnlock()
				return nil
			}
			stored, err := e.store.acceptScriptResult(ctx, current, due, result)
			e.pollMu.RUnlock()
			if errors.Is(err, errScriptChanged) {
				return nil
			}
			if err != nil {
				return err
			}

			source.recordDiagnostic(stored, result.Diagnostic)
			e.timerChanged(rule.ID)
			if stored.ScriptRun.EventID == 0 {
				return nil
			}
			// Sync 会撤销已停止的条目，派发仍由原 daemon 的生命周期管理。
			if source != nil {
				ctx = source.ctx
			}
			_, err = e.eventDispatcher().DispatchStored(ctx, stored.ScriptRun.EventID)
			return err
		},
	}
}

// 首次基准或唯一停止结果才写库。停止记录与唤醒事件一起提交。
func (s *Store) acceptScriptResult(ctx context.Context, rule CCRule, due time.Time, result scriptCheckResult) (CCRule, error) {
	inbox := s.EventInbox()
	return s.updateScript(ctx, rule.ID, ccVersion(rule), func(tx *sql.Tx, c *CCRule) error {
		if scriptStatus(*c) != "watching" {
			return errScriptChanged
		}
		run := c.ScriptRun
		if result.Status == "waiting" {
			if run.Baseline != "" || result.Baseline == "" {
				return errScriptChanged
			}
			run.Baseline = result.Baseline
			return nil
		}
		run.Status, run.Reason = result.Status, result.Reason
		if c.scriptHit() {
			run.NextBaseline = result.Baseline
		}
		ev, err := timerEvent(*c, due, result.Message)
		if err != nil {
			return err
		}
		stored, created, err := inbox.PutTx(context.WithoutCancel(ctx), tx, ev, eventinbox.PutOnce)
		if err != nil {
			return err
		}
		if !created {
			return errScriptChanged
		}
		run.EventID = stored.ID
		return nil
	})
}
