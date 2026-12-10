package bridge

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func seedSentReplyAttempt(t *testing.T, engine *Engine, itemID string, sentAt time.Time, mutate func(attempt *ActionAttempt)) {
	t.Helper()
	engine.updateItem(itemID, func(item *InboxItem) {
		item.Message.ConversationID = "cid-delivery"
		item.Messages[0].ConversationID = "cid-delivery"
		item.Status = StatusSent
		item.ActionPlan = &ActionPlan{PlanID: "plan-delivery", Actions: []Action{{ActionID: "action-1", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "确认投递"}}}}
		attempt := ActionAttempt{
			PlanID: "plan-delivery", ActionID: "action-1", Type: ActionTypeReply,
			Status: ActionDeliverySent, SentAt: &sentAt,
			RemoteConversationID: "cid-delivery",
			OutboundContentHash:  outboundContentHash("确认投递"),
		}
		if mutate != nil {
			mutate(&attempt)
		}
		item.ActionAttempts = []ActionAttempt{attempt}
	})
}

func TestReconcileUnconfirmedDeliveriesDegradesExpiredSent(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	now := time.Now()
	sentAt := now.Add(-deliveryConfirmationWindow - time.Minute)
	seedSentReplyAttempt(t, engine, itemID, sentAt, nil)

	engine.reconcileUnconfirmedDeliveries(context.Background(), now, []dingconfig.SubscriptionConfig{sub})

	item := engine.store.ItemSnapshot(itemID)
	attempt := item.ActionAttempts[0]
	if attempt.Status != ActionDeliveryUnknown || !attempt.DeliveryUncertain || attempt.Error == "" {
		t.Fatalf("expired attempt not degraded: %#v", attempt)
	}
	if item.Status != StatusFailed || item.Error == "" {
		t.Fatalf("item not surfaced for reconciliation: status=%q error=%q", item.Status, item.Error)
	}
}

func TestReconcileUnconfirmedDeliveriesKeepsInWindowSent(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	now := time.Now()
	sentAt := now.Add(-deliveryConfirmationWindow + time.Minute)
	seedSentReplyAttempt(t, engine, itemID, sentAt, nil)

	engine.reconcileUnconfirmedDeliveries(context.Background(), now, []dingconfig.SubscriptionConfig{sub})

	item := engine.store.ItemSnapshot(itemID)
	if item.ActionAttempts[0].Status != ActionDeliverySent || item.Status != StatusSent {
		t.Fatalf("in-window attempt was degraded: %#v", item.ActionAttempts[0])
	}
}

func TestReconcileUnconfirmedDeliveriesKeepsConfirmedAndRecalled(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	now := time.Now()
	sentAt := now.Add(-deliveryConfirmationWindow - time.Minute)

	seedSentReplyAttempt(t, engine, itemID, sentAt, func(attempt *ActionAttempt) {
		attempt.RemoteMessageID = "remote-confirmed"
	})
	engine.reconcileUnconfirmedDeliveries(context.Background(), now, []dingconfig.SubscriptionConfig{sub})
	if got := engine.store.ItemSnapshot(itemID).ActionAttempts[0]; got.Status != ActionDeliverySent {
		t.Fatalf("confirmed attempt was degraded: %#v", got)
	}

	seedSentReplyAttempt(t, engine, itemID, sentAt, func(attempt *ActionAttempt) {
		attempt.RecallStatus = ActionDeliveryRecalled
	})
	engine.reconcileUnconfirmedDeliveries(context.Background(), now, []dingconfig.SubscriptionConfig{sub})
	if got := engine.store.ItemSnapshot(itemID).ActionAttempts[0]; got.Status != ActionDeliverySent {
		t.Fatalf("recalled attempt was degraded: %#v", got)
	}
}

func TestReconcileUnconfirmedDeliveriesGrandfathersOldAttempts(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	now := time.Now()
	sentAt := now.Add(-deliveryConfirmationLookback - time.Hour)
	seedSentReplyAttempt(t, engine, itemID, sentAt, nil)

	engine.reconcileUnconfirmedDeliveries(context.Background(), now, []dingconfig.SubscriptionConfig{sub})

	if got := engine.store.ItemSnapshot(itemID).ActionAttempts[0]; got.Status != ActionDeliverySent {
		t.Fatalf("grandfathered attempt was degraded: %#v", got)
	}
}

