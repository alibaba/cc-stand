package bridge

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func TestPreRoundOwnerReplyGuardSkipsSession(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)

	engine.store.AppendMessages(sub.ID, []platformapi.Message{{
		ID:                  "owner-pre-round",
		OpenMessageID:       "owner-pre-round",
		Sender:              "我",
		SenderUserID:        "self-uid",
		SenderOpenID:        "self-open",
		Content:             "我自己回了",
		CreateTimeUnixMilli: triggerTs + 1000,
	}})

	ctx := context.Background()
	skipped := engine.skipRoundIfOwnerReplied(ctx, sub, itemID)
	if !skipped {
		t.Fatal("expected pre-round guard to skip, but it did not")
	}

	item := engine.store.Item(itemID)
	if item.Status != StatusIgnored {
		t.Fatalf("item status = %q, want ignored", item.Status)
	}
	if item.Decision == nil || item.Decision.Action != "ignore" {
		t.Fatalf("item decision = %+v, want ignore", item.Decision)
	}
}

func TestPreRoundOwnerReplyGuardDoesNotSkipWhenNoOwnerReply(t *testing.T) {
	engine, sub, itemID, _ := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)

	ctx := context.Background()
	skipped := engine.skipRoundIfOwnerReplied(ctx, sub, itemID)
	if skipped {
		t.Fatal("expected pre-round guard NOT to skip when owner has not replied")
	}

	item := engine.store.Item(itemID)
	if item.Status == StatusIgnored {
		t.Fatal("item should not be ignored when owner has not replied")
	}
}

func TestPreRoundOwnerReplyGuardAllowsExplicitOwnerTrigger(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-uid", OpenID: "self-open", Nick: "我"})
	ts := time.Now().Add(-time.Minute).UnixMilli()
	item := newRoundItem(sub, []platformapi.Message{
		peerMsg("peer-trigger", ts),
		ownerMsg("owner-reply", "我先自己回了一句", ts+1000),
		ownerMsg("owner-trigger", "鱼鱼，继续处理", ts+2000),
	}, nil)
	item.TriggeredMessageIDs = []string{"owner-trigger"}
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	if skipped := engine.skipRoundIfOwnerReplied(context.Background(), sub, item.ID); skipped {
		t.Fatal("explicit owner trigger should reach the proxy instead of being skipped pre-round")
	}
	if got := engine.store.Item(item.ID).Status; got == StatusIgnored {
		t.Fatal("explicit owner trigger should not be marked ignored by the pre-round guard")
	}
}

func TestPreRoundOwnerReplyGuardSkipsWhenOwnerRepliesAfterExplicitTrigger(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-uid", OpenID: "self-open", Nick: "我"})
	ts := time.Now().Add(-time.Minute).UnixMilli()
	item := newRoundItem(sub, []platformapi.Message{
		peerMsg("peer-trigger", ts),
		ownerMsg("owner-trigger", "鱼鱼，继续处理", ts+1000),
		ownerMsg("owner-reply-after-trigger", "我后来自己回复了", ts+2000),
	}, nil)
	item.TriggeredMessageIDs = []string{"owner-trigger"}
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	if skipped := engine.skipRoundIfOwnerReplied(context.Background(), sub, item.ID); !skipped {
		t.Fatal("pre-round guard should skip after a later manual owner reply")
	}
	if got := engine.store.Item(item.ID).Status; got != StatusIgnored {
		t.Fatalf("item status = %q, want %q", got, StatusIgnored)
	}
}

