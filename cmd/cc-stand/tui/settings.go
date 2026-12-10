package tui

import (
	"context"
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	qrterminal "github.com/mdp/qrterminal/v3"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/internal/textutil"
	platformapi "github.com/alibaba/cc-stand/platform"
)

type settingsScreen struct {
	client *Client
	width  int
	height int

	status StatusInfo
	daemon DaemonStatus
	dws    bridge.DWSStatusResponse
	self   platformapi.SelfInfo
	subs   []dingconfig.SubscriptionConfig

	cur   int // selected subscription row
	vp    viewport.Model
	ready bool

	// DWS 设备码扫码登录进行中的状态。
	deviceActive bool
	device       DeviceLoginState
	deviceQR     string // 已渲染的终端二维码

	// self override 输入态:用户填工号反推 openDingTalkId(GetSelf 失败时自救)。
	overrideActive bool
	overrideInput  textinput.Model
}

func newSettingsScreen(c *Client) *settingsScreen {
	oi := textinput.New()
	oi.Prompt = "工号 > "
	oi.Placeholder = "如 356259"
	return &settingsScreen{client: c, overrideInput: oi}
}

func (s *settingsScreen) init() tea.Cmd {
	return tea.Batch(loadStatusCmd(s.client), loadSubsCmd(s.client))
}

func (s *settingsScreen) capturesInput() bool { return s.overrideActive }

func (s *settingsScreen) setSize(w, h int) {
	s.width = w
	s.height = h
	if !s.ready {
		s.vp = viewport.New(w-2, h-2)
		s.ready = true
	} else {
		s.vp.Width = w - 2
		s.vp.Height = h - 2
	}
	s.render()
}

func (s *settingsScreen) footerHints() string {
	return "S start-daemon • X stop-daemon • P poll • L dws-login • Q 扫码登录 • F dws-fix • O 填工号反推 self • ↑/↓ sub • space toggle"
}

