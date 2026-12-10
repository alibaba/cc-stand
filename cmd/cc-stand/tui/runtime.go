package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/internal/textutil"
)

const (
	maxLiveEvents                   = 200
	executionCatalogRefreshInterval = 30 * time.Second
)

type runtimeScreen struct {
	client *Client
	width  int
	height int

	sessions []bridge.ExecutionSessionInfo
	cur      int
	focusLog bool

	live    []liveEvent
	logVP   viewport.Model
	vpReady bool

	continuation textinput.Model
	continuing   bool
	inputMode    string
	forkName     string
	originCur    int

	lastCatalogRefresh time.Time
}

type liveEvent struct {
	at  time.Time
	rec bridge.EventRecord
}

func newRuntimeScreen(c *Client) *runtimeScreen {
	input := textinput.New()
	input.Prompt = "continue> "
	input.Placeholder = "继续所选 Execution（enter 提交 · esc 取消）"
	return &runtimeScreen{client: c, continuation: input}
}

func (s *runtimeScreen) init() tea.Cmd {
	return s.refreshExecutionSessions(true, time.Now())
}

func (s *runtimeScreen) capturesInput() bool { return s.continuing }

func (s *runtimeScreen) setSize(w, h int) {
	s.width = w
	s.height = h
	logW := w - sessionPaneWidth - 4
	if logW < 20 {
		logW = 20
	}
	logH := h - 3
	if logH < 1 {
		logH = 1
	}
	if !s.vpReady {
		s.logVP = viewport.New(logW, logH)
		s.vpReady = true
	} else {
		s.logVP.Width = logW
		s.logVP.Height = logH
	}
	s.continuation.Width = w - 12
	if s.continuation.Width < 12 {
		s.continuation.Width = 12
	}
	s.renderLog()
}

func (s *runtimeScreen) footerHints() string {
	if s.continuing {
		return "enter confirm • esc cancel"
	}
	return "↑/↓ sessions • r continue • f fork • [/] choose Proxy • n reset managed • c clear-log"
}

const sessionPaneWidth = 32

func (s *runtimeScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case execSessionsMsg:
		if msg.err == nil {
			s.sessions = msg.sessions
			if s.cur >= len(s.sessions) {
				s.cur = 0
			}
			s.clampOriginSelection()
			s.renderLog()
		}
		return s, nil

	case sseMsg:
		if msg.ev.Event == "agent_event" {
			var rec bridge.EventRecord
			if err := json.Unmarshal(msg.ev.Data, &rec); err == nil {
				s.appendLive(rec)
			}
			return s, nil
		}
		if strings.HasPrefix(msg.ev.Event, "inbox_") {
			// session statuses may have changed
			return s, s.refreshExecutionSessions(true, time.Now())
		}
		return s, nil

	case tickMsg:
		return s, s.refreshExecutionSessions(false, time.Time(msg))

	case actionDoneMsg:
		if msg.err == nil && msg.refresh {
			return s, s.refreshExecutionSessions(true, time.Now())
		}
		return s, nil

	case tea.KeyMsg:
		if s.continuing {
			return s.updateContinuation(msg)
		}
		switch msg.String() {
		case "up", "k":
			if s.focusLog {
				s.logVP.LineUp(1)
			} else if s.cur > 0 {
				s.cur--
				s.originCur = 0
				s.renderLog()
			}
		case "down", "j":
			if s.focusLog {
				s.logVP.LineDown(1)
			} else if s.cur < len(s.sessions)-1 {
				s.cur++
				s.originCur = 0
				s.renderLog()
			}
		case "enter":
			s.focusLog = !s.focusLog
		case "c":
			s.live = nil
			s.renderLog()
		case "n":
			if s.cur >= 0 && s.cur < len(s.sessions) && s.sessions[s.cur].Kind == "managed" {
				key := s.sessions[s.cur].Key
				return s, actionCmd("reset-session", "", false, func(ctx context.Context) error {
					return s.client.ResetExecutionSession(ctx, key)
				})
			}
		case "r":
			s.startContinuation()
		case "f":
			s.startFork()
		case "[":
			s.moveOriginSelection(-1)
		case "]":
			s.moveOriginSelection(1)
		}
		return s, nil
	}
	return s, nil
}

// refreshExecutionSessions keeps explicit state changes responsive while
// preventing the global eight-second TUI fallback tick from repeatedly
// launching provider discovery processes. Adoption still performs its own
// request-scoped revalidation on the server.
func (s *runtimeScreen) refreshExecutionSessions(force bool, now time.Time) tea.Cmd {
	if now.IsZero() {
		now = time.Now()
	}
	if !force && !s.lastCatalogRefresh.IsZero() && now.Before(s.lastCatalogRefresh.Add(executionCatalogRefreshInterval)) {
		return nil
	}
	s.lastCatalogRefresh = now
	return loadExecSessionsCmd(s.client)
}

