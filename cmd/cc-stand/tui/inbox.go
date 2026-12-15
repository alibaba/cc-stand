package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/internal/textutil"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// inboxPane identifies which of the three panes has focus.
type inboxPane int

const (
	paneSubs inboxPane = iota
	paneTimeline
	paneInspector
)

// editMode is the active text-entry overlay, if any.
type editMode int

const (
	editNone editMode = iota
	editDraft
	editInstruction
	editSend
)

type inboxScreen struct {
	client *Client
	width  int
	height int

	subs     []dingconfig.SubscriptionConfig
	subCur   int
	focus    inboxPane
	loadedAt map[string]bool

	messages   []platformapi.Message
	pending    []*bridge.InboxItem
	hasMore    bool
	nextBefore string

	// inspector
	timelineCur int   // selected message index into timelineMessages(); -1 = none
	msgLine     []int // start line of each message in the rendered timeline (for scroll)
	rows        []timelineRow
	selItem     *bridge.InboxItem

	timeline  viewport.Model
	inspector viewport.Model
	vpReady   bool

	edit   editMode
	editor textarea.Model

	// chat-style compose bar at the bottom of the conversation
	compose      textinput.Model
	composing    bool
	composeAgent bool // false = send as me (DirectSend); true = ask agent (proactive)

	// localEchoes are messages sent from the TUI, shown immediately so the user
	// sees them without waiting for the 30s poll round-trip. They survive
	// reloads and drop out once the real synced message carries the same content.
	localEchoes []platformapi.Message

	loading bool
}

// timelineRow is either a plain message or a pending inbox item.
type timelineRow struct {
	isItem bool
	msg    platformapi.Message
	item   *bridge.InboxItem
}

func newInboxScreen(c *Client) *inboxScreen {
	ta := textarea.New()
	ta.Prompt = "│ "
	ta.CharLimit = 0
	ta.ShowLineNumbers = false
	ci := textinput.New()
	ci.Prompt = "> "
	ci.Placeholder = "message this chat (enter send · esc cancel)"
	return &inboxScreen{
		client:      c,
		focus:       paneSubs,
		loadedAt:    map[string]bool{},
		timelineCur: -1,
		editor:      ta,
		compose:     ci,
	}
}

func (s *inboxScreen) init() tea.Cmd {
	return loadSubsCmd(s.client)
}

func (s *inboxScreen) capturesInput() bool { return s.edit != editNone || s.composing }

func (s *inboxScreen) setSize(w, h int) {
	s.width = w
	s.height = h
	s.layout()
}

func (s *inboxScreen) footerHints() string {
	if s.composing {
		return "enter send/run • tab 切换发送方式 • esc cancel"
	}
	if s.edit != editNone {
		return "esc cancel • ctrl+s submit"
	}
	switch s.focus {
	case paneSubs:
		return "↑/↓ subs • 1-9 jump • →/enter open • e 编辑配置 • c compose • / commands"
	case paneTimeline:
		return "↑/↓ 选消息 • y 复制 • 1-9/[ ] 选待处理 • enter 打开 • pgup/pgdn 滚动 • g 更早"
	case paneInspector:
		return "[ ] 切换待处理 • a 批准发送 • e 改草稿 • r 加指令 • x 忽略 • p 重跑 • esc 返回 • / cmds"
	}
	return ""
}

const subsPaneWidth = 26

func (s *inboxScreen) layout() {
	if s.width <= 0 || s.height <= 0 {
		return
	}
	innerH := s.height - 3 // 2 pane border + 1 compose bar
	if innerH < 1 {
		innerH = 1
	}
	rightW := s.width - subsPaneWidth - 2
	if rightW < 20 {
		rightW = 20
	}
	tlW := rightW/2 - 2
	insW := rightW - tlW - 4
	if tlW < 10 {
		tlW = 10
	}
	if insW < 10 {
		insW = 10
	}
	if !s.vpReady {
		s.timeline = viewport.New(tlW, innerH)
		s.inspector = viewport.New(insW, innerH)
		s.vpReady = true
	} else {
		s.timeline.Width = tlW
		s.timeline.Height = innerH
		s.inspector.Width = insW
		s.inspector.Height = innerH
	}
	s.editor.SetWidth(rightW)
	s.editor.SetHeight(innerH - 2)
	s.compose.Width = s.width - 4
	s.renderTimeline()
	s.renderInspector()
}

// paneInnerH is the viewport content height (leaves room for borders + compose).
func (s *inboxScreen) paneInnerH() int {
	h := s.height - 3
	if h < 1 {
		h = 1
	}
	return h
}

