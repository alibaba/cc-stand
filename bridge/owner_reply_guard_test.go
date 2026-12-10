package bridge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// helper: 构造一个带明确时间戳的单聊触发轮次，并设置账号本人身份。
func newOwnerReplyTestEngine(t *testing.T, policy string) (*Engine, dingconfig.SubscriptionConfig, string, int64) {
	t.Helper()
	engine, sub, _ := newInternalTestEngine(t, policy)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-uid", OpenID: "self-open", Nick: "我"})

	triggerTs := time.Now().Add(-time.Minute).UnixMilli()
	trigger := platformapi.Message{
		ID:                  "trigger-1",
		OpenMessageID:       "trigger-1",
		Sender:              "对方",
		SenderUserID:        "peer-uid",
		SenderOpenID:        "peer-open",
		Content:             "在吗",
		CreateTimeUnixMilli: triggerTs,
	}
	item := newRoundItem(sub, []platformapi.Message{trigger}, nil)
	item.TriggeredMessageIDs = []string{trigger.ID}
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	return engine, sub, item.ID, triggerTs
}

func TestOwnerReplyGuardSkipsAutoSendWhenOwnerReplied(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)

	// 本人在触发消息之后手动回复。
	engine.store.AppendMessages(sub.ID, []platformapi.Message{{
		ID:                  "owner-1",
		OpenMessageID:       "owner-1",
		Sender:              "我",
		SenderUserID:        "self-uid",
		SenderOpenID:        "self-open",
		Content:             "我自己回了",
		CreateTimeUnixMilli: triggerTs + 1000,
	}})

	status, err := engine.InternalReply(context.Background(), itemID, "AI 拟回复", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "skipped_owner_replied" {
		t.Fatalf("status = %q, want skipped_owner_replied", status)
	}
	item := engine.store.Item(itemID)
	if item.Status != StatusIgnored {
		t.Fatalf("item status = %q, want %q", item.Status, StatusIgnored)
	}
	if item.SentAt != nil {
		t.Fatal("item should not be marked sent")
	}
	if item.ReplyDraft != "AI 拟回复" {
		t.Fatalf("ReplyDraft = %q, want retained AI draft", item.ReplyDraft)
	}
}

func TestOwnerReplyGuardSendsWhenNoOwnerReply(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"discover_profiles": false,
		"dws_bin": fakeDWSBin(t),
	})

	// 只有对方在触发消息之后又发了一条，本人没有手动回复。
	engine.store.AppendMessages(sub.ID, []platformapi.Message{{
		ID:                  "peer-2",
		OpenMessageID:       "peer-2",
		Sender:              "对方",
		SenderUserID:        "peer-uid",
		SenderOpenID:        "peer-open",
		Content:             "还在吗",
		CreateTimeUnixMilli: triggerTs + 1000,
	}})

	status, err := engine.InternalReply(context.Background(), itemID, "AI 回复", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("status = %q, want sent", status)
	}
	if item := engine.store.Item(itemID); item.Status != StatusSent {
		t.Fatalf("item status = %q, want %q", item.Status, StatusSent)
	}
}

func TestOwnerReplyGuardAllowsExplicitOwnerTrigger(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-uid", OpenID: "self-open", Nick: "我"})
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"discover_profiles": false,
		"dws_bin":           fakeDWSBin(t),
	})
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

	status, err := engine.InternalReply(context.Background(), item.ID, "Proxy 自主决定的回复", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("status = %q, want sent for an explicit owner-triggered round", status)
	}
}

func TestOwnerReplyGuardSkipsWhenOwnerRepliesAfterExplicitTrigger(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-uid", OpenID: "self-open", Nick: "我"})
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"discover_profiles": false,
		"dws_bin":           fakeDWSBin(t),
	})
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

	status, err := engine.InternalReply(context.Background(), item.ID, "AI 拟回复", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "skipped_owner_replied" {
		t.Fatalf("status = %q, want skipped_owner_replied after a later manual owner reply", status)
	}
	if got := engine.store.Item(item.ID).Status; got != StatusIgnored {
		t.Fatalf("item status = %q, want %q", got, StatusIgnored)
	}
}

