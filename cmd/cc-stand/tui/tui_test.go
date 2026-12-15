package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// feed applies a sequence of messages to the model, ignoring returned cmds
// (cmds are functions; we never execute them so no network happens).
func feed(m *rootModel, msgs ...tea.Msg) {
	for _, msg := range msgs {
		model, _ := m.Update(msg)
		_ = model
	}
}

func boolPtr(b bool) *bool { return &b }

func newTestModel() *rootModel {
	c := NewClient("http://127.0.0.1:8420")
	ch := make(chan SSEvent)
	m := newRootModel(c, ch, Options{Version: "test"})
	return m
}

func enabledSub() dingconfig.SubscriptionConfig {
	return dingconfig.SubscriptionConfig{
		ID:         "sub-abc",
		Name:       "Alice",
		Platform:   "dingtalkdws",
		Mode:       "translate_private",
		SendPolicy: "approval",
		Source:     dingconfig.SourceConfig{Type: "user", Target: "u1"},
		Enabled:    boolPtr(true),
	}
}

func TestInboxRenders(t *testing.T) {
	m := newTestModel()
	feed(m, tea.WindowSizeMsg{Width: 140, Height: 40})

	feed(m, statusMsg{
		status: StatusInfo{Version: "test", ServerAddr: ":8420", DataDir: "/tmp/x"},
		daemon: DaemonStatus{Running: true, PID: 4242},
		self:   platformapi.SelfInfo{Nick: "Fei"},
		dws:    bridge.DWSStatusResponse{Authenticated: true, SelfOK: true, Installed: true, VersionOK: true},
	})
	feed(m, subsLoadedMsg{subs: []dingconfig.SubscriptionConfig{enabledSub()}})
	feed(m, messagesLoadedMsg{
		subID: "sub-abc",
		page: MessagesPage{
			Messages: []platformapi.Message{
				{ID: "m1", Sender: "Alice", Content: "接口为啥 500", CreateTimeUnixMilli: time.Now().UnixMilli()},
			},
			Pending: []*bridge.InboxItem{
				{ID: "round-1", SubscriptionID: "sub-abc", Status: bridge.StatusDraft,
					SendPolicy: "approval", Mode: "translate_private",
					ReplyDraft: "我看下日志再回你", CreatedAt: time.Now()},
			},
		},
	})

	out := m.View()
	for _, want := range []string{"cc-stand", "Inbox", "Subscriptions", "Alice", "daemon", "Fei", "待处理", "草稿"} {
		if !strings.Contains(out, want) {
			t.Errorf("inbox view missing %q\n---\n%s", want, out)
		}
	}
}

func TestInboxInspectorShowsDraft(t *testing.T) {
	m := newTestModel()
	feed(m, tea.WindowSizeMsg{Width: 140, Height: 40})
	feed(m, subsLoadedMsg{subs: []dingconfig.SubscriptionConfig{enabledSub()}})
	feed(m, messagesLoadedMsg{
		subID: "sub-abc",
		page: MessagesPage{
			Pending: []*bridge.InboxItem{
				{ID: "round-1", SubscriptionID: "sub-abc", Status: bridge.StatusDraft,
					Decision:   &bridge.Decision{Action: "reply", Reasoning: "可以直接回复"},
					ReplyDraft: "稍等我查一下", CreatedAt: time.Now()},
			},
		},
	})
	// timeline focus, then enter to select the latest pending item -> inspector
	feed(m, tea.KeyMsg{Type: tea.KeyRight}) // subs -> timeline
	feed(m, tea.KeyMsg{Type: tea.KeyEnter}) // select latest pending, focus inspector
	out := m.View()
	for _, want := range []string{"Reply draft", "稍等我查一下", "Decision"} {
		if !strings.Contains(out, want) {
			t.Errorf("inspector missing %q\n---\n%s", want, out)
		}
	}
}