func (s *inboxScreen) curSub() (dingconfig.SubscriptionConfig, bool) {
	if s.subCur < 0 || s.subCur >= len(s.subs) {
		return dingconfig.SubscriptionConfig{}, false
	}
	return s.subs[s.subCur], true
}

func (s *inboxScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case subsLoadedMsg:
		if msg.err != nil {
			return s, func() tea.Msg { return errMsg{scope: "subscriptions", err: msg.err} }
		}
		s.subs = msg.subs
		if s.subCur >= len(s.subs) {
			s.subCur = 0
		}
		s.renderInspector() // reflect the selected sub's config in the inspector
		if sub, ok := s.curSub(); ok && !s.loadedAt[sub.ID] {
			return s, s.loadCurrent()
		}
		return s, nil

	case messagesLoadedMsg:
		if sub, ok := s.curSub(); !ok || msg.subID != sub.ID {
			return s, nil
		}
		s.loading = false
		if msg.err != nil {
			return s, func() tea.Msg { return errMsg{scope: "messages", err: msg.err} }
		}
		if msg.append {
			s.messages = append(msg.page.Messages, s.messages...)
		} else {
			s.messages = msg.page.Messages
		}
		s.pending = msg.page.Pending
		s.hasMore = msg.page.HasMore
		s.nextBefore = msg.page.NextBefore
		s.loadedAt[msg.subID] = true
		s.rebuildRows()
		if !msg.append {
			s.timeline.GotoBottom()
		}
		return s, nil

	case itemLoadedMsg:
		if msg.err == nil && msg.item != nil {
			// refresh the selected item and any matching pending entry
			if s.selItem != nil && s.selItem.ID == msg.item.ID {
				s.selItem = msg.item
				s.renderInspector()
			}
			for i, p := range s.pending {
				if p.ID == msg.item.ID {
					s.pending[i] = msg.item
				}
			}
		}
		return s, nil

	case actionDoneMsg:
		if msg.err == nil && msg.refresh {
			return s, tea.Batch(s.loadCurrent(), loadItemCmd(s.client, msg.itemID))
		}
		return s, nil

	case sseMsg:
		return s, s.handleSSE(msg.ev)

	case jumpSubMsg:
		return s, s.jumpTo(msg.index)

	case composeMsg:
		s.startCompose(msg.initial)
		return s, nil

	case inspectorActionMsg:
		return s, s.runInspectorAction(msg.action)

	case tea.KeyMsg:
		if s.composing {
			return s.updateCompose(msg)
		}
		if s.edit != editNone {
			return s.updateEditor(msg)
		}
		return s.handleKey(msg)
	}

	// Wheel/scroll: route to the pane under the cursor so trackpad scrolling
	// works regardless of keyboard focus — left selects subs, middle scrolls the
	// conversation, right cycles the pending selection.
	var cmd tea.Cmd
	if mm, ok := msg.(tea.MouseMsg); ok {
		up := mm.Button == tea.MouseButtonWheelUp
		down := mm.Button == tea.MouseButtonWheelDown
		switch s.paneAt(mm.X) {
		case paneSubs:
			if up {
				return s, s.setSubCursor(s.subCur - 1)
			}
			if down {
				return s, s.setSubCursor(s.subCur + 1)
			}
		case paneTimeline:
			s.timeline, cmd = s.timeline.Update(msg)
		case paneInspector:
			// 滚轮滚动右栏内容（Messages/Events 常常超出一屏）。
			// 待处理项的切换用 [ ] / 数字键，不占用滚轮。
			s.inspector, cmd = s.inspector.Update(msg)
		}
		return s, cmd
	}
	if s.focus == paneTimeline {
		s.timeline, cmd = s.timeline.Update(msg)
	} else if s.focus == paneInspector {
		s.inspector, cmd = s.inspector.Update(msg)
	}
	return s, cmd
}

// paneAt maps an X column to the pane occupying it (for mouse routing).
func (s *inboxScreen) paneAt(x int) inboxPane {
	if x < subsPaneWidth {
		return paneSubs
	}
	rightW := s.width - subsPaneWidth - 2
	tlW := rightW/2 - 2
	if x < subsPaneWidth+tlW+2 {
		return paneTimeline
	}
	return paneInspector
}

func (s *inboxScreen) loadCurrent() tea.Cmd {
	sub, ok := s.curSub()
	if !ok {
		return nil
	}
	s.loading = true
	return loadMessagesCmd(s.client, sub.ID, "", false)
}

