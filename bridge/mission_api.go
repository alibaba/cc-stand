package bridge

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
)

func (s *Server) handleMissionRecords(w http.ResponseWriter, r *http.Request) (any, error) {
	var req MissionRecordRequest
	internal := strings.HasPrefix(r.URL.Path, "/api/internal/")
	owner := false
	op := "list"
	if internal {
		if r.Method != http.MethodPost {
			return nil, methodNotAllowed()
		}
		op = strings.TrimPrefix(r.URL.Path, "/api/internal/mission/")
		if err := decodeMissionInternalJSON(w, r, &req); err != nil {
			return nil, httpError{status: 400, msg: err.Error()}
		}
		if r.Header.Get(ProxyTurnCapabilityHeader) == "" {
			if err := requireLocalOwnerControl(r, s.ownerControlToken); err != nil {
				return nil, err
			}
			owner = true
		} else if req.ProxySubscriptionID != r.Header.Get(ProxySubscriptionHeader) {
			return nil, httpError{status: 403, msg: "subscription identity mismatch"}
		}
	} else {
		if r.Header.Get(ProxyTurnCapabilityHeader) != "" || r.Header.Get(ProxySubscriptionHeader) != "" {
			return nil, httpError{status: 403, msg: "use the Turn-scoped mission API"}
		}
		if err := s.checkManagement(r, checkpoint.OpMissionRecordsManage); err != nil {
			return nil, err
		}
		owner = true
		path := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/missions"), "/")
		if r.Method == http.MethodGet {
			if path != "" {
				op = "show"
				req.ID = path
			}
			req.ProxySubscriptionID = r.URL.Query().Get("subscription_id")
			req.Scope = r.URL.Query().Get("scope")
			req.IncludeArchived = r.URL.Query().Get("include_archived") == "true"
			req.Offset, _ = strconv.Atoi(r.URL.Query().Get("offset"))
			req.Limit, _ = strconv.Atoi(r.URL.Query().Get("limit"))
		} else if r.Method == http.MethodPost {
			if err := decodeMissionInternalJSON(w, r, &req); err != nil {
				return nil, httpError{status: 400, msg: err.Error()}
			}
			if path == "start" {
				op = "start"
			} else {
				parts := strings.Split(path, "/")
				if len(parts) != 2 {
					return nil, httpError{status: 404, msg: "mission operation not found"}
				}
				req.ID = parts[0]
				op = parts[1]
			}
			if !missionOperationWrites(op) {
				return nil, methodNotAllowed()
			}
		} else {
			return nil, methodNotAllowed()
		}
	}
	if operation, ok := missionOwnerOperations[op]; ok {
		if err := s.checkManagement(r, operation); err != nil {
			return nil, httpError{status: 403, msg: "owner_required: " + err.Error()}
		}
	}
	if op == "report" || op == "context" {
		return nil, httpError{status: 410, msg: "旧 Mission 协议已退役；反馈请使用 subs message"}
	}
	result, err := s.engine.MissionRecordCommand(r.Context(), op, req, r.Header.Get(ProxyTurnCapabilityHeader), owner)
	if err != nil {
		return nil, missionAPIError(err)
	}
	if missionOperationWrites(op) {
		s.Broadcast("mission_updated", missionBroadcast(result))
	}
	return result, nil
}

// missionBroadcast：接手码的明文只回给要它的那次请求，不进广播。
func missionBroadcast(result any) any {
	if command, ok := result.(*MissionCommandResult); ok && command != nil && command.Code != "" {
		public := *command
		public.Code = ""
		return &public
	}
	return result
}

