package bridge

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/bridge/tree"
)

// errStandChatCCReadOnly：Stand 对话的内部 CC 由系统管，不能经 /api/cc 改或删。
var errStandChatCCReadOnly = httpError{status: http.StatusConflict, msg: "这是 Stand 对话的内部 CC，由系统管理，不能修改或删除"}

func (s *Server) handleCC(_ http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	filter := CCFilter{
		SourceKind: r.URL.Query().Get("source_kind"),
		SourceRef:  r.URL.Query().Get("source_ref"),
		StandID:    r.URL.Query().Get("stand_id"),
	}
	if value := r.URL.Query().Get("takeover"); value != "" {
		switch value {
		case "true":
			takeover := true
			filter.Takeover = &takeover
		case "false":
			takeover := false
			filter.Takeover = &takeover
		default:
			return nil, httpError{status: http.StatusBadRequest, msg: "takeover must be true or false"}
		}
	}
	rules, err := s.engine.store.ListCC(filter)
	if err != nil {
		return nil, err
	}
	owner := s.checkManagement(r, checkpoint.OpConversationProactive) == nil
	choices := make([]ccChoice, 0, len(rules))
	for _, rule := range rules {
		choice := s.engine.consoleCCChoice(rule)
		if !owner {
			choice.ActiveTask = nil
		}
		choices = append(choices, choice)
	}
	resp := map[string]any{"cc": choices, "semantic_trigger": true}
	if filter.SourceKind == CCSourceConversation && filter.SourceRef != "" {
		pending := []string{}
		deadlines := make(map[string]int64)
		for _, w := range s.engine.workersOfScope(filter.SourceRef) {
			w.mu.Lock()
			if w.lane == "" {
				resp["pending_trigger"] = w.hasTrigger
			}
			if w.hasTrigger && w.sub.CCID != "" {
				pending = append(pending, w.sub.CCID)
				if w.timer != nil && w.aggregateUntil.After(time.Now()) {
					deadlines[w.sub.CCID] = w.aggregateUntil.UnixMilli()
				}
			}
			w.mu.Unlock()
		}
		resp["pending_cc_ids"] = pending
		if len(deadlines) > 0 {
			resp["aggregate_until_ms"] = deadlines
		}
	}
	if routing := s.engine.routeSnapshot(choices); len(routing) > 0 {
		resp["routing"] = routing
	}
	return resp, nil
}

