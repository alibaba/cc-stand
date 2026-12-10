package tui

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// clipboardMsg reports a completed copy so the status bar can confirm it.
type clipboardMsg struct {
	n   int
	err error
}

// copyToClipboard writes text to the user's terminal clipboard via OSC52 (which
// tunnels through SSH, unlike a server-side pbcopy), wrapping for tmux when
// needed, and also persists a fallback file in case the terminal lacks OSC52.
func copyToClipboard(text string) tea.Cmd {
	return func() tea.Msg {
		if strings.TrimSpace(text) == "" {
			return clipboardMsg{n: 0}
		}
		writeOSC52(text)
		if home, err := os.UserHomeDir(); err == nil {
			dir := filepath.Join(home, ".cc-stand")
			_ = os.MkdirAll(dir, 0o755)
			_ = os.WriteFile(filepath.Join(dir, "last-copy.txt"), []byte(text), 0o600)
		}
		return clipboardMsg{n: len([]rune(text))}
	}
}

// writeOSC52 emits the OSC52 "set clipboard" escape sequence to the terminal.
// Inside tmux it must be wrapped in a passthrough envelope (with inner ESCs
// doubled) and tmux needs `set -g allow-passthrough on`.
func writeOSC52(text string) {
	seq := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\x07"
	if os.Getenv("TMUX") != "" {
		var b strings.Builder
		for _, r := range seq {
			if r == '\x1b' {
				b.WriteString("\x1b\x1b")
			} else {
				b.WriteRune(r)
			}
		}
		seq = "\x1bPtmux;" + b.String() + "\x1b\\"
	}
	_, _ = os.Stdout.WriteString(seq)
}
