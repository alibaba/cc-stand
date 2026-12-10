package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/internal/textutil"
)

var (
	modeOptions            = []string{"translate_private", "transparent", "translate_with_source"}
	policyOptions          = []string{"approval", "auto"}
	executionPolicyOptions = []string{"auto", "required", "disabled"}
	triggerOptions         = []string{"all", "others", "me"}
)

type subStep int

const (
	stepSearch subStep = iota // add only
	stepForm                  // add confirm / edit
)

// field kinds in the form step
type fieldKind int

const (
	fText fieldKind = iota
	fEnum
	fBool
	fTextarea
	fAction
)

type formField struct {
	label string
	kind  fieldKind
	opts  []string // for fEnum
}

type subForm struct {
	client *Client
	open   bool
	edit   bool
	step   subStep
	width  int
	height int

	// search (add)
	searchTab        string // "person" | "group" | "top"
	query            textinput.Model
	persons          []Contact
	groups           []Group
	topConversations []ActiveConversation
	resultCur        int
	searching        bool
	searchErr        string

	// form
	editID          string
	sourceType      string // user/group
	source          dingconfig.SourceConfig
	name            textinput.Model
	rules           textarea.Model
	mode            string
	sendPolicy      string
	executionPolicy string
	triggerScope    string
	enabled         bool

	fields    []formField
	fieldCur  int
	editingTA bool // rules textarea focused
}

func newSubForm(c *Client) *subForm {
	q := textinput.New()
	q.Placeholder = "name / id keyword"
	q.Prompt = "search: "
	n := textinput.New()
	n.Prompt = ""
	ta := textarea.New()
	ta.Prompt = "│ "
	ta.ShowLineNumbers = false
	return &subForm{client: c, query: q, name: n, rules: ta}
}

func (f *subForm) capturesInput() bool { return f.open }

func (f *subForm) setSize(w, h int) {
	f.width = w
	f.height = h
	f.rules.SetWidth(min(w-12, 80))
	f.rules.SetHeight(4)
}

func (f *subForm) showAdd() {
	f.open = true
	f.edit = false
	f.step = stepSearch
	f.searchTab = "person"
	f.query.SetValue("")
	f.query.Focus()
	f.persons = nil
	f.groups = nil
	f.topConversations = nil
	f.resultCur = 0
	f.searchErr = ""
}

func (f *subForm) showEdit(sub dingconfig.SubscriptionConfig) {
	f.open = true
	f.edit = true
	f.step = stepForm
	f.editID = sub.ID
	f.sourceType = sub.Source.Type
	f.source = sub.Source
	f.name.SetValue(sub.Name)
	f.mode = orDefault(sub.Mode, "translate_private")
	f.sendPolicy = orDefault(sub.SendPolicy, "approval")
	f.executionPolicy = orDefault(sub.ExecutionPolicy, dingconfig.ExecutionPolicyRequired)
	f.triggerScope = orDefault(sub.TriggerScope, "all")
	f.enabled = sub.Enabled == nil || *sub.Enabled
	f.rules.SetValue(sub.Rules)
	f.buildFields()
	f.fieldCur = 0
	f.name.Focus()
}

func (f *subForm) hide() {
	f.open = false
	f.query.Blur()
	f.name.Blur()
	f.rules.Blur()
	f.editingTA = false
}

func (f *subForm) buildFields() {
	if f.edit {
		f.fields = []formField{
			{"Name", fText, nil},
			{"Mode", fEnum, modeOptions},
			{"Send policy", fEnum, policyOptions},
			{"Execution policy", fEnum, executionPolicyOptions},
			{"Trigger scope", fEnum, triggerOptions},
			{"Enabled", fBool, nil},
			{"Rules (proxy prompt)", fTextarea, nil},
			{"Save", fAction, nil},
		}
	} else {
		f.fields = []formField{
			{"Name", fText, nil},
			{"Mode", fEnum, modeOptions},
			{"Send policy", fEnum, policyOptions},
			{"Execution policy", fEnum, executionPolicyOptions},
			{"Trigger scope", fEnum, triggerOptions},
			{"Rules (proxy prompt)", fTextarea, nil},
			{"Create", fAction, nil},
		}
	}
}