func TestPreRoundOwnerReplyGuardSkipsOnlyDirectChat(t *testing.T) {
	engine, _, _, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)

	groupSub := dingconfig.SubscriptionConfig{
		ID:       "sub-group",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "group", Target: "group-123"},
	}
	trigger := platformapi.Message{
		ID: "group-trigger", OpenMessageID: "group-trigger",
		Sender: "对方", SenderUserID: "peer-uid", SenderOpenID: "peer-open",
		Content: "群消息", CreateTimeUnixMilli: triggerTs,
	}
	item := newRoundItem(groupSub, []platformapi.Message{trigger}, nil)
	_ = engine.store.UpsertItem(item)

	engine.store.AppendMessages(groupSub.ID, []platformapi.Message{{
		ID: "owner-group", OpenMessageID: "owner-group",
		Sender: "我", SenderUserID: "self-uid", SenderOpenID: "self-open",
		Content: "我回了", CreateTimeUnixMilli: triggerTs + 1000,
	}})

	ctx := context.Background()
	skipped := engine.skipRoundIfOwnerReplied(ctx, groupSub, item.ID)
	if skipped {
		t.Fatal("pre-round guard should not skip group chats")
	}
}

func TestPreRoundOwnerReplyGuardRespectsTerminalStatus(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)

	// Mark item as already sent (terminal)
	engine.store.MutateItem(itemID, func(i *InboxItem) {
		i.Status = StatusSent
		i.UpdatedAt = time.Now()
	})

	engine.store.AppendMessages(sub.ID, []platformapi.Message{{
		ID: "owner-late", OpenMessageID: "owner-late",
		Sender: "我", SenderUserID: "self-uid", SenderOpenID: "self-open",
		Content: "迟到的回复", CreateTimeUnixMilli: triggerTs + 1000,
	}})

	ctx := context.Background()
	skipped := engine.skipRoundIfOwnerReplied(ctx, sub, itemID)
	if skipped {
		t.Fatal("pre-round guard should not mutate items already in terminal status")
	}
}

// TestPreRoundOwnerReplyGuardHasIndependentSwitch covers the multi-instance
// deployment reported from the field: the same DingTalk account is consumed by a
// cloud instance that answers within ~2s and a local cc-stand polling every 30s.
// The other instance's reply is a self message, so the pre-round guard used to
// silently disable the local instance for every direct chat, and the only way to
// stop it also removed the send-time anti-double-reply net because both gates
// shared one switch.
func TestPreRoundOwnerReplyGuardHasIndependentSwitch(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)

	off := false
	sub.SkipPreRoundIfOwnerReplied = &off
	engine.cfg.Subscriptions[0].SkipPreRoundIfOwnerReplied = &off

	// A self message from another consumer of the same account, not an echo this
	// instance recorded.
	engine.store.AppendMessages(sub.ID, []platformapi.Message{{
		ID:                  "other-instance-1",
		OpenMessageID:       "other-instance-1",
		Sender:              "我",
		SenderUserID:        "self-uid",
		SenderOpenID:        "self-open",
		Content:             "云端实例已经回了",
		CreateTimeUnixMilli: triggerTs + 1000,
	}})

	if skipped := engine.skipRoundIfOwnerReplied(context.Background(), sub, itemID); skipped {
		t.Fatal("pre-round gate must stay off when skip_pre_round_if_owner_replied=false")
	}
	item := engine.store.Item(itemID)
	if item.Status == StatusIgnored {
		t.Fatalf("item status = %q, want the round to reach the proxy", item.Status)
	}
	if item.Decision != nil {
		t.Fatalf("decision = %+v, want none: the round was not judged by an agent", item.Decision)
	}
	// The send-time gate is untouched: it still reports the self message, so the
	// operator keeps the anti-double-reply net while the round stays visible.
	if !sub.ShouldSkipOwnerReplied() {
		t.Fatal("send-time gate must remain enabled by default")
	}
	if _, replied := engine.ownerRepliedSinceTriggerLocal(sub, item); !replied {
		t.Fatal("send-time detection must still see the self message")
	}
}