func (s *settingsScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case statusMsg:
		if msg.err == nil {
			s.status = msg.status
			s.daemon = msg.daemon
			s.dws = msg.dws
			s.self = msg.self
			s.render()
		}
		return s, nil

	case subsLoadedMsg:
		if msg.err == nil {
			s.subs = msg.subs
			if s.cur >= len(s.subs) {
				s.cur = 0
			}
			s.render()
		}
		return s, nil

	case sseMsg:
		if msg.ev.Event == "subscriptions_changed" || msg.ev.Event == "config_changed" {
			return s, loadSubsCmd(s.client)
		}
		return s, nil

	case actionDoneMsg:
		if msg.err == nil && msg.refresh {
			return s, s.init()
		}
		return s, nil

	case deviceLoginMsg:
		if !s.deviceActive {
			return s, nil
		}
		if msg.err != nil {
			s.device = DeviceLoginState{Status: "error", Message: msg.err.Error()}
			s.deviceQR = ""
			s.render()
			return s, nil
		}
		s.device = msg.state
		switch msg.state.Status {
		case "pending":
			if msg.state.VerifyURL != "" && s.deviceQR == "" {
				s.deviceQR = renderQR(msg.state.VerifyURL)
			}
			s.render()
			return s, deviceLoginTickCmd()
		case "starting":
			s.render()
			return s, deviceLoginTickCmd()
		case "success":
			s.deviceActive = false
			s.deviceQR = ""
			s.render()
			return s, s.init() // 刷新 DWS 登录态
		default: // error / idle
			s.deviceQR = ""
			s.render()
			return s, nil
		}

	case deviceLoginTickMsg:
		if s.deviceActive && (s.device.Status == "pending" || s.device.Status == "starting") {
			return s, pollDeviceLoginCmd(s.client)
		}
		return s, nil

	case tea.MouseMsg:
		// 滚轮滚动整个 settings 面板：daemon 状态 + subscriptions 列表都在
		// 一个 viewport 里,直接把事件喂给它即可。选中项跟随由 render() 里
		// 的 Y offset 校正处理,和滚轮相互独立。
		if !s.ready {
			return s, nil
		}
		var cmd tea.Cmd
		s.vp, cmd = s.vp.Update(msg)
		return s, cmd

	case tea.KeyMsg:
		// override 输入态:优先处理 textinput,enter 提交 / esc 取消
		if s.overrideActive {
			switch msg.String() {
			case "enter":
				userID := strings.TrimSpace(s.overrideInput.Value())
				if userID == "" {
					return s, nil
				}
				s.overrideActive = false
				s.overrideInput.Blur()
				return s, actionCmd("self-override", userID, true, func(ctx context.Context) error {
					_, err := s.client.OverrideSelf(ctx, userID)
					return err
				})
			case "esc":
				s.overrideActive = false
				s.overrideInput.Blur()
				s.overrideInput.SetValue("")
				s.render()
				return s, nil
			}
			var cmd tea.Cmd
			s.overrideInput, cmd = s.overrideInput.Update(msg)
			s.render()
			return s, cmd
		}
		switch msg.String() {
		case "up", "k":
			if s.cur > 0 {
				s.cur--
				s.render()
			}
		case "down", "j":
			if s.cur < len(s.subs)-1 {
				s.cur++
				s.render()
			}
		case "S":
			return s, actionCmd("start-daemon", "", true, func(ctx context.Context) error { return s.client.StartDaemon(ctx) })
		case "X":
			return s, actionCmd("stop-daemon", "", true, func(ctx context.Context) error { return s.client.StopDaemon(ctx) })
		case "P":
			return s, actionCmd("poll-once", "", true, func(ctx context.Context) error { _, err := s.client.PollOnce(ctx); return err })
		case "L":
			return s, actionCmd("dws-login", "", true, func(ctx context.Context) error { return s.client.DWSLogin(ctx) })
		case "Q":
			if s.deviceActive {
				// 再按一次 Q：取消进行中的扫码登录。
				s.deviceActive = false
				s.deviceQR = ""
				s.device = DeviceLoginState{}
				s.render()
				return s, actionCmd("dws-cancel-login", "", false, s.client.CancelDeviceLogin)
			}
			s.deviceActive = true
			s.deviceQR = ""
			s.device = DeviceLoginState{Status: "starting"}
			s.render()
			return s, startDeviceLoginCmd(s.client)
		case "F":
			return s, actionCmd("dws-fix", "", true, func(ctx context.Context) error { return s.client.DWSFix(ctx) })
		case "O":
			// 进入 self override 输入态:填工号反推 openDingTalkId
			s.overrideActive = true
			s.overrideInput.SetValue("")
			s.overrideInput.Focus()
			s.render()
			return s, textinput.Blink
		case " ":
			return s, s.toggleEnabled()
		}
		return s, nil
	}
	return s, nil
}

