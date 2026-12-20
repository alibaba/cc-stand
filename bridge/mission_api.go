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
			if op != "start" && op != "update" && op != "archive" {
				return nil, methodNotAllowed()
			}
		} else {
			return nil, methodNotAllowed()
		}
	}
	if op == "report" || op == "context" {
		return nil, httpError{status: 410, msg: "旧 Mission 协议已退役；反馈请使用 subs message"}
	}
	result, err := s.engine.MissionRecordCommand(r.Context(), op, req, r.Header.Get(ProxyTurnCapabilityHeader), owner)
	if err != nil {
		return nil, missionAPIError(err)
	}
	if op == "start" || op == "update" || op == "archive" {
		s.Broadcast("mission_updated", result)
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
	// Only exact, public domain errors may cross the API boundary. Storage and
	// wrapped errors can contain paths or payloads, even when they include a
	// familiar word such as "denied".
	status := http.StatusBadRequest
	switch err.Error() {
	case "mission_access_denied", "mission_origin_required", "cross_subscription_messages_disabled", "turn_context_forbidden":
		status = http.StatusForbidden
	case "stale_turn", "request_id_conflict", "participant_endpoint_changed", "turn_context_unavailable":
		status = http.StatusConflict
	case "reply_message_not_found":
		status = http.StatusNotFound
	case "source_subscription_unavailable", "subscription_unavailable", "invalid_target_subscription",
		"goal is required", "mission content is too large", "invalid mission scope", "unknown mission operation",
		"message content must contain 1 to 64000 bytes", "reply_message_scope_mismatch":
		// Invalid user input remains actionable without exposing internal errors.
	default:
		return httpError{status: http.StatusInternalServerError, msg: "mission_command_failed"}
	}
	return httpError{status: status, msg: err.Error()}
}
