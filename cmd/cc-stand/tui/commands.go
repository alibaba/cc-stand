package tui

import (
	"context"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/alibaba/cc-stand/dingconfig"
)

// paletteCommand is one entry in the command palette (opened with "/").
type paletteCommand struct {
	title string         // shown and fuzzy-matched
	desc  string         // shown and fuzzy-matched
	run   func() tea.Cmd // executed on enter; may return nil
}

// commandSource is implemented by screens that contribute context-aware
// commands to the palette.
type commandSource interface {
	commands() []paletteCommand
}

// --- overlay-trigger messages (emitted by commands, handled by root/screens) -

// gotoTabMsg switches the active screen.
type gotoTabMsg struct{ tab tab }

// jumpSubMsg selects subscription #index (0-based) in the inbox.
type jumpSubMsg struct{ index int }

// composeMsg focuses the chat input in the inbox (optionally pre-filled).
type composeMsg struct{ initial string }

// openSubFormMsg opens the add/edit subscription overlay.
type openSubFormMsg struct {
	edit bool                          // false = add, true = edit
	sub  dingconfig.SubscriptionConfig // populated when edit
}

// inspectorActionMsg asks the inbox to run an inspector action on the selected item.
type inspectorActionMsg struct{ action string } // approve/ignore/reprocess/interrupt/convert/edit-draft/instruct

func cmdMsg(m tea.Msg) tea.Cmd { return func() tea.Msg { return m } }

// globalCommands are always available in the palette.
func (m *rootModel) globalCommands() []paletteCommand {
	c := m.client
	return []paletteCommand{
		{"Go: Inbox", "switch to the inbox screen", func() tea.Cmd { return cmdMsg(gotoTabMsg{tabInbox}) }},
		{"Go: Runtime", "execution sessions + live agent events", func() tea.Cmd { return cmdMsg(gotoTabMsg{tabRuntime}) }},
		{"Go: Settings", "daemon, dws, subscriptions", func() tea.Cmd { return cmdMsg(gotoTabMsg{tabSettings}) }},
		{"Refresh", "reload status and the active screen", func() tea.Cmd {
			return tea.Batch(loadStatusCmd(c), loadSubsCmd(c))
		}},
		{"Poll now", "trigger one dws poll on the server", func() tea.Cmd {
			return actionCmd("poll-once", "", true, func(ctx context.Context) error { _, err := c.PollOnce(ctx); return err })
		}},
		{"Daemon: start", "start the polling daemon", func() tea.Cmd {
			return actionCmd("start-daemon", "", true, c.StartDaemon)
		}},
		{"Daemon: stop", "stop the polling daemon", func() tea.Cmd {
			return actionCmd("stop-daemon", "", true, c.StopDaemon)
		}},
		{"DWS: login", "open dws login", func() tea.Cmd {
			return actionCmd("dws-login", "", false, c.DWSLogin)
		}},
		{"Add subscription", "search a person or group and subscribe", func() tea.Cmd {
			return cmdMsg(openSubFormMsg{edit: false})
		}},
		{"复制模式：开/关鼠标", "关闭鼠标后可用终端拖选复制文本，再按恢复滚轮 (ctrl+o)", func() tea.Cmd {
			return m.toggleMouse()
		}},
		{"Quit", "exit the TUI", func() tea.Cmd { return tea.Quit }},
	}
}
