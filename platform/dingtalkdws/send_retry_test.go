package dingtalkdws

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
)

func sendRetryFakeDWS(t *testing.T, script string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "dws")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func sendOnce(adapter *Adapter) error {
	source := platformapi.Source{Type: "user", TargetOpenID: "peer-open"}
	_, err := adapter.SendTracked(context.Background(), source, Message{IsSelf: true}, "确认一下", nil, true, "uuid-probe-1")
	return err
}

func countSendCalls(t *testing.T, logPath string) int {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "chat message send")
}

// 瞬态可重试：限流失败一次后重试成功，总共两次调用。
func TestSendTransientRetriedThenSucceeds(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	countPath := filepath.Join(dir, "count")
	bin := sendRetryFakeDWS(t, fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
count=0
if [ -f %q ]; then count=$(cat %q); fi
count=$((count + 1))
printf '%%s' "$count" > %q
if [ "$count" -eq 1 ]; then
  echo '{"error":{"server_error_code":"RATE_LIMIT_ERROR"}}' >&2
  exit 1
fi
echo '{"success":true,"result":{"openTaskId":"task-1"}}'
`, logPath, countPath, countPath, countPath))
	adapter := &Adapter{DWSBin: bin, SendRetryBackoff: time.Millisecond}

	if err := sendOnce(adapter); err != nil {
		t.Fatalf("SendTracked failed after transient retry: %v", err)
	}
	if got := countSendCalls(t, logPath); got != 2 {
		t.Fatalf("send calls = %d, want 2 (one transient retry)", got)
	}
}

// 瞬态重试耗尽：持续限流，3 次尝试后落 SendError(transient)，不越预算。
func TestSendTransientExhaustedFails(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	bin := sendRetryFakeDWS(t, fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
echo 'RATE_LIMIT_ERROR' >&2
exit 1
`, logPath))
	adapter := &Adapter{DWSBin: bin, SendAttempts: 3, SendRetryBackoff: time.Millisecond}

	err := sendOnce(adapter)
	var sendErr *SendError
	if !errors.As(err, &sendErr) || sendErr.Kind != SendFailureTransient {
		t.Fatalf("error = %v, want transient SendError", err)
	}
	if len(sendErr.Attempts) != 3 {
		t.Fatalf("retry history = %d, want 3", len(sendErr.Attempts))
	}
	if got := countSendCalls(t, logPath); got != 3 {
		t.Fatalf("send calls = %d, want bounded 3", got)
	}
}

// 确定不可重试：业务拒绝（权限失效）立即失败，只调用一次。
func TestSendDefiniteBusinessRejectionNotRetried(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	bin := sendRetryFakeDWS(t, fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
echo 'NO_PERMISSION: user is blacklisted' >&2
exit 1
`, logPath))
	adapter := &Adapter{DWSBin: bin, SendAttempts: 3, SendRetryBackoff: time.Millisecond}

	err := sendOnce(adapter)
	var sendErr *SendError
	if !errors.As(err, &sendErr) || sendErr.Kind != SendFailureDefinite {
		t.Fatalf("error = %v, want definite SendError", err)
	}
	if len(sendErr.Attempts) != 1 {
		t.Fatalf("retry history = %d, want 1 (no retry)", len(sendErr.Attempts))
	}
	if got := countSendCalls(t, logPath); got != 1 {
		t.Fatalf("send calls = %d, want 1 (definite failures never retry)", got)
	}
}

// 结果不明 + 显式关闭幂等重放：超时后只调用一次，落 unknown 分类。
func TestSendUncertainTimeoutNotRetriedWhenReplayDisabled(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	bin := sendRetryFakeDWS(t, fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
if [ "$1 $2" = "profile list" ]; then
  echo '{"success":true,"primaryProfile":"corp-test","currentProfile":"corp-test","profiles":[{"corpId":"corp-test","status":"active"}]}'
  exit 0
fi
sleep 8
`, logPath))
	adapter := New(map[string]any{
		"dws_bin":                bin,
		"discover_profiles":      false,
		"send_retry_backoff":     "1ms",
		"send_idempotent_replay": false,
	})

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	source := platformapi.Source{Type: "user", TargetOpenID: "peer-open"}
	_, err := adapter.SendTracked(ctx, source, Message{IsSelf: true}, "确认一下", nil, true, "uuid-probe-1")
	var sendErr *SendError
	if !errors.As(err, &sendErr) || sendErr.Kind != SendFailureUnknown {
		t.Fatalf("error = %v, want unknown SendError", err)
	}
	if got := countSendCalls(t, logPath); got > 1 {
		t.Fatalf("send calls = %d, want at most 1 (uncertain result must not replay when disabled)", got)
	}
}