func (s *runtimeScreen) commands() []paletteCommand {
	cmds := []paletteCommand{
		{"Clear event log", "clear the live agent-event log", func() tea.Cmd { s.live = nil; s.renderLog(); return nil }},
	}
	if s.cur >= 0 && s.cur < len(s.sessions) {
		session := s.sessions[s.cur]
		if session.CanContinue && len(session.Subscriptions) > 0 {
			cmds = append(cmds, paletteCommand{"Continue execution session", "send a follow-up through its subscription Proxy", func() tea.Cmd {
				s.startContinuation()
				return textinput.Blink
			}})
		}
		if canForkExecutionSession(session) && len(session.Subscriptions) > 0 {
			cmds = append(cmds, paletteCommand{"Fork execution session", "create an independent provider session in the same workdir", func() tea.Cmd {
				s.startFork()
				return textinput.Blink
			}})
		}
		if session.Kind == "managed" {
			key := session.Key
			cmds = append(cmds, paletteCommand{"Reset execution session", "new session for the selected managed workdir", func() tea.Cmd {
				return actionCmd("reset-session", "", false, func(ctx context.Context) error { return s.client.ResetExecutionSession(ctx, key) })
			}})
		}
	}
	return cmds
}

func (s *runtimeScreen) startContinuation() {
	if s.cur < 0 || s.cur >= len(s.sessions) {
		return
	}
	session := s.sessions[s.cur]
	if !session.CanContinue || len(session.Subscriptions) == 0 {
		return
	}
	s.continuing = true
	s.inputMode = "continue"
	s.continuation.Prompt = "continue> "
	s.continuation.Placeholder = "继续所选 Execution（enter 提交 · esc 取消）"
	s.continuation.SetValue("")
	s.continuation.Focus()
}

func canForkExecutionSession(session bridge.ExecutionSessionInfo) bool {
	return session.AgentSessionID != "" && (session.CanContinue || session.Kind == "managed")
}

func (s *runtimeScreen) startFork() {
	if s.cur < 0 || s.cur >= len(s.sessions) || len(s.sessions[s.cur].Subscriptions) == 0 || !canForkExecutionSession(s.sessions[s.cur]) {
		return
	}
	s.continuing = true
	s.inputMode = "fork-name"
	s.forkName = ""
	s.continuation.Prompt = "fork name> "
	s.continuation.Placeholder = "新会话名称（enter 继续 · esc 取消）"
	s.continuation.SetValue("")
	s.continuation.Focus()
}

func (s *runtimeScreen) updateContinuation(msg tea.KeyMsg) (screen, tea.Cmd) {
	switch msg.String() {
	case "esc":
		s.continuing = false
		s.inputMode = ""
		s.continuation.Blur()
		return s, nil
	case "enter":
		content := strings.TrimSpace(s.continuation.Value())
		if s.inputMode == "fork-name" {
			if content == "" {
				return s, nil
			}
			s.forkName = content
			s.inputMode = "fork-task"
			s.continuation.Prompt = "fork task> "
			s.continuation.Placeholder = "新分叉的任务（enter 提交 · esc 取消）"
			s.continuation.SetValue("")
			return s, nil
		}
		if content == "" || s.cur < 0 || s.cur >= len(s.sessions) {
			return s, nil
		}
		session := s.sessions[s.cur]
		if (s.inputMode == "continue" && !session.CanContinue) || (s.inputMode == "fork-task" && !canForkExecutionSession(session)) || len(session.Subscriptions) == 0 {
			return s, nil
		}
		key, subscriptionID := session.Key, s.selectedOriginSubscription()
		if subscriptionID == "" {
			return s, nil
		}
		s.continuing = false
		mode, forkName := s.inputMode, s.forkName
		s.inputMode = ""
		s.continuation.SetValue("")
		s.continuation.Blur()
		if mode == "fork-task" {
			return s, actionCmd("fork-execution", "", true, func(ctx context.Context) error {
				return s.client.ForkExecutionSession(ctx, key, subscriptionID, forkName, content)
			})
		}
		return s, actionCmd("continue-execution", "", true, func(ctx context.Context) error {
			return s.client.ContinueExecutionSession(ctx, key, subscriptionID, content)
		})
	}
	var cmd tea.Cmd
	s.continuation, cmd = s.continuation.Update(msg)
	return s, cmd
}

