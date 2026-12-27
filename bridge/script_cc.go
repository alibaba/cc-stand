package bridge

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

const MaxScriptCodeBytes = 32 << 10

// scriptRun 非空表示本人已确认。监测没有截止时间，暂停或已有停止结果时不再轮询。
type scriptRun struct {
	Baseline     string `json:"baseline,omitempty"`
	NextBaseline string `json:"next_baseline,omitempty"` // 命中时暂存，只有处理完本次命中并恢复监听才生效。
	AfterHit     bool   `json:"after_hit,omitempty"`     // Stand 恢复后等一个间隔再检查，避免立即重复命中。
	EventID      int64  `json:"event_id,omitempty"`
	Status       string `json:"status,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

func validateScriptCC(c CCRule) error {
	script := c.When.Script
	if script == nil || strings.TrimSpace(script.Code) == "" || len(script.Code) > MaxScriptCodeBytes || strings.ContainsRune(script.Code, 0) {
		return ccInvalid("请提供非空脚本，最长 32 KiB")
	}
	if utf8.RuneCountInString(script.Summary) > 120 || strings.ContainsAny(script.Summary, "\r\n\x00") {
		return ccInvalid("脚本摘要限一行，最多 120 字")
	}
	switch script.Language {
	case "sh", "bash", "python3":
	default:
		return ccInvalid("脚本解释器仅支持 sh、bash、python3")
	}
	if s := c.When.Schedule; s == nil || s.IntervalSeconds < 60 || s.IntervalSeconds > 86400 {
		return ccInvalid("临时脚本检查间隔为 60 到 86400 秒")
	}
	if c.State == CCStateActive && c.ScriptRun == nil {
		return ccInvalid("脚本 CC 需要本人确认")
	}
	return nil
}

func scriptStatus(rule CCRule) string {
	switch {
	case rule.Source.Kind != CCSourceScript:
		return ""
	case rule.ScriptRun == nil:
		return "pending"
	case rule.ScriptRun.Status != "":
		return rule.ScriptRun.Status
	case rule.State != CCStateActive:
		return "paused"
	default:
		return "watching"
	}
}

// 由已保存的状态生成面板和轮次文案，文案不参与事件复核。
func scriptSummary(rule CCRule) string {
	switch scriptStatus(rule) {
	case "pending":
		return "待本人确认"
	case "paused":
		return "已暂停"
	case "succeeded":
		return "监测目标已成功或条件已满足"
	case "failed":
		return "监测目标已失败"
	case "blocked":
		return "检查受阻，" + scriptBlockDetail(rule.ScriptRun.Reason) + "。处理后请在 CC 面板恢复检查"
	case "auth_required":
		return "登录已失效，请在运行 cc-stand 的电脑上重新登录对应工具，再到 CC 面板恢复检查"
	}
	return ""
}

var errScriptChanged = errors.New("脚本 CC 状态已变化，请重新查看后操作")

// 只消费本轮绑定的命中，不能启用草稿、覆盖本人暂停或修改已确认的规则。
func (s *Store) resumeScriptHit(ctx context.Context, turn ProxyTurnContext, source CCRule) (CCRule, error) {
	return s.updateScript(ctx, source.ID, ccVersion(source), func(_ *sql.Tx, rule *CCRule) error {
		item := s.state.Inbox[turn.ItemID]
		if item == nil || item.UserInterrupted || item.Status != StatusProcessing || item.CurrentRevision() != turn.Revision ||
			!item.matchesTimer(*rule) || !rule.allowsRoundActions(item) || !rule.scriptHit() {
			return errScriptChanged
		}
		run := rule.ScriptRun
		rule.ScriptRun = &scriptRun{Baseline: firstNonEmpty(run.NextBaseline, run.Baseline), AfterHit: true}
		return nil
	})
}

func (rule CCRule) scriptHit() bool {
	status := scriptStatus(rule)
	return status == "succeeded" || status == "failed"
}

// 本人可在确认启用或恢复时调整动作边界。确认时绑定本人看到的完整内容，提交检查时丢弃旧结果。
// edit 在 Store 锁和短事务内运行，不能再取 Store 锁或执行外部脚本。
func (s *Store) updateScript(ctx context.Context, id, version string, edit func(*sql.Tx, *CCRule) error) (CCRule, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return CCRule{}, err
	}
	defer unlock()
	tx, err := db.beginTx()
	if err != nil {
		return CCRule{}, err
	}
	defer tx.Rollback()
	rule, found, err := getCCTx(tx, id)
	if err != nil {
		return CCRule{}, err
	}
	if !found || rule.Source.Kind != CCSourceScript || ccVersion(rule) != version {
		return CCRule{}, errScriptChanged
	}
	if err := edit(tx, &rule); err != nil {
		return CCRule{}, err
	}
	rule.UpdatedAt = max(time.Now().UnixMilli(), rule.UpdatedAt+1)
	data, err := encodeStoredCC(rule)
	if err != nil {
		return CCRule{}, err
	}
	if _, err = tx.Exec("UPDATE cc SET state=?, updated_at=?, data=? WHERE id=?", rule.State, rule.UpdatedAt, string(data), id); err != nil {
		return CCRule{}, err
	}
	if err := ctx.Err(); err != nil {
		return CCRule{}, err
	}
	return rule, tx.Commit()
}
