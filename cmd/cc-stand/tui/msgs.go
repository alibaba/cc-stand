package tui

import (
	"context"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// opTimeout bounds a single API call issued from a tea.Cmd.
const opTimeout = 25 * time.Second

func opCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), opTimeout)
}

// --- inbound messages (results of async work) --------------------------------

type errMsg struct {
	scope string // which screen/action produced it
	err   error
}

type statusMsg struct {
	status StatusInfo
	daemon DaemonStatus
	self   platformapi.SelfInfo
	dws    bridge.DWSStatusResponse
	err    error
}

type subsLoadedMsg struct {
	subs []dingconfig.SubscriptionConfig
	err  error
}

type inboxLoadedMsg struct {
	subID string
	items []*bridge.InboxItem
	err   error
}

type messagesLoadedMsg struct {
	subID  string
	page   MessagesPage
	append bool // true when paginating older messages
	err    error
}

type itemLoadedMsg struct {
	item *bridge.InboxItem
	err  error
}

type execSessionsMsg struct {
	sessions []bridge.ExecutionSessionInfo
	err      error
}

// actionDoneMsg is the result of a write action (approve/ignore/reply/...).
type actionDoneMsg struct {
	label   string // human-readable action label for the status line
	refresh bool   // whether the caller should refresh after success
	itemID  string
	err     error
}

// sseMsg carries one decoded server-sent event into the Bubble Tea loop.
type sseMsg struct{ ev SSEvent }

// sseClosedMsg signals the SSE channel closed (reconnect handled by sseManager).
type sseClosedMsg struct{}

// sseStatusMsg surfaces an SSE (dis)connection reason to the status bar so it is
// not silently swallowed — making reconnect issues debuggable.
type sseStatusMsg struct{ err error }

// tickMsg drives periodic polling as an SSE fallback.
type tickMsg time.Time

func tickEvery(d time.Duration) tea.Cmd {
	return tea.Tick(d, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// --- command constructors ----------------------------------------------------

func loadStatusCmd(c *Client) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := opCtx()
		defer cancel()
		var out statusMsg
		out.status, out.err = c.Status(ctx)
		if d, err := c.DaemonStatus(ctx); err == nil {
			out.daemon = d
		}
		if s, err := c.Self(ctx); err == nil {
			out.self = s
		}
		if d, err := c.DWSStatus(ctx); err == nil {
			out.dws = d
		}
		return out
	}
}

func loadSubsCmd(c *Client) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := opCtx()
		defer cancel()
		subs, err := c.ListSubscriptions(ctx)
		return subsLoadedMsg{subs: subs, err: err}
	}
}

func loadInboxCmd(c *Client, subID string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := opCtx()
		defer cancel()
		items, err := c.ListInbox(ctx, subID)
		return inboxLoadedMsg{subID: subID, items: items, err: err}
	}
}

func loadMessagesCmd(c *Client, subID, before string, appendOlder bool) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		page, err := c.SubscriptionMessages(ctx, subID, before, 80)
		return messagesLoadedMsg{subID: subID, page: page, append: appendOlder, err: err}
	}
}

func loadItemCmd(c *Client, id string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := opCtx()
		defer cancel()
		item, err := c.GetInbox(ctx, id)
		return itemLoadedMsg{item: item, err: err}
	}
}

func loadExecSessionsCmd(c *Client) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := opCtx()
		defer cancel()
		sessions, err := c.ListExecutionSessions(ctx)
		return execSessionsMsg{sessions: sessions, err: err}
	}
}

// actionCmd runs a write action and reports its result.
func actionCmd(label, itemID string, refresh bool, fn func(context.Context) error) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := opCtx()
		defer cancel()
		err := fn(ctx)
		return actionDoneMsg{label: label, refresh: refresh, itemID: itemID, err: err}
	}
}

// --- DWS 设备码扫码登录 -------------------------------------------------------

// deviceLoginMsg 携带一次设备码登录的最新状态（start 或 poll 的结果）。
type deviceLoginMsg struct {
	state DeviceLoginState
	err   error
}

// deviceLoginTickMsg 驱动设备码登录的状态轮询。
type deviceLoginTickMsg struct{}

func startDeviceLoginCmd(c *Client) tea.Cmd {
	return func() tea.Msg {
		// start 端会等待验证链接出现（最多 ~12s），需放宽超时。
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		st, err := c.StartDeviceLogin(ctx)
		return deviceLoginMsg{state: st, err: err}
	}
}

func pollDeviceLoginCmd(c *Client) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := opCtx()
		defer cancel()
		st, err := c.DeviceLoginStatus(ctx)
		return deviceLoginMsg{state: st, err: err}
	}
}

func deviceLoginTickCmd() tea.Cmd {
	return tea.Tick(2500*time.Millisecond, func(time.Time) tea.Msg { return deviceLoginTickMsg{} })
}
