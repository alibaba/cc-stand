package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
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

	// 插件对外写入审批单（接入「待你处理」卡片）
	if parts[0] == "approvals" {
		if len(parts) == 1 {
			return s.handlePluginApprovals(r)
		}
		if len(parts) == 3 && (parts[2] == "approve" || parts[2] == "reject" || parts[2] == "resolve") {
			return s.handlePluginApprovalAction(r, parts[1], parts[2])
		}
		return nil, httpError{status: http.StatusNotFound, msg: "plugin approval route not found"}
	}

	// 从 GitHub 仓库或本机文件夹导入插件到 plugins/<id>/（静态校验通过后进入待确认安装态，不自动授权）
	if len(parts) == 1 && parts[0] == "import" {
		if r.Method != http.MethodPost {
			return nil, methodNotAllowed()
		}
		if err := s.checkManagement(r, checkpoint.OpPluginImport); err != nil {
			return nil, err
		}
		var body struct {
			Source string `json:"source"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
		}
		entry, err := s.pluginManager().ImportPluginFromSource(r.Context(), body.Source)
		if err != nil {
			return nil, pluginAPIError(err)
		}
		s.Broadcast("plugins_changed", map[string]any{"id": entry.ID})
		return map[string]any{"plugin": entry}, nil
	}

	// 读取或修改社区插件索引源（默认 GitHub Pages，可改内网索引 URL 或填 off 关闭）
	if len(parts) == 1 && parts[0] == "source" {
		switch r.Method {
		case http.MethodGet:
			return s.pluginManager().GetGallerySource(), nil
		case http.MethodPut:
			if err := s.checkManagement(r, checkpoint.OpPluginSourceWrite); err != nil {
				return nil, err
			}
			var body struct {
				URL string `json:"url"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
			}
			info, err := s.pluginManager().SetGallerySource(body.URL)
			if err != nil {
				return nil, pluginAPIError(err)
			}
			s.Broadcast("plugins_changed", map[string]any{"source": info.Source})
			return info, nil
		default:
			return nil, methodNotAllowed()
		}
	}

	// 当前生效的插件 Watch 登记清单（只读自省）
	if len(parts) == 1 && parts[0] == "watches" {
		if r.Method != http.MethodGet {
			return nil, methodNotAllowed()
		}
		return s.handlePluginWatches(r)
	}

	// 官方内置插件业务接口：待办（#44）与日历（#45）
	if parts[0] == "todos" {
		if len(parts) == 1 && (r.Method == http.MethodGet || r.Method == http.MethodPost) {
			return s.handlePluginTodos(r)
		}
		if len(parts) == 2 && (r.Method == http.MethodPatch || r.Method == http.MethodPut) {
			return s.handlePluginTodoUpdate(r, parts[1])
		}
		if len(parts) == 3 && parts[2] == "done" && r.Method == http.MethodPost {
			return s.handlePluginTodoDone(r, parts[1])
		}
	}
	if parts[0] == "calendar" && len(parts) >= 2 && parts[1] == "events" {
		if len(parts) == 2 && (r.Method == http.MethodGet || r.Method == http.MethodPost) {
			return s.handlePluginCalendarEvents(r)
		}
		if len(parts) == 3 && (r.Method == http.MethodPatch || r.Method == http.MethodPut) {
			return s.handlePluginCalendarEventUpdate(r, parts[2])
		}
		if len(parts) == 3 && r.Method == http.MethodDelete {
			return s.handlePluginCalendarEventDelete(r, parts[2])
		}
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

	if len(parts) == 2 && parts[1] == "update" {
		if r.Method != http.MethodPost {
			return nil, methodNotAllowed()
		}
		if err := s.checkManagement(r, checkpoint.OpPluginImport); err != nil {
			return nil, err
		}
		var body struct {
			Source string `json:"source"`
		}
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		entry, err := s.pluginManager().UpdateInstalledPluginFromSource(r.Context(), pluginID, body.Source)
		if err != nil {
			return nil, pluginAPIError(err)
		}
		s.Broadcast("plugins_changed", map[string]any{"id": pluginID})
		return map[string]any{"plugin": entry}, nil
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
		s.Broadcast("plugins_changed", map[string]any{"id": pluginID})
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
			s.Broadcast("plugins_changed", map[string]any{"id": pluginID})
			return entry, nil
		case http.MethodDelete:
			if err := s.checkManagement(r, checkpoint.OpPluginDelete); err != nil {
				return nil, err
			}
			purgeData := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("purge_data")), "true")
			if err := s.pluginManager().Uninstall(pluginID, purgeData); err != nil {
				return nil, pluginAPIError(err)
			}
			s.Broadcast("plugins_changed", map[string]any{"id": pluginID})
			return map[string]any{"ok": true, "id": pluginID, "purge_data": purgeData}, nil
		default:
			return nil, methodNotAllowed()
		}
	}

	return nil, httpError{status: http.StatusNotFound, msg: "plugin route not found"}
}

