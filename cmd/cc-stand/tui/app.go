package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// Options configures the TUI.
type Options struct {
	BaseURL string // cc-stand server base URL, e.g. http://127.0.0.1:8420
	Version string // build version, shown in the title
}

type tab int

const (
	tabInbox tab = iota
	tabRuntime
	tabSettings
)

// screen is one of the top-level views. Each owns its own state and refresh.
type screen interface {
	Update(msg tea.Msg) (screen, tea.Cmd)
	View() string
	setSize(w, h int)
	// footerHints returns context keybindings for the footer.
	footerHints() string
}

type rootModel struct {
	client  *Client
	opts    Options
	sseCh   <-chan SSEvent
	width   int
	height  int
	active  tab
	screens map[tab]screen

	// shared header data
	status StatusInfo
	daemon DaemonStatus
	self   platformapi.SelfInfo
	dws    bridge.DWSStatusResponse

	statusLine string
	statusErr  bool
	statusAt   time.Time

	palette paletteState
	subForm *subForm

	ready   bool
	mouseOn bool // mouse capture on (wheel scroll) vs off (terminal text selection/copy)
}

func newRootModel(c *Client, sseCh <-chan SSEvent, opts Options) *rootModel {
	m := &rootModel{
		client:  c,
		opts:    opts,
		sseCh:   sseCh,
		active:  tabInbox,
		palette: newPalette(),
		subForm: newSubForm(c),
		mouseOn: false, // default OFF so terminal drag-select/copy works; ctrl+o enables wheel
	}
	m.screens = map[tab]screen{
		tabInbox:    newInboxScreen(c),
		tabRuntime:  newRuntimeScreen(c),
		tabSettings: newSettingsScreen(c),
	}
	return m
}

// toggleMouse switches between mouse capture (wheel scroll) and terminal text
// selection, so the user can drag-select and copy conversation text.
func (m *rootModel) toggleMouse() tea.Cmd {
	m.mouseOn = !m.mouseOn
	if m.mouseOn {
		m.setStatus("滚轮已开（拖选复制会被拦截，再按 ctrl+o 关）", false)
		return tea.EnableMouseCellMotion
	}
	m.setStatus("滚轮已关 — 现在可用终端拖选/复制文本", false)
	return tea.DisableMouse
}

// gotoTab switches the active screen and re-inits it.
func (m *rootModel) gotoTab(t tab) tea.Cmd {
	m.active = t
	return m.screens[t].(interface{ init() tea.Cmd }).init()
}

// allCommands gathers global + active-screen commands for the palette.
func (m *rootModel) allCommands() []paletteCommand {
	cmds := m.globalCommands()
	if cs, ok := m.screens[m.active].(commandSource); ok {
		cmds = append(cs.commands(), cmds...)
	}
	return cmds
}

func (m *rootModel) Init() tea.Cmd {
	return tea.Batch(
		loadStatusCmd(m.client),
		loadSubsCmd(m.client),
		waitForSSECmd(m.sseCh),
		tickEvery(8*time.Second),
		m.screens[m.active].(interface{ init() tea.Cmd }).init(),
	)
}

func waitForSSECmd(ch <-chan SSEvent) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return sseClosedMsg{}
		}
		return sseMsg{ev: ev}
	}
}

func (m *rootModel) bodyHeight() int {
	h := m.height - 3 // tab bar + status bar + footer
	if h < 1 {
		h = 1
	}
	return h
}

func (m *rootModel) setStatus(text string, isErr bool) {
	m.statusLine = text
	m.statusErr = isErr
	m.statusAt = time.Now()
}

