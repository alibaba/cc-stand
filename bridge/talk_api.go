package bridge

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

// talkCommands keeps the HTTP boundary independent of the lifecycle owner. The
// Engine owns all persistence, authorization, sending and original-App routing.
type talkCommands interface {
	StartTalk(context.Context, TalkStartRequest) (TalkStatus, error)
	SendTalk(context.Context, string, TalkSendRequest) (TalkStatus, error)
	CloseTalk(context.Context, string, TalkCloseRequest) (TalkStatus, error)
	TalkStatus(context.Context, string) (TalkStatus, error)
	ListTalks(context.Context) ([]TalkStatus, error)
}

// Temporary conversations are not YAML subscriptions. Their registered sends
// still belong in the ordinary Inbox, including after the lease ends. Checking
// both sides of ownership keeps a stray TalkID from making an orphan visible.
func talkOwnsInboxItem(talk *TalkRecord, item *InboxItem) bool {
	if talk == nil || item == nil || talk.ID != item.TalkID || talk.ID != item.SubscriptionID ||
		talk.Subscription.ID != talk.ID || item.TalkGeneration == 0 || item.TalkGeneration > talk.Generation {
		return false
	}
	for requestID, send := range talk.SendRequests {
		if requestID != "" && send.RequestID == requestID && send.ItemID == item.ID {
			return true
		}
	}
	return false
}

func (s *Server) handleTalk(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method == http.MethodPost && (r.URL.Path == "/api/talk/start" || strings.HasSuffix(r.URL.Path, "/send")) && !s.daemonHealth.Load() {
		if err := authorizeTalkCaller(r); err != nil {
			return nil, err
		}
		return nil, talkAPIError(&TalkError{Code: "daemon_stopped", Message: "消息监听未运行，请先启动 daemon"})
	}
	return handleTalkCommand(w, r, s.engine)
}

func authorizeTalkCaller(r *http.Request) error {
	if !programNotifyCallerIsLocal(r) {
		return httpError{status: http.StatusForbidden, msg: "talk 入口只接受本机调用"}
	}
	// The server's general CORS policy also serves the Web console. A browser
	// connecting to localhost is local at the socket layer, but does not acquire
	// the CLI's authority to bind an App conversation or submit outgoing plans.
	if r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" {
		return httpError{status: http.StatusForbidden, msg: "talk 入口仅供本机 CLI 调用"}
	}
	if r.Method != http.MethodGet &&
		(r.Header.Get(ProxyTurnCapabilityHeader) != "" || r.Header.Get(ProxySubscriptionHeader) != "") {
		return httpError{status: http.StatusForbidden, msg: "Proxy 不能调用 talk 修改会话"}
	}
	return nil
}

func handleTalkCommand(w http.ResponseWriter, r *http.Request, engine talkCommands) (any, error) {
	if err := authorizeTalkCaller(r); err != nil {
		return nil, err
	}
	var result any
	var err error
	switch r.URL.Path {
	case "/api/talk":
		if r.Method != http.MethodGet {
			return nil, methodNotAllowed()
		}
		result, err = engine.ListTalks(r.Context())
	case "/api/talk/start":
		if r.Method != http.MethodPost {
			return nil, methodNotAllowed()
		}
		var req TalkStartRequest
		if err := decodeTalkRequest(w, r, &req); err != nil {
			return nil, err
		}
		result, err = engine.StartTalk(r.Context(), req)
	default:
		if !strings.HasPrefix(r.URL.Path, "/api/talk/") {
			return nil, httpError{status: http.StatusNotFound, msg: "talk 操作不存在"}
		}
		id, operation := splitAPIPath(r.URL.Path, "/api/talk/")
		if strings.TrimSpace(id) == "" || strings.ContainsAny(id, "\\?#") || strings.Contains(operation, "/") {
			return nil, httpError{status: http.StatusNotFound, msg: "talk 操作不存在"}
		}
		switch operation {
		case "":
			if r.Method != http.MethodGet || strings.HasSuffix(r.URL.Path, "/") {
				return nil, methodNotAllowed()
			}
			result, err = engine.TalkStatus(r.Context(), id)
		case "send":
			if r.Method != http.MethodPost {
				return nil, methodNotAllowed()
			}
			var req TalkSendRequest
			if err := decodeTalkRequest(w, r, &req); err != nil {
				return nil, err
			}
			result, err = engine.SendTalk(r.Context(), id, req)
		case "close":
			if r.Method != http.MethodPost {
				return nil, methodNotAllowed()
			}
			var req TalkCloseRequest
			if err := decodeTalkRequest(w, r, &req); err != nil {
				return nil, err
			}
			result, err = engine.CloseTalk(r.Context(), id, req)
		default:
			return nil, httpError{status: http.StatusNotFound, msg: "talk 操作不存在"}
		}
	}
	if err != nil {
		return nil, talkAPIError(err)
	}
	return result, nil
}

func decodeTalkRequest(w http.ResponseWriter, r *http.Request, target any) error {
	// A valid 64 KiB UTF-8 message may expand to six times its size in JSON
	// escapes. Limit the envelope separately; the Engine owns the text limit.
	r.Body = http.MaxBytesReader(w, r.Body, 512*1024)
	if err := decodeStrictInternalJSON(r, target); err != nil {
		return httpError{status: http.StatusBadRequest, msg: "talk 请求体无效或过大"}
	}
	return nil
}

func talkAPIError(err error) error {
	var domain *TalkError
	if !errors.As(err, &domain) {
		// Storage, provider and wrapped errors may contain private payloads or
		// paths. Only the Engine's explicit public failures cross this boundary.
		return httpError{status: http.StatusInternalServerError, msg: "talk_command_failed"}
	}
	status := http.StatusBadRequest
	switch domain.Code {
	case "not_found":
		status = http.StatusNotFound
	case "conflict", "route_conflict", "stale_close", "pending_messages", "unresolved_send", "unresolved_delivery", "first_send_pending":
		status = http.StatusConflict
	case "daemon_stopped", "origin_unavailable", "platform_unavailable":
		status = http.StatusServiceUnavailable
	case "not_authorized":
		status = http.StatusForbidden
	}
	message := domain.Code
	if domain.Message != "" {
		message += ": " + domain.Message
	}
	return httpError{status: status, msg: message}
}