// fieldHelp returns a one-line explanation for the focused field/option so the
// form is usable without prior knowledge of the config schema.
func (f *subForm) fieldHelp() string {
	switch f.fields[f.fieldCur].label {
	case "Name":
		return "订阅在列表里显示的名字，可自行修改。"
	case "Mode":
		switch f.mode {
		case "translate_private":
			return "Mode·translate_private：代理把结果改写成你的口吻，先作为草稿/仅你可见，按发送策略决定是否发出（推荐）。"
		case "transparent":
			return "Mode·transparent：直通，代理输出直接作为消息内容，不做口吻改写。"
		case "translate_with_source":
			return "Mode·translate_with_source：改写成你的口吻，并附带原始消息内容。"
		}
	case "Send policy":
		switch f.sendPolicy {
		case "approval":
			return "Send policy·approval：代理的回复先存为草稿，需你在收件箱审批后才发出（安全，建议先用这个）。"
		case "auto":
			return "Send policy·auto：代理决定后自动发出，无需人工审批。"
		}
	case "Execution policy":
		switch f.executionPolicy {
		case dingconfig.ExecutionPolicyAuto:
			return "Execution·auto：Proxy 直接处理或按需启动独立 Execution Session（新订阅默认）。"
		case dingconfig.ExecutionPolicyRequired:
			return "Execution·required：提示 Proxy 把工程任务始终委派给 Execution Session。"
		case dingconfig.ExecutionPolicyDisabled:
			return "Execution·disabled：禁用 Execution Session，任务全部由 Proxy 处理。"
		}
	case "Trigger scope":
		switch f.triggerScope {
		case "all":
			return "Trigger·all：该会话所有新消息都交给代理判断。"
		case "others":
			return "Trigger·others：只处理对方发来的消息，忽略你自己发的（默认，最常用）。"
		case "me":
			return "Trigger·me：只处理你自己发的消息，适合自助/指令式用法。"
		}
	case "Enabled":
		return "关闭后停止轮询该会话，订阅保留但不工作。"
	case "Rules (proxy prompt)":
		return "给代理的自定义规则/提示：哪些该回、哪些忽略、语气风格等。留空=用默认判断。"
	case "Save", "Create":
		return "ctrl+s 提交保存。"
	}
	return ""
}

func (f *subForm) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case subSearchMsg:
		f.searching = false
		if msg.err != nil {
			f.searchErr = msg.err.Error()
			return nil
		}
		f.searchErr = ""
		f.persons = msg.persons
		f.groups = msg.groups
		f.topConversations = msg.topConversations
		f.resultCur = 0
		return nil
	case subSavedMsg:
		if msg.err == nil {
			f.hide()
		}
		return nil
	case tea.KeyMsg:
		if f.step == stepSearch {
			return f.updateSearch(msg)
		}
		return f.updateForm(msg)
	}
	return nil
}

func (f *subForm) updateSearch(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "esc":
		f.hide()
		return nil
	case "ctrl+t":
		// person → group → top → person 循环;切到 top 时自动拉取置顶列表
		switch f.searchTab {
		case "person":
			f.searchTab = "group"
		case "group":
			f.searchTab = "top"
		default:
			f.searchTab = "person"
		}
		f.persons, f.groups, f.topConversations, f.resultCur = nil, nil, nil, 0
		f.searchErr = ""
		if f.searchTab == "top" {
			f.searching = true
			f.query.Blur()
			return searchTopCmd(f.client, 50, false)
		}
		f.query.Focus()
		return nil
	case "enter":
		// if a result is highlighted, pick it; otherwise run the search
		n := f.resultCount()
		if n > 0 {
			f.pickResult()
			return nil
		}
		if f.searchTab == "top" {
			// 置顶 tab 无 query,空列表时 enter 重新拉取
			f.searching = true
			return searchTopCmd(f.client, 50, false)
		}
		q := strings.TrimSpace(f.query.Value())
		if q == "" {
			return nil
		}
		f.searching = true
		return searchSubCmd(f.client, f.searchTab == "group", q)
	case "up":
		if f.resultCur > 0 {
			f.resultCur--
		}
		return nil
	case "down":
		if f.resultCur < f.resultCount()-1 {
			f.resultCur++
		}
		return nil
	case "tab":
		// jump from typing into the result list (re-run search)
		if f.searchTab == "top" {
			return nil
		}
		q := strings.TrimSpace(f.query.Value())
		if q != "" && f.resultCount() == 0 {
			f.searching = true
			return searchSubCmd(f.client, f.searchTab == "group", q)
		}
		return nil
	}
	if f.searchTab == "top" {
		// 置顶 tab 不接收输入框编辑
		return nil
	}
	var cmd tea.Cmd
	f.query, cmd = f.query.Update(msg)
	return cmd
}