func (m *rootModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.ready = true
		for _, s := range m.screens {
			s.setSize(m.width, m.bodyHeight())
		}
		m.subForm.setSize(m.width, m.height)
		return m, nil

	case tea.KeyMsg:
		// Overlays capture all keys first.
		if m.subForm.open {
			return m, m.subForm.update(msg)
		}
		if m.palette.open {
			return m, m.palette.update(msg)
		}
		// Active screen text-input mode (composing / editing) takes keys next.
		if blocker, ok := m.screens[m.active].(interface{ capturesInput() bool }); ok && blocker.capturesInput() {
			return m.delegate(msg)
		}
		switch msg.String() {
		case "ctrl+c", "q":
			return m, tea.Quit
		case "/", ":":
			m.palette.show(m.allCommands())
			return m, nil
		case "tab":
			return m, m.gotoTab((m.active + 1) % 3)
		case "shift+tab":
			return m, m.gotoTab((m.active + 2) % 3)
		case "?":
			m.palette.show(m.allCommands())
			return m, nil
		case "R":
			// global refresh
			return m, tea.Batch(loadStatusCmd(m.client), loadSubsCmd(m.client),
				m.screens[m.active].(interface{ init() tea.Cmd }).init())
		case "ctrl+o":
			// toggle mouse capture so the terminal can select/copy text
			return m, m.toggleMouse()
		}
		return m.delegate(msg)

	case tea.MouseMsg:
		// Overlays consume wheel scrolling so the page underneath stays put.
		if m.subForm.open {
			return m, m.subForm.updateMouse(msg)
		}
		if m.palette.open {
			return m, m.palette.updateMouse(msg)
		}
		return m.delegate(msg)

	case clipboardMsg:
		if msg.err != nil {
			m.setStatus("复制失败: "+msg.err.Error(), true)
		} else if msg.n > 0 {
			m.setStatus(fmt.Sprintf("已复制 %d 字到剪贴板", msg.n), false)
		}
		return m, nil

	case gotoTabMsg:
		return m, m.gotoTab(msg.tab)

	case openSubFormMsg:
		if msg.edit {
			m.subForm.showEdit(msg.sub)
		} else {
			m.subForm.showAdd()
		}
		return m, nil

	case jumpSubMsg, composeMsg, inspectorActionMsg:
		// these target the inbox; switch to it then deliver
		var cmd tea.Cmd
		if m.active != tabInbox {
			cmd = m.gotoTab(tabInbox)
		}
		s, c2 := m.screens[tabInbox].Update(msg)
		m.screens[tabInbox] = s
		return m, tea.Batch(cmd, c2)

	case subSearchMsg, subSavedMsg:
		cmd := m.subForm.update(msg)
		if sm, ok := msg.(subSavedMsg); ok && sm.err == nil {
			m.setStatus("subscription saved ✓", false)
			return m, tea.Batch(cmd, loadSubsCmd(m.client))
		}
		return m, cmd

	case statusMsg:
		if msg.err != nil {
			m.setStatus("server unreachable: "+msg.err.Error(), true)
		} else {
			m.status = msg.status
			m.daemon = msg.daemon
			m.self = msg.self
			m.dws = msg.dws
		}
		// Settings also renders this data; forward to the active screen.
		return m.delegate(msg)

	case sseMsg:
		// keep listening, then route the event
		cmds := []tea.Cmd{waitForSSECmd(m.sseCh)}
		if c := m.routeSSE(msg.ev); c != nil {
			cmds = append(cmds, c)
		}
		return m, tea.Batch(cmds...)

	case sseClosedMsg:
		// SSE manager reconnects on its own; just resume waiting.
		return m, waitForSSECmd(m.sseCh)

	case sseStatusMsg:
		// SSE dropped; sseManager retries with backoff. Surface the reason so
		// it is not swallowed (tickMsg keeps the rest of the UI fresh meanwhile).
		reason := "连接已关闭"
		if msg.err != nil {
			reason = msg.err.Error()
		}
		m.setStatus("SSE 断连，重连中: "+reason, true)
		return m, nil

	case tickMsg:
		// periodic refresh of header + active screen as an SSE fallback
		_, cmd := m.delegate(msg)
		return m, tea.Batch(loadStatusCmd(m.client), tickEvery(8*time.Second), cmd)

	case actionDoneMsg:
		if msg.err != nil {
			m.setStatus(msg.label+" failed: "+msg.err.Error(), true)
		} else {
			m.setStatus(msg.label+" ✓", false)
		}
		return m.delegate(msg)

	case errMsg:
		if msg.err != nil {
			m.setStatus(msg.scope+": "+msg.err.Error(), true)
		}
		return m.delegate(msg)
	}

	return m.delegate(msg)
}

// delegate forwards a message to the active screen.
func (m *rootModel) delegate(msg tea.Msg) (tea.Model, tea.Cmd) {
	s, cmd := m.screens[m.active].Update(msg)
	m.screens[m.active] = s
	return m, cmd
}