// clearConversation drops the displayed conversation buffers so switching
// subscriptions never leaks the previous chat's messages or inspector. The
// single message/pending buffer is shared across subs, so it must be reset
// (and reloaded) on every switch — otherwise stale rows stay on screen.
func (s *inboxScreen) clearConversation() {
	s.messages = nil
	s.pending = nil
	s.rows = nil
	s.selItem = nil
	s.localEchoes = nil
	s.timelineCur = -1
	s.msgLine = nil
	s.hasMore = false
	s.nextBefore = ""
	if s.vpReady {
		s.timeline.SetContent(dimStyle.Render("Loading…"))
		s.timeline.GotoTop()
		s.renderInspector() // selItem now nil → shows the new sub's config
		s.inspector.GotoTop()
	}
}

// setSubCursor moves the subscription selection, isolating conversation state
// and reloading the newly-selected subscription.
func (s *inboxScreen) setSubCursor(i int) tea.Cmd {
	if i < 0 || i >= len(s.subs) || i == s.subCur {
		return nil
	}
	s.subCur = i
	s.clearConversation()
	return s.loadCurrent()
}

func (s *inboxScreen) handleSSE(ev SSEvent) tea.Cmd {
	switch ev.Event {
	case "inbox_created", "inbox_updated", "inbox_failed", "inbox_ignored",
		"reply_draft_ready", "reply_sent", "proxy_decision", "agent_event", "user_instruction":
		// refresh current conversation if it concerns the open subscription
		sub, ok := s.curSub()
		if !ok {
			return nil
		}
		var probe struct {
			SubscriptionID string `json:"subscription_id"`
			ID             string `json:"id"`
		}
		_ = json.Unmarshal(ev.Data, &probe)
		if probe.SubscriptionID != "" && probe.SubscriptionID != sub.ID {
			return nil
		}
		cmds := []tea.Cmd{s.loadCurrent()}
		if s.selItem != nil {
			cmds = append(cmds, loadItemCmd(s.client, s.selItem.ID))
		}
		return tea.Batch(cmds...)
	}
	return nil
}

func (s *inboxScreen) handleKey(msg tea.KeyMsg) (screen, tea.Cmd) {
	k := msg.String()
	// digit 1-9 is context-aware: in the subs pane it jumps subscriptions; in
	// the timeline/inspector it selects the numbered pending item.
	if len(k) == 1 && k[0] >= '1' && k[0] <= '9' {
		n := int(k[0] - '1')
		if s.focus == paneSubs {
			return s, s.jumpTo(n)
		}
		s.selectPendingIndex(n)
		return s, nil
	}
	switch k {
	case "c":
		s.startCompose("")
		return s, nil
	case "y":
		return s, copyToClipboard(s.copyTargetText())
	case "left", "h":
		if s.focus > paneSubs {
			s.focus--
		}
		return s, nil
	case "right", "l":
		if s.focus < paneInspector {
			s.focus++
		}
		return s, nil
	}

	switch s.focus {
	case paneSubs:
		switch msg.String() {
		case "up", "k":
			return s, s.setSubCursor(s.subCur - 1)
		case "down", "j":
			return s, s.setSubCursor(s.subCur + 1)
		case "enter":
			s.focus = paneTimeline
			if sub, ok := s.curSub(); ok && !s.loadedAt[sub.ID] {
				return s, s.loadCurrent()
			}
		case "e":
			if sub, ok := s.curSub(); ok {
				return s, cmdMsg(openSubFormMsg{edit: true, sub: sub})
			}
		case "n":
			if sub, ok := s.curSub(); ok {
				subID := sub.ID
				return s, actionCmd("new-session", "", false, func(ctx context.Context) error { return s.client.NewSession(ctx, subID) })
			}
		}
		return s, nil

	case paneTimeline:
		switch msg.String() {
		case "up", "k":
			s.moveMsgCursor(-1)
		case "down", "j":
			s.moveMsgCursor(1)
		case "pgup":
			s.timeline.HalfViewUp()
		case "pgdown":
			s.timeline.HalfViewDown()
		case "g":
			if s.hasMore && s.nextBefore != "" && !s.loading {
				if sub, ok := s.curSub(); ok {
					s.loading = true
					return s, loadMessagesCmd(s.client, sub.ID, s.nextBefore, true)
				}
			}
		case "[":
			s.cyclePending(-1)
		case "]", " ":
			s.cyclePending(1)
		case "enter":
			// open the selected pending item in the inspector (latest if none picked)
			if s.selItem == nil {
				s.selectLatestPending()
			}
			s.focus = paneInspector
		}
		return s, nil

	case paneInspector:
		return s.handleInspectorKey(msg)
	}
	return s, nil
}