// pluginActionTurn 返回请求所带凭证对应的当前轮次；请求没带轮次凭证时 isTurn 为 false。
// 带了凭证但对不上正在跑的轮次时返回 403。
func (s *Server) pluginActionTurn(r *http.Request) (turn *InboxItem, isTurn bool, err error) {
	facts := requestFacts{server: s, request: r}
	if !facts.TurnCapability() && !facts.AgentIdentity() {
		return nil, false, nil
	}
	stale := httpError{status: http.StatusForbidden, msg: "轮次凭证无效或已过期，不能调用插件动作"}
	current, resolveErr := s.engine.ResolveProxyTurnContext(facts.identity())
	if resolveErr != nil || facts.capability() == "" || facts.capability() != current.Capability {
		return nil, true, stale
	}
	if turn = s.engine.Store().ItemSnapshot(current.ItemID); turn == nil {
		return nil, true, stale
	}
	return turn, true, nil
}

func (s *Server) handlePluginActionExecute(r *http.Request, pluginID, actionID string) (any, error) {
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
	itemID := strings.TrimSpace(body.ItemID)
	turn, isTurn, err := s.pluginActionTurn(r)
	if err != nil {
		return nil, err
	}
	if isTurn {
		// 轮次只能以自己的身份调用：借用另一条 CC 的边界或发送策略一律拒绝，没填的按当前轮次补上。
		if (ccID != "" && ccID != turn.CCID) || (standID != "" && standID != turn.StandID) || (itemID != "" && itemID != turn.ID) {
			return nil, httpError{status: http.StatusForbidden, msg: "cc_id、stand_id、item_id 必须与当前轮次一致"}
		}
		ccID, standID, itemID = turn.CCID, turn.StandID, turn.ID
	}
	if ccID == "" && itemID != "" && s.engine != nil && s.engine.Store() != nil {
		if item := s.engine.Store().ItemSnapshot(itemID); item != nil {
			ccID = strings.TrimSpace(item.CCID)
		}
	}

	// 若带有 CC，先反查 CC 校验归属与第四层边界（allowed_actions）
	var (
		boundRule CCRule
		hasRule   bool
	)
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
		if !pluginActionAllowedByCCBoundary(pluginID, actionID, rule.Boundary) {
			return nil, httpError{
				status: http.StatusForbidden,
				msg:    fmt.Sprintf("CC %q 的动作边界未允许执行 plugin:%s:%s", ccID, pluginID, actionID),
			}
		}
		boundRule = rule
		hasRule = true
	}

	// 前三层闸门：插件激活 ∩ 权限已授 ∩ Stand 白名单
	manifest, _, action, err := s.pluginManager().AuthorizeAction(pluginID, actionID, standID)
	if err != nil {
		return nil, pluginAPIError(err)
	}

	// 发送策略门禁：凡 external_write 动作，
	// 1. 绑定 CC 且 send_policy 为 auto/always 时直接执行；
	// 2. 绑定 CC 且 send_policy 为 approval（默认）时写入 plugin_action_approvals，进入「待你处理」由本人批准后再执行；
	// 3. 未绑定 CC 时必须通过检查点 OwnerOnly 校验（控制台本人/沙箱页面桥接可直接执行，防止 Agent 省略 cc_id 绕过）。
	params := body.Params
	if params == nil {
		params = map[string]any{}
	}
	if effectiveActionSideEffect(manifest, action) == "external_write" {
		if hasRule {
			policy := boundRule.EffectiveSendPolicy()
			if policy != dingconfig.SendPolicyAuto && policy != dingconfig.SendPolicyAlways {
				if s.engine == nil || s.engine.Store() == nil {
					return nil, httpError{
						status: http.StatusForbidden,
						msg:    fmt.Sprintf("CC %q 的发送策略为需要批准（%s），当前存储不可用，无法创建审批单", ccID, policy),
					}
				}
				subID := ""
				if itemID != "" {
					if item := s.engine.Store().ItemSnapshot(itemID); item != nil {
						subID = strings.TrimSpace(item.SubscriptionID)
					}
				}
				if subID == "" && boundRule.Source.Kind == CCSourceConversation {
					subID = strings.TrimSpace(boundRule.Source.Ref)
				}
				if subID == "" && standID != "" {
					subID = standChatScopeID(standID)
				}
				summary := summarizePluginActionParams(manifest.Name, action.Name, pluginID, actionID, params)
				rec, createErr := s.engine.Store().CreatePluginActionApproval(PluginActionApproval{
					PluginID:       pluginID,
					PluginName:     firstNonEmpty(manifest.Name, pluginID),
					ActionID:       actionID,
					ActionTitle:    firstNonEmpty(action.Name, actionID),
					StandID:        standID,
					CCID:           ccID,
					ItemID:         itemID,
					SubscriptionID: subID,
					Params:         params,
					Summary:        summary,
					Status:         "pending",
				})
				if createErr != nil {
					return nil, httpError{status: http.StatusInternalServerError, msg: fmt.Sprintf("创建插件动作审批单失败：%v", createErr)}
				}
				s.Broadcast("plugin_approvals_changed", map[string]any{
					"id":        rec.ID,
					"plugin_id": pluginID,
					"status":    rec.Status,
				})
				return map[string]any{
					"ok":          true,
					"status":      "pending_approval",
					"approval_id": rec.ID,
					"approval":    rec,
					"action":      pluginID + ":" + actionID,
					"message":     "已提交「待你处理」等待本人批准后执行",
				}, nil
			}
		} else {
			if err := s.checkManagement(r, checkpoint.OpPluginActionExternalWrite); err != nil {
				return nil, err
			}
		}
	}

	return s.executePluginAction(r.Context(), manifest, action, standID, ccID, params)
}

