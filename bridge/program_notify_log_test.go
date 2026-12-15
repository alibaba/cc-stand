package bridge

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// 批次 E4：一次成功、一次待审批、一次超时不可确认，各一条结构化日志，且不含正文。
func TestProgramNotifyOutboundLogIsStructuredAndRedacted(t *testing.T) {
	const probe = "E4-LOG-PROBE-9f3c1a7e-正文标题tok-webhook"
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	sent := newProgramNotifyHarness(t, dingconfig.SendPolicyAuto, nil)
	sent.submit(t, "req-log-sent", probe+"-sent")

	pending := newProgramNotifyHarness(t, dingconfig.SendPolicyApproval, nil)
	pending.submit(t, "req-log-pending", probe+"-pending")

	unknown := newProgramNotifyHarness(t, dingconfig.SendPolicyAuto, nil)
	installSleepingDWS(t, unknown)
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	_, err := unknown.engine.SubmitProgramNotification(ctx, ProgramNotifyRequest{
		Source:         "task-intake",
		SubscriptionID: unknown.sub.ID,
		RequestID:      "req-log-timeout",
		Body:           probe + "-timeout",
	})
	if err == nil {
		t.Fatal("超时发送应把错误返回给调用方，同时仍留下 unknown 日志")
	}

	lines := outboundAttemptLines(buf.String())
	if len(lines) != 3 {
		t.Fatalf("outbound logs = %d, want 3\n%s", len(lines), buf.String())
	}
	requireOutboundLine(t, lines, "req-log-sent", outboundResultSent, outboundBasisPlatformAccepted)
	requireOutboundLine(t, lines, "req-log-pending", outboundResultPendingApproval, outboundBasisAwaitingApproval)
	requireOutboundLine(t, lines, "req-log-timeout", outboundResultUnknown, outboundBasisTimeout)
	if strings.Contains(buf.String(), probe) {
		t.Fatalf("日志含有正文探针 %q\n%s", probe, buf.String())
	}
}

func outboundAttemptLines(output string) []string {
	var lines []string
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, `msg="outbound delivery attempt"`) {
			lines = append(lines, line)
		}
	}
	return lines
}

func requireOutboundLine(t *testing.T, lines []string, requestID, result, basis string) {
	t.Helper()
	var matched string
	for _, line := range lines {
		if strings.Contains(line, "request_id="+requestID) &&
			strings.Contains(line, "result="+result) &&
			strings.Contains(line, "result_basis="+basis) {
			matched = line
			break
		}
	}
	if matched == "" {
		t.Fatalf("缺少 request_id=%s result=%s basis=%s\n%v", requestID, result, basis, lines)
	}
	for _, field := range []string{"delivery_id=", "request_id=", "subscription_id=", "duration_ms=", "result=", "result_basis="} {
		if !strings.Contains(matched, field) {
			t.Fatalf("日志缺少 %s：%s", field, matched)
		}
	}
	if result == outboundResultSent && !strings.Contains(matched, "platform_ref=") {
		t.Fatalf("成功投递日志应带已获得的平台标识：%s", matched)
	}
}

func installSleepingDWS(t *testing.T, harness *programNotifyHarness) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dws-sleep")
	script := "#!/bin/sh\n" +
		"if [ \"$1 $2\" = \"profile list\" ]; then\n" +
		"  echo '{\"success\":true,\"primaryProfile\":\"corp-test\",\"currentProfile\":\"corp-test\",\"profiles\":[{\"corpId\":\"corp-test\",\"status\":\"active\"}]}'\n" +
		"  exit 0\n" +
		"fi\n" +
		"sleep 30\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := dingtalkdws.New(map[string]any{"dws_bin": path})
	adapter.SendAttempts = 1
	harness.engine.platforms[harness.sub.Platform] = adapter
}