// moveMsgCursor selects the prev/next conversation message (first press selects
// the latest) and scrolls to keep it visible. `y` then copies just that message.
func (s *inboxScreen) moveMsgCursor(delta int) {
	n := len(s.timelineMessages())
	if n == 0 {
		return
	}
	if s.timelineCur < 0 {
		s.timelineCur = n - 1
	} else {
		s.timelineCur += delta
		if s.timelineCur < 0 {
			s.timelineCur = 0
		}
		if s.timelineCur >= n {
			s.timelineCur = n - 1
		}
	}
	s.renderTimeline()
	s.ensureMsgVisible()
}

// ensureMsgVisible scrolls the timeline so the selected message stays on screen.
func (s *inboxScreen) ensureMsgVisible() {
	if s.timelineCur < 0 || s.timelineCur >= len(s.msgLine) {
		return
	}
	ln := s.msgLine[s.timelineCur]
	top := s.timeline.YOffset
	h := s.timeline.Height
	if ln < top {
		s.timeline.SetYOffset(ln)
	} else if ln >= top+h {
		s.timeline.SetYOffset(ln - h + 3)
	}
}

func (s *inboxScreen) selectLatestPending() {
	if len(s.pending) == 0 {
		s.selItem = nil
		return
	}
	sort.Slice(s.pending, func(i, j int) bool {
		return s.pending[i].CreatedAt.Before(s.pending[j].CreatedAt)
	})
	s.selItem = s.pending[len(s.pending)-1]
	s.renderInspector()
}

// jumpTo selects subscription #index and opens its conversation. It always
// isolates + reloads so the jumped-to chat never shows the prior sub's data.
func (s *inboxScreen) jumpTo(index int) tea.Cmd {
	if index < 0 || index >= len(s.subs) {
		return nil
	}
	s.focus = paneTimeline
	if index == s.subCur {
		return nil
	}
	s.subCur = index
	s.clearConversation()
	return s.loadCurrent()
}

func (s *inboxScreen) startCompose(initial string) {
	if _, ok := s.curSub(); !ok {
		return
	}
	s.composing = true
	s.compose.SetValue(initial)
	s.applyComposeMode()
	s.compose.Focus()
}

// applyComposeMode updates the prompt/placeholder to reflect the send target:
// directly as the user, or handed to the proxy agent (a proactive round).
func (s *inboxScreen) applyComposeMode() {
	if s.composeAgent {
		s.compose.Prompt = "🤖 "
		s.compose.Placeholder = "让代理处理这句（tab=改为我亲发 · enter 执行 · esc 取消）"
	} else {
		s.compose.Prompt = "> "
		s.compose.Placeholder = "以我的身份发到这个会话（tab=让代理处理 · enter 发送 · esc 取消）"
	}
}

// appendLocalEcho shows a just-sent message in the timeline immediately.
func (s *inboxScreen) appendLocalEcho(content string, agent bool) {
	sender := "我（直发）"
	if agent {
		sender = "我 → 代理"
	}
	s.localEchoes = append(s.localEchoes, platformapi.Message{
		ID:                  fmt.Sprintf("local-%d", time.Now().UnixNano()),
		Sender:              sender,
		Content:             content,
		IsSelf:              true,
		CreateTimeUnixMilli: time.Now().UnixMilli(),
	})
	s.renderTimeline()
	s.timeline.GotoBottom()
}

// timelineMessages merges synced messages with not-yet-synced local echoes,
// dropping any echo whose content has since arrived as a real self message.
func (s *inboxScreen) timelineMessages() []platformapi.Message {
	if len(s.localEchoes) == 0 {
		return s.messages
	}
	out := append([]platformapi.Message(nil), s.messages...)
	for _, e := range s.localEchoes {
		if s.hasSelfMessage(e.Content) {
			continue
		}
		out = append(out, e)
	}
	return out
}

func (s *inboxScreen) hasSelfMessage(content string) bool {
	for _, m := range s.messages {
		if m.IsSelf && strings.TrimSpace(m.Content) == strings.TrimSpace(content) {
			return true
		}
	}
	return false
}