// routeSSE pushes server events into every screen so each can refresh.
func (m *rootModel) routeSSE(ev SSEvent) tea.Cmd {
	var cmds []tea.Cmd
	for t, s := range m.screens {
		ns, cmd := s.Update(sseMsg{ev: ev})
		m.screens[t] = ns
		if cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

func (m *rootModel) View() string {
	if !m.ready {
		return "Loading cc-stand TUI..."
	}
	// The sub form is a focused full-screen task.
	if m.subForm.open {
		return m.chrome(m.subForm.view())
	}
	// The palette docks as a bottom bar so the active page stays visible above it.
	if m.palette.open {
		avail := m.bodyHeight()
		dock := m.palette.dockHeight(avail)
		top := clampHeight(m.screens[m.active].View(), avail-dock)
		return m.chrome(top + "\n" + m.palette.viewDocked(m.width, dock))
	}
	return m.chrome(m.screens[m.active].View())
}

// clampHeight forces s to exactly n display lines (truncating or padding with
// blanks) so a docked overlay keeps the status bar/footer pinned to the bottom.
func clampHeight(s string, n int) string {
	if n < 0 {
		n = 0
	}
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[:n]
	}
	for len(lines) < n {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}

// chrome wraps a body with the tab bar, status bar and footer.
func (m *rootModel) chrome(body string) string {
	var b strings.Builder
	b.WriteString(m.renderTabBar())
	b.WriteString("\n")
	b.WriteString(body)
	b.WriteString("\n")
	b.WriteString(m.renderStatusBar())
	b.WriteString("\n")
	b.WriteString(m.renderFooter())
	return b.String()
}

func (m *rootModel) renderTabBar() string {
	title := appTitleStyle.Render("cc-stand")
	tabs := []struct {
		t     tab
		label string
	}{
		{tabInbox, "Inbox"},
		{tabRuntime, "Runtime"},
		{tabSettings, "Settings"},
	}
	var parts []string
	parts = append(parts, title)
	for _, tb := range tabs {
		if tb.t == m.active {
			parts = append(parts, tabActive.Render(tb.label))
		} else {
			parts = append(parts, tabInactive.Render(tb.label))
		}
	}
	ver := m.opts.Version
	if ver == "" {
		ver = m.status.Version
	}
	right := dimStyle.Render(m.client.BaseURL() + "  " + ver)
	left := lipgloss.JoinHorizontal(lipgloss.Center, parts...)
	gap := m.width - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		gap = 1
	}
	return left + strings.Repeat(" ", gap) + right
}

func (m *rootModel) renderStatusBar() string {
	dot := func(ok bool) string {
		if ok {
			return okStyle.Render("●")
		}
		return errorStyle.Render("●")
	}
	daemon := dot(m.daemon.Running) + " daemon"
	if m.daemon.Running {
		daemon += dimStyle.Render(fmt.Sprintf("(%d)", m.daemon.PID))
	}
	dws := dot(m.dws.Authenticated && m.dws.SelfOK) + " dws"
	who := "—"
	if m.self.Nick != "" {
		who = m.self.Nick
	} else if m.self.Name != "" {
		who = m.self.Name
	}
	left := fmt.Sprintf("%s   %s   %s %s", daemon, dws, dimStyle.Render("self:"), who)

	right := ""
	if m.statusLine != "" {
		if m.statusErr {
			right = errorStyle.Render(m.statusLine)
		} else {
			right = okStyle.Render(m.statusLine)
		}
	}
	gap := m.width - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		gap = 1
	}
	return left + strings.Repeat(" ", gap) + right
}

func (m *rootModel) renderFooter() string {
	hints := m.screens[m.active].footerHints()
	global := dimStyle.Render("/ 命令 • y 复制 • tab 切换 • R 刷新 • q 退出")
	if m.mouseOn {
		global = accentStyle.Render("🖱滚轮(ctrl+o关→拖选)") + dimStyle.Render(" • ") + global
	} else {
		global = okStyle.Render("🖱可拖选复制(ctrl+o开滚轮)") + dimStyle.Render(" • ") + global
	}
	gap := m.width - lipgloss.Width(hints) - lipgloss.Width(global)
	if gap < 1 {
		gap = 1
	}
	return footerStyle.Render(hints) + strings.Repeat(" ", gap) + global
}

// Run starts the TUI against the given server.
func Run(opts Options) error {
	c := NewClient(opts.BaseURL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sseCh := make(chan SSEvent, 128)
	m := newRootModel(c, sseCh, opts)
	// No WithMouseCellMotion: mouse starts uncaptured so the terminal can
	// drag-select/copy text natively (the common workflow). ctrl+o enables
	// wheel scrolling on demand.
	p := tea.NewProgram(m, tea.WithAltScreen())
	go sseManager(ctx, c, sseCh, p)
	_, err := p.Run()
	return err
}

// sseManager keeps a single SSE connection alive, reconnecting with backoff,
// forwarding decoded events onto ch until ctx is cancelled. Disconnect reasons
// are surfaced to the UI (sseStatusMsg) instead of being swallowed.
func sseManager(ctx context.Context, c *Client, ch chan<- SSEvent, p *tea.Program) {
	backoff := time.Second
	for ctx.Err() == nil {
		err := c.StreamEvents(ctx, ch)
		if ctx.Err() != nil {
			return
		}
		p.Send(sseStatusMsg{err: err})
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 10*time.Second {
			backoff *= 2
		}
	}
}

// ensure dingconfig import is used (SubscriptionConfig referenced across files).
var _ = dingconfig.SubscriptionConfig{}