func TestDeliverExpiredDeadlineWithTransientMarkerUUIDStaysUnknown(t *testing.T) {
	bin := sendRetryFakeDWS(t, "#!/bin/sh\nexit 1\n")
	adapter := &Adapter{DWSBin: bin, SendAttempts: 1}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	result, err := adapter.Deliver(ctx, platformapi.Outbound{
		Source:      platformapi.Source{Type: "user", TargetOpenID: "peer-open"},
		Text:        "超时分类测试",
		OperationID: "00000000-0000-0000-0000-000000000503",
	})
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("context error = %v, want deadline exceeded", ctx.Err())
	}
	var sendErr *SendError
	if !errors.As(err, &sendErr) || sendErr.Kind != SendFailureUnknown {
		t.Fatalf("delivery error = %v, want unknown SendError", err)
	}
	if result.State != "" || !platformapi.IsUnknownMutation(err) {
		t.Fatalf("delivery = %#v, error = %v, want unknown rather than rejected", result, err)
	}
	if len(sendErr.Attempts) != 1 {
		t.Fatalf("retry history = %d, want 1 (expired deadline must not retry)", len(sendErr.Attempts))
	}
}

// 结果不明 + 默认幂等重放（未配置即开启）：超时后凭同一 uuid 重放成功，共两次调用。
func TestSendUncertainReplayedByDefault(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	countPath := filepath.Join(dir, "count")
	bin := sendRetryFakeDWS(t, fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
if [ "$1 $2" = "profile list" ]; then
  echo '{"success":true,"primaryProfile":"corp-test","currentProfile":"corp-test","profiles":[{"corpId":"corp-test","status":"active"}]}'
  exit 0
fi
count=0
if [ -f %q ]; then count=$(cat %q); fi
count=$((count + 1))
printf '%%s' "$count" > %q
if [ "$count" -eq 1 ]; then
  sleep 3
  exit 1
fi
echo '{"success":true,"result":{"openTaskId":"task-1"}}'
`, logPath, countPath, countPath, countPath))
	adapter := New(map[string]any{
		"dws_bin":            bin,
		"discover_profiles":  false,
		"send_retry_backoff": "1ms",
	})

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	source := platformapi.Source{Type: "user", TargetOpenID: "peer-open"}
	if _, err := adapter.SendTracked(ctx, source, Message{IsSelf: true}, "确认一下", nil, true, "uuid-probe-1"); err != nil {
		t.Fatalf("SendTracked failed after idempotent replay: %v", err)
	}
	if got := countSendCalls(t, logPath); got != 2 {
		t.Fatalf("send calls = %d, want 2 (one uuid-safe replay)", got)
	}
}

// 重复 uuid 拒绝：服务端证明原发送已投递，返回 RepeatedUUIDRejection 且不重试。
func TestSendRepeatedUUIDRejectionProvesDelivery(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	bin := sendRetryFakeDWS(t, fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
echo "sendPersonalMessageByServerPush error: Request is repeated with uuid 'uuid-probe-1'." >&2
exit 1
`, logPath))
	adapter := &Adapter{DWSBin: bin, SendAttempts: 3, SendRetryBackoff: time.Millisecond, SendIdempotentReplay: true}

	err := sendOnce(adapter)
	var repeated *RepeatedUUIDRejection
	if !errors.As(err, &repeated) {
		t.Fatalf("error = %v, want RepeatedUUIDRejection", err)
	}
	if got := countSendCalls(t, logPath); got != 1 {
		t.Fatalf("send calls = %d, want 1 (repeated uuid is terminal proof of delivery)", got)
	}
}