// updateMouse lets the trackpad / wheel move the selection in either step.
func (f *subForm) updateMouse(msg tea.MouseMsg) tea.Cmd {
	var down bool
	switch msg.Button {
	case tea.MouseButtonWheelDown:
		down = true
	case tea.MouseButtonWheelUp:
		down = false
	default:
		return nil
	}
	if f.step == stepSearch {
		if down {
			if f.resultCur < f.resultCount()-1 {
				f.resultCur++
			}
		} else if f.resultCur > 0 {
			f.resultCur--
		}
		return nil
	}
	if down {
		f.moveField(1)
	} else {
		f.moveField(-1)
	}
	return nil
}

func (f *subForm) resultCount() int {
	switch f.searchTab {
	case "group":
		return len(f.groups)
	case "top":
		return len(f.topConversations)
	default:
		return len(f.persons)
	}
}

func (f *subForm) pickResult() {
	switch f.searchTab {
	case "group":
		if f.resultCur >= len(f.groups) {
			return
		}
		g := f.groups[f.resultCur]
		f.sourceType = "group"
		f.source = dingconfig.SourceConfig{Type: "group", Target: g.OpenConversationID, Profile: g.Profile}
		f.name.SetValue(g.Title)
	case "top":
		if f.resultCur >= len(f.topConversations) {
			return
		}
		conv := f.topConversations[f.resultCur]
		if conv.Source.Type == "user" {
			// 单聊但对方身份未补全时不可选(前端应 disable,这里防御性 return)
			if conv.Source.Target == "" && conv.Source.TargetOpenID == "" {
				return
			}
			f.sourceType = "user"
			f.source = dingconfig.SourceConfig{Type: "user", Target: conv.Source.Target, TargetOpenID: conv.Source.TargetOpenID, ConversationID: conv.ID, Profile: conv.Source.Profile}
		} else {
			// 群聊:Target 是 openConversationId,空则不可选(防御性 return)
			if conv.Source.Target == "" {
				return
			}
			f.sourceType = "group"
			f.source = dingconfig.SourceConfig{Type: "group", Target: conv.Source.Target, ConversationID: conv.ID, Profile: conv.Source.Profile}
		}
		f.name.SetValue(conv.Title)
	default:
		if f.resultCur >= len(f.persons) {
			return
		}
		p := f.persons[f.resultCur]
		f.sourceType = "user"
		f.source = dingconfig.SourceConfig{Type: "user", Target: p.UserID, TargetOpenID: p.OpenDingTalkID, Profile: p.Profile}
		label := p.Name
		if p.Nick != "" {
			label = fmt.Sprintf("%s(%s)", p.Name, p.Nick)
		}
		f.name.SetValue(label)
	}
	f.mode = "translate_private"
	f.sendPolicy = "approval"
	f.executionPolicy = dingconfig.ExecutionPolicyAuto
	f.triggerScope = "others"
	f.rules.SetValue("")
	f.buildFields()
	f.step = stepForm
	f.fieldCur = 0
	f.query.Blur()
	f.name.Focus()
}