func (s *inboxScreen) updateCompose(msg tea.KeyMsg) (screen, tea.Cmd) {
	switch msg.String() {
	case "esc":
		s.composing = false
		s.compose.Blur()
		return s, nil
	case "tab":
		s.composeAgent = !s.composeAgent
		s.applyComposeMode()
		return s, nil
	case "enter":
		content := strings.TrimSpace(s.compose.Value())
		if content == "" {
			return s, nil
		}
		s.compose.SetValue("")
		sub, ok := s.curSub()
		if !ok {
			return s, nil
		}
		subID := sub.ID
		// Echo into the timeline right away — polling is on a 30s interval, so
		// otherwise the user wouldn't see their own message for many seconds.
		s.appendLocalEcho(content, s.composeAgent)
		if s.composeAgent {
			return s, actionCmd("ask-agent", "", true, func(ctx context.Context) error { return s.client.StartProactive(ctx, subID, content) })
		}
		return s, actionCmd("send", "", true, func(ctx context.Context) error { return s.client.DirectSend(ctx, subID, content) })
	}
	var cmd tea.Cmd
	s.compose, cmd = s.compose.Update(msg)
	return s, cmd
}

// runInspectorAction performs an inspector action by name (used by the palette).
func (s *inboxScreen) runInspectorAction(action string) tea.Cmd {
	if s.selItem == nil {
		s.selectLatestPending()
	}
	if action == "send" {
		s.startCompose("")
		return nil
	}
	if s.selItem == nil {
		return nil
	}
	id := s.selItem.ID
	switch action {
	case "approve":
		return actionCmd("approve", id, true, func(ctx context.Context) error { return s.client.Approve(ctx, id) })
	case "ignore":
		return actionCmd("ignore", id, true, func(ctx context.Context) error { return s.client.Ignore(ctx, id) })
	case "interrupt":
		return actionCmd("interrupt", id, true, func(ctx context.Context) error { return s.client.Interrupt(ctx, id) })
	case "reprocess":
		return actionCmd("reprocess", id, true, func(ctx context.Context) error { return s.client.Reprocess(ctx, id) })
	case "convert":
		return actionCmd("convert-to-draft", id, true, func(ctx context.Context) error { return s.client.ConvertToDraft(ctx, id) })
	case "edit-draft":
		s.openEditor(editDraft, s.selItem.ReplyDraft)
	case "instruct":
		s.openEditor(editInstruction, "")
	}
	return nil
}

// commands contributes inbox actions to the command palette.
func (s *inboxScreen) commands() []paletteCommand {
	cmds := []paletteCommand{
		{"Compose message", "type and send into this chat", func() tea.Cmd { return cmdMsg(composeMsg{}) }},
	}
	for i, sub := range s.subs {
		idx := i
		name := sub.Name
		if name == "" {
			name = sub.ID
		}
		cmds = append(cmds, paletteCommand{
			title: fmt.Sprintf("Jump: %d %s", i+1, name),
			desc:  "open this subscription",
			run:   func() tea.Cmd { return cmdMsg(jumpSubMsg{idx}) },
		})
	}
	cmds = append(cmds,
		paletteCommand{"Approve draft", "send the selected pending reply", func() tea.Cmd { return cmdMsg(inspectorActionMsg{"approve"}) }},
		paletteCommand{"Edit draft", "edit the reply draft", func() tea.Cmd { return cmdMsg(inspectorActionMsg{"edit-draft"}) }},
		paletteCommand{"Add instruction", "steer the agent mid-flight", func() tea.Cmd { return cmdMsg(inspectorActionMsg{"instruct"}) }},
		paletteCommand{"Ignore item", "mark the selected item ignored", func() tea.Cmd { return cmdMsg(inspectorActionMsg{"ignore"}) }},
		paletteCommand{"Reprocess item", "re-run the selected item", func() tea.Cmd { return cmdMsg(inspectorActionMsg{"reprocess"}) }},
		paletteCommand{"Interrupt item", "stop the running item", func() tea.Cmd { return cmdMsg(inspectorActionMsg{"interrupt"}) }},
	)
	if sub, ok := s.curSub(); ok {
		cur := sub
		cmds = append(cmds,
			paletteCommand{"Edit subscription", "change rules / policy / mode", func() tea.Cmd { return cmdMsg(openSubFormMsg{edit: true, sub: cur}) }},
			paletteCommand{"New proxy session", "reset this subscription's session", func() tea.Cmd {
				id := cur.ID
				return actionCmd("new-session", "", false, func(ctx context.Context) error { return s.client.NewSession(ctx, id) })
			}},
		)
	}
	return cmds
}