func (s *Server) executePluginAction(
	ctx context.Context,
	manifest PluginManifest,
	action PluginAction,
	standID, ccID string,
	params map[string]any,
) (any, error) {
	if params == nil {
		params = map[string]any{}
	}
	pluginID := manifest.ID
	actionID := action.ID
	strParam := func(k string) string {
		if v, ok := params[k].(string); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}
	boolParam := func(k string, def bool) bool {
		if v, ok := params[k].(bool); ok {
			return v
		}
		return def
	}
	intParam := func(k string, def int) int {
		switch v := params[k].(type) {
		case float64:
			return int(v)
		case int:
			return v
		}
		return def
	}

	switch strings.ToLower(strings.TrimSpace(manifest.Runtime.Kind)) {
	case "cli":
		out, err := executeCLIPluginAction(ctx, s.pluginManager(), manifest, action, standID, ccID, params)
		if err != nil {
			return nil, httpError{status: http.StatusBadGateway, msg: err.Error(), cause: err}
		}
		return out, nil
	case "http":
		out, err := executeHTTPPluginAction(ctx, manifest, action, standID, ccID, params)
		if err != nil {
			return nil, httpError{status: http.StatusBadGateway, msg: err.Error(), cause: err}
		}
		return out, nil
	}

	switch pluginID + ":" + actionID {
	case "todos:todo_list":
		doneStr := strings.ToLower(strParam("done"))
		size := intParam("size", 50)
		if size <= 0 || size > 100 {
			size = 50
		}
		var doneFilter *bool
		if doneStr == "true" {
			v := true
			doneFilter = &v
		} else if doneStr == "" || doneStr == "false" {
			v := false
			doneFilter = &v
		}
		tasks, err := s.engine.ListTodos(ctx, "", doneFilter, 1, size)
		if err != nil {
			return nil, httpError{status: http.StatusBadGateway, msg: err.Error()}
		}
		if tasks == nil {
			tasks = []platformapi.TodoTask{}
		}
		return map[string]any{"ok": true, "action": "todos:todo_list", "result": tasks}, nil

	case "todos:todo_create":
		title := strParam("title")
		if title == "" {
			return nil, httpError{status: http.StatusBadRequest, msg: "params.title is required"}
		}
		task, err := s.engine.CreateSelfTodo(ctx, title, strParam("due_at"), intParam("priority", 0))
		if err != nil {
			return nil, builtinMutationError(err)
		}
		return map[string]any{"ok": true, "action": "todos:todo_create", "result": task}, nil

	case "todos:todo_update":
		id := strParam("id")
		if id == "" {
			return nil, httpError{status: http.StatusBadRequest, msg: "params.id is required"}
		}
		var patch platformapi.TodoPatch
		if title := strParam("title"); title != "" {
			patch.Title = &title
		}
		if dueAt := strParam("due_at"); dueAt != "" {
			patch.DueAt = &dueAt
		}
		if p := intParam("priority", 0); p > 0 {
			patch.Priority = &p
		}
		if err := s.engine.UpdateTodoDirect(ctx, "", id, patch); err != nil {
			return nil, builtinMutationError(err)
		}
		return map[string]any{"ok": true, "action": "todos:todo_update", "id": id}, nil

	case "todos:todo_done":
		id := strParam("id")
		if id == "" {
			return nil, httpError{status: http.StatusBadRequest, msg: "params.id is required"}
		}
		done := boolParam("done", true)
		if err := s.engine.SetTodoDoneDirect(ctx, "", id, done); err != nil {
			return nil, builtinMutationError(err)
		}
		return map[string]any{"ok": true, "action": "todos:todo_done", "id": id, "done": done}, nil

	case "calendar:event_list":
		start := strParam("start")
		end := strParam("end")
		if start == "" || end == "" {
			now := time.Now()
			if start == "" {
				start = now.Add(-2 * time.Hour).Format(time.RFC3339)
			}
			if end == "" {
				end = now.Add(7 * 24 * time.Hour).Format(time.RFC3339)
			}
		}
		events, err := s.engine.ListCalendarEvents(ctx, "", start, end, 100)
		if err != nil {
			return nil, httpError{status: http.StatusBadGateway, msg: err.Error()}
		}
		if events == nil {
			events = []platformapi.CalendarEvent{}
		}
		return map[string]any{"ok": true, "action": "calendar:event_list", "result": events}, nil

	case "calendar:event_create":
		title := strParam("title")
		start := strParam("start")
		end := strParam("end")
		if title == "" || start == "" || end == "" {
			return nil, httpError{status: http.StatusBadRequest, msg: "params.title, params.start and params.end are required"}
		}
		addOnline := boolParam("add_online_meeting", false)
		ev, err := s.engine.CreateCalendarEvent(ctx, "", platformapi.CalendarEventCreateInput{
			Title:            title,
			Start:            start,
			End:              end,
			IsAllDay:         boolParam("is_all_day", false),
			Location:         strParam("location"),
			Description:      strParam("description"),
			AddOnlineMeeting: &addOnline,
		})
		if err != nil {
			return nil, builtinMutationError(err)
		}
		return map[string]any{"ok": true, "action": "calendar:event_create", "result": ev}, nil

	case "calendar:event_update":
		id := strParam("id")
		if id == "" {
			return nil, httpError{status: http.StatusBadRequest, msg: "params.id is required"}
		}
		var allDay *bool
		if v, ok := params["is_all_day"].(bool); ok {
			allDay = &v
		}
		ev, err := s.engine.UpdateCalendarEvent(ctx, "", id, platformapi.CalendarEventUpdateInput{
			Title:       strParam("title"),
			Start:       strParam("start"),
			End:         strParam("end"),
			Location:    strParam("location"),
			Description: strParam("description"),
			IsAllDay:    allDay,
		})
		if err != nil {
			return nil, builtinMutationError(err)
		}
		return map[string]any{"ok": true, "action": "calendar:event_update", "result": ev}, nil

	case "calendar:event_delete":
		id := strParam("id")
		if id == "" {
			return nil, httpError{status: http.StatusBadRequest, msg: "params.id is required"}
		}
		if err := s.engine.DeleteCalendarEvent(ctx, "", id); err != nil {
			return nil, builtinMutationError(err)
		}
		return map[string]any{"ok": true, "action": "calendar:event_delete", "id": id}, nil

	default:
		return nil, httpError{status: http.StatusNotImplemented, msg: fmt.Sprintf("plugin action %s:%s runtime executor not yet supported", pluginID, actionID)}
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

const todoSearchCacheTTL = 60 * time.Second

type todoSearchCacheEntry struct {
	tasks     []platformapi.TodoTask
	fetchedAt time.Time
}

func (s *Server) invalidateTodoSearchCache() {
	s.todoSearchMu.Lock()
	s.todoSearchCache = nil
	s.todoSearchMu.Unlock()
}

func (s *Server) searchCachedTodos(ctx context.Context, cacheKey string, doneFilter *bool, forceRefresh bool) ([]platformapi.TodoTask, error) {
	if !forceRefresh {
		s.todoSearchMu.Lock()
		if entry, ok := s.todoSearchCache[cacheKey]; ok && time.Since(entry.fetchedAt) < todoSearchCacheTTL {
			out := append([]platformapi.TodoTask(nil), entry.tasks...)
			s.todoSearchMu.Unlock()
			return out, nil
		}
		s.todoSearchMu.Unlock()
	}
	// DWS 无服务端关键词过滤参数：拉取最近 100 条并在本地内存短缓存 60s，后续键入即搜 <5ms
	tasks, err := s.engine.ListTodos(ctx, "", doneFilter, 1, 100)
	if err != nil {
		return nil, err
	}
	if tasks == nil {
		tasks = []platformapi.TodoTask{}
	}
	if doneFilter != nil {
		for i := range tasks {
			tasks[i].Done = *doneFilter
		}
	}
	s.todoSearchMu.Lock()
	if s.todoSearchCache == nil {
		s.todoSearchCache = map[string]todoSearchCacheEntry{}
	}
	s.todoSearchCache[cacheKey] = todoSearchCacheEntry{
		tasks:     append([]platformapi.TodoTask(nil), tasks...),
		fetchedAt: time.Now(),
	}
	s.todoSearchMu.Unlock()
	return tasks, nil
}

func (s *Server) handlePluginTodos(r *http.Request) (any, error) {
	ctx := r.Context()
	switch r.Method {
	case http.MethodGet:
		if err := s.requirePluginPermission("todos", "todo.read"); err != nil {
			return nil, err
		}
		doneParam := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("done")))
		queryText := strings.TrimSpace(r.URL.Query().Get("q"))
		forceRefresh := strings.TrimSpace(r.URL.Query().Get("refresh")) == "1"
		if forceRefresh {
			s.invalidateTodoSearchCache()
		}
		page := 1
		if raw := strings.TrimSpace(r.URL.Query().Get("page")); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 500 {
				page = n
			}
		}
		size := 20
		if raw := strings.TrimSpace(r.URL.Query().Get("size")); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 100 {
				size = n
			}
		}
		var doneFilter *bool
		cacheKey := "all"
		if doneParam == "true" {
			v := true
			doneFilter = &v
			cacheKey = "true"
		} else if doneParam == "false" {
			v := false
			doneFilter = &v
			cacheKey = "false"
		}

		if queryText != "" {
			allTasks, err := s.searchCachedTodos(ctx, cacheKey, doneFilter, forceRefresh)
			if err != nil {
				return nil, httpError{status: http.StatusBadGateway, msg: err.Error()}
			}
			needle := strings.ToLower(queryText)
			matched := make([]platformapi.TodoTask, 0, len(allTasks))
			for _, t := range allTasks {
				if strings.Contains(strings.ToLower(t.Title), needle) {
					matched = append(matched, t)
				}
			}
			start := (page - 1) * size
			if start > len(matched) {
				start = len(matched)
			}
			end := start + size
			if end > len(matched) {
				end = len(matched)
			}
			return map[string]any{
				"tasks":    matched[start:end],
				"page":     page,
				"size":     size,
				"has_more": end < len(matched),
				"total":    len(matched),
			}, nil
		}

		tasks, err := s.engine.ListTodos(ctx, "", doneFilter, page, size)
		if err != nil {
			return nil, httpError{status: http.StatusBadGateway, msg: err.Error()}
		}
		if tasks == nil {
			tasks = []platformapi.TodoTask{}
		}
		if doneFilter != nil {
			for i := range tasks {
				tasks[i].Done = *doneFilter
			}
		}
		return map[string]any{
			"tasks":    tasks,
			"page":     page,
			"size":     size,
			"has_more": len(tasks) >= size,
		}, nil

	case http.MethodPost:
		if err := s.requirePluginPermission("todos", "todo.write"); err != nil {
			return nil, err
		}
		if err := s.checkManagement(r, checkpoint.OpPluginTodoWrite); err != nil {
			return nil, err
		}
		var body struct {
			Title    string `json:"title"`
			DueAt    string `json:"due_at"`
			Priority int    `json:"priority"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
		}
		cleanTitle := strings.TrimSpace(body.Title)
		cleanDue := strings.TrimSpace(body.DueAt)
		task, err := s.engine.CreateSelfTodo(ctx, cleanTitle, cleanDue, body.Priority)
		if err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: err.Error()}
		}
		if strings.TrimSpace(task.Title) == "" {
			task.Title = cleanTitle
		}
		if strings.TrimSpace(task.DueAt) == "" && cleanDue != "" {
			task.DueAt = cleanDue
		}
		if strings.TrimSpace(task.CreatedAt) == "" {
			task.CreatedAt = time.Now().Format(time.RFC3339)
		}
		if task.Priority == 0 && body.Priority != 0 {
			task.Priority = body.Priority
		}
		s.invalidateTodoSearchCache()
		return task, nil
	default:
		return nil, methodNotAllowed()
	}
}

func (s *Server) handlePluginTodoUpdate(r *http.Request, taskID string) (any, error) {
	if err := s.requirePluginPermission("todos", "todo.write"); err != nil {
		return nil, err
	}
	if err := s.checkManagement(r, checkpoint.OpPluginTodoWrite); err != nil {
		return nil, err
	}
	var body struct {
		Title    *string `json:"title"`
		DueAt    *string `json:"due_at"`
		Priority *int    `json:"priority"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
	}
	var patch platformapi.TodoPatch
	if body.Title != nil {
		trimmed := strings.TrimSpace(*body.Title)
		if trimmed == "" {
			return nil, httpError{status: http.StatusBadRequest, msg: "待办标题不能为空"}
		}
		patch.Title = &trimmed
	}
	if body.DueAt != nil {
		trimmed := strings.TrimSpace(*body.DueAt)
		if trimmed != "" {
			patch.DueAt = &trimmed
		}
	}
	if body.Priority != nil && *body.Priority > 0 {
		p := *body.Priority
		patch.Priority = &p
	}
	if patch.Title == nil && patch.DueAt == nil && patch.Priority == nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "至少需要提供一项要修改的字段"}
	}
	if err := s.engine.UpdateTodoDirect(r.Context(), "", taskID, patch); err != nil {
		return nil, httpError{status: http.StatusBadGateway, msg: err.Error()}
	}
	s.invalidateTodoSearchCache()
	return map[string]any{
		"ok":       true,
		"id":       taskID,
		"title":    patch.Title,
		"due_at":   patch.DueAt,
		"priority": patch.Priority,
	}, nil
}