// handleHandoff 是执行体和值守进程的入口。它们只凭交接 ID、接手码或租约标识说话，没有别的身份；
// 带着轮次身份来的一律拒绝，免得 Stand 或委托执行替自己接手。
func (s *Server) handleHandoff(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	if r.Header.Get(ProxyTurnCapabilityHeader) != "" || r.Header.Get(ProxySubscriptionHeader) != "" {
		return nil, httpError{status: http.StatusForbidden, msg: "executor_required"}
	}
	var req HandoffRequest
	if err := decodeMissionInternalJSON(w, r, &req); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: err.Error()}
	}
	op := strings.TrimPrefix(r.URL.Path, "/api/internal/handoff/")
	result, err := s.engine.HandoffCommand(r.Context(), op, req)
	if err != nil {
		return nil, missionAPIError(err)
	}
	if op != "wait" && op != "renew" {
		s.Broadcast("mission_updated", map[string]string{"handoff_id": result.HandoffID, "status": result.Status})
	}
	return result, nil
}

func (s *Server) handleSubscriptionMessage(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var req SubscriptionMessageRequest
	if err := decodeMissionInternalJSON(w, r, &req); err != nil {
		return nil, httpError{status: 400, msg: err.Error()}
	}
	owner := false
	if r.Header.Get(ProxyTurnCapabilityHeader) == "" {
		if err := requireLocalOwnerControl(r, s.ownerControlToken); err != nil {
			return nil, err
		}
		owner = true
	} else if req.ProxySubscriptionID != r.Header.Get(ProxySubscriptionHeader) {
		return nil, httpError{status: 403, msg: "subscription identity mismatch"}
	}
	result, err := s.engine.SendSubscriptionMessage(r.Context(), req, r.Header.Get(ProxyTurnCapabilityHeader), owner)
	if err != nil {
		return nil, missionAPIError(err)
	}
	return result, nil
}

func missionAPIError(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return httpError{status: 404, msg: "mission not found"}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, ErrStoreClosed) {
		// cc-stand 正在停：长轮询的客户端看到 503 就重连，不当成命令失败。
		return httpError{status: http.StatusServiceUnavailable, msg: "unavailable"}
	}
	// Only exact, public domain errors may cross the API boundary. Storage and
	// wrapped errors can contain paths or payloads, even when they include a
	// familiar word such as "denied".
	status := http.StatusBadRequest
	switch err.Error() {
	case "mission_access_denied", "mission_origin_required", "cross_subscription_messages_disabled", "turn_context_forbidden",
		"owner_required", "mission_cc_required", "mission_not_in_round", "listen_round_command_refused",
		"grant_required", "grant_suspended", "no_outbound":
		status = http.StatusForbidden
	case "stale_turn", "request_id_conflict", "participant_endpoint_changed", "turn_context_unavailable",
		"mission_archived", "already_answered", "pending_settled", "not_answered", "too_many_members",
		"already_claimed", "use instruct", "instructions_unreviewed", "verify_required", "nothing_to_verify", "watch_off":
		status = http.StatusConflict
	case "throttled":
		status = http.StatusTooManyRequests
	case "reply_message_not_found", "source_message_not_found", "question_not_found", "pending_not_found", "member_not_found", "cc_not_found",
		"handoff_not_found", "instruction_not_found":
		status = http.StatusNotFound
	case "source_subscription_unavailable", "subscription_unavailable", "invalid_target_subscription",
		"goal is required", "mission content is too large", "invalid mission scope", "unknown mission operation",
		"message content must contain 1 to 64000 bytes", "reply_message_scope_mismatch",
		"message_not_in_round", "mission brief is too long", "mission text is required", "mission note is too long",
		"invalid wait_for", "requester_missing", "condition_not_own", "use satisfy", "condition_self_answer",
		"condition_same_round", "answer_needs_unsure", "invalid archive reason", "on is required",
		"invalid reminder days", "user_id_required", "invalid change",
		"invalid grant dir", "invalid grant", "code_required", "code_invalid", "handoff_required", "event_required",
		"effect_required", "invalid report kind", "unknown handoff operation", "instruction_required",
		"holder_required", "invalid run outcome", "invalid watch change", "invalid watch limits":
		// Invalid user input remains actionable without exposing internal errors.
	default:
		return httpError{status: http.StatusInternalServerError, msg: "mission_command_failed"}
	}
	return httpError{status: status, msg: err.Error()}
}
