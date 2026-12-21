package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
)

func isPluginActionTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// summarizePluginActionParams 把插件对外写入动作的参数整理成面向本人的简明预览，
// 供「待你处理」卡片在批准前核对操作对象与关键内容。
func summarizePluginActionParams(pluginName, actionTitle, pluginID, actionID string, params map[string]any) string {
	str := func(k string) string {
		if params == nil {
			return ""
		}
		if v, ok := params[k].(string); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}
	switch pluginID + ":" + actionID {
	case "calendar:event_create":
		title := str("title")
		start := str("start")
		end := str("end")
		loc := str("location")
		base := fmt.Sprintf("创建日程「%s」（%s ~ %s）", title, start, end)
		if loc != "" {
			base += "，地点：" + loc
		}
		return truncateRunes(base, 240)
	case "calendar:event_update":
		parts := []string{"修改日程 " + str("id")}
		if t := str("title"); t != "" {
			parts = append(parts, "标题："+t)
		}
		if s := str("start"); s != "" {
			parts = append(parts, "开始："+s)
		}
		if e := str("end"); e != "" {
			parts = append(parts, "结束："+e)
		}
		return truncateRunes(strings.Join(parts, "，"), 240)
	case "calendar:event_delete":
		return truncateRunes("取消日程 "+str("id"), 240)
	case "todos:todo_create":
		base := fmt.Sprintf("新建待办「%s」", str("title"))
		if due := str("due_at"); due != "" {
			base += "，截止：" + due
		}
		return truncateRunes(base, 240)
	case "todos:todo_update":
		parts := []string{"更新待办 " + str("id")}
		if t := str("title"); t != "" {
			parts = append(parts, "标题："+t)
		}
		if d := str("due_at"); d != "" {
			parts = append(parts, "截止："+d)
		}
		return truncateRunes(strings.Join(parts, "，"), 240)
	case "todos:todo_done":
		done := true
		if v, ok := params["done"].(bool); ok {
			done = v
		}
		verb := "标记待办已完成"
		if !done {
			verb = "重新打开待办"
		}
		return truncateRunes(verb+"："+str("id"), 240)
	}

	label := firstNonEmpty(actionTitle, actionID)
	if pluginName != "" {
		label = pluginName + " · " + label
	}
	if len(params) == 0 {
		return label
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		v := strings.TrimSpace(fmt.Sprint(params[k]))
		if v == "" {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s=%s", k, v))
	}
	if len(parts) == 0 {
		return ""
	}
	return truncateRunes(strings.Join(parts, "，"), 240)
}

func (s *Server) handlePluginApprovals(r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	if s.engine == nil || s.engine.Store() == nil {
		return map[string]any{"approvals": []PluginActionApproval{}}, nil
	}
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	list, err := s.engine.Store().ListPluginActionApprovals(status, limit)
	if err != nil {
		return nil, httpError{status: http.StatusInternalServerError, msg: err.Error()}
	}
	return map[string]any{"approvals": list}, nil
}

func (s *Server) handlePluginApprovalAction(r *http.Request, approvalID, verb string) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	if err := s.checkManagement(r, checkpoint.OpPluginActionApprove); err != nil {
		return nil, err
	}
	if s.engine == nil || s.engine.Store() == nil {
		return nil, httpError{status: http.StatusServiceUnavailable, msg: "store unavailable"}
	}
	store := s.engine.Store()
	rec, ok, err := store.GetPluginActionApproval(approvalID)
	if err != nil {
		return nil, httpError{status: http.StatusInternalServerError, msg: err.Error()}
	}
	if !ok {
		return nil, httpError{status: http.StatusNotFound, msg: "plugin action approval not found"}
	}
	if verb != "resolve" && rec.Status != "pending" {
		return nil, httpError{status: http.StatusConflict, msg: fmt.Sprintf("审批单状态为 %s，无法重复处理", rec.Status)}
	}
	if verb == "resolve" && rec.Status != "unknown" {
		return nil, httpError{status: http.StatusConflict, msg: fmt.Sprintf("只有超时待核对（unknown）状态的审批单支持人工确认结果，当前状态为 %s", rec.Status)}
	}

	switch verb {
	case "reject":
		updated, rejected, err := store.RejectPluginActionApproval(approvalID, time.Now())
		if err != nil {
			return nil, httpError{status: http.StatusInternalServerError, msg: err.Error()}
		}
		if !rejected {
			return nil, httpError{status: http.StatusConflict, msg: "审批单已被处理"}
		}
		s.Broadcast("plugin_approvals_changed", map[string]any{"id": approvalID, "status": updated.Status})
		return map[string]any{"ok": true, "approval": updated}, nil

	case "approve":
		// 批准执行前重新校验插件激活态、授权、Stand 白名单与 CC 动作边界，避免等待期间撤权被绕过。
		if rec.CCID != "" {
			rule, found, err := store.GetCC(rec.CCID)
			if err != nil {
				return nil, httpError{status: http.StatusInternalServerError, msg: err.Error()}
			}
			if !found {
				return nil, httpError{status: http.StatusForbidden, msg: fmt.Sprintf("关联的 CC %q 已不存在，拒绝执行", rec.CCID)}
			}
			if !pluginActionAllowedByCCBoundary(rec.PluginID, rec.ActionID, rule.Boundary) {
				return nil, httpError{status: http.StatusForbidden, msg: fmt.Sprintf("CC %q 的动作边界已不再允许 plugin:%s:%s", rec.CCID, rec.PluginID, rec.ActionID)}
			}
		}
		manifest, _, action, err := s.pluginManager().AuthorizeAction(rec.PluginID, rec.ActionID, rec.StandID)
		if err != nil {
			return nil, pluginAPIError(err)
		}

		claimed, ok, err := store.ClaimPluginActionApproval(approvalID, time.Now())
		if err != nil {
			return nil, httpError{status: http.StatusInternalServerError, msg: err.Error()}
		}
		if !ok {
			return nil, httpError{status: http.StatusConflict, msg: "审批单正在执行或已被处理"}
		}

		res, execErr := s.executePluginAction(r.Context(), manifest, action, claimed.StandID, claimed.CCID, claimed.Params)
		if execErr != nil {
			if isPluginActionTimeoutError(execErr) {
				errText := fmt.Sprintf("执行超时，外部操作可能已生效，请核对目标平台后再确认结果（%v）", execErr)
				updated, _ := store.ResolvePluginActionApproval(approvalID, "unknown", nil, errText, time.Now())
				s.Broadcast("plugin_approvals_changed", map[string]any{"id": approvalID, "status": "unknown"})
				return nil, httpError{
					status: http.StatusGatewayTimeout,
					msg:    errText,
					body:   map[string]any{"error": errText, "approval": updated},
				}
			}
			updated, _ := store.ResolvePluginActionApproval(approvalID, "failed", nil, execErr.Error(), time.Now())
			s.Broadcast("plugin_approvals_changed", map[string]any{"id": approvalID, "status": "failed"})
			return nil, httpError{
				status: http.StatusBadGateway,
				msg:    fmt.Sprintf("批准后执行失败：%v", execErr),
				body:   map[string]any{"error": fmt.Sprintf("批准后执行失败：%v", execErr), "approval": updated},
			}
		}
		updated, err := store.ResolvePluginActionApproval(approvalID, "executed", res, "", time.Now())
		if err != nil {
			return nil, httpError{status: http.StatusInternalServerError, msg: err.Error()}
		}
		s.Broadcast("plugin_approvals_changed", map[string]any{
			"id":        approvalID,
			"plugin_id": rec.PluginID,
			"status":    updated.Status,
		})
		return map[string]any{"ok": true, "approval": updated, "result": res}, nil

	case "resolve":
		var body struct {
			Outcome string `json:"outcome"` // executed | failed
			Note    string `json:"note"`
		}
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		outcome := strings.ToLower(strings.TrimSpace(body.Outcome))
		if outcome != "executed" && outcome != "failed" {
			return nil, httpError{status: http.StatusBadRequest, msg: "outcome must be executed or failed"}
		}
		errMsg := ""
		if outcome == "failed" {
			errMsg = firstNonEmpty(strings.TrimSpace(body.Note), "人工核对确认未生效")
		}
		updated, err := store.ResolvePluginActionApproval(approvalID, outcome, map[string]any{"manual_verified": true, "note": strings.TrimSpace(body.Note)}, errMsg, time.Now())
		if err != nil {
			return nil, httpError{status: http.StatusInternalServerError, msg: err.Error()}
		}
		s.Broadcast("plugin_approvals_changed", map[string]any{"id": approvalID, "status": updated.Status})
		return map[string]any{"ok": true, "approval": updated}, nil

	default:
		return nil, httpError{status: http.StatusNotFound, msg: "unknown approval verb"}
	}
}

