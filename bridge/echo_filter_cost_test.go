package bridge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// TestOutboundEchoFilterForScansTheInboxOnce pins the cost side of the filter: both
// legs come from ONE inbox list read. Each ListInboxForSubscriptionFor call takes the
// store write lock and copies plus sorts every resident round of the subscription,
// and outboundEchoFilterFor runs per poll tick per subscription on the two ingestion
// paths — so the second scan the id leg used to add was a per-tick cost, not a
// one-off. The controls keep the merged scan honest: dropping a leg to reach one
// read would fail the leg assertions below.
func TestOutboundEchoFilterForScansTheInboxOnce(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
	// A fraction of the window rather than "2 minutes": this reply has to be INSIDE the
	// content window for the leg assertions below to have a subject. A hardcoded offset
	// fails loudly when the window shrinks past it (measured: at a 2m window this test
	// reported "the content leg is empty after the merged scan"), which is the good
	// failure mode — deriving it keeps the premise true instead of relying on the alarm.
	sentAt := time.Now().Add(-dingconfig.EchoGuardWindow / 5)
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Status = StatusSent
		i.SentAt = &sentAt
		i.ActionPlan = &ActionPlan{PlanID: "plan-echo", Actions: []Action{{
			ActionID:      "action-echo",
			ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "1) 原始正文"},
		}}}
		i.ActionAttempts = []ActionAttempt{{
			PlanID: "plan-echo", ActionID: "action-echo", Type: ActionTypeReply,
			Status: ActionDeliverySent, SentAt: &sentAt, StartedAt: &sentAt,
			RemoteConversationID: duplicateTestConversation, RemoteMessageID: "remote-echo-1",
		}}
	})

	guardReads := func() int64 {
		return engine.store.ResidencyStats().ReadsByPurpose[InboxReadPurposeGuard]
	}
	reads := func(fn func()) int64 {
		before := guardReads()
		fn()
		return guardReads() - before
	}

	var filter outboundEchoFilter
	got := reads(func() {
		filter = engine.outboundEchoFilterFor(sub, dingconfig.EchoGuardWindow, true, engine.runtimeConfigSnapshot())
	})
	if got != 1 {
		t.Fatalf("outboundEchoFilterFor performed %d guard-purpose inbox list reads, want exactly 1", got)
	}
	if len(filter.contents) == 0 {
		t.Fatal("the content leg is empty after the merged scan; the single read must still feed it")
	}
	if _, ok := filter.remoteIDs["remote-echo-1"]; !ok {
		t.Fatalf("the id leg lost remote-echo-1: %v", filter.remoteIDs)
	}

	// Controls: the single-leg entry points are one read each, so the assertion
	// above is about the merge and not about reads being free.
	if n := reads(func() {
		engine.outboundEchoes(sub, dingconfig.EchoGuardWindow, true, engine.runtimeConfigSnapshot())
	}); n != 1 {
		t.Fatalf("outboundEchoes performed %d reads, want 1", n)
	}
	if n := reads(func() {
		engine.subscriptionOutboundMessageIDs(sub.ID)
	}); n != 1 {
		t.Fatalf("subscriptionOutboundMessageIDs performed %d reads, want 1", n)
	}
}

// TestOutboundEchoFilterNamesTheLegThatMatched covers the evidence label the drop
// logs carry. A suppressed message never reaches the store, so "which leg fired" is
// the only thing that tells an operator an exact id of ours matched (always ours)
// from a content fingerprint match (the platform rewrites outbound text, so this one
// is the fallible leg).
func TestOutboundEchoFilterNamesTheLegThatMatched(t *testing.T) {
	filter := outboundEchoFilter{
		contents:  []string{normalizeContent("1) 原始正文")},
		remoteIDs: map[string]struct{}{"remote-echo-1": {}},
	}
	cases := []struct {
		name string
		msg  platformapi.Message
		want outboundEchoLeg
	}{
		{"id match", platformapi.Message{ID: "remote-echo-1", Content: "无关正文"}, outboundEchoLegRemoteID},
		{"open id match", platformapi.Message{OpenMessageID: "remote-echo-1"}, outboundEchoLegRemoteID},
		{"content match", platformapi.Message{ID: "other", Content: "1) 原始正文"}, outboundEchoLegContent},
		// Both legs fire: the exact evidence must win, otherwise the log understates
		// how sure the drop was.
		{"id wins over content", platformapi.Message{ID: "remote-echo-1", Content: "1) 原始正文"}, outboundEchoLegRemoteID},
		{"no match", platformapi.Message{ID: "other", Content: "别人的消息"}, outboundEchoLegNone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if leg := filter.matchLeg(tc.msg); leg != tc.want {
				t.Fatalf("matchLeg = %q, want %q", leg, tc.want)
			}
			if got, want := filter.matches(tc.msg), tc.want != outboundEchoLegNone; got != want {
				t.Fatalf("matches = %v, want %v (matches must stay the boolean cast of matchLeg)", got, want)
			}
		})
	}
	if string(outboundEchoLegRemoteID) == "" || string(outboundEchoLegContent) == "" {
		t.Fatal("every named leg must have a non-empty log value")
	}
}