func TestRuntimeRenders(t *testing.T) {
	m := newTestModel()
	feed(m, tea.WindowSizeMsg{Width: 140, Height: 40})
	feed(m, gotoTabMsg{tabRuntime}) // runtime tab
	feed(m, execSessionsMsg{sessions: []bridge.ExecutionSessionInfo{
		{Key: "execution:abc", WorkDir: "/home/user/workspace/proj", SessionID: "sess-1", Status: "idle"},
	}})
	// a live agent event over SSE
	feed(m, sseMsg{ev: SSEvent{Event: "agent_event", Data: []byte(`{"role":"execution","type":"tool_call","tool_name":"Bash","tool_input":"ls","tool_status":"success","at":"2026-06-29T10:00:00Z"}`)}})

	out := m.View()
	for _, want := range []string{"Runtime", "Execution sessions", "Live agent events", "Bash"} {
		if !strings.Contains(out, want) {
			t.Errorf("runtime view missing %q\n---\n%s", want, out)
		}
	}
}

func TestRuntimeFiltersLiveEventsByExecutionSession(t *testing.T) {
	s := newRuntimeScreen(NewClient("http://127.0.0.1:8420"))
	s.sessions = []bridge.ExecutionSessionInfo{
		{SessionID: "session-a", AgentSessionID: "provider-a"},
		{SessionID: "session-b", AgentSessionID: "provider-b"},
	}
	s.cur = 0
	if !s.liveEventMatchesSelectedSession(bridge.EventRecord{Role: "execution", ExecutionSessionID: "session-a"}) {
		t.Fatal("selected bridge-owned session event was filtered")
	}
	if s.liveEventMatchesSelectedSession(bridge.EventRecord{Role: "execution", ExecutionSessionID: "session-b"}) {
		t.Fatal("event from another execution session was mixed in")
	}
	if !s.liveEventMatchesSelectedSession(bridge.EventRecord{Role: "execution", SessionID: "provider-a"}) {
		t.Fatal("legacy provider session fallback was filtered")
	}
	if s.liveEventMatchesSelectedSession(bridge.EventRecord{Role: "execution"}) {
		t.Fatal("ambiguous legacy event should not be assigned with multiple sessions")
	}
	if s.liveEventMatchesSelectedSession(bridge.EventRecord{Role: "proxy", ExecutionSessionID: "session-a"}) {
		t.Fatal("proxy event should not enter execution runtime log")
	}
}

func TestRuntimeShowsExternalTaskAndChoosesOriginProxy(t *testing.T) {
	s := newRuntimeScreen(NewClient("http://127.0.0.1:8420"))
	s.setSize(140, 38)
	s.sessions = []bridge.ExecutionSessionInfo{{
		Key:            "external:qoder:/repo:provider-1",
		Kind:           "external",
		Name:           "修复登录竞态",
		AgentType:      "qoder",
		AgentWorkDir:   "/repo",
		AgentSessionID: "provider-1",
		Status:         "unknown",
		StatusSource:   "provider",
		ProviderSource: "acp",
		CanContinue:    true,
		CurrentTask:    "正在检查登录状态机与恢复路径",
		Subscriptions:  []string{"sub-a", "sub-b"},
	}}

	out := s.View()
	for _, want := range []string{"修复登录竞态", "external", "qoder", "unknown (provider)", "正在检查登录状态机", "sub-a"} {
		if !strings.Contains(out, want) {
			t.Errorf("runtime external session missing %q\n---\n%s", want, out)
		}
	}

	_, _ = s.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("]")})
	if got := s.selectedOriginSubscription(); got != "sub-b" {
		t.Fatalf("selected origin Proxy = %q, want sub-b", got)
	}
	_, _ = s.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	if !s.capturesInput() || !strings.Contains(s.View(), "continue>") {
		t.Fatal("r did not open the Execution continuation input")
	}
}

