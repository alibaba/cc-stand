package tui

import (
	"strings"

	"github.com/alibaba/cc-stand/internal/textutil"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// paletteState is the command-palette overlay (opened with "/").
type paletteState struct {
	input    textinput.Model
	all      []paletteCommand
	filtered []int
	cursor   int
	open     bool
}

func newPalette() paletteState {
	ti := textinput.New()
	ti.Placeholder = "type a command…"
	ti.Prompt = "/ "
	return paletteState{input: ti}
}

func (p *paletteState) show(cmds []paletteCommand) {
	p.all = cmds
	p.input.SetValue("")
	p.input.Focus()
	p.cursor = 0
	p.open = true
	p.refilter()
}

func (p *paletteState) hide() {
	p.open = false
	p.input.Blur()
}

func (p *paletteState) refilter() {
	q := strings.ToLower(strings.TrimSpace(p.input.Value()))
	p.filtered = p.filtered[:0]
	for i, c := range p.all {
		if q == "" || fuzzyMatch(q, strings.ToLower(c.title+" "+c.desc)) {
			p.filtered = append(p.filtered, i)
		}
	}
	if p.cursor >= len(p.filtered) {
		p.cursor = len(p.filtered) - 1
	}
	if p.cursor < 0 {
		p.cursor = 0
	}
}

// update handles a key while the palette is open. It returns the (possibly)
// updated state and a command. When the palette wants to close it sets open=false
// (caller checks p.open after).
func (p *paletteState) update(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "esc":
		p.hide()
		return nil
	case "up", "ctrl+p":
		if p.cursor > 0 {
			p.cursor--
		}
		return nil
	case "down", "ctrl+n":
		if p.cursor < len(p.filtered)-1 {
			p.cursor++
		}
		return nil
	case "enter":
		var cmd tea.Cmd
		if p.cursor >= 0 && p.cursor < len(p.filtered) {
			cmd = p.all[p.filtered[p.cursor]].run()
		}
		p.hide()
		return cmd
	}
	var cmd tea.Cmd
	p.input, cmd = p.input.Update(msg)
	p.refilter()
	return cmd
}

// updateMouse lets the trackpad / wheel move the selection while open.
func (p *paletteState) updateMouse(msg tea.MouseMsg) tea.Cmd {
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		if p.cursor > 0 {
			p.cursor--
		}
	case tea.MouseButtonWheelDown:
		if p.cursor < len(p.filtered)-1 {
			p.cursor++
		}
	}
	return nil
}

// dockHeight is how many bottom lines the palette bar occupies, leaving the
// page visible above it (so opening "/" doesn't blank the screen).
func (p *paletteState) dockHeight(avail int) int {
	h := len(p.filtered) + 3 // rule + input + footer
	if h > 13 {
		h = 13
	}
	maxH := avail - 4 // keep at least a few lines of the page visible
	if maxH < 5 {
		maxH = 5
	}
	if h > maxH {
		h = maxH
	}
	if h < 5 {
		h = 5
	}
	return h
}

// viewDocked renders the palette as a bottom command bar of exactly `height`
// lines (rule + input + list + footer), so it docks under the active page.
func (p *paletteState) viewDocked(width, height int) string {
	listRows := height - 3
	if listRows < 1 {
		listRows = 1
	}
	var b strings.Builder
	rule := "── Command palette "
	if pad := width - lipgloss.Width(rule); pad > 0 {
		rule += strings.Repeat("─", pad)
	}
	b.WriteString(accentStyle.Render(rule))
	b.WriteString("\n")
	b.WriteString(p.input.View())
	b.WriteString("\n")

	start := 0
	if p.cursor >= listRows {
		start = p.cursor - listRows + 1
	}
	end := start + listRows
	if end > len(p.filtered) {
		end = len(p.filtered)
	}
	lines := 0
	if len(p.filtered) == 0 {
		b.WriteString(dimStyle.Render("  no matching command"))
		b.WriteString("\n")
		lines++
	}
	for i := start; i < end; i++ {
		c := p.all[p.filtered[i]]
		descW := width - len(c.title) - 8
		if descW < 0 {
			descW = 0
		}
		line := "  " + c.title + "  " + dimStyle.Render(textutil.Truncate(c.desc, descW))
		if i == p.cursor {
			line = selectedRow.Render("▸ "+c.title) + "  " + dimStyle.Render(textutil.Truncate(c.desc, descW))
		}
		b.WriteString(line)
		b.WriteString("\n")
		lines++
	}
	for lines < listRows {
		b.WriteString("\n")
		lines++
	}
	b.WriteString(footerStyle.Render("↑/↓ / 滚轮 move · enter run · esc close"))
	return b.String()
}

// fuzzyMatch reports whether all runes of q appear in s in order (subsequence).
func fuzzyMatch(q, s string) bool {
	if q == "" {
		return true
	}
	qi := 0
	qr := []rune(q)
	for _, r := range s {
		if r == qr[qi] {
			qi++
			if qi == len(qr) {
				return true
			}
		}
	}
	return false
}