// TestSyncMessagesDropsEchoOnIDEvidenceAlone is the call-site test the id leg never
// had. The state is not an edge case: the content leg is bounded by the 10-minute
// window while the id leg is bounded only by residency, so "contents empty, ids
// non-empty" is the normal state once the last outbound is older than the window —
// and it is exactly the state in which the `!echoFilter.empty()` guard is the only
// thing keeping syncMessages from letting our own reply through. Block coverage of
// that guard was 0 before this test.
func TestSyncMessagesDropsEchoOnIDEvidenceAlone(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	now := time.Now()
	const echoID = "remote-echo-1"
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  *"chat message list"*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":%q,"openConversationId":"cid-sync","content":"1. 平台改写过的正文（来自小数）","timestamp":%d}]}}'
    ;;
  *) echo '{"success":true,"result":[]}' ;;
esac
`, echoID, now.UnixMilli())
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := dingconfig.SubscriptionConfig{
		ID: "sync-sub", Platform: "dingtalkdws", TriggerScope: "none",
		Source: dingconfig.SourceConfig{Type: "user", Target: "peer", ConversationID: "cid-sync"},
	}
	engine, store := newConversationScanTestEngine(t, bin, sub)

	// Our own reply, sent just beyond the production window with the platform's message
	// id bound: outside the content window, so only the id leg can recognise the echo.
	// Both the offset and the window below derive from dingconfig.EchoGuardWindow —
	// hardcoding either insulates this test from the value production actually uses.
	sentAt := beyondEchoGuardWindow(now)
	seed := newRoundItem(sub, nil, nil)
	seed.ID = sub.ID + "-rdl-echo"
	seed.Status = StatusSent
	seed.SentAt = &sentAt
	seed.ActionPlan = &ActionPlan{PlanID: "plan-echo", Actions: []Action{{
		ActionID: "action-echo", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "1) 原始正文"},
	}}}
	seed.ActionAttempts = []ActionAttempt{{
		PlanID: "plan-echo", ActionID: "action-echo", Type: ActionTypeReply,
		Status: ActionDeliverySent, SentAt: &sentAt, StartedAt: &sentAt,
		RemoteConversationID: "cid-sync", RemoteMessageID: echoID,
	}}
	if err := store.UpsertItem(seed); err != nil {
		t.Fatal(err)
	}

	filter := engine.outboundEchoFilterFor(sub, dingconfig.EchoGuardWindow, true, engine.runtimeConfigSnapshot())
	if len(filter.contents) != 0 {
		t.Fatalf("precondition: the content leg must be empty (sent %s ago, window %s), got %v",
			time.Since(sentAt).Round(time.Second), dingconfig.EchoGuardWindow, filter.contents)
	}
	if len(filter.remoteIDs) != 1 {
		t.Fatalf("precondition: the id leg must hold the bound remote id, got %v", filter.remoteIDs)
	}
	if filter.empty() {
		t.Fatal("precondition: the filter must not report empty while the id leg has evidence")
	}

	count, err := engine.syncMessages(context.Background(), engine.Config().Subscriptions[0], engine.dwsAdapterFor("dingtalkdws"), now, downloadOpts{})
	if err != nil {
		t.Fatalf("syncMessages: %v", err)
	}
	if count != 0 {
		t.Fatalf("syncMessages appended %d message(s); an echo recognised by id evidence alone must not enter the store", count)
	}
	if store.Seen(sub.ID, echoID) {
		t.Fatal("the echoed message was persisted; the id leg did not reach this call site")
	}
	if items := store.ListInboxForSubscriptionFor(sub.ID, InboxReadPurposePoint); len(items) != 1 {
		t.Fatalf("inbox holds %d rounds, want only the seeded one (the echo must not create a round)", len(items))
	}
}