// 退避时序：基础间隔按 4 倍递增（30ms -> 120ms），总耗时有下界。
func TestSendBackoffTimingSchedule(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	bin := sendRetryFakeDWS(t, fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
echo 'RATE_LIMIT_ERROR' >&2
exit 1
`, logPath))
	adapter := &Adapter{DWSBin: bin, SendAttempts: 3, SendRetryBackoff: 30 * time.Millisecond}

	start := time.Now()
	err := sendOnce(adapter)
	elapsed := time.Since(start)
	var sendErr *SendError
	if !errors.As(err, &sendErr) {
		t.Fatalf("error = %v, want SendError", err)
	}
	if elapsed < 150*time.Millisecond {
		t.Fatalf("elapsed = %v, want at least 30ms+120ms backoff", elapsed)
	}
	wantDelays := []int64{30, 120}
	for index, record := range sendErr.Attempts[:2] {
		if record.DelayMS != wantDelays[index] {
			t.Fatalf("attempt %d delay = %dms, want %dms", record.Attempt, record.DelayMS, wantDelays[index])
		}
	}
	if sendErr.Attempts[2].DelayMS != 0 {
		t.Fatalf("final attempt delay = %dms, want 0", sendErr.Attempts[2].DelayMS)
	}
}

func TestClassifySendFailure(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		err  error
		want SendFailureKind
	}{
		{"rate limit", errors.New("dws chat message send failed: RATE_LIMIT_ERROR"), SendFailureTransient},
		{"connection refused", errors.New("dial tcp: connection refused"), SendFailureTransient},
		{"server busy 503", errors.New("server returned 503 service unavailable"), SendFailureTransient},
		{"permission", errors.New("NO_PERMISSION: not allowed"), SendFailureDefinite},
		{"auth denied", errors.New("AUTH_PERMISSION_DENIED"), SendFailureDefinite},
		{"missing scope", errors.New("MISSING_SCOPE for chat.send"), SendFailureDefinite},
		{"repeated uuid", errors.New("Request is repeated with uuid 'abc'"), SendFailureRepeatedUUID},
		{"deadline", errors.New("context deadline exceeded"), SendFailureUnknown},
		{"raw deadline", context.DeadlineExceeded, SendFailureUnknown},
		{"wrapped deadline with uuid marker", fmt.Errorf("dws send --uuid synthetic503: %w", context.DeadlineExceeded), SendFailureUnknown},
		{"killed", errors.New("signal: killed"), SendFailureUnknown},
		{"opaque", errors.New("some unknown failure"), SendFailureUnknown},
	}
	for _, tc := range cases {
		if got := classifySendFailure(ctx, tc.err); got != tc.want {
			t.Fatalf("%s: classify = %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := classifySendFailure(ctx, errors.New("boom")); got != SendFailureUnknown {
		t.Fatalf("plain error classify = %q, want unknown", got)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if got := classifySendFailure(canceled, errors.New("boom")); got != SendFailureUnknown {
		t.Fatalf("canceled ctx classify = %q, want unknown", got)
	}
	expired, cancelDeadline := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancelDeadline()
	commandErr := dwsCommandError([]string{"chat", "message", "send", "--uuid", "00000000-0000-0000-0000-000000000503"}, nil, errors.New("signal: killed"))
	if got := classifySendFailure(expired, commandErr); got != SendFailureUnknown {
		t.Fatalf("expired ctx with UUID 503 classify = %q, want unknown", got)
	}
}
