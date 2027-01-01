package bridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/dingconfig"
)

func (s *Server) pluginManager() *PluginManager {
	if s.plugins != nil {
		return s.plugins
	}
	var store *Store
	if s.engine != nil {
		store = s.engine.store
	}
	return NewPluginManager(s.configSnapshot().Runtime.DataDir, store)
}

func (s *Server) handlePlugins(_ http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	sortBy := strings.TrimSpace(r.URL.Query().Get("sort"))
	entries, err := s.pluginManager().List(sortBy)
	if err != nil {
		return nil, httpError{status: http.StatusInternalServerError, msg: err.Error()}
	}
	return map[string]any{"plugins": entries}, nil
}

func (s *Server) handlePluginRoute(_ http.ResponseWriter, r *http.Request) (any, error) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/plugins/")
	rest = strings.Trim(rest, "/")
	if rest == "" {
		return nil, httpError{status: http.StatusNotFound, msg: "plugin route not found"}
	}
	parts := strings.Split(rest, "/")

	// 无副作用静态校验接口（供控制台与全局 Stand 复用）
	if len(parts) == 1 && parts[0] == "check" {
		if r.Method != http.MethodPost {
			return nil, methodNotAllowed()
		}
		var body struct {
			Dir          string `json:"dir"`
			ID           string `json:"id"`
			ManifestYAML string `json:"manifest_yaml"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
		}
		if strings.TrimSpace(body.Dir) != "" {
			return CheckPluginDir(body.Dir), nil
		}
		if strings.TrimSpace(body.ManifestYAML) != "" {
			return CheckPluginYAML(body.ID, body.ManifestYAML), nil
		}
		return nil, httpError{status: http.StatusBadRequest, msg: "dir or manifest_yaml is required"}
	}

	if len(parts) == 1 && parts[0] == "watches" {
		return s.handlePluginWatches(r)
	}

	// 日历页、待办页的接口
	if route, id, ok := matchPluginPage(r.Method, parts); ok {
		return s.handlePluginPage(r, route, id)
	}

	// 插件管理写接口：后端鉴权硬拒绝来自 Agent 会话的调用（仅允许本人在控制台操作）
	pluginID := parts[0]
	if len(parts) == 2 && parts[1] == "recipe" {
		if r.Method != http.MethodGet {
			return nil, methodNotAllowed()
		}
		recipe, err := s.pluginManager().ReadRecipe(pluginID)
		if err != nil {
			return nil, pluginAPIError(err)
		}
		return map[string]any{"id": pluginID, "recipe": recipe}, nil
	}

	// 受控插件动作执行入口（供 Stand 通过 cc-stand plugin act 调用，后端强制校验四层闸门）
	if len(parts) == 3 && parts[1] == "actions" {
		if r.Method != http.MethodPost {
			return nil, methodNotAllowed()
		}
		return s.handlePluginActionExecute(r, pluginID, parts[2])
	}

	if len(parts) == 2 && parts[1] == "install" {
		if r.Method != http.MethodPost {
			return nil, methodNotAllowed()
		}
		if err := s.checkManagement(r, checkpoint.OpPluginInstall); err != nil {
			return nil, err
		}
		var body struct {
			GrantedPermissions []string `json:"granted_permissions"`
			SourceURL          string   `json:"source_url"`
		}
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		entry, err := s.pluginManager().Install(pluginID, body.GrantedPermissions, body.SourceURL)
		if err != nil {
			return nil, pluginAPIError(err)
		}
		s.pluginChanged(pluginID)
		return entry, nil
	}

	if len(parts) == 1 {
		switch r.Method {
		case http.MethodGet:
			entry, ok, err := s.pluginManager().Get(pluginID)
			if err != nil {
				return nil, httpError{status: http.StatusInternalServerError, msg: err.Error()}
			}
			if !ok {
				return nil, httpError{status: http.StatusNotFound, msg: "plugin not found"}
			}
			return entry, nil
		case http.MethodPut:
			if err := s.checkManagement(r, checkpoint.OpPluginWrite); err != nil {
				return nil, err
			}
			var patch PluginPatch
			if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
				return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
			}
			entry, err := s.pluginManager().Update(pluginID, patch)
			if err != nil {
				return nil, pluginAPIError(err)
			}
			s.pluginChanged(pluginID)
			return entry, nil
		case http.MethodDelete:
			if err := s.checkManagement(r, checkpoint.OpPluginDelete); err != nil {
				return nil, err
			}
			purgeData := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("purge_data")), "true")
			if err := s.pluginManager().Uninstall(pluginID, purgeData); err != nil {
				return nil, pluginAPIError(err)
			}
			s.pluginChanged(pluginID)
			return map[string]any{"ok": true, "id": pluginID, "purge_data": purgeData}, nil
		default:
			return nil, methodNotAllowed()
		}
	}

	return nil, httpError{status: http.StatusNotFound, msg: "plugin route not found"}
}

func (s *Server) handlePluginActionExecute(r *http.Request, pluginID, actionID string) (any, error) {
	if r.Header.Get(HistoryExecItemHeader) != "" || r.Header.Get(HistoryExecIDHeader) != "" || r.Header.Get(HistoryExecCapabilityHeader) != "" {
		return nil, httpError{status: http.StatusForbidden, msg: "执行轮次不能调用插件动作"}
	}
	hasProxyHeader := r.Header.Get(ProxyTurnCapabilityHeader) != "" || r.Header.Get(ProxySubscriptionHeader) != ""
	if !hasProxyHeader {
		// 非 Proxy 轮次调用必须走本人管理检查点，防止运行中的 Agent 剥离轮次头绕过鉴权与发送策略。
		if err := s.checkManagement(r, checkpoint.OpPluginActionExecute); err != nil {
			return nil, err
		}
	}
	var body struct {
		StandID string         `json:"stand_id"`
		CCID    string         `json:"cc_id"`
		ItemID  string         `json:"item_id"`
		Params  map[string]any `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
	}
	standID := strings.TrimSpace(body.StandID)
	ccID := strings.TrimSpace(body.CCID)
	var timerItem *InboxItem
	itemID := strings.TrimSpace(body.ItemID)
	// Agent 只能以当前轮次的身份调用：没填的按轮次补上，不能借用另一条更宽松的 CC。
	inTurn := false
	if hasProxyHeader {
		turn, err := s.engine.ResolveProxyTurnContext(r.Header.Get(ProxySubscriptionHeader))
		if err != nil || turn.Capability != r.Header.Get(ProxyTurnCapabilityHeader) {
			return nil, httpError{status: http.StatusForbidden, msg: "stale_turn"}
		}
		item := s.engine.store.ItemSnapshot(turn.ItemID)
		if item == nil || item.continuationInternalOnly() {
			return nil, httpError{status: http.StatusForbidden, msg: "受托 Stand 只能进行内部回传"}
		}
		if item.isTimer() {
			timerItem = item
		}
		if ccID != "" && ccID != item.CCID || standID != "" && standID != item.StandID || itemID != "" && itemID != item.ID {
			return nil, httpError{status: http.StatusForbidden, msg: "stand、cc、item 必须是当前轮次的，可以不填"}
		}
		ccID, standID, itemID, inTurn = item.CCID, item.StandID, item.ID, true
	}
	if ccID == "" && itemID != "" && s.engine != nil && s.engine.Store() != nil {
		if item := s.engine.Store().ItemSnapshot(itemID); item != nil {
			ccID = strings.TrimSpace(item.CCID)
		}
	}

	// 若带有 CC，先反查 CC 校验归属与第四层边界（allowed_actions）
	needsApproval := inTurn // 轮次不属于任何 CC 时没有发送策略可依据，按需要批准处理
	if ccID != "" && s.engine != nil && s.engine.Store() != nil {
		rule, ok, err := s.engine.Store().GetCC(ccID)
		if err != nil {
			return nil, httpError{status: http.StatusInternalServerError, msg: err.Error()}
		}
		if !ok {
			return nil, httpError{status: http.StatusForbidden, msg: fmt.Sprintf("cc %q not found", ccID)}
		}
		if standID == "" {
			standID = rule.StandID
		} else if rule.StandID != "" && standID != rule.StandID {
			return nil, httpError{status: http.StatusForbidden, msg: fmt.Sprintf("stand %q does not own cc %q", standID, ccID)}
		}
		if !rule.allowsRoundActions(timerItem) || (timerItem != nil && !s.engine.timerRoundValid(timerItem, rule)) {
			return nil, httpError{status: http.StatusForbidden, msg: "定时 CC 已变更或停用"}
		}
		if !pluginActionAllowedByCCBoundary(pluginID, actionID, rule.Boundary) {
			return nil, httpError{
				status: http.StatusForbidden,
				msg:    fmt.Sprintf("CC %q 的动作边界未允许执行 plugin:%s:%s", ccID, pluginID, actionID),
			}
		}
		policy := rule.EffectiveSendPolicy()
		needsApproval = policy != dingconfig.SendPolicyAuto && policy != dingconfig.SendPolicyAlways
	}

	// 前三层闸门：插件激活 ∩ 权限已授 ∩ Stand 白名单
	manifest, _, action, err := s.pluginManager().AuthorizeAction(pluginID, actionID, standID)
	if err != nil {
		return nil, pluginAPIError(err)
	}
	// 插件动作还没有「批准后再执行」的流程（#74），需要批准的先拒绝，不能跳过批准直接写。
	if needsApproval && pluginActionWritesExternally(manifest, action) {
		return nil, httpError{
			status: http.StatusForbidden,
			msg:    fmt.Sprintf("没有执行 %s:%s：当前发送策略要求本人批准，而插件动作还不支持批准后执行。不要重试，把要做的内容告诉本人，由本人在控制台操作", pluginID, actionID),
		}
	}

	ref := pluginID + ":" + actionID
	out, err := s.engine.runPluginAction(r.Context(), pluginID, actionID, body.Params, action.Params...)
	var rejected errPluginActionRejected
	var unknown errPluginActionUnknown
	switch {
	case errors.Is(err, errPluginActionUnsupported):
		return nil, httpError{status: http.StatusNotImplemented, msg: fmt.Sprintf("plugin action %s runtime executor not yet supported", ref)}
	case errors.As(err, &rejected):
		return nil, httpError{
			status: http.StatusBadRequest,
			msg:    err.Error(),
			body: map[string]any{
				"ok":      false,
				"action":  ref,
				"outcome": "rejected",
				"error":   err.Error(),
			},
		}
	case errors.As(err, &unknown):
		return nil, pluginActionUnknownError(ref, err)
	case err != nil:
		return nil, httpError{
			status: http.StatusBadGateway,
			msg:    err.Error(),
			body: map[string]any{
				"ok":      false,
				"action":  ref,
				"outcome": "failed",
				"error":   err.Error(),
			},
		}
	}
	resp, ok := out.(map[string]any)
	if !ok {
		resp = map[string]any{"result": out}
	}
	resp["ok"], resp["action"] = true, ref
	return resp, nil
}