func TestReconcileUnconfirmedDeliveriesRebindsFromStoredHistory(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	now := time.Now()
	sentAt := now.Add(-deliveryConfirmationWindow - time.Minute)
	seedSentReplyAttempt(t, engine, itemID, sentAt, func(attempt *ActionAttempt) {
		attempt.OutboundContentHash = outboundContentHash("晚到的回显")
	})
	echo := platformapi.Message{
		ID: "echo-1", OpenMessageID: "open-echo-1", ConversationID: "cid-delivery",
		Content: "晚到的回显", IsSelf: true, CreateTimeUnixMilli: sentAt.Add(30 * time.Second).UnixMilli(),
	}
	if _, err := engine.store.PersistMessages(sub.ID, []platformapi.Message{echo}, echo.CreateTimeUnixMilli); err != nil {
		t.Fatal(err)
	}

	engine.reconcileUnconfirmedDeliveries(context.Background(), now, []dingconfig.SubscriptionConfig{sub})

	item := engine.store.ItemSnapshot(itemID)
	attempt := item.ActionAttempts[0]
	if attempt.Status != ActionDeliverySent || attempt.RemoteMessageID != "open-echo-1" {
		t.Fatalf("stored-history rebind failed: %#v", attempt)
	}
	if item.Status != StatusSent {
		t.Fatalf("rebind should not change item status: %q", item.Status)
	}
}

func TestSendReplyActionMarksExitZeroRejectionAsFailed(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	dwsBin := filepath.Join(t.TempDir(), "dws")
	script := "#!/bin/sh\necho '{\"success\":false,\"errorMsg\":\"target rejected\"}'\n"
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": dwsBin, "discover_profiles": false})

	item := engine.store.ItemSnapshot(itemID)
	_, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{{
		Ref: "reply", Type: ActionTypeReply, AnchorMessageID: item.Message.ID, Content: "会被业务拒绝的回复",
	}}}, ActionPlanAuthorization{})
	if err == nil {
		t.Fatal("SubmitActionPlan accepted an exit-0 rejected send")
	}

	updated := engine.store.ItemSnapshot(itemID)
	attempt := updated.ActionAttempts[0]
	if attempt.Status != ActionDeliveryFailed {
		t.Fatalf("rejected send attempt = %#v, want definite failed", attempt)
	}
	if updated.Status != StatusFailed {
		t.Fatalf("item status = %q, want failed", updated.Status)
	}
}

func TestReconcileConfirmsDeliveryFromReceipt(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	now := time.Now()
	sentAt := now.Add(-deliveryConfirmationWindow - time.Minute)
	seedSentReplyAttempt(t, engine, itemID, sentAt, func(attempt *ActionAttempt) {
		attempt.RemoteTaskID = "task-receipt-1"
	})
	engine.deliveryReceiptQuerierForTest = func(_ context.Context, _, taskID string) (platformapi.Delivery, error) {
		if taskID != "task-receipt-1" {
			return dingtalkdws.NormalizeDeliveryStatus(dingtalkdws.SendStatusResult{}), errors.New("unexpected task id")
		}
		return dingtalkdws.NormalizeDeliveryStatus(dingtalkdws.SendStatusResult{SendStatus: "SUCCESS", OpenMessageID: "open-receipt-1"}), nil
	}

	engine.reconcileUnconfirmedDeliveries(context.Background(), now, []dingconfig.SubscriptionConfig{sub})

	item := engine.store.ItemSnapshot(itemID)
	attempt := item.ActionAttempts[0]
	if attempt.Status != ActionDeliverySent || attempt.RemoteMessageID != "open-receipt-1" {
		t.Fatalf("receipt confirmation failed to bind: %#v", attempt)
	}
	if item.Status != StatusSent {
		t.Fatalf("receipt confirmation should keep item sent, got %q", item.Status)
	}
}

