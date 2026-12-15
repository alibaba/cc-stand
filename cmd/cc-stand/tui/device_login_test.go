package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// 设备码扫码登录在 settings 屏的状态流：Q 发起 → pending 渲染二维码+授权码 → success 收起。
func TestSettingsDeviceLoginFlow(t *testing.T) {
	m := newTestModel()
	feed(m, tea.WindowSizeMsg{Width: 140, Height: 50})
	feed(m, gotoTabMsg{tabSettings})

	// 按 Q 发起：进入 starting，显示“正在获取设备授权码”。
	feed(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("Q")})
	if out := m.View(); !strings.Contains(out, "正在获取设备授权码") {
		t.Fatalf("按 Q 后应显示获取授权码中，实际：\n%s", out)
	}

	// 收到 pending：渲染二维码 + 授权码。
	feed(m, deviceLoginMsg{state: DeviceLoginState{
		Status:    "pending",
		UserCode:  "ABCD-WXYZ",
		VerifyURL: "https://login.dingtalk.com/oauth2/device/verify.htm?user_code=ABCD-WXYZ",
	}})
	out := m.View()
	for _, want := range []string{"扫一扫", "ABCD-WXYZ", "授权码"} {
		if !strings.Contains(out, want) {
			t.Errorf("pending 视图缺少 %q\n---\n%s", want, out)
		}
	}

	// 收到 success：收起二维码（不再显示授权码/扫一扫提示）。
	feed(m, deviceLoginMsg{state: DeviceLoginState{Status: "success"}})
	out = m.View()
	if strings.Contains(out, "ABCD-WXYZ") || strings.Contains(out, "扫一扫") {
		t.Errorf("success 后应收起二维码，实际仍含登录区：\n%s", out)
	}
}

// 错误态展示信息并提示重试。
func TestSettingsDeviceLoginError(t *testing.T) {
	m := newTestModel()
	feed(m, tea.WindowSizeMsg{Width: 140, Height: 50})
	feed(m, gotoTabMsg{tabSettings})
	feed(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("Q")})
	feed(m, deviceLoginMsg{state: DeviceLoginState{Status: "error", Message: "授权超时，请重新发起扫码登录"}})
	if out := m.View(); !strings.Contains(out, "扫码登录失败") || !strings.Contains(out, "授权超时") {
		t.Errorf("error 视图缺少失败提示：\n%s", out)
	}
}

func TestRenderQRNonEmpty(t *testing.T) {
	qr := renderQR("https://login.dingtalk.com/oauth2/device/verify.htm?user_code=ABCD-WXYZ")
	if strings.TrimSpace(qr) == "" {
		t.Fatal("renderQR 返回空")
	}
	if lines := strings.Count(qr, "\n"); lines < 5 {
		t.Fatalf("二维码行数过少(%d)，疑似未正确渲染", lines)
	}
}