func TestRuntimeDoesNotOfferResetOrContinueForRunningExternalSession(t *testing.T) {
	s := newRuntimeScreen(NewClient("http://127.0.0.1:8420"))
	s.setSize(120, 30)
	s.sessions = []bridge.ExecutionSessionInfo{{
		Key:           "external:codex:/repo:active",
		Kind:          "external",
		Name:          "active",
		Status:        "running",
		CanContinue:   false,
		BlockedReason: "provider reports an active turn",
		Subscriptions: []string{"sub-a"},
	}}

	_, _ = s.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	if s.capturesInput() {
		t.Fatal("running external session unexpectedly opened continuation input")
	}
	for _, cmd := range s.commands() {
		if strings.Contains(strings.ToLower(cmd.title), "reset") || strings.Contains(strings.ToLower(cmd.title), "continue") {
			t.Fatalf("running external session exposed action %q", cmd.title)
		}
	}
}

func TestRuntimeForkCollectsNameThenTask(t *testing.T) {
	s := newRuntimeScreen(NewClient("http://127.0.0.1:8420"))
	s.setSize(120, 30)
	s.sessions = []bridge.ExecutionSessionInfo{{
		Key: "managed:/state/source", Kind: "managed", AgentSessionID: "provider-source",
		Status: "running", Subscriptions: []string{"sub-a"},
	}}
	_, _ = s.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("f")})
	if !s.capturesInput() || s.inputMode != "fork-name" {
		t.Fatalf("fork input state = %q", s.inputMode)
	}
	s.continuation.SetValue("验证另一条路径")
	_, _ = s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if s.inputMode != "fork-task" || s.forkName != "验证另一条路径" {
		t.Fatalf("fork task state = %q, name = %q", s.inputMode, s.forkName)
	}
}

func TestRuntimeThrottlesPeriodicCatalogDiscovery(t *testing.T) {
	s := newRuntimeScreen(NewClient("http://127.0.0.1:8420"))
	started := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	if cmd := s.refreshExecutionSessions(false, started); cmd == nil {
		t.Fatal("initial catalog refresh was throttled")
	}
	if cmd := s.refreshExecutionSessions(false, started.Add(8*time.Second)); cmd != nil {
		t.Fatal("eight-second fallback tick triggered provider discovery")
	}
	if cmd := s.refreshExecutionSessions(false, started.Add(executionCatalogRefreshInterval)); cmd == nil {
		t.Fatal("catalog was not refreshed after the throttle interval")
	}
	if cmd := s.refreshExecutionSessions(true, started.Add(executionCatalogRefreshInterval+time.Second)); cmd == nil {
		t.Fatal("explicit state change was throttled")
	}
}

func TestSettingsRenders(t *testing.T) {
	m := newTestModel()
	feed(m, tea.WindowSizeMsg{Width: 140, Height: 40})
	feed(m, gotoTabMsg{tabSettings}) // settings tab
	feed(m, statusMsg{
		daemon: DaemonStatus{Running: true, PID: 99},
		dws:    bridge.DWSStatusResponse{Installed: true, Authenticated: true, VersionOK: true, SelfOK: true},
		self:   platformapi.SelfInfo{Nick: "Fei", UserID: "1234"},
	})
	feed(m, subsLoadedMsg{subs: []dingconfig.SubscriptionConfig{enabledSub()}})

	out := m.View()
	for _, want := range []string{"Settings", "Daemon", "DingTalk", "Subscriptions", "Alice", "running"} {
		if !strings.Contains(out, want) {
			t.Errorf("settings view missing %q\n---\n%s", want, out)
		}
	}
}

func TestPaletteOpensAndFilters(t *testing.T) {
	m := newTestModel()
	feed(m, tea.WindowSizeMsg{Width: 140, Height: 40})
	feed(m, subsLoadedMsg{subs: []dingconfig.SubscriptionConfig{enabledSub()}})
	// open palette with "/"
	feed(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	if !m.palette.open {
		t.Fatal("palette did not open on /")
	}
	if !strings.Contains(m.View(), "Command palette") {
		t.Error("palette header not shown")
	}
	// fuzzy-filter to a specific command
	feed(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("addsub")})
	if !strings.Contains(m.View(), "Add subscription") {
		t.Errorf("filter did not surface Add subscription\n%s", m.View())
	}
	feed(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.palette.open {
		t.Error("palette did not close on esc")
	}
}

func TestComposeBarSends(t *testing.T) {
	m := newTestModel()
	feed(m, tea.WindowSizeMsg{Width: 140, Height: 40})
	feed(m, subsLoadedMsg{subs: []dingconfig.SubscriptionConfig{enabledSub()}})
	inbox := m.screens[tabInbox].(*inboxScreen)
	feed(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("c")}) // start compose
	if !inbox.composing {
		t.Fatal("compose did not start on c")
	}
	out := m.View()
	if !strings.Contains(out, ">") {
		t.Errorf("compose bar not shown\n%s", out)
	}
	feed(m, tea.KeyMsg{Type: tea.KeyEsc})
	if inbox.composing {
		t.Error("compose did not cancel on esc")
	}
}