func (s *Server) handlePluginTodoDone(r *http.Request, taskID string) (any, error) {
	if err := s.requirePluginPermission("todos", "todo.write"); err != nil {
		return nil, err
	}
	if err := s.checkManagement(r, checkpoint.OpPluginTodoWrite); err != nil {
		return nil, err
	}
	var body struct {
		Done bool `json:"done"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
	}
	if err := s.engine.SetTodoDoneDirect(r.Context(), "", taskID, body.Done); err != nil {
		return nil, httpError{status: http.StatusBadGateway, msg: err.Error()}
	}
	s.invalidateTodoSearchCache()
	return map[string]any{"ok": true, "id": taskID, "done": body.Done}, nil
}

func (s *Server) handlePluginCalendarEvents(r *http.Request) (any, error) {
	ctx := r.Context()
	switch r.Method {
	case http.MethodGet:
		if err := s.requirePluginPermission("calendar", "calendar.read"); err != nil {
			return nil, err
		}
		start := strings.TrimSpace(r.URL.Query().Get("start"))
		end := strings.TrimSpace(r.URL.Query().Get("end"))
		if start == "" || end == "" {
			now := time.Now()
			monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
			monthEnd := monthStart.AddDate(0, 1, 0).Add(-time.Second)
			if start == "" {
				start = monthStart.Format(time.RFC3339)
			}
			if end == "" {
				end = monthEnd.Format(time.RFC3339)
			}
		}
		events, err := s.engine.ListCalendarEvents(ctx, "", start, end, 100)
		if err != nil {
			return nil, httpError{status: http.StatusBadGateway, msg: err.Error()}
		}
		if events == nil {
			events = []platformapi.CalendarEvent{}
		}
		return map[string]any{"events": events, "start": start, "end": end}, nil

	case http.MethodPost:
		if err := s.requirePluginPermission("calendar", "calendar.write"); err != nil {
			return nil, err
		}
		if err := s.checkManagement(r, checkpoint.OpPluginCalendarWrite); err != nil {
			return nil, err
		}
		var body struct {
			Title            string `json:"title"`
			Start            string `json:"start"`
			End              string `json:"end"`
			IsAllDay         bool   `json:"is_all_day"`
			Location         string `json:"location"`
			Description      string `json:"description"`
			AddOnlineMeeting *bool  `json:"add_online_meeting"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
		}
		ev, err := s.engine.CreateCalendarEvent(ctx, "", platformapi.CalendarEventCreateInput{
			Title:            body.Title,
			Start:            body.Start,
			End:              body.End,
			IsAllDay:         body.IsAllDay,
			Location:         body.Location,
			Description:      body.Description,
			AddOnlineMeeting: body.AddOnlineMeeting,
		})
		if err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: err.Error()}
		}
		return ev, nil
	default:
		return nil, methodNotAllowed()
	}
}