func (s *inboxScreen) handleInspectorKey(msg tea.KeyMsg) (screen, tea.Cmd) {
	switch msg.String() {
	case "esc":
		// back out of a message → show the subscription config again
		s.selItem = nil
		s.focus = paneTimeline
		s.renderInspector()
		return s, nil
	case "up", "k":
		s.inspector.LineUp(1)
		return s, nil
	case "down", "j":
		s.inspector.LineDown(1)
		return s, nil
	case "[":
		s.cyclePending(-1)
		return s, nil
	case "]", " ":
		s.cyclePending(1)
		return s, nil
	}
	if s.selItem == nil {
		// Config view is showing → e edits the current subscription.
		if msg.String() == "e" {
			if sub, ok := s.curSub(); ok {
				return s, cmdMsg(openSubFormMsg{edit: true, sub: sub})
			}
		}
		return s, nil
	}
	id := s.selItem.ID
	switch msg.String() {
	case "a":
		return s, actionCmd("approve", id, true, func(ctx context.Context) error { return s.client.Approve(ctx, id) })
	case "x":
		return s, actionCmd("ignore", id, true, func(ctx context.Context) error { return s.client.Ignore(ctx, id) })
	case "i":
		return s, actionCmd("interrupt", id, true, func(ctx context.Context) error { return s.client.Interrupt(ctx, id) })
	case "p":
		return s, actionCmd("reprocess", id, true, func(ctx context.Context) error { return s.client.Reprocess(ctx, id) })
	case "c":
		return s, actionCmd("convert-to-draft", id, true, func(ctx context.Context) error { return s.client.ConvertToDraft(ctx, id) })
	case "e":
		s.openEditor(editDraft, s.selItem.ReplyDraft)
		return s, nil
	case "r":
		s.openEditor(editInstruction, "")
		return s, nil
	case "s":
		s.openEditor(editSend, "")
		return s, nil
	}
	return s, nil
}

// selectPendingIndex selects pending item #n (0-based) and focuses the inspector.
func (s *inboxScreen) selectPendingIndex(n int) {
	if n < 0 || n >= len(s.pending) {
		return
	}
	s.selItem = s.pending[n]
	s.focus = paneInspector
	s.renderInspector()
	s.renderTimeline()
}

func (s *inboxScreen) cyclePending(delta int) {
	if len(s.pending) == 0 {
		return
	}
	// First selection grabs the first displayed item (#1); then it cycles.
	if s.selItem == nil {
		s.selItem = s.pending[0]
		s.renderInspector()
		s.renderTimeline()
		return
	}
	idx := 0
	for i, p := range s.pending {
		if p.ID == s.selItem.ID {
			idx = i
			break
		}
	}
	idx = (idx + delta + len(s.pending)) % len(s.pending)
	s.selItem = s.pending[idx]
	s.renderInspector()
	s.renderTimeline()
}

func (s *inboxScreen) openEditor(mode editMode, initial string) {
	s.edit = mode
	s.editor.Reset()
	if initial != "" {
		s.editor.SetValue(initial)
	}
	s.editor.Focus()
}

func (s *inboxScreen) updateEditor(msg tea.KeyMsg) (screen, tea.Cmd) {
	switch msg.String() {
	case "esc":
		s.edit = editNone
		s.editor.Blur()
		return s, nil
	case "ctrl+s":
		content := strings.TrimSpace(s.editor.Value())
		mode := s.edit
		s.edit = editNone
		s.editor.Blur()
		if content == "" {
			return s, nil
		}
		if s.selItem == nil && mode != editSend {
			return s, nil
		}
		switch mode {
		case editDraft:
			id := s.selItem.ID
			return s, actionCmd("set-draft", id, true, func(ctx context.Context) error { return s.client.Reply(ctx, id, content) })
		case editInstruction:
			id := s.selItem.ID
			return s, actionCmd("instruction", id, true, func(ctx context.Context) error { return s.client.AddInstruction(ctx, id, content) })
		case editSend:
			if sub, ok := s.curSub(); ok {
				return s, actionCmd("send", "", true, func(ctx context.Context) error { return s.client.DirectSend(ctx, sub.ID, content) })
			}
		}
		return s, nil
	}
	var cmd tea.Cmd
	s.editor, cmd = s.editor.Update(msg)
	return s, cmd
}

// --- rendering ---------------------------------------------------------------

func (s *inboxScreen) rebuildRows() {
	rows := make([]timelineRow, 0, len(s.messages)+len(s.pending))
	for _, m := range s.messages {
		rows = append(rows, timelineRow{msg: m})
	}
	s.rows = rows
	s.rebuildPendingSelection()
	s.renderTimeline()
	s.renderInspector()
}