func pluginActionUnknownError(ref string, err error) httpError {
	msg := "执行结果不明（可能已经生效，请勿重试，先到平台核对）：" + err.Error()
	return httpError{
		status: http.StatusGatewayTimeout,
		msg:    msg,
		body: map[string]any{
			"ok":        false,
			"action":    ref,
			"outcome":   "unknown",
			"retryable": false,
			"error":     msg,
		},
	}
}

func (s *Server) requirePluginPermission(pluginID, permission string) error {
	active, entry, err := s.pluginManager().IsActive(pluginID)
	if err != nil {
		return httpError{status: http.StatusInternalServerError, msg: err.Error()}
	}
	if !active {
		if entry.Status == "pending_reapproval" {
			return httpError{status: http.StatusForbidden, msg: "插件声明了新权限，请先在插件页重新确认授权"}
		}
		if entry.Status == "error" {
			return httpError{status: http.StatusForbidden, msg: "插件清单异常：" + entry.Error}
		}
		return httpError{status: http.StatusForbidden, msg: fmt.Sprintf("请先在插件页安装并启用「%s」插件", firstNonEmpty(entry.Name, pluginID))}
	}
	if permission != "" && len(missingPermissions([]string{permission}, entry.GrantedPermissions)) > 0 {
		return httpError{status: http.StatusForbidden, msg: fmt.Sprintf("插件「%s」缺少所需权限 %s", firstNonEmpty(entry.Name, pluginID), permission)}
	}
	return nil
}

func pluginAPIError(err error) error {
	switch {
	case errors.Is(err, ErrPluginNotFound), errors.Is(err, ErrPluginActionNotFound):
		return httpError{status: http.StatusNotFound, msg: err.Error()}
	case errors.Is(err, ErrPluginInvalid):
		return httpError{status: http.StatusBadRequest, msg: err.Error()}
	case errors.Is(err, ErrPluginDisabled), errors.Is(err, ErrPluginPermissionDenied), errors.Is(err, ErrPluginStandDenied):
		return httpError{status: http.StatusForbidden, msg: err.Error()}
	default:
		return httpError{status: http.StatusInternalServerError, msg: err.Error()}
	}
}
