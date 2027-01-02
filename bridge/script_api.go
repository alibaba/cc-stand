package bridge

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
)

// 批量接口不给源码。查看源码和启用本机脚本都要求本人凭据或本机同源控制台，
// 即使没有活跃轮次，也不能将匿名请求视为确认。
func (s *Server) scriptOwner(r *http.Request) error {
	if err := s.checkManagement(r, checkpoint.OpScriptManage); err != nil {
		return err
	}
	f := requestFacts{server: s, request: r}
	// 通用同源判断允许 external_url 和反向代理。本机脚本只接受直连回环控制台。
	origin := r.Header.Get("Origin")
	local := isLoopbackBindAddr(r.RemoteAddr) && isLoopbackBindAddr(r.Host) && r.Header.Get("X-Forwarded-Host") == "" &&
		r.Header.Get("X-Forwarded-For") == "" && r.Header.Get("Forwarded") == "" &&
		(origin == "" || strings.EqualFold(hostOf(origin), r.Host)) && f.SameOriginConsole()
	if f.OwnerCredential() || local {
		return nil
	}
	return httpError{status: http.StatusForbidden, msg: "请在本机控制台查看并确认脚本"}
}

func (s *Server) controlScript(r *http.Request, id string) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	if err := s.scriptOwner(r); err != nil {
		return nil, err
	}
	var req struct {
		Action   string      `json:"action"`
		Boundary *CCBoundary `json:"boundary"`
		Version  string      `json:"binding_version"`
	}
	if decodeStrictInternalJSON(r, &req) != nil || req.Version == "" {
		return nil, ccAPIError(ccInvalid("请先查看脚本内容"))
	}
	if req.Action == "test" && req.Boundary == nil {
		return s.engine.testScriptCC(r.Context(), id, req.Version)
	}
	if req.Action == "check" && req.Boundary == nil {
		rule, found, err := s.engine.store.GetCC(id)
		if err != nil {
			return nil, err
		}
		if !found || ccVersion(rule) != req.Version || scriptStatus(rule) != "watching" {
			return nil, httpError{status: http.StatusConflict, msg: errScriptChanged.Error()}
		}
		choice := s.engine.consoleCCChoice(rule)
		h := s.engine.heartbeat.Load()
		if choice.Unavailable || h == nil || !h.CheckNow(CCSourceTimer, id, req.Version) {
			return nil, httpError{status: http.StatusConflict, msg: "正在检查或监听已停用，请稍后刷新"}
		}
		return s.engine.consoleCCChoice(rule), nil
	}
	rule, err := s.engine.store.updateScript(r.Context(), id, req.Version, func(_ *sql.Tx, c *CCRule) error {
		state := scriptStatus(*c)
		switch {
		case req.Action == "pause" && state == "watching" && req.Boundary == nil:
			c.State = CCStatePaused
		case req.Action == "enable" && state == "pending",
			req.Action == "resume" && (state == "paused" || state == "blocked" || state == "auth_required"):
			if b := req.Boundary; b != nil {
				if err := validateCCBoundary(b.AllowedActions, b.SendPolicy); err != nil {
					return err
				}
				c.Boundary = b
			}
			run := &scriptRun{}
			if c.ScriptRun != nil {
				run.Baseline = c.ScriptRun.Baseline
			}
			c.State, c.ScriptRun = CCStateActive, run
		default:
			return ccInvalid("该脚本当前不支持此操作")
		}
		return nil
	})
	if errors.Is(err, errScriptChanged) {
		return nil, httpError{status: http.StatusConflict, msg: err.Error()}
	}
	if err != nil {
		return nil, ccAPIError(err)
	}
	if source := s.engine.timerCCs.Load(); source != nil {
		source.diagnostics.Delete(id)
	}
	s.engine.timerChanged(rule.ID)
	return s.engine.consoleCCChoice(rule), nil
}

// 只运行本人查看的版本。试运行不提交结果，仅将脱敏诊断返回给本人。
func (e *Engine) testScriptCC(ctx context.Context, id, version string) (any, error) {
	h := e.heartbeat.Load()
	if h == nil {
		return nil, httpError{status: http.StatusServiceUnavailable, msg: "请先启动后台服务"}
	}
	release, err := h.Acquire(ctx, triggerGroupScript)
	if err != nil {
		return nil, err
	}
	defer release()
	rule, found, err := e.store.GetCC(id)
	if err != nil {
		return nil, err
	}
	if !found || ccVersion(rule) != version {
		return nil, httpError{status: http.StatusConflict, msg: errScriptChanged.Error()}
	}
	switch scriptStatus(rule) {
	case "pending", "paused", "auth_required", "blocked":
	default:
		return nil, ccAPIError(ccInvalid("仅待确认、已暂停或检查受阻的脚本可试运行"))
	}
	var baseline string
	if rule.ScriptRun != nil {
		baseline = rule.ScriptRun.Baseline
	}
	start := time.Now()
	result, err := runScriptCheck(ctx, *rule.When.Script, baseline)
	if err != nil {
		return nil, err
	}
	detail := "检查成功，暂未命中"
	switch result.Status {
	case "succeeded":
		detail = "已命中，目标成功或条件已满足"
	case "failed":
		detail = "已命中，监测目标已失败"
	case "auth_required":
		detail = "请先在本机登录对应工具"
	case "blocked":
		detail = scriptBlockDetail(result.Reason)
	}
	return map[string]any{"status": result.Status, "detail": detail, "elapsed_ms": time.Since(start).Milliseconds(), "diagnostic": result.Diagnostic}, nil
}

func (e *Engine) scriptChoice(c *ccChoice, rule CCRule) {
	script := *rule.When.Script
	script.Code = ""
	c.When.Script = &script
	c.ScriptRun = nil
	c.ScriptStatus = scriptStatus(rule)
	c.ScriptDetail = scriptSummary(rule)
	if c.ScriptStatus == "watching" {
		h := e.heartbeat.Load()
		if h == nil || c.Unavailable {
			return
		}
		st := h.StatusFor(CCSourceTimer, rule.ID)
		if !st.NextDue.IsZero() {
			c.NextAt = &st.NextDue
		}
		switch {
		case st.Failures > 0:
			c.ScriptFailures = st.Failures
			// 只展示脚本检查的固定原因，不透传底层存储错误或脚本输出。
			switch st.LastError {
			case scriptBlockDetail("unavailable"), scriptBlockDetail("timeout"):
				c.ScriptDetail = st.LastError
			default:
				c.ScriptDetail = "检查暂时失败"
			}
		case !st.StartedAt.IsZero():
			c.ScriptDetail = "正在检查"
		case !st.LastSuccess.IsZero():
			c.ScriptDetail = "最近检查 " + st.LastSuccess.Local().Format("01-02 15:04:05")
		}
	} else if run := rule.ScriptRun; run != nil && run.EventID > 0 {
		item := e.store.ItemForEvent(run.EventID)
		if item != nil && (item.Status == StatusFailed || item.Status == StatusIgnored) {
			c.ScriptDetail += " · 未完成汇报"
		} else if item == nil {
			// 轮次可能已归档。仅有明确失败或跳过记录时才断言未送达。
			if ev, found, err := e.store.EventInbox().Get(run.EventID); err == nil && found && (ev.Error != "" || strings.HasPrefix(ev.Outcome, "skipped:")) {
				c.ScriptDetail += " · 未完成汇报"
			}
		}
	}
}