func TestSubFormAddOpens(t *testing.T) {
	m := newTestModel()
	feed(m, tea.WindowSizeMsg{Width: 140, Height: 40})
	feed(m, openSubFormMsg{edit: false})
	if !m.subForm.open {
		t.Fatal("sub form did not open")
	}
	out := m.View()
	if !strings.Contains(out, "Add subscription") {
		t.Errorf("add-subscription form not rendered\n%s", out)
	}
	feed(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.subForm.open {
		t.Error("sub form did not close on esc")
	}
}

func TestSubFormEditShowsFields(t *testing.T) {
	m := newTestModel()
	feed(m, tea.WindowSizeMsg{Width: 140, Height: 40})
	feed(m, openSubFormMsg{edit: true, sub: enabledSub()})
	out := m.View()
	for _, want := range []string{"Edit subscription", "Send policy", "Rules"} {
		if !strings.Contains(out, want) {
			t.Errorf("edit form missing %q\n%s", want, out)
		}
	}
}

func TestSubSwitchIsolatesConversation(t *testing.T) {
	m := newTestModel()
	feed(m, tea.WindowSizeMsg{Width: 140, Height: 40})
	subA := enabledSub()
	subB := enabledSub()
	subB.ID = "sub-b"
	subB.Name = "Bob"
	subB.Source = dingconfig.SourceConfig{Type: "user", Target: "u2"}
	feed(m, subsLoadedMsg{subs: []dingconfig.SubscriptionConfig{subA, subB}})
	feed(m, messagesLoadedMsg{subID: "sub-abc", page: MessagesPage{
		Messages: []platformapi.Message{{ID: "m1", Sender: "Alice", Content: "secret-from-alice", CreateTimeUnixMilli: time.Now().UnixMilli()}},
	}})
	inbox := m.screens[tabInbox].(*inboxScreen)
	if len(inbox.messages) == 0 {
		t.Fatal("precondition: sub A messages not loaded")
	}
	feed(m, tea.KeyMsg{Type: tea.KeyDown}) // paneSubs: move to sub B
	if inbox.subCur != 1 {
		t.Fatalf("expected subCur=1, got %d", inbox.subCur)
	}
	if len(inbox.messages) != 0 {
		t.Errorf("conversation not isolated: %d messages leaked", len(inbox.messages))
	}
	if strings.Contains(m.View(), "secret-from-alice") {
		t.Error("previous subscription content leaked into the switched view")
	}
}

func TestComposeAgentToggle(t *testing.T) {
	m := newTestModel()
	feed(m, tea.WindowSizeMsg{Width: 140, Height: 40})
	feed(m, subsLoadedMsg{subs: []dingconfig.SubscriptionConfig{enabledSub()}})
	inbox := m.screens[tabInbox].(*inboxScreen)
	feed(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("c")})
	if !inbox.composing {
		t.Fatal("compose did not start")
	}
	feed(m, tea.KeyMsg{Type: tea.KeyTab})
	if !inbox.composeAgent {
		t.Fatal("tab did not switch compose to agent mode")
	}
	if !strings.Contains(m.View(), "代理处理") {
		t.Errorf("agent-mode label missing\n%s", m.View())
	}
	feed(m, tea.KeyMsg{Type: tea.KeyTab})
	if inbox.composeAgent {
		t.Error("second tab did not switch back to send-as-me")
	}
}