func TestReconcileDegradesDeliveryOnReceiptFailure(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	now := time.Now()
	sentAt := now.Add(-deliveryConfirmationWindow - time.Minute)
	seedSentReplyAttempt(t, engine, itemID, sentAt, func(attempt *ActionAttempt) {
		attempt.RemoteTaskID = "task-receipt-2"
	})
	engine.deliveryReceiptQuerierForTest = func(_ context.Context, _, _ string) (platformapi.Delivery, error) {
		return dingtalkdws.NormalizeDeliveryStatus(dingtalkdws.SendStatusResult{SendStatus: "FAILED"}), nil
	}

	engine.reconcileUnconfirmedDeliveries(context.Background(), now, []dingconfig.SubscriptionConfig{sub})

	item := engine.store.ItemSnapshot(itemID)
	attempt := item.ActionAttempts[0]
	if attempt.Status != ActionDeliveryFailed || attempt.DeliveryUncertain || attempt.Error == "" {
		t.Fatalf("receipt failure should degrade to definite failed: %#v", attempt)
	}
	if item.Status != StatusFailed || item.Error == "" {
		t.Fatalf("item should surface receipt failure: status=%q error=%q", item.Status, item.Error)
	}
}

func TestReconcileFallsBackToEchoWhenReceiptUnavailable(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	now := time.Now()
	sentAt := now.Add(-deliveryConfirmationWindow - time.Minute)
	seedSentReplyAttempt(t, engine, itemID, sentAt, func(attempt *ActionAttempt) {
		attempt.RemoteTaskID = "task-receipt-3"
		attempt.OutboundContentHash = outboundContentHash("回退回显")
	})
	engine.deliveryReceiptQuerierForTest = func(_ context.Context, _, _ string) (platformapi.Delivery, error) {
		return dingtalkdws.NormalizeDeliveryStatus(dingtalkdws.SendStatusResult{}), errors.New("openTaskId解密失败")
	}
	echo := platformapi.Message{
		ID: "echo-fb", OpenMessageID: "open-echo-fb", ConversationID: "cid-delivery",
		Content: "回退回显", IsSelf: true, CreateTimeUnixMilli: sentAt.Add(30 * time.Second).UnixMilli(),
	}
	if _, err := engine.store.PersistMessages(sub.ID, []platformapi.Message{echo}, echo.CreateTimeUnixMilli); err != nil {
		t.Fatal(err)
	}

	engine.reconcileUnconfirmedDeliveries(context.Background(), now, []dingconfig.SubscriptionConfig{sub})

	attempt := engine.store.ItemSnapshot(itemID).ActionAttempts[0]
	if attempt.Status != ActionDeliverySent || attempt.RemoteMessageID != "open-echo-fb" {
		t.Fatalf("unavailable receipt should fall back to echo rebind: %#v", attempt)
	}
}

func TestReconcileDegradesUnknownWhenReceiptUnavailableAndNoEcho(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	now := time.Now()
	sentAt := now.Add(-deliveryConfirmationWindow - time.Minute)
	seedSentReplyAttempt(t, engine, itemID, sentAt, func(attempt *ActionAttempt) {
		attempt.RemoteTaskID = "task-receipt-4"
	})
	engine.deliveryReceiptQuerierForTest = func(_ context.Context, _, _ string) (platformapi.Delivery, error) {
		return dingtalkdws.NormalizeDeliveryStatus(dingtalkdws.SendStatusResult{}), errors.New("unsupported command")
	}

	engine.reconcileUnconfirmedDeliveries(context.Background(), now, []dingconfig.SubscriptionConfig{sub})

	attempt := engine.store.ItemSnapshot(itemID).ActionAttempts[0]
	if attempt.Status != ActionDeliveryUnknown || !attempt.DeliveryUncertain {
		t.Fatalf("no receipt + no echo should degrade to unknown: %#v", attempt)
	}
}