func (s *runtimeScreen) clampOriginSelection() {
	if s.cur < 0 || s.cur >= len(s.sessions) || len(s.sessions[s.cur].Subscriptions) == 0 {
		s.originCur = 0
		return
	}
	if s.originCur < 0 || s.originCur >= len(s.sessions[s.cur].Subscriptions) {
		s.originCur = 0
	}
}

func (s *runtimeScreen) moveOriginSelection(delta int) {
	if s.cur < 0 || s.cur >= len(s.sessions) {
		return
	}
	count := len(s.sessions[s.cur].Subscriptions)
	if count < 2 {
		return
	}
	s.originCur = (s.originCur + delta + count) % count
}

func (s *runtimeScreen) selectedOriginSubscription() string {
	s.clampOriginSelection()
	if s.cur < 0 || s.cur >= len(s.sessions) || len(s.sessions[s.cur].Subscriptions) == 0 {
		return ""
	}
	return s.sessions[s.cur].Subscriptions[s.originCur]
}

func (s *runtimeScreen) appendLive(rec bridge.EventRecord) {
	s.live = append(s.live, liveEvent{at: time.Now(), rec: rec})
	if len(s.live) > maxLiveEvents {
		s.live = s.live[len(s.live)-maxLiveEvents:]
	}
	s.renderLog()
	s.logVP.GotoBottom()
}

func (s *runtimeScreen) renderLog() {
	if !s.vpReady {
		return
	}
	if len(s.live) == 0 {
		s.logVP.SetContent(dimStyle.Render("Waiting for agent events… (live stream)"))
		return
	}
	recs := make([]bridge.EventRecord, 0, len(s.live))
	for _, l := range s.live {
		if s.liveEventMatchesSelectedSession(l.rec) {
			recs = append(recs, l.rec)
		}
	}
	if len(recs) == 0 {
		s.logVP.SetContent(dimStyle.Render("Waiting for events from the selected execution session…"))
		return
	}
	s.logVP.SetContent(renderEvents(recs, s.logVP.Width))
}

func (s *runtimeScreen) liveEventMatchesSelectedSession(rec bridge.EventRecord) bool {
	if rec.Role != "execution" || s.cur < 0 || s.cur >= len(s.sessions) {
		return false
	}
	selected := s.sessions[s.cur]
	if rec.ExecutionSessionID != "" {
		return rec.ExecutionSessionID == selected.SessionID
	}
	if rec.SessionID != "" && selected.AgentSessionID != "" {
		return rec.SessionID == selected.AgentSessionID
	}
	// Legacy records lack both bridge and provider ids. They are only safe to
	// display when the catalog contains a single possible execution session.
	return rec.SessionID == "" && len(s.sessions) == 1
}

func (s *runtimeScreen) View() string {
	if !s.vpReady {
		return "Loading..."
	}
	left := s.renderSessions()
	right := s.renderRightPane()
	return lipgloss.JoinHorizontal(lipgloss.Top, left, right) + "\n" + s.renderContinuationBar()
}

