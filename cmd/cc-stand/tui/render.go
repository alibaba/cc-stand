package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/internal/textutil"
)

// renderSubConfig shows the selected subscription's configuration in the
// inspector when no pending item is selected, so the rightmost pane doubles as
// a "current subscription settings" view with inline explanations.
func renderSubConfig(sub dingconfig.SubscriptionConfig, width int) string {
	var b strings.Builder
	b.WriteString(headerStyle.Render("订阅配置"))
	b.WriteString("  ")
	if sub.Enabled == nil || *sub.Enabled {
		b.WriteString(okStyle.Render("● 启用"))
	} else {
		b.WriteString(dimStyle.Render("○ 停用"))
	}
	b.WriteString("\n")
	b.WriteString(dimStyle.Render(strings.Repeat("─", min(width, 50))))
	b.WriteString("\n")

	field := func(label, value, help string) {
		b.WriteString(accentStyle.Render(label) + ": " + value + "\n")
		if help != "" {
			b.WriteString(dimStyle.Render(wrapIndent(help, 4, width)))
			b.WriteString("\n")
		}
	}
	field("名称", dashIfEmpty(sub.Name), "")
	field("来源", sub.Source.Type+" · "+dashIfEmpty(sub.Source.Target), "订阅的人/群")
	field("Mode", dashIfEmpty(sub.Mode), modeHelpShort(sub.Mode))
	field("Send policy", dashIfEmpty(sub.SendPolicy), policyHelpShort(sub.SendPolicy))
	field("Trigger", sub.EffectiveTriggerScope(), triggerHelpShort(sub.EffectiveTriggerScope()))

	rules := strings.TrimSpace(sub.Rules)
	b.WriteString(accentStyle.Render("Rules") + ":\n")
	if rules == "" {
		b.WriteString(dimStyle.Render(wrapIndent("(空 — 代理用默认判断；可写：哪些该回、哪些忽略、语气等)", 4, width)))
	} else {
		b.WriteString(wrapIndent(rules, 4, width))
	}
	b.WriteString("\n\n")
	b.WriteString(footerStyle.Render("e 编辑配置 · 在 timeline 按 enter 看消息详情"))
	return b.String()
}

func dashIfEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}

func modeHelpShort(mode string) string {
	switch mode {
	case "translate_private":
		return "改写成你的口吻，先出草稿/仅你可见，按发送策略决定是否发出。"
	case "transparent":
		return "直通：代理输出直接作为消息，不做口吻改写。"
	case "translate_with_source":
		return "改写成你的口吻并附上原文。"
	}
	return ""
}

func policyHelpShort(policy string) string {
	switch policy {
	case "approval":
		return "回复先存草稿，需你审批后才发出（安全）。"
	case "auto":
		return "代理决定后自动发出，无需审批。"
	}
	return ""
}

func triggerHelpShort(scope string) string {
	switch scope {
	case "all":
		return "该会话所有新消息都交给代理判断。"
	case "others":
		return "只处理对方发来的消息，忽略你自己发的（默认）。"
	case "me":
		return "只处理你自己发的消息（自助/指令式）。"
	}
	return ""
}

// oneLine collapses all whitespace runs into single spaces.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// oneBlock trims trailing whitespace but preserves internal newlines.
func oneBlock(s string) string {
	return strings.TrimRight(s, " \t\n")
}

// wrapIndent hard-wraps s to width and indents every line by n spaces.
func wrapIndent(s string, indent, width int) string {
	avail := width - indent
	if avail < 8 {
		avail = 8
	}
	prefix := strings.Repeat(" ", indent)
	var out []string
	for _, raw := range strings.Split(s, "\n") {
		if raw == "" {
			out = append(out, prefix)
			continue
		}
		for len(raw) > 0 {
			r := []rune(raw)
			if len(r) <= avail {
				out = append(out, prefix+raw)
				break
			}
			out = append(out, prefix+string(r[:avail]))
			raw = string(r[avail:])
		}
	}
	return strings.Join(out, "\n")
}

// shortTime formats a unix-milli timestamp as HH:MM (or "" if zero).
func shortTime(unixMilli int64) string {
	if unixMilli <= 0 {
		return ""
	}
	return time.UnixMilli(unixMilli).Format("15:04")
}