func TestReconcileTreatsUnrecognizedReceiptStatusAsFallback(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	now := time.Now()
	sentAt := now.Add(-deliveryConfirmationWindow - time.Minute)
	seedSentReplyAttempt(t, engine, itemID, sentAt, func(attempt *ActionAttempt) {
		attempt.RemoteTaskID = "task-receipt-5"
	})
	engine.deliveryReceiptQuerierForTest = func(_ context.Context, _, _ string) (platformapi.Delivery, error) {
		return dingtalkdws.NormalizeDeliveryStatus(dingtalkdws.SendStatusResult{SendStatus: "SOMETHING_NEW"}), nil
	}

	engine.reconcileUnconfirmedDeliveries(context.Background(), now, []dingconfig.SubscriptionConfig{sub})

	attempt := engine.store.ItemSnapshot(itemID).ActionAttempts[0]
	if attempt.Status != ActionDeliveryUnknown || attempt.Status == ActionDeliveryFailed {
		t.Fatalf("unrecognized status must fall back to unknown, not failed: %#v", attempt)
	}
}

func TestReconcileSkipsReceiptWithoutRemoteTaskID(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	now := time.Now()
	sentAt := now.Add(-deliveryConfirmationWindow - time.Minute)
	seedSentReplyAttempt(t, engine, itemID, sentAt, nil) // no RemoteTaskID
	called := false
	engine.deliveryReceiptQuerierForTest = func(_ context.Context, _, _ string) (platformapi.Delivery, error) {
		called = true
		return dingtalkdws.NormalizeDeliveryStatus(dingtalkdws.SendStatusResult{SendStatus: "SUCCESS", OpenMessageID: "should-not-bind"}), nil
	}

	engine.reconcileUnconfirmedDeliveries(context.Background(), now, []dingconfig.SubscriptionConfig{sub})

	if called {
		t.Fatalf("receipt querier must not run for attempts without RemoteTaskID")
	}
	attempt := engine.store.ItemSnapshot(itemID).ActionAttempts[0]
	if attempt.Status != ActionDeliveryUnknown {
		t.Fatalf("no-task attempt should follow existing echo/degrade path: %#v", attempt)
	}
}

// TestPromptReceiptBindingBindsFreshReply covers option A of the echo-completion
// fix. The late confirmation pass only runs after deliveryConfirmationWindow (15m),
// but the echo of our own reply arrives within one or two poll cycles: measured
// 2026-09-17, a reply sent at 22:30:07 was polled back at 22:32:10 while its attempt
// still had RemoteMessageID = None and no receipt query had run, so the echo
// filter's ID-level leg had nothing to match. Binding promptly is what gives that
// leg its evidence in time.
func TestPromptReceiptBindingBindsFreshReply(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	now := time.Now()
	sentAt := now.Add(-30 * time.Second) // fresh: far inside the late-confirmation window
	// The reply text this attempt actually sent. seedSentReplyAttempt hardcodes the
	// plan action's content, and the echo filter's content leg is built from that
	// action text (actionPlanReplyEchoes -> formatOutboundContent), not from the
	// attempt hash - so the real text has to be planted here, or the "the rewrite
	// must not match the fingerprint" precondition below compares two unrelated
	// strings and passes for any pair.
	const sent = "1) 订阅 id：sub_x\n2) 探针：存在"
	seedSentReplyAttempt(t, engine, itemID, sentAt, func(attempt *ActionAttempt) {
		attempt.RemoteTaskID = "task-prompt-1"
		attempt.OutboundContentHash = outboundContentHash(sent)
	})
	engine.updateItem(itemID, func(i *InboxItem) {
		i.ActionPlan.Actions[0].ActionRequest.Content = sent
	})

	queries := 0
	engine.deliveryReceiptQuerierForTest = func(_ context.Context, _, taskID string) (platformapi.Delivery, error) {
		queries++
		if taskID != "task-prompt-1" {
			return dingtalkdws.NormalizeDeliveryStatus(dingtalkdws.SendStatusResult{}), errors.New("unexpected task id")
		}
		return dingtalkdws.NormalizeDeliveryStatus(dingtalkdws.SendStatusResult{SendStatus: "SUCCESS", OpenMessageID: "open-prompt-1"}), nil
	}

	engine.reconcileUnconfirmedDeliveries(context.Background(), now, []dingconfig.SubscriptionConfig{sub})

	item := engine.store.ItemSnapshot(itemID)
	attempt := item.ActionAttempts[0]
	if attempt.RemoteMessageID != "open-prompt-1" {
		t.Fatalf("a 30-second-old sent reply was not bound promptly: %#v", attempt)
	}
	if attempt.Status != ActionDeliverySent {
		t.Fatalf("prompt binding must not change the delivery status, got %q", attempt.Status)
	}
	if queries == 0 {
		t.Fatal("the receipt query was never attempted")
	}

	// And the point of binding: the echo filter now recognises our own reply even
	// though the platform rewrote its text (the shape measured in production).
	delivered := platformapi.Message{
		ID: "open-prompt-1", OpenMessageID: "open-prompt-1", IsSelf: true,
		Content:             "1. 订阅 id：sub_x\n2. 探针：存在  \n来自小数（power by 秦粤）",
		AgentSent:           platformapi.AgentSentYes,
		CreateTimeUnixMilli: sentAt.UnixMilli(),
	}
	filter := engine.outboundEchoFilterFor(sub, dingconfig.EchoGuardWindow, true, dingconfig.RuntimeConfig{})
	if len(filter.contents) == 0 {
		t.Fatal("precondition: the content leg must hold the fingerprint of the reply we sent, otherwise the next two assertions compare nothing")
	}
	if !isOutboundEcho(sent, filter.contents) {
		t.Fatal("precondition: the unrewritten text must match the content fingerprint, otherwise this test says nothing about the rewrite")
	}
	if isOutboundEcho(delivered.Content, filter.contents) {
		t.Fatal("precondition: the rewritten text must not match the content fingerprint, otherwise this asserts nothing about the ID leg")
	}
	if !filter.matches(delivered) {
		t.Fatal("with the id bound, the rewritten echo must be recognised as our own outbound")
	}
	if leg := filter.matchLeg(delivered); leg != outboundEchoLegRemoteID {
		t.Fatalf("matchLeg = %q, want %q: the drop must be attributable to the id leg", leg, outboundEchoLegRemoteID)
	}
}