func (s *runtimeScreen) renderSessions() string {
	var b strings.Builder
	b.WriteString(headerStyle.Render("Execution sessions"))
	b.WriteString("\n")
	for i, sess := range s.sessions {
		st := dimStyle
		switch sess.Status {
		case "running":
			st = accentStyle
		case "failed":
			st = errorStyle
		case "idle":
			st = okStyle
		}
		name := strings.TrimSpace(sess.Name)
		if name == "" {
			name = workdirShort(sess.AgentWorkDir)
		}
		kind := "M"
		if sess.Kind == "external" {
			kind = "E"
		}
		line := fmt.Sprintf("  %s %s %s", st.Render("●"), dimStyle.Render(kind), textutil.Truncate(name, sessionPaneWidth-10))
		if i == s.cur && !s.focusLog {
			line = selectedRow.Render(fmt.Sprintf("▸ %s %s %s", st.Render("●"), kind, textutil.Truncate(name, sessionPaneWidth-10)))
		}
		b.WriteString(line)
		b.WriteString("\n")
	}
	if len(s.sessions) == 0 {
		b.WriteString(dimStyle.Render("  (no active sessions)"))
		b.WriteString("\n")
	}

	// detail of selected
	if s.cur >= 0 && s.cur < len(s.sessions) {
		sess := s.sessions[s.cur]
		b.WriteString("\n")
		b.WriteString(dimStyle.Render(strings.Repeat("─", sessionPaneWidth-2)))
		b.WriteString("\n")
		b.WriteString(accentStyle.Render("kind: ") + defaultString(sess.Kind, "managed") + "\n")
		if sess.AgentType != "" {
			b.WriteString(accentStyle.Render("agent: ") + sess.AgentType + "\n")
		}
		if sess.AgentConfigName != "" {
			b.WriteString(accentStyle.Render("config: ") + textutil.Truncate(sess.AgentConfigName, sessionPaneWidth-10) + "\n")
		}
		providerID := sess.AgentSessionID
		if providerID == "" {
			providerID = sess.SessionID
		}
		if providerID != "" {
			b.WriteString(accentStyle.Render("session: ") + textutil.Truncate(providerID, sessionPaneWidth-11) + "\n")
		}
		status := sess.Status
		if sess.StatusSource != "" {
			status += " (" + sess.StatusSource + ")"
		}
		b.WriteString(accentStyle.Render("status: ") + textutil.Truncate(status, sessionPaneWidth-10) + "\n")
		if sess.ProviderSource != "" {
			b.WriteString(accentStyle.Render("source: ") + textutil.Truncate(sess.ProviderSource, sessionPaneWidth-10) + "\n")
		}
		if sess.CanContinue {
			b.WriteString(okStyle.Render("continue: yes") + "\n")
		} else if sess.BlockedReason != "" {
			b.WriteString(errorStyle.Render("blocked: ") + wrapIndent(sess.BlockedReason, 0, sessionPaneWidth-2) + "\n")
		}
		task := strings.TrimSpace(sess.CurrentTask)
		if task == "" {
			task = strings.TrimSpace(sess.Summary)
		}
		if task == "" {
			task = strings.TrimSpace(sess.LastResult)
		}
		if task != "" {
			b.WriteString(accentStyle.Render("task: ") + wrapIndent(task, 0, sessionPaneWidth-2) + "\n")
		}
		if sess.LastEventAt != "" {
			b.WriteString(accentStyle.Render("last: ") + textutil.Truncate(sess.LastEventAt, sessionPaneWidth-8) + "\n")
		}
		if len(sess.Subscriptions) > 0 {
			origin := s.selectedOriginSubscription()
			b.WriteString(accentStyle.Render("proxy: ") + textutil.Truncate(origin, sessionPaneWidth-9))
			if len(sess.Subscriptions) > 1 {
				b.WriteString(dimStyle.Render(fmt.Sprintf(" (%d; [ / ])", len(sess.Subscriptions))))
			}
			b.WriteString("\n")
		}
		workDir := sess.AgentWorkDir
		if workDir == "" {
			workDir = sess.WorkDir
		}
		b.WriteString(dimStyle.Render(wrapIndent(workDir, 0, sessionPaneWidth-2)))
	}

	border := paneBorder
	if !s.focusLog {
		border = paneFocus
	}
	return border.Width(sessionPaneWidth).Height(s.height - 3).Render(b.String())
}

func (s *runtimeScreen) renderRightPane() string {
	title := headerStyle.Render("Live agent events")
	body := title + "\n" + s.logVP.View()
	border := paneBorder
	if s.focusLog {
		border = paneFocus
	}
	w := s.width - sessionPaneWidth - 4
	if w < 20 {
		w = 20
	}
	return border.Width(w).Height(s.height - 3).Render(body)
}

func (s *runtimeScreen) renderContinuationBar() string {
	if s.continuing {
		return accentStyle.Render(s.continuation.View())
	}
	if s.cur < 0 || s.cur >= len(s.sessions) {
		return dimStyle.Render("r: select an Execution session to continue")
	}
	session := s.sessions[s.cur]
	if session.CanContinue && len(session.Subscriptions) > 0 {
		origin := s.selectedOriginSubscription()
		return dimStyle.Render("r: continue • f: fork through Proxy " + origin + "  •  [ / ] choose Proxy")
	}
	if canForkExecutionSession(session) && len(session.Subscriptions) > 0 {
		return dimStyle.Render("f: fork through Proxy " + s.selectedOriginSubscription())
	}
	reason := strings.TrimSpace(session.BlockedReason)
	if reason == "" && len(session.Subscriptions) == 0 {
		reason = "no eligible subscription"
	}
	if reason == "" {
		reason = "continuation unavailable"
	}
	return dimStyle.Render("continue unavailable: " + reason)
}

func defaultString(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func workdirShort(p string) string {
	if p == "" {
		return "(unknown)"
	}
	parts := strings.Split(strings.TrimRight(p, "/"), "/")
	if len(parts) <= 2 {
		return p
	}
	return ".../" + strings.Join(parts[len(parts)-2:], "/")
}
