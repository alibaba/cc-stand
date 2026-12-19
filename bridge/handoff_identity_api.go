package bridge

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// HandoffIdentity is submission context, not an external task or its status.
type HandoffIdentity struct {
	SubscriptionID string `json:"subscription_id"`
	RequestID      string `json:"request_id"`
}

func (s *Server) handleInternalHandoffIdentity(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		ProxySubscriptionID string `json:"proxy_subscription_id"`
		Title               string `json:"title"`
		Description         string `json:"description"`
		StableKey           string `json:"stable_key,omitempty"`
	}
	if err := decodeMissionInternalJSON(w, r, &body); err != nil {
		return nil, err
	}
	if strings.TrimSpace(body.Title) == "" || strings.TrimSpace(body.Description) == "" {
		return nil, httpError{status: http.StatusBadRequest, msg: "任务标题和内容不能为空"}
	}
	turn, err := s.engine.ResolveProxyTurnContext(body.ProxySubscriptionID)
	if err != nil {
		return nil, err
	}
	if capability := strings.TrimSpace(r.Header.Get(ProxyTurnCapabilityHeader)); capability == "" || capability != turn.Capability {
		return nil, errors.New("stale_turn")
	}
	// A structured pair avoids ambiguous concatenation and preserves the exact
	// content used by the caller. The server owns the data directory, including
	// a runtime --data-dir override that a CLI config read would miss.
	task, err := json.Marshal([2]string{body.Title, body.Description})
	if err != nil {
		return nil, err
	}
	// 绑定值是处理键；交接标识按对话记账。
	subID := proxyBindingScope(body.ProxySubscriptionID)
	var id string
	switch {
	case body.StableKey != "" && strings.TrimSpace(body.StableKey) == "":
		return nil, httpError{status: http.StatusBadRequest, msg: "业务键不能为空"}
	case strings.TrimSpace(body.StableKey) != "":
		id, err = EnsureStableHandoffIdentity(s.engine.Config().Runtime.DataDir, subID, body.StableKey, string(task))
	default:
		id, err = EnsureHandoffIdentity(s.engine.Config().Runtime.DataDir, subID, turn.ItemID, string(task))
	}
	if errors.Is(err, ErrHandoffStableKeyConflict) {
		return nil, httpError{status: http.StatusConflict, msg: err.Error()}
	}
	if errors.Is(err, ErrHandoffStableKeyInvalid) {
		return nil, httpError{status: http.StatusBadRequest, msg: "业务键无效：必须以字母或数字开头，其余只允许字母、数字和 . _ : @ / -，最长 128 个字符，区分大小写"}
	}
	if err != nil {
		return nil, err
	}
	return HandoffIdentity{SubscriptionID: subID, RequestID: id}, nil
}