// TestPromptReceiptBindingStaysBounded pins the cost side: the prompt pass only
// queries attempts that are sent, unbound, carry a task id, and are inside
// promptReceiptBindingWindow. Everything else is left to the late pass, so this
// does not turn into a per-poll query for every historical attempt.
func TestPromptReceiptBindingStaysBounded(t *testing.T) {
	cases := []struct {
		name        string
		sentAt      func(now time.Time) time.Time
		mutate      func(*ActionAttempt)
		wantQueries int
	}{
		{
			name:   "older than the prompt window but younger than confirmation",
			sentAt: func(now time.Time) time.Time { return now.Add(-promptReceiptBindingWindow - time.Minute) },
			mutate: func(a *ActionAttempt) { a.RemoteTaskID = "task-old" },
			// Neither pass acts in this gap: the prompt window has closed and
			// deliveryConfirmationWindow has not expired.
			wantQueries: 0,
		},
		{
			name:        "already bound",
			sentAt:      func(now time.Time) time.Time { return now.Add(-20 * time.Second) },
			mutate:      func(a *ActionAttempt) { a.RemoteTaskID = "task-bound"; a.RemoteMessageID = "open-already" },
			wantQueries: 0,
		},
		{
			name:        "no task id to query with",
			sentAt:      func(now time.Time) time.Time { return now.Add(-20 * time.Second) },
			mutate:      func(a *ActionAttempt) { a.RemoteTaskID = "" },
			wantQueries: 0,
		},
		{
			name:        "fresh and unbound",
			sentAt:      func(now time.Time) time.Time { return now.Add(-20 * time.Second) },
			mutate:      func(a *ActionAttempt) { a.RemoteTaskID = "task-fresh" },
			wantQueries: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
			now := time.Now()
			seedSentReplyAttempt(t, engine, itemID, tc.sentAt(now), tc.mutate)

			queries := 0
			engine.deliveryReceiptQuerierForTest = func(_ context.Context, _, _ string) (platformapi.Delivery, error) {
				queries++
				return dingtalkdws.NormalizeDeliveryStatus(dingtalkdws.SendStatusResult{SendStatus: "SUCCESS", OpenMessageID: "open-x"}), nil
			}
			engine.reconcileUnconfirmedDeliveries(context.Background(), now, []dingconfig.SubscriptionConfig{sub})

			if queries != tc.wantQueries {
				t.Fatalf("receipt queries = %d, want %d", queries, tc.wantQueries)
			}
		})
	}
}
