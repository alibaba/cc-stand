package tui

import "github.com/charmbracelet/lipgloss"

// Shared lipgloss styles for the cc-stand TUI. Colors follow the existing
// earlier sessions TUI palette so the two feel consistent.
var (
	appTitleStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("230")).Background(lipgloss.Color("57")).Padding(0, 1)
	tabActive     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("230")).Background(lipgloss.Color("62")).Padding(0, 1)
	tabInactive   = lipgloss.NewStyle().Foreground(lipgloss.Color("245")).Padding(0, 1)

	headerStyle = lipgloss.NewStyle().Bold(true)
	dimStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("241"))
	footerStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("241"))
	errorStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("203")).Bold(true)
	okStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("78"))
	warnStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
	accentStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("117"))

	userStyle      = lipgloss.NewStyle().Bold(true).Background(lipgloss.Color("62")).Foreground(lipgloss.Color("230"))
	assistantStyle = lipgloss.NewStyle().Bold(true).Background(lipgloss.Color("22")).Foreground(lipgloss.Color("230"))
	selfStyle      = lipgloss.NewStyle().Bold(true).Background(lipgloss.Color("130")).Foreground(lipgloss.Color("230"))

	paneBorder = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("240"))
	paneFocus  = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("117"))

	selectedRow = lipgloss.NewStyle().Foreground(lipgloss.Color("229")).Background(lipgloss.Color("57"))
)

// statusBadge returns a colored short label for an inbox status.
func statusBadge(status string) string {
	st := dimStyle
	label := status
	switch status {
	case "draft":
		st, label = warnStyle, "草稿"
	case "pending_reply":
		st, label = warnStyle, "待回复"
	case "processing":
		st, label = accentStyle, "⏳ 处理中"
	case "queued":
		st, label = accentStyle, "排队中"
	case "sent":
		st, label = okStyle, "已发送"
	case "failed":
		st, label = errorStyle, "失败"
	case "ignored":
		st, label = dimStyle, "已忽略"
	case "superseded":
		st, label = dimStyle, "已取代"
	}
	return st.Render(label)
}