// toggleEnabled flips the selected subscription's Enabled flag via a full
// config round-trip (GET, mutate, PUT) so we never clobber other fields.
func (s *settingsScreen) toggleEnabled() tea.Cmd {
	if s.cur < 0 || s.cur >= len(s.subs) {
		return nil
	}
	subID := s.subs[s.cur].ID
	return actionCmd("toggle-subscription", "", true, func(ctx context.Context) error {
		cfg, err := s.client.GetConfig(ctx)
		if err != nil {
			return err
		}
		found := false
		for i := range cfg.Subscriptions {
			if cfg.Subscriptions[i].ID == subID {
				cur := cfg.Subscriptions[i].Enabled == nil || *cfg.Subscriptions[i].Enabled
				next := !cur
				cfg.Subscriptions[i].Enabled = &next
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("subscription %s not found", subID)
		}
		return s.client.PutConfig(ctx, cfg)
	})
}

func (s *settingsScreen) commands() []paletteCommand {
	c := s.client
	cmds := []paletteCommand{
		{"Daemon: start", "start the polling daemon", func() tea.Cmd { return actionCmd("start-daemon", "", true, c.StartDaemon) }},
		{"Daemon: stop", "stop the polling daemon", func() tea.Cmd { return actionCmd("stop-daemon", "", true, c.StopDaemon) }},
		{"Poll once", "trigger one dws poll", func() tea.Cmd {
			return actionCmd("poll-once", "", true, func(ctx context.Context) error { _, err := c.PollOnce(ctx); return err })
		}},
		{"DWS: login", "open dws login", func() tea.Cmd { return actionCmd("dws-login", "", false, c.DWSLogin) }},
		{"DWS: 扫码登录", "用手机钉钉扫码登录（设备码流）", func() tea.Cmd {
			s.deviceActive = true
			s.deviceQR = ""
			s.device = DeviceLoginState{Status: "starting"}
			return startDeviceLoginCmd(c)
		}},
		{"DWS: fix", "repair the dws link", func() tea.Cmd { return actionCmd("dws-fix", "", true, c.DWSFix) }},
	}
	if s.cur >= 0 && s.cur < len(s.subs) {
		cmds = append(cmds, paletteCommand{"Toggle subscription", "enable/disable the selected subscription", func() tea.Cmd { return s.toggleEnabled() }})
	}
	return cmds
}

func (s *settingsScreen) render() {
	if !s.ready {
		return
	}
	w := s.vp.Width
	var b strings.Builder

	// Daemon section
	b.WriteString(headerStyle.Render("Daemon"))
	b.WriteString("\n")
	if s.daemon.Running {
		b.WriteString("  " + okStyle.Render("● running") + dimStyle.Render(fmt.Sprintf("  pid %d", s.daemon.PID)))
	} else {
		b.WriteString("  " + errorStyle.Render("● stopped"))
	}
	b.WriteString("\n")
	b.WriteString(dimStyle.Render(fmt.Sprintf("  interval poll • addr %s • data %s", s.status.ServerAddr, s.status.DataDir)))
	b.WriteString("\n")
	b.WriteString(dimStyle.Render("  [S] start   [X] stop   [P] poll-once"))
	b.WriteString("\n\n")

	// DWS section
	b.WriteString(headerStyle.Render("DingTalk (DWS)"))
	b.WriteString("\n")
	b.WriteString("  " + boolDot(s.dws.Installed) + " installed   " +
		boolDot(s.dws.Authenticated) + " authenticated   " +
		boolDot(s.dws.VersionOK) + " version   " +
		boolDot(s.dws.SelfOK) + " self")
	b.WriteString("\n")
	who := s.self.Nick
	if who == "" {
		who = s.self.Name
	}
	if who != "" {
		b.WriteString(dimStyle.Render("  self: ") + who)
		if s.self.UserID != "" {
			b.WriteString(dimStyle.Render("  (" + s.self.UserID + ")"))
		}
		b.WriteString("\n")
	}
	if s.dws.AuthError != nil {
		b.WriteString("  " + errorStyle.Render(oneLine(s.dws.AuthError.Message)))
		b.WriteString("\n")
	}
	b.WriteString(dimStyle.Render("  [L] dws-login   [F] dws-fix   [Q] 扫码登录   [O] 填工号反推 self"))
	b.WriteString("\n")
	if s.overrideActive {
		b.WriteString(accentStyle.Render("  填工号反推 openDingTalkId(从置顶/未读单聊反推,只需一次):"))
		b.WriteString("\n")
		b.WriteString("  " + s.overrideInput.View())
		b.WriteString("\n")
		b.WriteString(dimStyle.Render("  enter 提交 · esc 取消"))
		b.WriteString("\n")
	} else if s.dws.SelfOK && s.self.UserID == "" && s.self.OpenID == "" {
		b.WriteString(dimStyle.Render("  self 未获取(get-self 失败),按 [O] 填工号反推"))
		b.WriteString("\n")
	}
	if s.deviceActive {
		b.WriteString(s.renderDeviceLogin())
	}
	b.WriteString("\n")

	// Subscriptions section
	b.WriteString(headerStyle.Render(fmt.Sprintf("Subscriptions (%d)", len(s.subs))))
	b.WriteString(dimStyle.Render("   space=enable/disable"))
	b.WriteString("\n")
	// 记录选中订阅在最终字符串里的行号(0-based),渲染完再校正 viewport,
	// 保证 ↑/↓ 移到列表尾部时,选中项不会被 viewport 高度裁到看不见。
	selectedLine := -1
	for i, sub := range s.subs {
		if i == s.cur {
			selectedLine = strings.Count(b.String(), "\n")
		}
		enabled := sub.Enabled == nil || *sub.Enabled
		dot := okStyle.Render("●")
		if !enabled {
			dot = dimStyle.Render("○")
		}
		name := sub.Name
		if name == "" {
			name = sub.ID
		}
		row := fmt.Sprintf("%s %-22s %s",
			dot, textutil.Truncate(name, 22),
			dimStyle.Render(fmt.Sprintf("%s · %s · %s", sub.Source.Type, sub.Mode, sub.SendPolicy)))
		if i == s.cur {
			row = selectedRow.Render("▸ "+textutil.Truncate(name, 22)) + " " +
				dimStyle.Render(fmt.Sprintf("%s · %s · %s", sub.Source.Type, sub.Mode, sub.SendPolicy))
			row = dot + " " + row
		} else {
			row = "  " + row
		}
		b.WriteString(row)
		b.WriteString("\n")
	}
	if len(s.subs) == 0 {
		b.WriteString(dimStyle.Render("  (none — run cc-stand on the web console to add)"))
		b.WriteString("\n")
	}
	b.WriteString("\n")
	b.WriteString(dimStyle.Render(wrapIndent("Deep config (rules, agents, prompts) lives in ~/.cc-stand/config.yaml or the web console; the TUI exposes the day-to-day controls.", 0, w)))

	s.vp.SetContent(b.String())

	// 选中项跟随:如果 cursor 落在 viewport 可视窗口之外,把窗口挪到能看到它,
	// 但不主动打搅用户滚轮已经手动滚到的位置(cursor 在可视区内就啥也不动)。
	if selectedLine >= 0 {
		vpH := s.vp.Height
		if vpH < 1 {
			vpH = 1
		}
		yOff := s.vp.YOffset
		switch {
		case selectedLine < yOff:
			s.vp.SetYOffset(selectedLine)
		case selectedLine >= yOff+vpH:
			s.vp.SetYOffset(selectedLine - vpH + 1)
		}
	}
}

func (s *settingsScreen) View() string {
	if !s.ready {
		return "Loading..."
	}
	return paneBorder.Width(s.width - 2).Height(s.height - 2).Render(s.vp.View())
}

func boolDot(ok bool) string {
	if ok {
		return okStyle.Render("●")
	}
	return errorStyle.Render("○")
}

// renderDeviceLogin 渲染进行中的设备码扫码登录区块（二维码 + 授权码 + 状态）。
func (s *settingsScreen) renderDeviceLogin() string {
	var b strings.Builder
	switch s.device.Status {
	case "error":
		b.WriteString("  " + errorStyle.Render("● 扫码登录失败："+oneLine(s.device.Message)))
		b.WriteString("\n")
		b.WriteString(dimStyle.Render("  [Q] 重试"))
		b.WriteString("\n")
		return b.String()
	}
	if s.device.UserCode == "" || s.deviceQR == "" {
		b.WriteString(dimStyle.Render("  正在获取设备授权码…  [Q] 取消"))
		b.WriteString("\n")
		return b.String()
	}
	b.WriteString("  " + headerStyle.Render("用钉钉「扫一扫」扫码，并在钉钉里确认授权"))
	b.WriteString("\n")
	// 二维码每行缩进对齐
	for _, line := range strings.Split(strings.TrimRight(s.deviceQR, "\n"), "\n") {
		b.WriteString("  " + line + "\n")
	}
	b.WriteString(dimStyle.Render("  授权码 ") + s.device.UserCode +
		dimStyle.Render("   （15 分钟内有效，确认后自动完成）  [Q] 取消"))
	b.WriteString("\n")
	return b.String()
}

// renderQR 把内容渲染成紧凑的终端二维码字符串（半块，高度减半）。
func renderQR(content string) string {
	var b strings.Builder
	qrterminal.GenerateWithConfig(content, qrterminal.Config{
		Level:      qrterminal.L,
		Writer:     &b,
		HalfBlocks: true,
		QuietZone:  2,
	})
	return b.String()
}