// handlePluginPageAsset 为 page.kind == "html" 的第三方插件提供受限静态页面资源。
// 强制校验插件处于 active、路径严格约束在 plugins/<id>/ 内、附带严格 CSP 与同源帧限制，
// 禁止沙箱页面直接访问宿主接口或外联，所有业务数据交互必须经宿主 postMessage 桥接。
func (s *Server) handlePluginPageAsset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/plugin-pages/")
	rest = strings.TrimPrefix(rest, "/")
	if rest == "" {
		http.NotFound(w, r)
		return
	}
	parts := strings.SplitN(rest, "/", 2)
	pluginID := strings.TrimSpace(parts[0])
	if !pluginIDPattern.MatchString(pluginID) {
		http.NotFound(w, r)
		return
	}

	pm := s.pluginManager()
	active, entry, err := pm.IsActive(pluginID)
	if err != nil {
		http.Error(w, "plugin lookup failed", http.StatusInternalServerError)
		return
	}
	if !active || entry.PageKind != "html" {
		http.Error(w, "plugin custom page is not active", http.StatusForbidden)
		return
	}

	manifest, _, err := pm.GetManifest(pluginID)
	if err != nil || manifest.Page == nil || strings.ToLower(strings.TrimSpace(manifest.Page.Kind)) != "html" {
		http.NotFound(w, r)
		return
	}
	rel := strings.TrimSpace(manifest.Page.Entry)
	if len(parts) == 2 && strings.TrimSpace(parts[1]) != "" {
		rel = strings.TrimSpace(parts[1])
	}
	if rel == "" {
		http.NotFound(w, r)
		return
	}

	// 禁止暴露清单文件或点文件，防止把配置或隐藏文件当静态资源输出。
	base := strings.ToLower(filepath.Base(rel))
	if base == pluginManifestFile || strings.HasPrefix(base, ".") {
		http.Error(w, "forbidden asset", http.StatusForbidden)
		return
	}

	pluginDir := filepath.Join(pm.rootDir, pluginID)
	fullPath, err := resolveSafeSubpath(pluginDir, rel)
	if err != nil {
		http.Error(w, "invalid plugin asset path", http.StatusForbidden)
		return
	}
	info, err := os.Stat(fullPath)
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}
	data, err := os.ReadFile(fullPath)
	if err != nil {
		http.Error(w, "read plugin asset failed", http.StatusInternalServerError)
		return
	}

	contentType := mime.TypeByExtension(strings.ToLower(filepath.Ext(fullPath)))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Permissions-Policy", "camera=(), geolocation=(), microphone=()")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy",
		"default-src 'self' 'unsafe-inline' data: blob:; connect-src 'none'; object-src 'none'; base-uri 'none'; frame-ancestors 'self'; form-action 'none'",
	)
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(data)
	}
}