func (s *Server) handleCCByID(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, rest := splitAPIPath(r.URL.Path, "/api/cc/")
	if id != "" && rest == "script" {
		return s.controlScript(r, id)
	}
	if id == "timer" && rest == "preview" {
		return s.previewTimer(r)
	}
	if id != "" && rest == "retry-route" {
		if r.Method != http.MethodPost {
			return nil, methodNotAllowed()
		}
		if err := s.checkManagement(r, checkpoint.OpCCRetryRoute); err != nil {
			return nil, err
		}
		var req struct {
			RouteID string `json:"route_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.RouteID == "" {
			return nil, httpError{status: http.StatusBadRequest, msg: "请选择要重试的匹配记录"}
		}
		if err := s.engine.retryRoute(id, req.RouteID); err != nil {
			return nil, err
		}
		return map[string]string{"status": "queued"}, nil
	}
	if id == "" || rest != "" {
		return nil, httpError{status: http.StatusNotFound, msg: "not found"}
	}
	switch r.Method {
	case http.MethodGet:
		rule, found, err := s.engine.store.GetCC(id)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, httpError{status: http.StatusNotFound, msg: "cc not found"}
		}
		if rule.Source.Kind == CCSourceScript {
			if err := s.scriptOwner(r); err != nil {
				return nil, err
			}
			choice := s.engine.consoleCCChoice(rule)
			choice.When.Script = rule.When.Script
			if source := s.engine.timerCCs.Load(); source != nil {
				if v, ok := source.diagnostics.Load(id); ok {
					if d := v.(scriptDiagnostic); d.version == choice.Version {
						choice.ScriptDiagnostic = d.text
					}
				}
			}
			return choice, nil
		}
		if rule.Source.Kind == CCSourceTimer {
			return s.engine.consoleCCChoice(rule), nil
		}
		return rule, nil
	case http.MethodPut:
		return s.putCC(r, id)
	case http.MethodDelete:
		if err := s.checkManagement(r, checkpoint.OpCCDelete); err != nil {
			return nil, err
		}
		old, _, _ := s.engine.store.GetCC(id)
		if old.Source.Kind == CCSourceScript {
			if err := s.scriptOwner(r); err != nil {
				return nil, err
			}
		}
		if old.Source.Kind == CCSourceChat {
			return nil, errStandChatCCReadOnly
		}
		if old.Source.Kind == CCSourceDoc {
			return nil, ccAPIError(ccInvalid("文档 CC 请在知识库或 Stand 资料里管理"))
		}
		if err := s.engine.store.DeleteCC(id); err != nil {
			return nil, ccAPIError(err)
		}
		if source := s.engine.timerCCs.Load(); source != nil {
			source.diagnostics.Delete(id)
		}
		s.engine.discardCCSession(id)
		s.Broadcast("cc_changed", map[string]any{"id": id})
		if old.Takeover {
			s.fallBackToOwnStand(old.Source)
		}
		s.reloadCCs()
		return map[string]string{"status": "ok"}, nil
	default:
		return nil, methodNotAllowed()
	}
}

func (s *Server) putCC(r *http.Request, id string) (any, error) {
	if err := s.checkManagement(r, checkpoint.OpCCWrite); err != nil {
		return nil, err
	}
	if current, _, _ := s.engine.store.GetCC(id); current.Source.Kind == CCSourceChat {
		return nil, errStandChatCCReadOnly
	} else if current.Source.Kind == CCSourceDoc {
		return nil, ccAPIError(ccInvalid("文档 CC 请在知识库或 Stand 资料里管理"))
	}
	var req struct {
		CCRule
		Version string `json:"binding_version"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
	}
	rule := req.CCRule
	rule.ID = id
	if rule.Source.Kind == CCSourceDoc {
		return nil, ccAPIError(ccInvalid("文档 CC 请在知识库或 Stand 资料里管理"))
	}
	if rule.Source.Kind == CCSourceScript || rule.ScriptRun != nil {
		return nil, ccAPIError(ccInvalid("脚本 CC 请交由 Stand 生成，在面板确认后启用"))
	}
	if rule.Source.Kind == CCSourceTimer {
		return s.putTimerCC(r, rule, req.Version)
	}
	if err := normalizeCC(&rule); err != nil {
		return nil, ccAPIError(err)
	}
	switch rule.Source.Kind {
	case CCSourceConversation:
		found := false
		for _, sub := range s.configSnapshot().Subscriptions {
			if sub.ID == rule.Source.Ref {
				found = true
				break
			}
		}
		if !found {
			return nil, httpError{status: http.StatusBadRequest, msg: "cc source subscription not found"}
		}
	case CCSourcePlugin:
		parts := strings.SplitN(rule.Source.Ref, ":", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return nil, httpError{status: http.StatusBadRequest, msg: "plugin cc source.ref must be <plugin_id>:<trigger_id>"}
		}
		entry, ok, err := s.pluginManager().Get(parts[0])
		if err != nil {
			return nil, httpError{status: http.StatusInternalServerError, msg: err.Error()}
		}
		if !ok || !entry.Installed {
			return nil, httpError{status: http.StatusBadRequest, msg: "cc source plugin is not installed"}
		}
		var matchedTrigger *PluginTrigger
		for i := range entry.Triggers {
			if entry.Triggers[i].ID == parts[1] {
				matchedTrigger = &entry.Triggers[i]
				break
			}
		}
		if matchedTrigger == nil {
			return nil, httpError{status: http.StatusBadRequest, msg: "cc source plugin trigger not found"}
		}
		if err := validatePluginWhenParams(matchedTrigger.WhenSchema, rule.When.PluginParams); err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: err.Error()}
		}
	}
	workspace, err := s.workspaceOrError()
	if err != nil {
		return nil, err
	}
	if err := validateCCWorkspace(workspace, rule); err != nil {
		return nil, ccAPIError(err)
	}
	old, existed, _ := s.engine.store.GetCC(rule.ID)
	stored, err := s.engine.store.PutCC(rule, time.Now())
	if err != nil {
		return nil, ccAPIError(err)
	}
	if existed && (old.Source != rule.Source || old.StandID != rule.StandID || old.Folder != rule.Folder) {
		// 换了来源、Stand 或工作子目录：旧会话不再接续。
		s.engine.discardCCSession(rule.ID)
	}
	if existed && old.Takeover && (!rule.Takeover || old.Source != rule.Source) {
		// 这条 CC 不再接管原来的对话了
		s.fallBackToOwnStand(old.Source)
	}
	s.reloadCCs()
	s.Broadcast("cc_changed", map[string]any{"id": id})
	return stored, nil
}

func validateCCWorkspace(workspace tree.Workspace, rule CCRule) error {
	if _, err := workspace.Stand(rule.StandID); err != nil {
		if errors.Is(err, tree.ErrNotFound) || errors.Is(err, tree.ErrNotStand) || errors.Is(err, tree.ErrInvalidPath) {
			return ccInvalid("cc stand not found")
		}
		return err
	}
	if _, err := workspace.Abs(rule.StandID, rule.Folder); err != nil {
		if errors.Is(err, tree.ErrInvalidPath) || errors.Is(err, tree.ErrNotFound) {
			return ccInvalid("cc folder is not usable: %v", err)
		}
		return err
	}
	return nil
}

// fallBackToOwnStand 在一个对话的接管 CC 没了之后立刻补一条：对话不能没有接管 CC，
// 回到它自己的 Stand，触发条件和边界照默认规则。
func (s *Server) fallBackToOwnStand(source CCSource) {
	if source.Kind != CCSourceConversation {
		return
	}
	sub, ok := s.engine.rawSubscription(source.Ref)
	if !ok {
		return
	}
	if _, err := s.engine.ensureConversationCC(sub, ccSeedOwnStand); err != nil && !errors.Is(err, errCCWorkspaceUnavailable) {
		slog.Warn("fall back to the conversation's own stand failed", "subscription_id", sub.ID, "error", err)
	}
}

func ccAPIError(err error) error {
	var status int
	switch {
	case errors.Is(err, errCCWorkspaceUnavailable):
		status = http.StatusServiceUnavailable
	case errors.Is(err, ErrCCInvalid):
		status = http.StatusBadRequest
	case errors.Is(err, ErrCCNotFound):
		status = http.StatusNotFound
	case errors.Is(err, ErrCCTakeoverExists), errors.Is(err, errTimerChanged):
		status = http.StatusConflict
	default:
		return err
	}
	return httpError{status: status, msg: err.Error()}
}