func TestOwnerReplyGuardIgnoresOwnEcho(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	engine.cfg.Runtime.ReplyDisclaimer = false // 隔离回显匹配：不附加声明后缀
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"discover_profiles": false,
		"dws_bin": fakeDWSBin(t),
	})

	// 模拟 cc-stand 自己之前发出的一条回复（已 StatusSent），会被 DWS 拉回成本人消息。
	sentAt := time.UnixMilli(triggerTs + 500)
	prev := newRoundItem(sub, []platformapi.Message{{ID: "prev-trigger", CreateTimeUnixMilli: triggerTs - 5000}}, nil)
	prev.Status = StatusSent
	prev.SentAt = &sentAt
	prev.ReplyDraft = "这是 cc-stand 自己发的回复"
	prev.Direct = false // cc-stand 自己的 AI 回复是普通轮次(Direct=false),非用户直发
	if err := engine.store.UpsertItem(prev); err != nil {
		t.Fatal(err)
	}
	engine.store.AppendMessages(sub.ID, []platformapi.Message{{
		ID:                  "echo-1",
		OpenMessageID:       "echo-1",
		Sender:              "我",
		SenderUserID:        "self-uid",
		SenderOpenID:        "self-open",
		Content:             "这是 cc-stand 自己发的回复",
		CreateTimeUnixMilli: triggerTs + 1000,
	}})

	status, err := engine.InternalReply(context.Background(), itemID, "AI 新回复", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("status = %q, want sent (own echo must not count as owner reply)", status)
	}
}

func TestOwnerReplyGuardDisabledSends(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	disabled := false
	engine.cfg.Subscriptions[0].SkipIfOwnerReplied = &disabled
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"discover_profiles": false,
		"dws_bin": fakeDWSBin(t),
	})

	engine.store.AppendMessages(sub.ID, []platformapi.Message{{
		ID:                  "owner-1",
		OpenMessageID:       "owner-1",
		Sender:              "我",
		SenderUserID:        "self-uid",
		SenderOpenID:        "self-open",
		Content:             "我自己回了",
		CreateTimeUnixMilli: triggerTs + 1000,
	}})

	status, err := engine.InternalReply(context.Background(), itemID, "AI 回复", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("status = %q, want sent when guard disabled", status)
	}
}

func TestShouldSkipOwnerRepliedDefault(t *testing.T) {
	var sub dingconfig.SubscriptionConfig
	if !sub.ShouldSkipOwnerReplied() {
		t.Fatal("nil SkipIfOwnerReplied should default to true")
	}
	off := false
	sub.SkipIfOwnerReplied = &off
	if sub.ShouldSkipOwnerReplied() {
		t.Fatal("explicit false should disable")
	}
}

// fakeDWSBinFailingListDirect fails the guard's list-direct poll but lets
// message send succeed, to exercise the fail-open path.
func fakeDWSBinFailingListDirect(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dws")
	script := `#!/bin/sh
case "$*" in
  *"list-direct"*) echo "list-direct boom" >&2; exit 1 ;;
  *) echo '{"errorCode":0,"errorMessage":"ok","success":true,"result":{}}' ;;
esac
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// fakeDWSBinBlockingListDirect blocks list-direct for sleepSecs (simulating a
// hung DWS), and lets send succeed. Used to exercise the guard's poll timeout
// and the concurrent-terminal race without a production test hook.
func fakeDWSBinBlockingListDirect(t *testing.T, sleepSecs int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  *"list-direct"*) sleep %d; echo '{"success":true,"result":{"messages":[]}}' ;;
  *) echo '{"errorCode":0,"errorMessage":"ok","success":true,"result":{}}' ;;
esac
`, sleepSecs)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// directRoundItem builds a single-chat round item with explicit messages and
// upserts it, returning the item id.
func directRoundItem(t *testing.T, engine *Engine, sub dingconfig.SubscriptionConfig, msgs []platformapi.Message) string {
	t.Helper()
	item := newRoundItem(sub, msgs, nil)
	item.Direct = false
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	return item.ID
}

func peerMsg(id string, ts int64) platformapi.Message {
	return platformapi.Message{ID: id, OpenMessageID: id, Sender: "对方", SenderUserID: "peer-uid", SenderOpenID: "peer-open", Content: "在吗", CreateTimeUnixMilli: ts}
}

func ownerMsg(id, content string, ts int64) platformapi.Message {
	return platformapi.Message{ID: id, OpenMessageID: id, Sender: "我", SenderUserID: "self-uid", SenderOpenID: "self-open", Content: content, CreateTimeUnixMilli: ts}
}

