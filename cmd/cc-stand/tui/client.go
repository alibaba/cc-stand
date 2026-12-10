package tui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// Client talks to a running `cc-stand server` over its Bridge HTTP API.
// It is the single transport the TUI uses; the TUI never reimplements
// bridge state logic (same contract the web console consumes).
type Client struct {
	baseURL string
	http    *http.Client
}

// NewClient builds a client for the given base URL (e.g. http://127.0.0.1:8420).
func NewClient(baseURL string) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		http:    &http.Client{Timeout: 30 * time.Second},
	}
}

// BaseURL returns the configured server base URL.
func (c *Client) BaseURL() string { return c.baseURL }

func (c *Client) do(ctx context.Context, method, path string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if isMutatingHTTPMethod(method) && isLoopbackControlURL(req.URL) {
		if token := strings.TrimSpace(os.Getenv(bridge.OwnerControlTokenEnv)); len(token) >= 32 {
			req.Header.Set(bridge.OwnerControlTokenHeader, token)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(data))
		if msg == "" {
			msg = resp.Status
		}
		return fmt.Errorf("%s %s: %s", method, path, msg)
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("decode %s: %w", path, err)
		}
	}
	return nil
}

func isMutatingHTTPMethod(method string) bool {
	switch strings.ToUpper(strings.TrimSpace(method)) {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func isLoopbackControlURL(target *url.URL) bool {
	if target == nil {
		return false
	}
	host := strings.TrimSpace(target.Hostname())
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// --- Status / health ---------------------------------------------------------

// StatusInfo mirrors GET /api/status.
type StatusInfo struct {
	App              string   `json:"app"`
	PID              int      `json:"pid"`
	Version          string   `json:"version"`
	Commit           string   `json:"commit"`
	BuildTime        string   `json:"build_time"`
	DataDir          string   `json:"data_dir"`
	ServerAddr       string   `json:"server_addr"`
	ConfigPath       string   `json:"config_path"`
	RegisteredAgents []string `json:"registered_agents"`
}

func (c *Client) Status(ctx context.Context) (StatusInfo, error) {
	var s StatusInfo
	err := c.do(ctx, http.MethodGet, "/api/status", nil, &s)
	return s, err
}

// DaemonStatus mirrors GET /api/daemon/status.
type DaemonStatus struct {
	Running bool `json:"running"`
	PID     int  `json:"pid"`
}

func (c *Client) DaemonStatus(ctx context.Context) (DaemonStatus, error) {
	var d DaemonStatus
	err := c.do(ctx, http.MethodGet, "/api/daemon/status", nil, &d)
	return d, err
}

func (c *Client) StartDaemon(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/api/daemon/start", nil, nil)
}

func (c *Client) StopDaemon(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/api/daemon/stop", nil, nil)
}

// PollOnce triggers a single poll and returns the number of new messages.
func (c *Client) PollOnce(ctx context.Context) (int, error) {
	var out struct {
		NewMessages int `json:"new_messages"`
	}
	err := c.do(ctx, http.MethodPost, "/api/poll-once", nil, &out)
	return out.NewMessages, err
}

func (c *Client) Self(ctx context.Context) (platformapi.SelfInfo, error) {
	var s platformapi.SelfInfo
	err := c.do(ctx, http.MethodGet, "/api/self", nil, &s)
	return s, err
}

// OverrideSelf 用户手动填工号反推当前用户 openDingTalkId。
// 用于 GetSelf 接口失败时自救:POST {user_id} → 后端反推 → 持久化到 store。
func (c *Client) OverrideSelf(ctx context.Context, userID string) (platformapi.SelfInfo, error) {
	var s platformapi.SelfInfo
	err := c.do(ctx, http.MethodPost, "/api/self/override", map[string]string{"user_id": userID}, &s)
	return s, err
}

// --- Subscriptions -----------------------------------------------------------

func (c *Client) ListSubscriptions(ctx context.Context) ([]dingconfig.SubscriptionConfig, error) {
	var subs []dingconfig.SubscriptionConfig
	err := c.do(ctx, http.MethodGet, "/api/subscriptions", nil, &subs)
	return subs, err
}

// MessagesPage mirrors GET /api/subscriptions/{id}/messages.
type MessagesPage struct {
	Messages   []platformapi.Message        `json:"messages"`
	Pending    []*bridge.InboxItem          `json:"pending"`
	HasMore    bool                         `json:"has_more"`
	NextBefore string                       `json:"next_before"`
	SyncError  *bridge.DWSAvailabilityIssue `json:"sync_error,omitempty"`
}

func (c *Client) SubscriptionMessages(ctx context.Context, subID string, before string, limit int) (MessagesPage, error) {
	var page MessagesPage
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if before != "" {
		q.Set("before", before)
	}
	path := "/api/subscriptions/" + url.PathEscape(subID) + "/messages"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	err := c.do(ctx, http.MethodGet, path, nil, &page)
	return page, err
}

// DirectSend posts a manual reply into the subscription (POST .../send).
func (c *Client) DirectSend(ctx context.Context, subID, content string) error {
	return c.do(ctx, http.MethodPost, "/api/subscriptions/"+url.PathEscape(subID)+"/send",
		map[string]string{"content": content}, nil)
}

// NewSession resets the proxy session for a subscription.
func (c *Client) NewSession(ctx context.Context, subID string) error {
	return c.do(ctx, http.MethodPost, "/api/subscriptions/"+url.PathEscape(subID)+"/new-session", nil, nil)
}

// StartProactive asks the proxy agent to act on a self-authored instruction,
// without needing an incoming message from a counterpart. Mirrors the web
// console's “主动发起” — the round still flows through the proxy and send policy.
func (c *Client) StartProactive(ctx context.Context, subID, content string) error {
	return c.do(ctx, http.MethodPost, "/api/subscriptions/"+url.PathEscape(subID)+"/proactive",
		map[string]string{"content": content}, nil)
}

// Contact mirrors a person search result (GET /api/search/person).
type Contact struct {
	Name           string `json:"name"`
	Nick           string `json:"nick"`
	UserID         string `json:"userId"`
	OpenDingTalkID string `json:"openDingTalkId"`
	Department     string `json:"department"`
	Profile        string `json:"profile,omitempty"`
}

// Group mirrors a group search result (GET /api/search/group).
type Group struct {
	Title              string `json:"title"`
	OpenConversationID string `json:"openConversationId"`
	MemberCount        int    `json:"memberCount"`
	MyRole             string `json:"myRole"`
	GroupType          string `json:"groupType"`
	Profile            string `json:"profile,omitempty"`
}

// ActiveConversation mirrors a top/unread conversation entry
// (GET /api/conversations/top). Source.Target / TargetOpenID for singleChat
// may be empty when aisearch can't resolve the peer — caller should disable
// picking such entries.
type ActiveConversation struct {
	ID          string                  `json:"id"`
	Title       string                  `json:"title"`
	Type        string                  `json:"type"`
	UnreadCount int                     `json:"unread_count"`
	Source      dingconfig.SourceConfig `json:"source"`
}

func (c *Client) SearchPerson(ctx context.Context, q string) ([]Contact, error) {
	var out []Contact
	err := c.do(ctx, http.MethodGet, "/api/search/person?q="+url.QueryEscape(q), nil, &out)
	return out, err
}

func (c *Client) SearchGroup(ctx context.Context, q string) ([]Group, error) {
	var out []Group
	err := c.do(ctx, http.MethodGet, "/api/search/group?q="+url.QueryEscape(q), nil, &out)
	return out, err
}

// TopConversations fetches the user's pinned conversations
// (GET /api/conversations/top?limit=N).
func (c *Client) TopConversations(ctx context.Context, limit int, excludeMuted bool) ([]ActiveConversation, error) {
	if limit <= 0 {
		limit = 50
	}
	q := url.Values{}
	q.Set("limit", strconv.Itoa(limit))
	if excludeMuted {
		q.Set("exclude-muted", "true")
	}
	var out []ActiveConversation
	err := c.do(ctx, http.MethodGet, "/api/conversations/top?"+q.Encode(), nil, &out)
	return out, err
}

// CreateSubscription posts a new subscription (POST /api/subscriptions). The
// server derives the ID from the source.
func (c *Client) CreateSubscription(ctx context.Context, sub dingconfig.SubscriptionConfig) (dingconfig.SubscriptionConfig, error) {
	var out dingconfig.SubscriptionConfig
	err := c.do(ctx, http.MethodPost, "/api/subscriptions", sub, &out)
	return out, err
}

// UpdateSubscription replaces a subscription (PUT /api/subscriptions/{id}).
func (c *Client) UpdateSubscription(ctx context.Context, id string, sub dingconfig.SubscriptionConfig) error {
	return c.do(ctx, http.MethodPut, "/api/subscriptions/"+url.PathEscape(id), sub, nil)
}

// GetConfig fetches the full runtime config (GET /api/config).
func (c *Client) GetConfig(ctx context.Context) (dingconfig.Config, error) {
	var cfg dingconfig.Config
	err := c.do(ctx, http.MethodGet, "/api/config", nil, &cfg)
	return cfg, err
}

// PutConfig replaces the full runtime config (PUT /api/config).
func (c *Client) PutConfig(ctx context.Context, cfg dingconfig.Config) error {
	return c.do(ctx, http.MethodPut, "/api/config", cfg, nil)
}

// --- Inbox -------------------------------------------------------------------

func (c *Client) ListInbox(ctx context.Context, subID string) ([]*bridge.InboxItem, error) {
	var items []*bridge.InboxItem
	path := "/api/inbox"
	if subID != "" {
		path += "?subscription_id=" + url.QueryEscape(subID)
	}
	err := c.do(ctx, http.MethodGet, path, nil, &items)
	return items, err
}

func (c *Client) GetInbox(ctx context.Context, id string) (*bridge.InboxItem, error) {
	var item bridge.InboxItem
	err := c.do(ctx, http.MethodGet, "/api/inbox/"+url.PathEscape(id), nil, &item)
	if err != nil {
		return nil, err
	}
	return &item, nil
}

// inboxAction posts a no-body action under /api/inbox/{id}/{action}.
func (c *Client) inboxAction(ctx context.Context, id, action string) error {
	return c.do(ctx, http.MethodPost, "/api/inbox/"+url.PathEscape(id)+"/"+action, nil, nil)
}

func (c *Client) Approve(ctx context.Context, id string) error {
	item, err := c.GetInbox(ctx, id)
	if err != nil {
		return err
	}
	body := map[string]string{}
	if item.ActionPlan != nil {
		body["plan_id"] = item.ActionPlan.PlanID
	}
	return c.do(ctx, http.MethodPost, "/api/inbox/"+url.PathEscape(id)+"/approve", body, nil)
}
func (c *Client) Ignore(ctx context.Context, id string) error {
	return c.inboxAction(ctx, id, "ignore")
}
func (c *Client) Interrupt(ctx context.Context, id string) error {
	return c.inboxAction(ctx, id, "interrupt")
}
func (c *Client) Reprocess(ctx context.Context, id string) error {
	return c.inboxAction(ctx, id, "reprocess")
}
func (c *Client) ConvertToDraft(ctx context.Context, id string) error {
	return c.inboxAction(ctx, id, "convert-to-draft")
}

// Reply sets/overrides the reply draft (and applies send policy).
func (c *Client) Reply(ctx context.Context, id, content string) error {
	return c.do(ctx, http.MethodPost, "/api/inbox/"+url.PathEscape(id)+"/reply",
		map[string]string{"content": content}, nil)
}

// AddInstruction injects a mid-flight steering instruction.
func (c *Client) AddInstruction(ctx context.Context, id, content string) error {
	return c.do(ctx, http.MethodPost, "/api/inbox/"+url.PathEscape(id)+"/instruction",
		map[string]string{"content": content}, nil)
}

// --- Execution sessions ------------------------------------------------------

func (c *Client) ListExecutionSessions(ctx context.Context) ([]bridge.ExecutionSessionInfo, error) {
	var sessions []bridge.ExecutionSessionInfo
	err := c.do(ctx, http.MethodGet, "/api/execution-sessions", nil, &sessions)
	return sessions, err
}

func (c *Client) ResetExecutionSession(ctx context.Context, key string) error {
	return c.do(ctx, http.MethodPost, "/api/execution-sessions/"+url.PathEscape(key)+"/new-session", nil, nil)
}

// ContinueExecutionSession asks the selected subscription Proxy to continue an
// existing Managed or discovered External Execution session. The server owns
// session validation and routing; the TUI never starts an execution directly.
func (c *Client) ContinueExecutionSession(ctx context.Context, key, subscriptionID, content string) error {
	return c.do(ctx, http.MethodPost, "/api/execution-sessions/"+url.PathEscape(key)+"/command",
		map[string]string{"subscription_id": subscriptionID, "content": content}, nil)
}

func (c *Client) ForkExecutionSession(ctx context.Context, key, subscriptionID, name, content string) error {
	return c.do(ctx, http.MethodPost, "/api/execution-sessions/"+url.PathEscape(key)+"/command",
		map[string]string{"subscription_id": subscriptionID, "content": content, "mode": "fork", "name": name}, nil)
}

// --- DWS ---------------------------------------------------------------------

func (c *Client) DWSStatus(ctx context.Context) (bridge.DWSStatusResponse, error) {
	var d bridge.DWSStatusResponse
	err := c.do(ctx, http.MethodGet, "/api/dws/status", nil, &d)
	return d, err
}

func (c *Client) DWSLogin(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/api/dws/login", nil, nil)
}

func (c *Client) DWSFix(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/api/dws/fix", nil, nil)
}

// DeviceLoginState mirrors the JSON of /api/dws/device-login*.
type DeviceLoginState struct {
	Status    string `json:"status"` // idle|starting|pending|success|error
	UserCode  string `json:"user_code"`
	VerifyURL string `json:"verification_uri_complete"`
	Message   string `json:"message"`
}

// StartDeviceLogin 发起一次设备码扫码登录，返回（含验证链接的）初始状态。
func (c *Client) StartDeviceLogin(ctx context.Context) (DeviceLoginState, error) {
	var s DeviceLoginState
	err := c.do(ctx, http.MethodPost, "/api/dws/device-login/start", nil, &s)
	return s, err
}

// DeviceLoginStatus 轮询设备码登录进度。
func (c *Client) DeviceLoginStatus(ctx context.Context) (DeviceLoginState, error) {
	var s DeviceLoginState
	err := c.do(ctx, http.MethodGet, "/api/dws/device-login", nil, &s)
	return s, err
}

// CancelDeviceLogin 取消进行中的设备码登录。
func (c *Client) CancelDeviceLogin(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/api/dws/device-login/cancel", nil, nil)
}

// --- SSE event stream --------------------------------------------------------

// SSEvent is one server-sent event from GET /api/events.
type SSEvent struct {
	Event string
	Data  json.RawMessage
}

// StreamEvents connects to /api/events and pushes parsed events onto out until
// ctx is cancelled or the connection drops. It returns the terminating error
// (context.Canceled on clean shutdown).
func (c *Client) StreamEvents(ctx context.Context, out chan<- SSEvent) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/events", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	// No client timeout for the long-lived stream.
	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("events: %s", resp.Status)
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var evName string
	var dataBuf strings.Builder
	flush := func() {
		if dataBuf.Len() == 0 && evName == "" {
			return
		}
		ev := SSEvent{Event: evName, Data: json.RawMessage(dataBuf.String())}
		select {
		case out <- ev:
		case <-ctx.Done():
		}
		evName = ""
		dataBuf.Reset()
	}
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, ":"):
			// comment / ping, ignore
		case strings.HasPrefix(line, "event:"):
			evName = strings.TrimSpace(line[len("event:"):])
		case strings.HasPrefix(line, "data:"):
			dataBuf.WriteString(strings.TrimSpace(line[len("data:"):]))
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return io.EOF
}
