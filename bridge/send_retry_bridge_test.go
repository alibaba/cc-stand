package bridge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// sendRetryFakeDWSBin scripts a dws that answers profile discovery and fails
// ordinary sends with the given stderr marker.
func sendRetryFakeDWSBin(t *testing.T, callsPath, failureMarker string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
if [ "$1 $2" = "profile list" ]; then
  echo '{"success":true,"primaryProfile":"corp-test","currentProfile":"corp-test","profiles":[{"corpId":"corp-test","status":"active"}]}'
  exit 0
fi
echo %q >&2
exit 1
`, callsPath, failureMarker)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func submitReplyPlan(t *testing.T, engine *Engine, itemID string) (ActionPlanResult, error) {
	t.Helper()
	item := engine.store.ItemSnapshot(itemID)
	return engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions: []ActionRequest{{
			Ref: "reply", Type: ActionTypeReply, AnchorMessageID: item.Message.ID, Content: "收到，稍等",
		}},
	}, ActionPlanAuthorization{})
}

// 瞬态重试耗尽：attempt 落 failed（确定未投递，可显式重试），并带完整重试历史。
func TestTransientSendExhaustionPersistsRetryHistory(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin":            sendRetryFakeDWSBin(t, callsPath, "RATE_LIMIT_ERROR"),
		"send_retry_backoff": "1ms",
	})

	_, err := submitReplyPlan(t, engine, itemID)
	if err == nil {
		t.Fatalf("SubmitActionPlan succeeded despite persistent rate limiting")
	}
	stored := engine.store.ItemSnapshot(itemID)
	if stored.Status != StatusFailed {
		t.Fatalf("item status = %q, want failed", stored.Status)
	}
	attempt := stored.ActionAttempts[0]
	if attempt.Status != ActionDeliveryFailed || attempt.DeliveryUncertain {
		t.Fatalf("attempt = %#v, want definite failed without uncertain flag", attempt)
	}
	if len(attempt.RetryHistory) != 3 {
		t.Fatalf("retry history = %d records, want 3", len(attempt.RetryHistory))
	}
	for index, record := range attempt.RetryHistory {
		if record.Attempt != index+1 || record.Kind != "transient" || !strings.Contains(record.Reason, "RATE_LIMIT_ERROR") {
			t.Fatalf("retry record %d = %#v", index, record)
		}
	}
	if got := existingActionPlanResult(stored).Status; got != "failed" {
		t.Fatalf("existingActionPlanResult = %q, want failed (retryable, not reconcile_required)", got)
	}
	data, readErr := os.ReadFile(callsPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if got := strings.Count(string(data), "chat message send"); got != 3 {
		t.Fatalf("send calls = %d, want bounded 3", got)
	}
}

// 确定业务拒绝：不重试，attempt 直接 failed 且不进 uncertain 对账闸。
func TestDefiniteSendRejectionFailsWithoutRetry(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin":            sendRetryFakeDWSBin(t, callsPath, "NO_PERMISSION: conversation not available"),
		"send_retry_backoff": "1ms",
	})

	_, err := submitReplyPlan(t, engine, itemID)
	if err == nil {
		t.Fatalf("SubmitActionPlan succeeded despite business rejection")
	}
	stored := engine.store.ItemSnapshot(itemID)
	attempt := stored.ActionAttempts[0]
	if attempt.Status != ActionDeliveryFailed || attempt.DeliveryUncertain {
		t.Fatalf("attempt = %#v, want definite failed", attempt)
	}
	if len(attempt.RetryHistory) != 1 {
		t.Fatalf("retry history = %d records, want 1 (no retry for definite failures)", len(attempt.RetryHistory))
	}
	if attempt.RetryHistory[0].Kind != "definite" {
		t.Fatalf("retry record kind = %q, want definite", attempt.RetryHistory[0].Kind)
	}
	data, readErr := os.ReadFile(callsPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if got := strings.Count(string(data), "chat message send"); got != 1 {
		t.Fatalf("send calls = %d, want 1 (definite failures never retry)", got)
	}
}

// 重复 uuid 拒绝：服务端证明原发送已投递，动作收敛为 sent，绝不二次投递。
func TestRepeatedUUIDRejectionClosesReplyAsSent(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	bin := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
if [ "$1 $2" = "profile list" ]; then
  echo '{"success":true,"primaryProfile":"corp-test","currentProfile":"corp-test","profiles":[{"corpId":"corp-test","status":"active"}]}'
  exit 0
fi
echo "sendPersonalMessageByServerPush error: Request is repeated with uuid 'x'." >&2
exit 1
`, callsPath)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin":                bin,
		"send_retry_backoff":     "1ms",
		"send_idempotent_replay": true,
	})

	result, err := submitReplyPlan(t, engine, itemID)
	if err != nil || result.Status != "sent" {
		t.Fatalf("SubmitActionPlan() = %#v, %v; want sent via repeated-uuid proof", result, err)
	}
	stored := engine.store.ItemSnapshot(itemID)
	if stored.Status != StatusSent || stored.ActionAttempts[0].Status != ActionDeliverySent {
		t.Fatalf("item = %#v, want sent", stored)
	}
	data, readErr := os.ReadFile(callsPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if got := strings.Count(string(data), "chat message send"); got != 1 {
		t.Fatalf("send calls = %d, want exactly 1 (repeated uuid is terminal)", got)
	}
}