func (s *Server) handlePluginCalendarEventUpdate(r *http.Request, eventID string) (any, error) {
	if err := s.requirePluginPermission("calendar", "calendar.write"); err != nil {
		return nil, err
	}
	if err := s.checkManagement(r, checkpoint.OpPluginCalendarWrite); err != nil {
		return nil, err
	}
	var body struct {
		Title       string `json:"title"`
		Start       string `json:"start"`
		End         string `json:"end"`
		IsAllDay    *bool  `json:"is_all_day"`
		Location    string `json:"location"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
	}
	ev, err := s.engine.UpdateCalendarEvent(r.Context(), "", eventID, platformapi.CalendarEventUpdateInput{
		Title:       body.Title,
		Start:       body.Start,
		End:         body.End,
		IsAllDay:    body.IsAllDay,
		Location:    body.Location,
		Description: body.Description,
	})
	if err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: err.Error()}
	}
	return ev, nil
}

func (s *Server) handlePluginCalendarEventDelete(r *http.Request, eventID string) (any, error) {
	if err := s.requirePluginPermission("calendar", "calendar.write"); err != nil {
		return nil, err
	}
	if err := s.checkManagement(r, checkpoint.OpPluginCalendarWrite); err != nil {
		return nil, err
	}
	if err := s.engine.DeleteCalendarEvent(r.Context(), "", eventID); err != nil {
		return nil, httpError{status: http.StatusBadGateway, msg: err.Error()}
	}
	return map[string]any{"ok": true, "id": eventID}, nil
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

// Engine 侧待办写操作与日历能力包装（复用 platform.Tasks / platform.Calendar Seam）。

func (e *Engine) CreateSelfTodo(ctx context.Context, title, dueAt string, priority int) (platformapi.TodoTask, error) {
	if strings.TrimSpace(title) == "" {
		return platformapi.TodoTask{}, pluginNotSentError("待办标题不能为空")
	}
	adapter := capabilityForContext[platformapi.Tasks](ctx, e, "dingtalkdws")
	if adapter == nil {
		return platformapi.TodoTask{}, pluginNotSentError("当前平台不支持待办能力")
	}
	executorID := ""
	if self := e.selfInfoForProfile(""); self != nil {
		executorID = self.ComparableUserID()
	}
	if executorID == "" {
		if self, err := adapter.GetSelfProfile(ctx, ""); err == nil && self != nil {
			executorID = self.ComparableUserID()
		}
	}
	if executorID == "" {
		return platformapi.TodoTask{}, pluginNotSentError("无法解析当前钉钉账号的 userId，请先确认 DWS 登录态")
	}
	return adapter.CreateTodo(ctx, "", platformapi.TodoCreateInput{
		Title:           strings.TrimSpace(title),
		ExecutorUserIDs: []string{executorID},
		DueAt:           strings.TrimSpace(dueAt),
		Priority:        priority,
	})
}

func (e *Engine) SetTodoDoneDirect(ctx context.Context, profile, taskID string, done bool) error {
	adapter := capabilityForContext[platformapi.Tasks](ctx, e, "dingtalkdws")
	if adapter == nil {
		return pluginNotSentError("当前平台不支持待办能力")
	}
	return adapter.SetTodoDone(ctx, strings.TrimSpace(profile), strings.TrimSpace(taskID), done)
}

func (e *Engine) UpdateTodoDirect(ctx context.Context, profile, taskID string, patch platformapi.TodoPatch) error {
	adapter := capabilityForContext[platformapi.Tasks](ctx, e, "dingtalkdws")
	if adapter == nil {
		return pluginNotSentError("当前平台不支持待办能力")
	}
	return adapter.UpdateTodo(ctx, strings.TrimSpace(profile), strings.TrimSpace(taskID), patch)
}

func (e *Engine) ListCalendarEvents(ctx context.Context, profile, start, end string, limit int) ([]platformapi.CalendarEvent, error) {
	adapter := capabilityForContext[platformapi.Calendar](ctx, e, "dingtalkdws")
	if adapter == nil {
		return nil, fmt.Errorf("当前平台不支持日历能力")
	}
	return adapter.ListCalendarEvents(ctx, strings.TrimSpace(profile), start, end, limit)
}

func (e *Engine) CreateCalendarEvent(ctx context.Context, profile string, in platformapi.CalendarEventCreateInput) (platformapi.CalendarEvent, error) {
	adapter := capabilityForContext[platformapi.Calendar](ctx, e, "dingtalkdws")
	if adapter == nil {
		return platformapi.CalendarEvent{}, pluginNotSentError("当前平台不支持日历能力")
	}
	return adapter.CreateCalendarEvent(ctx, strings.TrimSpace(profile), in)
}

func (e *Engine) UpdateCalendarEvent(ctx context.Context, profile, eventID string, in platformapi.CalendarEventUpdateInput) (platformapi.CalendarEvent, error) {
	adapter := capabilityForContext[platformapi.Calendar](ctx, e, "dingtalkdws")
	if adapter == nil {
		return platformapi.CalendarEvent{}, pluginNotSentError("当前平台不支持日历能力")
	}
	return adapter.UpdateCalendarEvent(ctx, strings.TrimSpace(profile), strings.TrimSpace(eventID), in)
}

func (e *Engine) DeleteCalendarEvent(ctx context.Context, profile, eventID string) error {
	adapter := capabilityForContext[platformapi.Calendar](ctx, e, "dingtalkdws")
	if adapter == nil {
		return pluginNotSentError("当前平台不支持日历能力")
	}
	return adapter.DeleteCalendarEvent(ctx, strings.TrimSpace(profile), strings.TrimSpace(eventID))
}