func (f *subForm) updateForm(msg tea.KeyMsg) tea.Cmd {
	cur := f.fields[f.fieldCur]

	// textarea editing mode captures everything except esc
	if f.editingTA {
		if msg.String() == "esc" {
			f.editingTA = false
			f.rules.Blur()
			return nil
		}
		var cmd tea.Cmd
		f.rules, cmd = f.rules.Update(msg)
		return cmd
	}

	switch msg.String() {
	case "esc":
		f.hide()
		return nil
	case "ctrl+s":
		return f.save()
	case "up", "shift+tab":
		f.moveField(-1)
		return nil
	case "down", "tab":
		f.moveField(1)
		return nil
	case "enter":
		if cur.kind == fAction {
			return f.save()
		}
		if cur.kind == fTextarea {
			f.editingTA = true
			f.rules.Focus()
			return nil
		}
		if cur.kind == fBool {
			f.enabled = !f.enabled
			return nil
		}
		f.moveField(1)
		return nil
	case "left", "right", " ":
		switch cur.kind {
		case fEnum:
			f.cycleEnum(cur.opts, msg.String() != "left")
		case fBool:
			f.enabled = !f.enabled
		}
		return nil
	}

	// text field captures the rest
	if cur.kind == fText {
		var cmd tea.Cmd
		f.name, cmd = f.name.Update(msg)
		return cmd
	}
	return nil
}

func (f *subForm) moveField(d int) {
	f.name.Blur()
	f.fieldCur = (f.fieldCur + d + len(f.fields)) % len(f.fields)
	if f.fields[f.fieldCur].kind == fText {
		f.name.Focus()
	}
}

func (f *subForm) cycleEnum(opts []string, fwd bool) {
	get, set := f.enumRef()
	cur := 0
	for i, o := range opts {
		if o == get() {
			cur = i
			break
		}
	}
	if fwd {
		cur = (cur + 1) % len(opts)
	} else {
		cur = (cur - 1 + len(opts)) % len(opts)
	}
	set(opts[cur])
}

func (f *subForm) enumRef() (func() string, func(string)) {
	switch f.fields[f.fieldCur].label {
	case "Mode":
		return func() string { return f.mode }, func(v string) { f.mode = v }
	case "Send policy":
		return func() string { return f.sendPolicy }, func(v string) { f.sendPolicy = v }
	case "Execution policy":
		return func() string { return f.executionPolicy }, func(v string) { f.executionPolicy = v }
	case "Trigger scope":
		return func() string { return f.triggerScope }, func(v string) { f.triggerScope = v }
	}
	return func() string { return "" }, func(string) {}
}

func (f *subForm) save() tea.Cmd {
	sub := dingconfig.SubscriptionConfig{
		ID:              f.editID,
		Name:            strings.TrimSpace(f.name.Value()),
		Platform:        "dingtalkdws",
		Source:          f.source,
		Mode:            f.mode,
		SendPolicy:      f.sendPolicy,
		ExecutionPolicy: f.executionPolicy,
		TriggerScope:    f.triggerScope,
		Rules:           f.rules.Value(),
		ProxyAgent:      "subscription_proxy",
		ExecutionAgent:  "execution",
	}
	// Both create and update return subSavedMsg so the overlay closes and the
	// subscription list refreshes through the same path (see rootModel.Update).
	if f.edit {
		en := f.enabled
		sub.Enabled = &en
		id := f.editID
		return func() tea.Msg {
			ctx, cancel := opCtx()
			defer cancel()
			err := f.client.UpdateSubscription(ctx, id, sub)
			return subSavedMsg{name: sub.Name, err: err}
		}
	}
	en := true
	sub.Enabled = &en
	// Let the server resolve the current global profile defaults for new subscriptions.
	sub.ProxyAgent = ""
	sub.ExecutionAgent = ""
	return func() tea.Msg {
		ctx, cancel := opCtx()
		defer cancel()
		_, err := f.client.CreateSubscription(ctx, sub)
		return subSavedMsg{name: sub.Name, err: err}
	}
}

