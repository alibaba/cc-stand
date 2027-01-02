package bridge

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/dingconfig"
)

// timerSubscriptionLocked 只接受实际群聊或平台单聊，不把通道绑定值或独立对话当成订阅。
// 调用方持有 pollMu。
func (e *Engine) timerSubscriptionLocked(id string) (dingconfig.SubscriptionConfig, bool) {
	if _, chat := standChatScopeStand(id); chat {
		return dingconfig.SubscriptionConfig{}, false
	}
	sub, ok := e.rawSubscriptionLocked(id)
	return sub, ok && sub.ID == id && (sub.Source.Type == "group" || sub.Source.Type == "user")
}

// PutTimerCC 由已校验调用方身份和授权的入口调用，创建或替换一条定时 CC。
// 创建时版本为空，编辑时必须提交读取规则时的版本。
func (e *Engine) PutTimerCC(rule CCRule, version string, now time.Time) (CCRule, error) {
	old, _, err := e.store.GetCC(strings.TrimSpace(rule.ID))
	if err != nil {
		return CCRule{}, err
	}
	if err := e.prepareTimerCC(&rule, old, now); err != nil {
		return CCRule{}, err
	}
	// 从确认对话归属到持久化期间不允许删除或改名，重载前释放读锁。
	e.pollMu.RLock()
	if _, ok := e.timerSubscriptionLocked(rule.Source.Ref); !ok {
		e.pollMu.RUnlock()
		return CCRule{}, ccInvalid("请选择已存在的群聊或平台单聊")
	}
	stored, err := e.store.putCC(rule, now, &version)
	e.pollMu.RUnlock()
	if err != nil {
		return CCRule{}, err
	}
	if old.ID != "" && (old.StandID != stored.StandID || old.Folder != stored.Folder) {
		e.discardCCSession(stored.ID)
	}
	e.timerChanged(stored.ID)
	return stored, nil
}

// 面板和 Stand 共用同一套写入校验。工作区检查在 Store 锁外完成。
func (e *Engine) prepareTimerCC(rule *CCRule, old CCRule, now time.Time) error {
	if !rule.scheduled() {
		return ccInvalid("仅适用于定时 CC")
	}
	if err := normalizeCC(rule); err != nil {
		return err
	}
	ws := e.ccWorkspace()
	if ws == nil {
		return errCCWorkspaceUnavailable
	}
	if err := validateCCWorkspace(ws, *rule); err != nil {
		return err
	}
	// 手动恢复与 daemon 启动补偿不同，不能在恢复时触发已经过期的 Once。
	resumeOnce := old.State == CCStatePaused && rule.State == CCStateActive && rule.When.Schedule.OnceAt != ""
	if resumeOnce || old.When.Schedule == nil || *old.When.Schedule != *rule.When.Schedule {
		_, err := nextTimerDate(*rule, now)
		if resumeOnce && err != nil {
			return ccInvalid("单次任务已过期，请重新选择执行时间后启用")
		}
		return err
	}
	return nil
}

// 调用前须释放轮次和配置锁。
func (e *Engine) timerChanged(id string) {
	e.reloadCCs()
	e.emit("cc_changed", map[string]any{"id": id})
}

func (s *Server) putTimerCC(r *http.Request, rule CCRule, version string) (any, error) {
	// 已通过 putCC 的 cc.write 检查。创建者来自服务端轮次，不能由请求体指定。
	rule.CreatedBy = CCCreatedByUser
	facts := requestFacts{server: s, request: r}
	if facts.TurnCapability() {
		turn, err := s.engine.ResolveProxyTurnContext(facts.identity())
		if err != nil || turn.Capability != facts.capability() {
			return nil, httpError{status: http.StatusForbidden, msg: "当前轮次已失效"}
		}
		item := s.engine.store.ItemSnapshot(turn.ItemID)
		if item == nil || item.StandID == "" {
			return nil, httpError{status: http.StatusForbidden, msg: "无法确认创建定时 CC 的 Stand"}
		}
		rule.CreatedBy = "stand:" + item.StandID
	}
	stored, err := s.engine.PutTimerCC(rule, version, time.Now())
	if err != nil {
		return nil, ccAPIError(err)
	}
	return s.engine.consoleCCChoice(stored), nil
}

func (s *Server) previewTimer(r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	if err := s.checkManagement(r, checkpoint.OpCCWrite); err != nil {
		return nil, err
	}
	var schedule dingconfig.CCSchedule
	if err := json.NewDecoder(r.Body).Decode(&schedule); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "请提供 cron_expr、once_at 或 interval_seconds（正整数秒）"}
	}
	rule := CCRule{When: CCWhen{Schedule: &schedule}}
	if id := r.URL.Query().Get("cc_id"); id != "" && schedule.IntervalSeconds > 0 {
		saved, found, err := s.engine.store.GetCC(id)
		if err != nil {
			return nil, err
		}
		if !found || saved.Source.Kind != CCSourceTimer {
			return nil, ccAPIError(ErrCCNotFound)
		}
		rule.CreatedAt = saved.CreatedAt
	}
	next, err := nextTimerDate(rule, time.Now())
	if err != nil {
		return nil, ccAPIError(err)
	}
	return map[string]time.Time{"next_at": next}, nil
}

func nextTimerDate(rule CCRule, now time.Time) (time.Time, error) {
	plan, err := timerSchedule(rule)
	if err != nil {
		return time.Time{}, err
	}
	next := plan.Next(now)
	if next.IsZero() {
		return time.Time{}, ccInvalid("没有未来的触发时间，请检查计划时间")
	}
	return next, nil
}

func (e *Engine) timerNextAt(rule CCRule, now time.Time) (*time.Time, string) {
	if rule.Source.Kind == CCSourceScript && scriptStatus(rule) != "watching" {
		return nil, scriptSummary(rule)
	}
	if rule.State != CCStateActive {
		return nil, "已暂停"
	}
	e.pollMu.RLock()
	sub, ok := e.timerSubscriptionLocked(rule.Source.Ref)
	enabled := e.cfg != nil && e.cfg.Runtime.ScheduleEnabled
	e.pollMu.RUnlock()
	if !ok || !sub.IsEnabled() {
		return nil, "所属对话已暂停或不存在"
	}
	if !enabled {
		return nil, "定时任务已全局暂停"
	}
	// 展示已保存的新配置，不能使用仍在执行的旧轮次固定的绑定。
	e.ccs.mu.RLock()
	b, found := e.ccs.byCC[rule.ID]
	e.ccs.mu.RUnlock()
	if b.standMissing {
		return nil, "执行 Stand 已删除，请改派或删除"
	}
	if !found || b.broken != "" {
		return nil, "定时 CC 不可用"
	}
	// 脚本按上一次检查结束时间排期，实际时间由 scriptChoice 读取。
	if rule.Source.Kind == CCSourceScript {
		return nil, ""
	}
	next, err := nextTimerDate(rule, now)
	if err != nil {
		return nil, "已结束"
	}
	return &next, ""
}