// renderInspector renders the full detail of a pending inbox item.
func renderInspector(item *bridge.InboxItem, width int) string {
	var b strings.Builder
	b.WriteString(headerStyle.Render("Inbox " + shortID(item.ID)))
	b.WriteString("  ")
	b.WriteString(statusBadge(string(item.Status)))
	b.WriteString("\n")
	b.WriteString(dimStyle.Render(fmt.Sprintf("%s · policy=%s · mode=%s",
		item.CreatedAt.Format("01-02 15:04"), item.SendPolicy, item.Mode)))
	b.WriteString("\n")
	b.WriteString(dimStyle.Render(strings.Repeat("─", min(width, 50))))
	b.WriteString("\n")

	// Original messages
	msgs := item.AllMessages()
	if len(msgs) > 0 {
		b.WriteString(accentStyle.Render("Messages"))
		b.WriteString("\n")
		for _, m := range msgs {
			who := m.Sender
			if m.IsSelf {
				who = "me"
			}
			b.WriteString(wrapIndent(fmt.Sprintf("%s: %s", who, oneBlock(m.Content)), 2, width))
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}

	// Decision
	if d := item.Decision; d != nil {
		b.WriteString(accentStyle.Render("Decision"))
		b.WriteString("  " + dimStyle.Render(d.Action))
		b.WriteString("\n")
		if d.Reasoning != "" {
			b.WriteString(wrapIndent(d.Reasoning, 2, width))
			b.WriteString("\n")
		}
		if d.Task != "" {
			b.WriteString(dimStyle.Render("  task: "))
			b.WriteString(wrapIndent(d.Task, 2, width)[2:])
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}

	// Events (agent steps)
	if len(item.Events) > 0 {
		b.WriteString(accentStyle.Render(fmt.Sprintf("Events (%d)", len(item.Events))))
		b.WriteString("\n")
		b.WriteString(renderEvents(item.Events, width))
		b.WriteString("\n")
	}

	// Execution result
	if item.ExecutionResult != "" {
		b.WriteString(accentStyle.Render("Execution result"))
		b.WriteString("\n")
		b.WriteString(wrapIndent(oneBlock(item.ExecutionResult), 2, width))
		b.WriteString("\n\n")
	}

	// Instructions
	if len(item.Instructions) > 0 {
		b.WriteString(accentStyle.Render("Your instructions"))
		b.WriteString("\n")
		for _, ins := range item.Instructions {
			b.WriteString(wrapIndent("• "+oneBlock(ins.Content), 2, width))
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}

	// Reply draft
	draft := item.ReplyDraft
	if draft == "" && item.Decision != nil {
		draft = item.Decision.ReplyDraft
	}
	if draft != "" {
		b.WriteString(warnStyle.Render("Reply draft"))
		b.WriteString("\n")
		b.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("230")).Render(wrapIndent(oneBlock(draft), 2, width)))
		b.WriteString("\n\n")
	}

	if item.Error != "" {
		b.WriteString(errorStyle.Render("Error"))
		b.WriteString("\n")
		b.WriteString(wrapIndent(item.Error, 2, width))
		b.WriteString("\n")
	}

	return b.String()
}

// renderEvents renders agent turn events compactly (thoughts, tool calls).
func renderEvents(events []bridge.EventRecord, width int) string {
	var b strings.Builder
	for _, e := range events {
		ts := dimStyle.Render(e.At.Format("15:04:05"))
		switch string(e.Type) {
		case "tool_call":
			status := e.ToolStatus
			st := dimStyle
			switch status {
			case "success":
				st = okStyle
			case "error":
				st = errorStyle
			case "pending", "":
				st = accentStyle
			}
			b.WriteString(fmt.Sprintf("%s %s %s\n", ts, st.Render("⚙ "+e.ToolName), dimStyle.Render(textutil.Truncate(oneLine(e.ToolInput), width-20))))
			if e.ToolResult != "" {
				b.WriteString(wrapIndent(dimStyle.Render(textutil.Truncate(oneLine(e.ToolResult), width*2)), 4, width))
				b.WriteString("\n")
			}
		default:
			if c := strings.TrimSpace(e.Content); c != "" {
				role := e.Role
				tag := dimStyle.Render(" " + role + " ")
				b.WriteString(fmt.Sprintf("%s %s\n", ts, tag))
				b.WriteString(wrapIndent(oneBlock(e.Content), 4, width))
				b.WriteString("\n")
			}
		}
		if e.Error != "" {
			b.WriteString(wrapIndent(errorStyle.Render(e.Error), 4, width))
			b.WriteString("\n")
		}
	}
	return b.String()
}

func shortID(id string) string {
	if len(id) <= 12 {
		return id
	}
	return id[:12]
}