func (f *subForm) view() string {
	if f.step == stepSearch {
		return f.viewSearch()
	}
	return f.viewForm()
}

func (f *subForm) viewSearch() string {
	var b strings.Builder
	kind := f.searchTab
	if kind == "" {
		kind = "person"
	}
	b.WriteString(headerStyle.Render("Add subscription") + "  " + dimStyle.Render("("+kind+" · ctrl+t 切换 人/群/置顶)"))
	b.WriteString("\n")
	if f.searchTab == "top" {
		b.WriteString(dimStyle.Render(wrapIndent("从钉钉置顶会话直接选订阅;单聊未找到对方身份时会标灰,请切到 person 手动搜。", 0, f.boxW()-4)))
		b.WriteString("\n")
	} else {
		b.WriteString(dimStyle.Render(wrapIndent("先搜索要订阅的人或群：输入关键字回车搜索，↑/↓ 选中，再回车进入配置。", 0, f.boxW()-4)))
		b.WriteString("\n")
		b.WriteString(f.query.View())
		b.WriteString("\n")
	}
	if f.searchErr != "" {
		b.WriteString(errorStyle.Render(textutil.Truncate(oneLine(f.searchErr), f.boxW()-4)))
		b.WriteString("\n")
	}
	b.WriteString(dimStyle.Render(strings.Repeat("─", f.boxW()-2)))
	b.WriteString("\n")
	if f.searching {
		b.WriteString(dimStyle.Render("  searching…"))
	} else if f.searchTab == "group" {
		for i, g := range f.groups {
			profile := ""
			if g.Profile != "" {
				profile = "[" + g.Profile + "]·"
			}
			row := fmt.Sprintf("  %s  %s", g.Title, dimStyle.Render(fmt.Sprintf("%s%d人·%s", profile, g.MemberCount, g.GroupType)))
			if i == f.resultCur {
				row = selectedRow.Render("▸ "+g.Title) + "  " + dimStyle.Render(fmt.Sprintf("%d人", g.MemberCount))
			}
			b.WriteString(row + "\n")
		}
		if len(f.groups) == 0 {
			b.WriteString(dimStyle.Render("  enter to search groups"))
		}
	} else if f.searchTab == "top" {
		for i, conv := range f.topConversations {
			isDirect := conv.Source.Type == "user"
			resolved := isDirect && (conv.Source.Target != "" || conv.Source.TargetOpenID != "")
			var row string
			profile := ""
			if conv.Source.Profile != "" {
				profile = "[" + conv.Source.Profile + "]·"
			}
			if isDirect && !resolved {
				row = fmt.Sprintf("  %s  %s", dimStyle.Render(conv.Title), dimStyle.Render("单聊·未找到身份"))
				if i == f.resultCur {
					row = dimStyle.Render("▸ " + conv.Title + "  单聊·未找到身份,请切到 person 手动搜")
				}
			} else {
				kind := "群聊"
				if isDirect {
					kind = "单聊"
				}
				row = fmt.Sprintf("  %s  %s", conv.Title, dimStyle.Render(profile+kind+"·置顶"))
				if i == f.resultCur {
					row = selectedRow.Render("▸ "+conv.Title) + "  " + dimStyle.Render(kind+"·置顶")
				}
			}
			b.WriteString(row + "\n")
		}
		if len(f.topConversations) == 0 {
			b.WriteString(dimStyle.Render("  enter 重新拉取置顶"))
		}
	} else {
		for i, p := range f.persons {
			label := p.Name
			if p.Nick != "" {
				label = fmt.Sprintf("%s(%s)", p.Name, p.Nick)
			}
			detail := p.Department
			if p.Profile != "" {
				detail = "[" + p.Profile + "]·" + detail
			}
			row := fmt.Sprintf("  %s  %s", label, dimStyle.Render(detail))
			if i == f.resultCur {
				row = selectedRow.Render("▸ "+label) + "  " + dimStyle.Render(detail)
			}
			b.WriteString(row + "\n")
		}
		if len(f.persons) == 0 {
			b.WriteString(dimStyle.Render("  enter to search people"))
		}
	}
	b.WriteString("\n" + footerStyle.Render("enter search/pick · ↑/↓ · ctrl+t person|group|top · esc cancel"))
	return f.box(b.String())
}