func TestPaletteDockedKeepsPageVisible(t *testing.T) {
	m := newTestModel()
	feed(m, tea.WindowSizeMsg{Width: 140, Height: 40})
	feed(m, subsLoadedMsg{subs: []dingconfig.SubscriptionConfig{enabledSub()}})
	feed(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	out := m.View()
	if !strings.Contains(out, "Command palette") {
		t.Error("docked palette header missing")
	}
	if !strings.Contains(out, "Subscriptions") {
		t.Errorf("page content not visible under docked palette\n%s", out)
	}
}

func TestSubFormFieldHelpShown(t *testing.T) {
	m := newTestModel()
	feed(m, tea.WindowSizeMsg{Width: 140, Height: 40})
	feed(m, openSubFormMsg{edit: true, sub: enabledSub()})
	if !strings.Contains(m.View(), "订阅在列表里显示的名字") {
		t.Errorf("per-field help not shown\n%s", m.View())
	}
}

func TestInspectorShowsSubConfigWhenIdle(t *testing.T) {
	m := newTestModel()
	feed(m, tea.WindowSizeMsg{Width: 140, Height: 40})
	feed(m, subsLoadedMsg{subs: []dingconfig.SubscriptionConfig{enabledSub()}})
	out := m.View()
	// no pending item selected → rightmost pane shows the subscription config
	if !strings.Contains(out, "订阅配置") {
		t.Errorf("inspector did not show subscription config\n%s", out)
	}
	for _, want := range []string{"Mode", "Send policy", "Trigger", "Rules"} {
		if !strings.Contains(out, want) {
			t.Errorf("config view missing %q", want)
		}
	}
}

func TestInspectorEscReturnsToConfig(t *testing.T) {
	m := newTestModel()
	feed(m, tea.WindowSizeMsg{Width: 140, Height: 40})
	feed(m, subsLoadedMsg{subs: []dingconfig.SubscriptionConfig{enabledSub()}})
	feed(m, messagesLoadedMsg{subID: "sub-abc", page: MessagesPage{
		Pending: []*bridge.InboxItem{
			{ID: "r1", SubscriptionID: "sub-abc", Status: bridge.StatusDraft, ReplyDraft: "草稿内容X", CreatedAt: time.Now()},
		},
	}})
	inbox := m.screens[tabInbox].(*inboxScreen)
	feed(m, tea.KeyMsg{Type: tea.KeyRight}) // subs -> timeline
	feed(m, tea.KeyMsg{Type: tea.KeyEnter}) // select latest pending -> inspector
	if inbox.selItem == nil {
		t.Fatal("pending item not selected")
	}
	feed(m, tea.KeyMsg{Type: tea.KeyEsc}) // back to config
	if inbox.selItem != nil {
		t.Error("esc did not deselect the item")
	}
	if !strings.Contains(m.View(), "订阅配置") {
		t.Errorf("config view not restored after esc\n%s", m.View())
	}
}

func TestEditSubscriptionFromSubsPane(t *testing.T) {
	m := newTestModel()
	feed(m, tea.WindowSizeMsg{Width: 140, Height: 40})
	feed(m, subsLoadedMsg{subs: []dingconfig.SubscriptionConfig{enabledSub()}})
	// focus is paneSubs by default; "e" emits a command that opens the edit form
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("e")})
	if cmd == nil {
		t.Fatal("e produced no command")
	}
	feed(m, cmd()) // execute the command to deliver openSubFormMsg
	if !m.subForm.open || !m.subForm.edit {
		t.Fatal("e did not open the edit-subscription form")
	}
	if !strings.Contains(m.View(), "Edit subscription") {
		t.Error("edit form not rendered after e")
	}
}

// TestTabSwitchNoPanic exercises Update across all tabs and key paths.
func TestTabSwitchNoPanic(t *testing.T) {
	m := newTestModel()
	feed(m, tea.WindowSizeMsg{Width: 100, Height: 30})
	keys := []string{"2", "3", "1", "tab", "shift+tab", "R"}
	for _, k := range keys {
		feed(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)})
		_ = m.View()
	}
}