func (s *inboxScreen) rebuildPendingSelection() {
	if s.selItem == nil {
		return
	}
	for _, p := range s.pending {
		if p.ID == s.selItem.ID {
			s.selItem = p
			return
		}
	}
}

func (s *inboxScreen) renderTimeline() {
	if !s.vpReady {
		return
	}
	var b strings.Builder
	line := 0
	if s.anyProcessing() {
		b.WriteString(accentStyle.Render("⏳ 代理处理中…"))
		b.WriteString("\n\n")
		line += 2
	}
	msgs := s.timelineMessages()
	if len(msgs) == 0 {
		b.WriteString(dimStyle.Render("暂无消息"))
	}
	s.msgLine = make([]int, len(msgs))
	for i, m := range msgs {
		s.msgLine[i] = line
		block := renderMessage(m, s.timeline.Width, i == s.timelineCur)
		b.WriteString(block)
		b.WriteString("\n")
		line += strings.Count(block, "\n") + 1
	}
	if len(s.pending) > 0 {
		b.WriteString("\n")
		b.WriteString(dimStyle.Render(strings.Repeat("─", min(s.timeline.Width, 40))))
		b.WriteString("\n")
		b.WriteString(headerStyle.Render(fmt.Sprintf("待处理 (%d)", len(s.pending))))
		b.WriteString(dimStyle.Render("  [ ] 选择 · enter 打开"))
		b.WriteString("\n")
		for i, p := range s.pending {
			marker := dimStyle.Render(fmt.Sprintf("%d. ", i+1))
			if s.selItem != nil && s.selItem.ID == p.ID {
				marker = accentStyle.Render(fmt.Sprintf("▸%d ", i+1))
			}
			line := fmt.Sprintf("%s%s  %s", marker, statusBadge(string(p.Status)), textutil.Truncate(oneLine(p.ExtractReplyContent()), s.timeline.Width-18))
			b.WriteString(line)
			b.WriteString("\n")
		}
	}
	s.timeline.SetContent(b.String())
}

func (s *inboxScreen) renderInspector() {
	if !s.vpReady {
		return
	}
	if s.edit != editNone {
		return
	}
	if s.selItem == nil {
		// No message selected → show the current subscription's configuration,
		// so the rightmost pane doubles as a settings view.
		if sub, ok := s.curSub(); ok {
			s.inspector.SetContent(renderSubConfig(sub, s.inspector.Width))
		} else {
			s.inspector.SetContent(dimStyle.Render("No subscription selected."))
		}
		return
	}
	s.inspector.SetContent(renderInspector(s.selItem, s.inspector.Width))
}

func (s *inboxScreen) View() string {
	if !s.vpReady {
		return "Loading..."
	}
	subsPane := s.renderSubsPane()

	var rightInner string
	if s.edit != editNone {
		rightInner = s.renderEditor()
	} else {
		tl := s.borderFor(paneTimeline).Render(s.timeline.View())
		ins := s.borderFor(paneInspector).Render(s.inspector.View())
		rightInner = lipgloss.JoinHorizontal(lipgloss.Top, tl, ins)
	}
	panes := lipgloss.JoinHorizontal(lipgloss.Top, subsPane, rightInner)
	return panes + "\n" + s.renderComposeBar()
}

// renderComposeBar draws the persistent chat input line at the bottom.
func (s *inboxScreen) renderComposeBar() string {
	if s.composing {
		mode := dimStyle.Render(" [我亲发]")
		if s.composeAgent {
			mode = accentStyle.Render(" [代理处理]")
		}
		return accentStyle.Render(s.compose.View()) + mode
	}
	sub, ok := s.curSub()
	hint := "按 c 输入消息（可发送 / 交给代理）"
	if ok {
		hint = "按 c 给「" + sub.Name + "」发消息或让代理处理"
	}
	return dimStyle.Render("> " + hint)
}

func (s *inboxScreen) borderFor(p inboxPane) lipgloss.Style {
	if s.focus == p {
		return paneFocus
	}
	return paneBorder
}