func (f *subForm) viewForm() string {
	var b strings.Builder
	title := "Add subscription"
	if f.edit {
		title = "Edit subscription"
	}
	b.WriteString(headerStyle.Render(title))
	b.WriteString("  " + dimStyle.Render(f.sourceType+":"+f.source.Target))
	b.WriteString("\n\n")
	for i, fl := range f.fields {
		marker := "  "
		lbl := fl.label
		if i == f.fieldCur {
			marker = accentStyle.Render("▸ ")
			lbl = accentStyle.Render(fl.label)
		}
		var val string
		switch fl.kind {
		case fText:
			val = f.name.View()
		case fEnum:
			val = enumDisplay(fl.opts, f.enumValue(fl.label))
		case fBool:
			val = boolText(f.enabled, "on", "off")
		case fTextarea:
			if f.editingTA {
				val = "\n" + f.rules.View()
			} else {
				rv := oneLine(f.rules.Value())
				if rv == "" {
					rv = dimStyle.Render("(empty — enter to edit)")
				}
				val = textutil.Truncate(rv, f.boxW()-20)
			}
		case fAction:
			lbl = ""
			val = accentStyle.Render("[ " + fl.label + " ]  (ctrl+s)")
		}
		if fl.kind == fAction {
			b.WriteString(marker + val + "\n")
		} else {
			b.WriteString(fmt.Sprintf("%s%-22s %s\n", marker, lbl, val))
		}
	}
	if h := f.fieldHelp(); h != "" {
		b.WriteString("\n" + dimStyle.Render(wrapIndent(h, 0, f.boxW()-4)))
	}
	b.WriteString("\n" + footerStyle.Render("↑/↓ field · ←/→ change · enter edit/toggle · ctrl+s save · esc cancel"))
	return f.box(b.String())
}

func (f *subForm) enumValue(label string) string {
	switch label {
	case "Mode":
		return f.mode
	case "Send policy":
		return f.sendPolicy
	case "Trigger scope":
		return f.triggerScope
	}
	return ""
}

func (f *subForm) boxW() int {
	w := f.width * 3 / 4
	if w > 84 {
		w = 84
	}
	if w < 36 {
		w = 36
	}
	return w
}

func (f *subForm) box(s string) string {
	box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("117")).
		Width(f.boxW()).Padding(0, 1).Render(s)
	return lipgloss.Place(f.width, f.height, lipgloss.Center, lipgloss.Center, box)
}

func enumDisplay(opts []string, cur string) string {
	var parts []string
	for _, o := range opts {
		if o == cur {
			parts = append(parts, accentStyle.Render("["+o+"]"))
		} else {
			parts = append(parts, dimStyle.Render(o))
		}
	}
	return strings.Join(parts, " ")
}

func boolText(v bool, on, off string) string {
	if v {
		return okStyle.Render("[" + on + "]")
	}
	return dimStyle.Render("[" + off + "]")
}

func orDefault(v, d string) string {
	if strings.TrimSpace(v) == "" {
		return d
	}
	return v
}

// --- commands / messages -----------------------------------------------------

type subSearchMsg struct {
	persons          []Contact
	groups           []Group
	topConversations []ActiveConversation
	err              error
}

type subSavedMsg struct {
	name string
	err  error
}

func searchSubCmd(c *Client, group bool, q string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if group {
			g, err := c.SearchGroup(ctx, q)
			return subSearchMsg{groups: g, err: err}
		}
		p, err := c.SearchPerson(ctx, q)
		return subSearchMsg{persons: p, err: err}
	}
}

// searchTopCmd 拉取置顶会话列表,用于 subForm 的 top tab。
func searchTopCmd(c *Client, limit int, excludeMuted bool) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		items, err := c.TopConversations(ctx, limit, excludeMuted)
		return subSearchMsg{topConversations: items, err: err}
	}
}
