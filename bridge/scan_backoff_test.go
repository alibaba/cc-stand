package bridge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

// SVIP-4：跨组织/扫描类失败指数退避（2s 起 ×4 封顶 10m）+ 告警收敛。

func TestScanFailureBackoffEscalatesByFactor4ToCap(t *testing.T) {
	crossOrg := errors.New("server_error_code=CrossOrgPermissionDenied")
	scanKey := profileCollectorKey("dingtalkdws", "", "conversation:sub")
	tests := []struct {
		failures int
		want     time.Duration
	}{
		{1, 2 * time.Second},
		{2, 8 * time.Second},
		{3, 32 * time.Second},
		{4, 128 * time.Second},
		{5, 512 * time.Second},
		{6, 10 * time.Minute},
		{9, 10 * time.Minute},
	}
	for _, tc := range tests {
		if got := profilePollFailureDelay(scanKey, crossOrg, tc.failures); got != tc.want {
			t.Fatalf("scan-class delay(%d) = %s, want %s", tc.failures, got, tc.want)
		}
	}

	// 普通 collector 的非扫描类失败保持既有 5s×2/1m 表。
	unreadKey := profileCollectorKey("dingtalkdws", "", profileCollectorUnread)
	if got := profilePollFailureDelay(unreadKey, errors.New("NETWORK_ERROR"), 3); got != 20*time.Second {
		t.Fatalf("generic delay = %s, want 20s", got)
	}
	// incomplete/boundary 进度信号即使落在 conversation key 上也走短退避，
	// 消息可见性抖动不能被拖成分钟级。
	if got := profilePollFailureDelay(scanKey, errConversationScanIncomplete, 3); got != 20*time.Second {
		t.Fatalf("incomplete delay on scan key = %s, want generic 20s", got)
	}
	// 扫描抓取失败即使落在普通 collector key 上也升级。
	catchupKey := profileCollectorKey("dingtalkdws", "", profileCollectorCatchup)
	fetchErr := fmt.Errorf("%w: boom", errConversationScanFetch)
	if got := profilePollFailureDelay(catchupKey, fetchErr, 2); got != 8*time.Second {
		t.Fatalf("fetch delay on catch-up key = %s, want escalated 8s", got)
	}
}

func TestPollFailureAlertConvergesToDebug(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(prev)

	key := profileCollectorKey("dingtalkdws", "", "conversation:sub")
	err := errors.New("server_error_code=CrossOrgPermissionDenied")
	wantWarn := map[int]bool{1: true, 2: true, 3: true, 4: true, 5: true, 6: true, 10: true}
	for failures := 1; failures <= 12; failures++ {
		buf.Reset()
		logPollFailure("scan failed", key, profilePollBackoff{Failures: failures, NextAttemptAt: time.Unix(1785830500, 0)}, err)
		gotWarn := strings.Contains(buf.String(), "level=WARN")
		if gotWarn != wantWarn[failures] {
			t.Fatalf("failure #%d logged WARN=%v, want %v (%s)", failures, gotWarn, wantWarn[failures], buf.String())
		}
	}
}

// TestCrossOrgConversationScanBacksOffExponentially 验证持续跨组织拒绝的群
// 扫描不再按分钟打转：首次失败 2s 退避，窗口内不重扫，第二次失败升到 8s。
func TestCrossOrgConversationScanBacksOffExponentially(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls.log")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","status":"active"}]}'
    ;;
  *"contact user get-self"*)
    echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Current User","userId":"self-user","openId":"self-open"}}]}'
    ;;
  *"list-unread-conversations"*) echo '{"success":true,"result":{"conversations":[]}}' ;;
  *"chat message list-all"*) echo '{"success":true,"result":{"conversationMessagesList":[],"hasMore":false}}' ;;
  *"chat message list --group cid-xorg"*)
    echo 'CrossOrgPermissionDenied' >&2
    exit 1
    ;;
  *) echo '{"success":true,"result":[]}' ;;
esac
`, calls)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := dingconfig.SubscriptionConfig{
		ID: "xorg-sub", Platform: "dingtalkdws", TriggerScope: "none",
		Source: dingconfig.SourceConfig{Type: "group", Target: "cid-xorg"},
	}
	engine, _ := newConversationScanTestEngine(t, bin, sub)
	now := time.Date(2026, 8, 26, 10, 0, 0, 0, time.Local)
	engine.pollNow = func() time.Time { return now }

	scanCalls := func() int {
		data, err := os.ReadFile(calls)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(data), "chat message list --group cid-xorg")
	}

	// 首次失败：跨组织拒绝 + 探测不可判定，记录陡化退避（2s）。
	_, _ = engine.PollOnce(context.Background())
	key := profileCollectorKey("dingtalkdws", "", "conversation:xorg-sub")
	backoff := engine.profilePollBackoffs[key]
	if backoff.Failures != 1 || backoff.NextAttemptAt != now.Add(scanFailureBackoffBase) {
		t.Fatalf("backoff = %#v, want one failure retrying in %s", backoff, scanFailureBackoffBase)
	}
	first := scanCalls()
	if first == 0 {
		t.Fatal("scan never attempted the failing conversation")
	}

	// 退避窗口内不重扫。
	now = now.Add(time.Second)
	if n, err := engine.PollOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("backoff PollOnce() = %d, %v; want 0, nil", n, err)
	}
	if got := scanCalls(); got != first {
		t.Fatalf("scan calls during backoff = %d, want %d (no retry inside window)", got, first)
	}

	// 第二次失败要等退避窗口与扫描节流（conversationScanMinInterval）
	// 都过期；退避 2s 远小于节流 1min，节流决定最早重试点。
	now = now.Add(conversationScanMinInterval + time.Second)
	_, _ = engine.PollOnce(context.Background())
	backoff = engine.profilePollBackoffs[key]
	if backoff.Failures != 2 || backoff.NextAttemptAt != now.Add(8*time.Second) {
		t.Fatalf("backoff = %#v, want two failures retrying in 8s", backoff)
	}

	// 8s 窗口内依旧不重扫——不再按分钟打转。
	now = now.Add(3 * time.Second)
	if n, err := engine.PollOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("escalated-backoff PollOnce() = %d, %v; want 0, nil", n, err)
	}
	if got := scanCalls(); got <= first {
		t.Fatalf("scan calls = %d, want a retry after the first window (was %d)", got, first)
	}

	// 第三次失败升到 32s；窗口内不重扫。
	now = now.Add(conversationScanMinInterval)
	_, _ = engine.PollOnce(context.Background())
	backoff = engine.profilePollBackoffs[key]
	if backoff.Failures != 3 || backoff.NextAttemptAt != now.Add(32*time.Second) {
		t.Fatalf("backoff = %#v, want three failures retrying in 32s", backoff)
	}
	afterThird := scanCalls()
	now = now.Add(20 * time.Second)
	if n, err := engine.PollOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("32s-window PollOnce() = %d, %v; want 0, nil", n, err)
	}
	if got := scanCalls(); got != afterThird {
		t.Fatalf("scan calls = %d, want no retry inside the escalated window (was %d)", got, afterThird)
	}
}