func (s *inboxScreen) renderSubsPane() string {
	var b strings.Builder
	b.WriteString(headerStyle.Render("Subscriptions"))
	b.WriteString("\n")
	// 列表可能远超一屏（几十条订阅）：按选中项做窗口滚动，保证 subCur 始终可见，
	// 否则往下移光标会被 .Height() 裁到可视区外，看起来像"上下键失效"。
	rows := s.paneInnerH() - 1 // 减去 "Subscriptions" 标题行
	if rows < 1 {
		rows = 1
	}
	top := 0
	if len(s.subs) > rows {
		if s.subCur >= rows {
			top = s.subCur - rows + 1
		}
		if max := len(s.subs) - rows; top > max {
			top = max
		}
		if top < 0 {
			top = 0
		}
	}
	end := top + rows
	if end > len(s.subs) {
		end = len(s.subs)
	}
	for i := top; i < end; i++ {
		sub := s.subs[i]
		name := sub.Name
		if name == "" {
			name = sub.ID
		}
		num := "  "
		if i < 9 {
			num = dimStyle.Render(fmt.Sprintf("%d ", i+1))
		}
		pend := s.pendingCountFor(sub.ID)
		nameW := subsPaneWidth - 8
		label := textutil.Truncate(name, nameW)
		if i == s.subCur {
			label = selectedRow.Render("▸" + textutil.Truncate(name, nameW))
		} else {
			label = " " + label
		}
		line := num + label
		if pend > 0 {
			line += " " + warnStyle.Render(fmt.Sprintf("(%d)", pend))
		}
		b.WriteString(line)
		b.WriteString("\n")
	}
	if len(s.subs) == 0 {
		b.WriteString(dimStyle.Render("  (none — / then Add subscription)"))
	}
	return s.borderFor(paneSubs).Width(subsPaneWidth).Height(s.paneInnerH()).Render(b.String())
}

// copyTargetText is what `y` copies — content only, no "sender:" prefixes.
// When a pending item is selected it copies just that item's reply draft (or
// its message text); otherwise it copies the loaded conversation's contents.
func (s *inboxScreen) copyTargetText() string {
	join := func(msgs []platformapi.Message) string {
		var parts []string
		for _, m := range msgs {
			if c := strings.TrimSpace(m.Content); c != "" {
				parts = append(parts, c)
			}
		}
		return strings.Join(parts, "\n")
	}
	msgs := s.timelineMessages()
	// A specific message is selected in the timeline → copy only that one.
	if s.focus == paneTimeline && s.timelineCur >= 0 && s.timelineCur < len(msgs) {
		return strings.TrimSpace(msgs[s.timelineCur].Content)
	}
	// Inspecting a pending item → its reply draft (or its messages).
	if s.selItem != nil {
		if d := strings.TrimSpace(s.selItem.ReplyDraft); d != "" {
			return d
		}
		return join(s.selItem.AllMessages())
	}
	// Fallback: the whole loaded conversation.
	return join(msgs)
}

// anyProcessing reports whether the agent is currently working a round for the
// open subscription (so the timeline can show a "处理中" hint).
func (s *inboxScreen) anyProcessing() bool {
	for _, p := range s.pending {
		if p.Status == bridge.StatusProcessing || p.Status == bridge.StatusQueued {
			return true
		}
	}
	return false
}

func (s *inboxScreen) pendingCountFor(subID string) int {
	// only accurate for the currently-open subscription
	if sub, ok := s.curSub(); ok && sub.ID == subID {
		return len(s.pending)
	}
	return 0
}

func (s *inboxScreen) renderEditor() string {
	var title string
	switch s.edit {
	case editDraft:
		title = "Edit reply draft — ctrl+s save (applies send policy), esc cancel"
	case editInstruction:
		title = "Add steering instruction — ctrl+s send, esc cancel"
	case editSend:
		title = "Send message directly to chat — ctrl+s send, esc cancel"
	}
	body := headerStyle.Render(title) + "\n\n" + s.editor.View()
	rightW := s.width - subsPaneWidth - 2
	return paneFocus.Width(rightW).Height(s.paneInnerH()).Render(body)
}

// renderMessage renders one chat message line block.
func renderMessage(m platformapi.Message, width int, selected bool) string {
	ts := dimStyle.Render(shortTime(m.CreateTimeUnixMilli))
	var who string
	switch {
	case m.IsSelf:
		who = selfStyle.Render(" me ")
	default:
		name := m.Sender
		if name == "" {
			name = "user"
		}
		who = userStyle.Render(" " + name + " ")
	}
	content := oneBlock(m.Content)
	head := fmt.Sprintf("%s %s", ts, who)
	if len(m.Attachments) > 0 {
		head += " " + dimStyle.Render(fmt.Sprintf("[%d attach]", len(m.Attachments)))
	}
	// ▸ marks the selected message (confined to this pane, no full-row highlight);
	// `y` copies exactly this message.
	marker := "  "
	if selected {
		marker = accentStyle.Render("▸ ")
	}
	return marker + head + "\n" + wrapIndent(content, 2, width)
}