// fakeDWSBinReturningDirectMessage returns a single-chat (list-direct) style
// payload (result.messages) so pollUser parses the message for a user source.
// The shared fakeDWSBinReturningMessage is group-style (conversationMessagesList)
// and only fits group polls. Profile discovery is disabled by the caller.
func fakeDWSBinReturningDirectMessage(t *testing.T, msg platformapi.Message) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dws")
	body := fmt.Sprintf(`{"success":true,"result":{"messages":[{"openMessageId":%q,"sender":%q,"senderUserId":%q,"senderOpenDingTalkId":%q,"content":%q,"createTime":%q,"timestamp":%d}]}}`,
		msg.ID, msg.Sender, msg.SenderUserID, msg.SenderOpenID, msg.Content, msg.CreateTime, msg.CreateTimeUnixMilli)
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  *"list-direct"*) cat <<'JSON'
%s
JSON
  ;;
  *) echo '{"success":true,"result":{}}' ;;
esac
`, body)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// P2-6: owner reply visible only via a fresh DWS list-direct poll (local
// repository has not synced it yet) must still be detected.
func TestOwnerReplyGuardDWSOnlyHitSkips(t *testing.T) {
	engine, _, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"discover_profiles": false,
		"dws_bin": fakeDWSBinReturningDirectMessage(t, ownerMsg("owner-dws-1", "我自己回了", triggerTs+1000)),
	})
	status, err := engine.InternalReply(context.Background(), itemID, "AI 回复", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "skipped_owner_replied" {
		t.Fatalf("status = %q, want skipped_owner_replied (DWS-only owner reply)", status)
	}
	if got := engine.store.Item(itemID).Status; got != StatusIgnored {
		t.Fatalf("status = %q, want ignored", got)
	}
}

// P2-6: a failed poll must not block the send (fail-open). Local repo and poll
// both surface no owner reply, so this proves a poll error is not treated as a
// hit and does not error/block; the "owner replied but only the failed poll
// could have seen it" case is inherently non-constructible in a unit test.
func TestOwnerReplyGuardPollFailureFailOpen(t *testing.T) {
	engine, sub, itemID, _ := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	_ = sub
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"discover_profiles": false,
		"dws_bin": fakeDWSBinFailingListDirect(t),
	})
	status, err := engine.InternalReply(context.Background(), itemID, "AI 回复", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("status = %q, want sent (poll failure must fail open)", status)
	}
}

// P1-1: owner reply pulled into the same aggregation round (so max time is the
// owner message itself) must still be detected.
func TestOwnerReplyGuardSameRoundOwnerReply(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-uid", OpenID: "self-open", Nick: "我"})
	ts := time.Now().Add(-time.Minute).UnixMilli()
	itemID := directRoundItem(t, engine, sub, []platformapi.Message{
		peerMsg("peer-1", ts),
		ownerMsg("owner-1", "我自己回了", ts+2000),
	})
	status, err := engine.InternalReply(context.Background(), itemID, "AI 回复", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "skipped_owner_replied" {
		t.Fatalf("status = %q, want skipped_owner_replied (same-round owner reply)", status)
	}
}

// P1-1: owner reply sharing the trigger's exact timestamp must be detected
// (strict > would miss it).
func TestOwnerReplyGuardSameTimestampOwnerReply(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-uid", OpenID: "self-open", Nick: "我"})
	ts := time.Now().Add(-time.Minute).UnixMilli()
	itemID := directRoundItem(t, engine, sub, []platformapi.Message{
		peerMsg("peer-1", ts),
		ownerMsg("owner-1", "同毫秒回复", ts),
	})
	status, err := engine.InternalReply(context.Background(), itemID, "AI 回复", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "skipped_owner_replied" {
		t.Fatalf("status = %q, want skipped_owner_replied (same-timestamp owner reply)", status)
	}
}

// P1-2: an item that was sent then continued into execute (StatusProcessing/
// Superseded, but SentAt set) must still count as an outbound echo, so its
// echo is not mistaken for a manual owner reply.
func TestOwnerReplyGuardSentThenExecuteEchoNotOwnerReply(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	engine.cfg.Runtime.ReplyDisclaimer = false // 隔离回显匹配：不附加声明后缀
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"discover_profiles": false, "dws_bin": fakeDWSBin(t)})

	sentAt := time.UnixMilli(triggerTs + 200)
	prev := newRoundItem(sub, []platformapi.Message{{ID: "prev", CreateTimeUnixMilli: triggerTs - 5000}}, nil)
	prev.Status = StatusProcessing // sent, then went back to processing via execute
	prev.SentAt = &sentAt
	prev.ReplyDraft = "这条是我发过的回复"
	prev.Direct = false // AI 轮次(Direct=false),非用户直发
	if err := engine.store.UpsertItem(prev); err != nil {
		t.Fatal(err)
	}
	engine.store.AppendMessages(sub.ID, []platformapi.Message{ownerMsg("echo-1", "这条是我发过的回复", triggerTs+1000)})

	status, err := engine.InternalReply(context.Background(), itemID, "AI 新回复", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("status = %q, want sent (sent-then-execute echo must not count as owner reply)", status)
	}
}

// P1-3: a full reply_mode intermediate message (recorded via recordOutboundEcho,
// not written to ReplyDraft/SentAt) must be recognized as an echo.
func TestOwnerReplyGuardIntermediateEchoNotOwnerReply(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"discover_profiles": false, "dws_bin": fakeDWSBin(t)})

	engine.recordOutboundEcho(sub.ID, "让我想想…")
	engine.store.AppendMessages(sub.ID, []platformapi.Message{ownerMsg("mid-1", "让我想想…", triggerTs+1000)})

	status, err := engine.InternalReply(context.Background(), itemID, "AI 回复", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("status = %q, want sent (intermediate echo must not count as owner reply)", status)
	}
}

// P1-4: after a skip the round is terminal; a repeat reply is idempotent.
func TestOwnerReplyGuardSkipIsIdempotent(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	engine.store.AppendMessages(sub.ID, []platformapi.Message{ownerMsg("owner-1", "我自己回了", triggerTs+1000)})

	if status, err := engine.InternalReply(context.Background(), itemID, "AI 回复", false, nil); err != nil || status != "skipped_owner_replied" {
		t.Fatalf("first reply status=%q err=%v, want skipped_owner_replied", status, err)
	}
	status, err := engine.InternalReply(context.Background(), itemID, "AI 回复二", false, nil)
	if err != nil {
		t.Fatalf("second InternalReply failed: %v", err)
	}
	if status != "already_ignored" {
		t.Fatalf("status = %q, want already_ignored", status)
	}
	_ = sub
}

// P1-4: if a human action pushes the item to a terminal state during the
// guard's DWS poll, the guard must not commit its skip or misreport status.
// Uses a blocking fake DWS (real timing) + a concurrent Ignore landing while the
// poll is in flight — no production test hook needed.
func TestOwnerReplyGuardConcurrentTerminalYieldsToHuman(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	// Owner reply present locally so the guard would decide to skip; the poll
	// blocks ~1s, opening a window for a concurrent human Ignore.
	engine.store.AppendMessages(sub.ID, []platformapi.Message{ownerMsg("owner-1", "我自己回了", triggerTs+1000)})
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"discover_profiles": false,
		"dws_bin": fakeDWSBinBlockingListDirect(t, 1),
	})

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		time.Sleep(300 * time.Millisecond) // land while the 1s poll is in flight
		_, _ = engine.store.MutateItem(itemID, func(i *InboxItem) { i.Status = StatusIgnored })
	}()

	status, err := engine.InternalReply(context.Background(), itemID, "AI 回复", false, nil)
	wg.Wait()
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "already_ignored" {
		t.Fatalf("status = %q, want already_ignored (guard must yield to concurrent human action)", status)
	}
}

// P2: verify the guard's DWS poll honors ownerReplyGuardPollTimeout — a hung
// list-direct must fail open near the timeout bound, not block for its full
// duration. Shortens the timeout so the test is fast.
func TestOwnerReplyGuardPollTimeoutFailOpen(t *testing.T) {
	engine, sub, itemID, _ := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	_ = sub
	engine.ownerReplyGuardPollTimeout = 300 * time.Millisecond
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"discover_profiles": false,
		"dws_bin": fakeDWSBinBlockingListDirect(t, 30), // hangs far beyond the timeout
	})

	start := time.Now()
	status, err := engine.InternalReply(context.Background(), itemID, "AI 回复", false, nil)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("status = %q, want sent (hung poll must fail open)", status)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("guard blocked %v, want ~timeout bound (poll should not wait the full 30s)", elapsed)
	}
}

// codex P1: a user console DirectSend (Direct=true item) is a MANUAL owner reply,
// not an AI echo — it must count as "owner replied" and skip the pending AI
// auto-send. This must hold even when DWS has NOT echoed the direct-send back
// yet: DirectSend only Upserts an InboxItem (SentAt set) and never appends a
// message, so the guard has to detect the local Direct item directly rather than
// relying on a poll echo. Uses a real DirectSend via the engine + a poll that
// returns no messages.
func TestOwnerReplyGuardDirectSendCountsAsOwnerReply(t *testing.T) {
	engine, sub, itemID, _ := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	// Poll returns no messages: the direct-send has not echoed back yet.
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"discover_profiles": false, "dws_bin": fakeDWSBin(t)})

	// Real console DirectSend after the trigger (creates a Direct=true item,
	// SentAt set, no AppendMessages).
	if _, err := engine.DirectSend(context.Background(), sub.ID, "我直接回了"); err != nil {
		t.Fatalf("DirectSend failed: %v", err)
	}

	status, err := engine.InternalReply(context.Background(), itemID, "AI 回复", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "skipped_owner_replied" {
		t.Fatalf("status = %q, want skipped_owner_replied (direct-send with no echo is a manual owner reply)", status)
	}
	if got := engine.store.Item(itemID).Status; got != StatusIgnored {
		t.Fatalf("status = %q, want ignored", got)
	}
}

// codex P1: same as above but the guard's poll outright fails. The local Direct
// item must still be detected (fail-open on the poll must not lose a real
// manual owner reply that is already recorded locally).
func TestOwnerReplyGuardDirectSendDetectedWhenPollFails(t *testing.T) {
	engine, sub, itemID, _ := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"discover_profiles": false, "dws_bin": fakeDWSBinFailingListDirect(t)})

	if _, err := engine.DirectSend(context.Background(), sub.ID, "我直接回了"); err != nil {
		t.Fatalf("DirectSend failed: %v", err)
	}

	status, err := engine.InternalReply(context.Background(), itemID, "AI 回复", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "skipped_owner_replied" {
		t.Fatalf("status = %q, want skipped_owner_replied (local direct-send detected despite poll failure)", status)
	}
}

// codex P2 (clock skew): a DirectSend from BEFORE this round was created must not
// suppress the current AI auto-send. The boundary is the round item's local
// CreatedAt (same clock as SentAt), so an older direct-send is correctly ignored.
func TestOwnerReplyGuardOldDirectSendDoesNotSuppress(t *testing.T) {
	engine, sub, itemID, _ := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"discover_profiles": false, "dws_bin": fakeDWSBin(t)})

	// A stale direct-send from an hour before this round item was created.
	createdAt := engine.store.Item(itemID).CreatedAt
	old := createdAt.Add(-time.Hour)
	stale := &InboxItem{
		ID:             sub.ID + "-dOld",
		SubscriptionID: sub.ID,
		Status:         StatusSent,
		Direct:         true,
		SentAt:         &old,
		ReplyDraft:     "上一轮早就直发过的",
	}
	if err := engine.store.UpsertItem(stale); err != nil {
		t.Fatal(err)
	}

	status, err := engine.InternalReply(context.Background(), itemID, "AI 回复", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("status = %q, want sent (stale direct-send before the round must not suppress)", status)
	}
}

// codex P3: a caller-cancelled context must make the guard's poll return
// promptly (not wait the full timeout) and fail open to a normal send. Exercises
// the context.Canceled (Info-level) branch of messagesAfter's select.
func TestOwnerReplyGuardCallerCancelReturnsPromptly(t *testing.T) {
	engine, sub, itemID, _ := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	_ = sub
	// A generous timeout so a prompt return can only come from the cancel path.
	engine.ownerReplyGuardPollTimeout = 30 * time.Second
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"discover_profiles": false,
		"dws_bin": fakeDWSBinBlockingListDirect(t, 30), // would hang without the cancel
	})

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	status, err := engine.InternalReply(ctx, itemID, "AI 回复", false, nil)
	elapsed := time.Since(start)
	// The caller-cancel unblocks the guard poll (fail-open, no suppression); the
	// subsequent send() runs on the same cancelled ctx and errors, so we don't
	// assert "sent". What matters: the guard returned promptly (not the full 30s)
	// and did NOT wrongly skip based on the aborted poll.
	if status == "skipped_owner_replied" {
		t.Fatalf("status = %q, guard must fail open on caller-cancel, not suppress", status)
	}
	_ = err
	if elapsed > 3*time.Second {
		t.Fatalf("guard blocked %v, want prompt return on caller-cancel (not the full 30s timeout)", elapsed)
	}
}