// TestPreRoundOwnerReplyGuardInheritsSendTimeSwitch pins the compatibility rule:
// with the new field unset, the pre-round gate follows skip_if_owner_replied
// exactly, so existing configuration keeps its current behavior.
func TestPreRoundOwnerReplyGuardInheritsSendTimeSwitch(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)

	off := false
	sub.SkipIfOwnerReplied = &off

	engine.store.AppendMessages(sub.ID, []platformapi.Message{{
		ID:                  "owner-inherit",
		OpenMessageID:       "owner-inherit",
		Sender:              "我",
		SenderUserID:        "self-uid",
		SenderOpenID:        "self-open",
		Content:             "我自己回了",
		CreateTimeUnixMilli: triggerTs + 1000,
	}})

	if skipped := engine.skipRoundIfOwnerReplied(context.Background(), sub, itemID); skipped {
		t.Fatal("unset skip_pre_round_if_owner_replied must inherit skip_if_owner_replied=false")
	}

	on := true
	sub.SkipPreRoundIfOwnerReplied = &on
	if skipped := engine.skipRoundIfOwnerReplied(context.Background(), sub, itemID); !skipped {
		t.Fatal("explicit skip_pre_round_if_owner_replied=true must override the inherited false")
	}
}

// TestPreRoundOwnerReplyGuardRecordsEvidence makes the ignore self-diagnosable:
// the reasoning must name the self message that fired the guard so an operator
// can tell a human reply from another instance answering first.
func TestPreRoundOwnerReplyGuardRecordsEvidence(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)

	engine.store.AppendMessages(sub.ID, []platformapi.Message{{
		ID:                  "self-evidence-1",
		OpenMessageID:       "open-self-evidence-1",
		Sender:              "我",
		SenderUserID:        "self-uid",
		SenderOpenID:        "self-open",
		Content:             "已经处理",
		CreateTimeUnixMilli: triggerTs + 1000,
	}})

	if skipped := engine.skipRoundIfOwnerReplied(context.Background(), sub, itemID); !skipped {
		t.Fatal("expected pre-round guard to skip")
	}
	item := engine.store.Item(itemID)
	if item.Decision == nil {
		t.Fatal("missing decision")
	}
	reasoning := item.Decision.Reasoning
	if !strings.HasPrefix(reasoning, preRoundSkipReasonBase) {
		t.Fatalf("reasoning = %q, want it to keep the stable prefix %q", reasoning, preRoundSkipReasonBase)
	}
	if !strings.Contains(reasoning, "self-evidence-1") {
		t.Fatalf("reasoning = %q, want the triggering self message id", reasoning)
	}
	// Message content must not leak into the reasoning.
	if strings.Contains(reasoning, "已经处理") {
		t.Fatalf("reasoning = %q, must not carry message content", reasoning)
	}
}

// TestPreRoundOwnerReplyGuardRecordsDirectSendEvidence covers the console
// DirectSend branch, which has no DWS message to cite yet.
func TestPreRoundOwnerReplyGuardRecordsDirectSendEvidence(t *testing.T) {
	engine, sub, itemID, _ := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)

	sentAt := time.Now()
	direct := newRoundItem(sub, nil, nil)
	direct.ID = sub.ID + "-direct-1"
	direct.Direct = true
	direct.SentAt = &sentAt
	direct.Status = StatusSent
	if err := engine.store.UpsertItem(direct); err != nil {
		t.Fatal(err)
	}

	evidence, replied := engine.ownerRepliedSinceTriggerLocal(sub, engine.store.Item(itemID))
	if !replied || !evidence.DirectSend {
		t.Fatalf("replied = %v evidence = %+v, want a direct-send hit", replied, evidence)
	}
	if detail := evidence.String(); !strings.Contains(detail, "控制台直发") {
		t.Fatalf("evidence = %q, want it to name the console direct send", detail)
	}
}

// The accessor's own truth table lives in dingconfig/owner_reply_gate_test.go,
// next to the code it covers. What stays here is the engine-level consequence:
// the pre-round guard must actually honour the inherited switch.
