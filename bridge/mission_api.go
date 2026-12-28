package bridge

import (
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
		path := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/missions"), "/")
		if id, name, _ := strings.Cut(path, "/"); missionOwnerOperations[name] != "" {
			return s.handleMissionOwnerOperation(w, r, id, name)
		}
		if err := s.checkManagement(r, checkpoint.OpMissionRecordsManage); err != nil {
			return nil, err
		}
		owner = true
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
	result, err := s.engine.MissionRecordCommand(r.Context(), op, req, r.Header.Get(ProxyTurnCapabilityHeader), owner)
	if err != nil {
		return nil, missionAPIError(err)
	}
	if missionOperationWrites(op) {
		s.Broadcast("mission_updated", result)
	}
	return result, nil
}

func missionOperationWrites(op string) bool {
	switch op {
	case "start", "update", "archive", "reopen", "note", "expect", "drop":
		return true
	}
	return false
}

// handleMissionOwnerOperation 是只给本人的操作，各按自己的操作名在检查点判定：全局 Agent 能改派 CC，
// 不能替本人确认，也开不了长期跟进、加不了要听的人。
func (s *Server) handleMissionOwnerOperation(w http.ResponseWriter, r *http.Request, id, op string) (any, error) {
	if err := s.checkManagement(r, missionOwnerOperations[op]); err != nil {
		return nil, err
	}
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var req MissionOwnerRequest
	if err := decodeMissionInternalJSON(w, r, &req); err != nil {
		return nil, httpError{status: 400, msg: err.Error()}
	}
	view, err := s.engine.MissionOwnerCommand(r.Context(), op, id, req)
	if err != nil {
		return nil, missionAPIError(err)
	}
	s.Broadcast("mission_updated", view)
	return view, nil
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
	// Only exact, public domain errors may cross the API boundary. Storage and
	// wrapped errors can contain paths or payloads, even when they include a
	// familiar word such as "denied".
	status := http.StatusBadRequest
	switch err.Error() {
	case "continuation_internal_only", "continuation_forbidden", "mission_access_denied", "mission_origin_required", "mission_cc_required", "mission_stand_unconfirmed", "condition_not_own", "cross_subscription_messages_disabled", "turn_context_forbidden":
		status = http.StatusForbidden
	case "stale_turn", "request_id_conflict", "mission_stand_changed", "mission_archived", "proposal_settled", "too_many_members", "requester_missing", "participant_endpoint_changed", "turn_context_unavailable":
		status = http.StatusConflict
	case "reply_message_not_found", "condition_not_found", "source_message_not_found":
		status = http.StatusNotFound
	case "throttled":
		status = http.StatusTooManyRequests
	case "source_subscription_unavailable", "subscription_unavailable", "invalid_target_subscription",
		"text is required", "text is too long", "mission brief is too long", "invalid wait_for", "member_not_found",
		"field does not belong to this command", "on is required", "invalid reminder days", "invalid change", "user_id_required",
		"message_not_in_round", "invalid archive reason", "goal is required", "mission content is too large", "invalid mission scope", "unknown mission operation",
		"message content must contain 1 to 64000 bytes", "reply_message_scope_mismatch":
		// Invalid user input remains actionable without exposing internal errors.
	default:
		return httpError{status: http.StatusInternalServerError, msg: "mission_command_failed"}
	}
	return httpError{status: status, msg: err.Error()}
}
