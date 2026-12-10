package bridge

import (
	"context"
	"log"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// R1 (peer coordination review §5-R1): the
// owner-reply guard must fire on a *human* reply only. A self message produced by
// another consumer of the same DingTalk account — a cloud digital employee, a
// cc-stand on another machine — is not the owner taking over, and treating it as
// such silently disabled every direct chat in that topology (one `ignored` row,
// no error, nobody told).
//
// The platform does not say which instance sent a message, but it does say
// whether an agent sent it (platformapi.Message.AgentSent, populated by the
// dingtalkdws adapter from messageAiSendFlag). These tests pin the resulting
// three states on both guard paths.

func selfMessage(id string, ts int64, agentSent platformapi.AgentSentState) platformapi.Message {
	return platformapi.Message{
		ID:                  id,
		OpenMessageID:       "open-" + id,
		Sender:              "我",
		SenderUserID:        "self-uid",
		SenderOpenID:        "self-open",
		Content:             "已经处理",
		CreateTimeUnixMilli: ts,
		AgentSent:           agentSent,
	}
}

func TestClassifyOutboundOriginThreeStates(t *testing.T) {
	cases := []struct {
		name      string
		msg       platformapi.Message
		match     localOutboundMatch
		want      outboundOrigin
		wantFires bool
	}{
		{
			name: "our own outbound, matched by remote id", msg: selfMessage("m", 1, platformapi.AgentSentYes),
			match: localOutboundByID, want: originSelfInstance, wantFires: false,
		},
		{
			name: "our own outbound, matched by content only", msg: selfMessage("m", 1, platformapi.AgentSentYes),
			match: localOutboundByContent, want: originSelfInstance, wantFires: false,
		},
		{
			name: "human typed it", msg: selfMessage("m", 1, platformapi.AgentSentNo),
			want: originOwnerHuman, wantFires: true,
		},
		{
			name: "another consumer of the account", msg: selfMessage("m", 1, platformapi.AgentSentYes),
			want: originPeerInstance, wantFires: false,
		},
		{
			name: "platform gave no signal", msg: selfMessage("m", 1, platformapi.AgentSentUnknown),
			want: originUnattributed, wantFires: true, // conservative: unknownAgentSentOrigin
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyOutboundOrigin(tc.msg, tc.match)
			if got != tc.want {
				t.Fatalf("classifyOutboundOrigin = %q, want %q", got, tc.want)
			}
			if fires := got.firesOwnerReplyGuard(); fires != tc.wantFires {
				t.Fatalf("%q.firesOwnerReplyGuard() = %v, want %v", got, fires, tc.wantFires)
			}
			if got.label() == "" || got.label() == string(got) {
				t.Fatalf("%q has no operator-facing label", got)
			}
		})
	}
}

// TestUnknownAgentSentOriginIsResolvable pins the fallback constant itself: it must
// name a concrete verdict, otherwise firesOwnerReplyGuard would consult
// originUnattributed and answer by recursion-by-constant. Flipping the direction
// (the peer review argues for failing toward "peer instance") is a deliberate,
// reviewed change — this test is where that decision becomes visible.
func TestUnknownAgentSentOriginIsResolvable(t *testing.T) {
	if unknownAgentSentOrigin == originUnattributed {
		t.Fatal("unknownAgentSentOrigin must resolve to a concrete verdict, not to originUnattributed")
	}
	if unknownAgentSentOrigin != originOwnerHuman {
		t.Fatalf("unknownAgentSentOrigin = %q; if this is intentional (owner ratified failing toward the peer instance), update the docs and this assertion together", unknownAgentSentOrigin)
	}
	if !originUnattributed.firesOwnerReplyGuard() {
		t.Fatal("with the current constant, an unattributed self message must still fire the guard (pre-R1 behaviour)")
	}
}

func TestOwnerReplyGuardIgnoresPeerInstanceOutbound(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)

	// A cloud instance of the same account answered first: agent-sent, and not
	// bound to any local outbound.
	engine.store.AppendMessages(sub.ID, []platformapi.Message{
		selfMessage("peer-instance-1", triggerTs+1000, platformapi.AgentSentYes),
	})

	item := engine.store.Item(itemID)
	if engine.ownerRepliedSinceTrigger(context.Background(), sub, item) {
		t.Fatal("a peer instance's outbound must not count as the owner replying")
	}
	if _, fired := engine.ownerRepliedSinceTriggerLocal(sub, item); fired {
		t.Fatal("pre-round guard must not fire on a peer instance's outbound either")
	}
}

func TestOwnerReplyGuardStillFiresOnHumanReply(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)

	engine.store.AppendMessages(sub.ID, []platformapi.Message{
		selfMessage("owner-human-1", triggerTs+1000, platformapi.AgentSentNo),
	})

	item := engine.store.Item(itemID)
	if !engine.ownerRepliedSinceTrigger(context.Background(), sub, item) {
		t.Fatal("a human reply must still fire the send-time guard")
	}
	evidence, fired := engine.ownerRepliedSinceTriggerLocal(sub, item)
	if !fired {
		t.Fatal("a human reply must still fire the pre-round guard")
	}
	if evidence.Origin != originOwnerHuman {
		t.Fatalf("evidence origin = %q, want %q", evidence.Origin, originOwnerHuman)
	}
	detail := evidence.String()
	if !strings.Contains(detail, "本人手打") {
		t.Fatalf("evidence = %q, want it to say the owner typed it", detail)
	}
	if strings.Contains(detail, "已经处理") {
		t.Fatalf("evidence = %q, must never carry message content", detail)
	}
}

func TestPreRoundGuardLabelsUnattributedFallback(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)

	// Archived messages and adapters without the signal land here: the guard still
	// fires (conservative), but the evidence must say it was a fallback verdict —
	// that is how a moved or dropped AI-send signal becomes visible instead of
	// looking like a normal human reply.
	engine.store.AppendMessages(sub.ID, []platformapi.Message{
		selfMessage("legacy-1", triggerTs+1000, platformapi.AgentSentUnknown),
	})

	if skipped := engine.skipRoundIfOwnerReplied(context.Background(), sub, itemID); !skipped {
		t.Fatal("an unattributed self message must keep the pre-R1 behaviour and skip")
	}
	item := engine.store.Item(itemID)
	if item.Decision == nil {
		t.Fatal("missing decision")
	}
	reasoning := item.Decision.Reasoning
	if !strings.HasPrefix(reasoning, preRoundSkipReasonBase) {
		t.Fatalf("reasoning = %q, want the stable prefix %q", reasoning, preRoundSkipReasonBase)
	}
	if !strings.Contains(reasoning, "未见 AI 发送标识") {
		t.Fatalf("reasoning = %q, want the fallback verdict labelled as such", reasoning)
	}
	if strings.Contains(reasoning, "已经处理") {
		t.Fatalf("reasoning = %q, must not carry message content", reasoning)
	}
}

// TestPreRoundGuardSkipsPeerInstanceRound covers the end-to-end consequence: the
// round survives, so the local instance still answers its own truth domain
// instead of going quiet for every direct chat.
func TestPreRoundGuardSkipsPeerInstanceRound(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)

	engine.store.AppendMessages(sub.ID, []platformapi.Message{
		selfMessage("peer-instance-2", triggerTs+1000, platformapi.AgentSentYes),
	})

	if skipped := engine.skipRoundIfOwnerReplied(context.Background(), sub, itemID); skipped {
		t.Fatal("a peer instance answering must not skip the round")
	}
	item := engine.store.Item(itemID)
	if item.Status == StatusIgnored {
		t.Fatalf("item status = %q, want the round to stay alive", item.Status)
	}
	if item.Decision != nil && item.Decision.Action == "ignore" &&
		strings.HasPrefix(item.Decision.Reasoning, preRoundSkipReasonBase) {
		t.Fatalf("decision = %+v, want no pre-round owner-reply skip", item.Decision)
	}
}

// TestResolveOutboundOriginLogsProvenanceConflict pins the observation side of F3
// (CR 246278145): the Warn must fire on ID-level evidence only, must not fire when
// the owner merely quotes our own reply back inside the echo window, and must never
// carry message content, the sender's display name or reasoning. The last part is
// the invariant worth a test of its own — today the fields are ids and timestamps,
// and nothing should let a later change add the body quietly.
func TestResolveOutboundOriginLogsProvenanceConflict(t *testing.T) {
	const content = "Q3 绩效校准名单：张三 3.75"
	const senderName = "李四（真人显示名）"
	msg := platformapi.Message{
		ID: "m-conflict", OpenMessageID: "open-m-conflict", Sender: senderName,
		Content: content, CreateTimeUnixMilli: 1_700_000_000_000,
	}

	capture := func(fn func()) string {
		var buf lockedLogBuffer
		prev := slog.Default()
		prevOutput, prevFlags := log.Writer(), log.Flags()
		slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
		defer func() {
			slog.SetDefault(prev)
			log.SetOutput(prevOutput)
			log.SetFlags(prevFlags)
		}()
		fn()
		return buf.String()
	}

	t.Run("id-level match with a human-typed marker warns", func(t *testing.T) {
		out := capture(func() {
			resolveOutboundOrigin("sub_a", "sub_a-1-1", withAgentSent(msg, platformapi.AgentSentNo), localOutboundByID)
		})
		if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "aiSendFlagKeys") {
			t.Fatalf("log = %q, want a WARN naming aiSendFlagKeys", out)
		}
		for _, want := range []string{"message_id=m-conflict", "open_message_id=open-m-conflict",
			"create_time_unix_milli=1700000000000", "local_outbound_evidence=remote_message_id"} {
			if !strings.Contains(out, want) {
				t.Errorf("log = %q, want %q", out, want)
			}
		}
		for _, forbidden := range []string{content, senderName, "reasoning"} {
			if strings.Contains(out, forbidden) {
				t.Errorf("log = %q, must not carry %q", out, forbidden)
			}
		}
	})

	t.Run("content-only match does not warn", func(t *testing.T) {
		// The false alarm the reviewer described: the owner forwards or repeats our
		// own outbound text within the echo window. Human-typed, content-identical,
		// and nothing has happened to the platform marker.
		out := capture(func() {
			resolveOutboundOrigin("sub_a", "sub_a-1-1", withAgentSent(msg, platformapi.AgentSentNo), localOutboundByContent)
		})
		if strings.Contains(out, "level=WARN") {
			t.Fatalf("log = %q, a content-only match must not claim the marker moved", out)
		}
		if !strings.Contains(out, "content fingerprint only") || !strings.Contains(out, "local_outbound_evidence=content_fingerprint") {
			t.Fatalf("log = %q, want an Info that names the weak evidence kind", out)
		}
		if strings.Contains(out, content) || strings.Contains(out, senderName) {
			t.Fatalf("log = %q, must not carry message content or the display name", out)
		}
	})

	t.Run("peer instance names the evidence it did not find", func(t *testing.T) {
		out := capture(func() {
			resolveOutboundOrigin("sub_a", "sub_a-1-1", withAgentSent(msg, platformapi.AgentSentYes), localOutboundNone)
		})
		if !strings.Contains(out, "level=INFO") || !strings.Contains(out, "local_outbound_evidence=none") {
			t.Fatalf("log = %q, want an Info with evidence kind none", out)
		}
		if strings.Contains(out, content) || strings.Contains(out, senderName) {
			t.Fatalf("log = %q, must not carry message content or the display name", out)
		}
	})
}

func withAgentSent(m platformapi.Message, state platformapi.AgentSentState) platformapi.Message {
	m.AgentSent = state
	return m
}

// The two tests below cover the reviewer's point (CR 246200502): both guard call
// sites used to pass isLocalOutbound=false, so originSelfInstance was unreachable
// in production and "peer instance" was a verdict by elimination. Our own outbound
// escapes the content fingerprint through routes that need no platform assumption
// — the echo window closing, delivery reconciliation downgrading an attempt out of
// `sent`, or a disclosure/@-target edit changing the recomputed fingerprint — and
// each of those used to be reported to the operator as "another consumer of this
// account answered".

func sentReplyAttempt(actionID, remoteMessageID, content string, status ActionDeliveryStatus, when time.Time) ActionAttempt {
	return ActionAttempt{
		PlanID: "plan-x", ActionID: actionID, Type: ActionTypeReply,
		Status: status, SentAt: &when, StartedAt: &when,
		RemoteMessageID:     remoteMessageID,
		OutboundContentHash: outboundContentHash(content),
	}
}

func itemWithReplyAttempt(t *testing.T, engine *Engine, sub dingconfig.SubscriptionConfig, id string, attempt ActionAttempt) *InboxItem {
	t.Helper()
	item := newRoundItem(sub, nil, nil)
	item.ID = id
	item.ActionPlan = &ActionPlan{PlanID: "plan-x", Actions: []Action{{
		ActionID:      attempt.ActionID,
		ActionRequest: ActionRequest{Type: ActionTypeReply},
	}}}
	item.ActionAttempts = []ActionAttempt{attempt}
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	return item
}

func TestSubscriptionOutboundMessageIDsSurvivesStatusDowngrade(t *testing.T) {
	engine, sub, _, _ := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	// Beyond the production echo window (derived, not a literal): the point of this case
	// is that the content leg can no longer reach the attempt, so only the recorded
	// remote id identifies it. A hardcoded "-30 minutes" silently stops meaning that if
	// EchoGuardWindow grows past it, and the test still passes because its content never
	// matched the fingerprint anyway.
	old := beyondEchoGuardWindow(time.Now())

	itemWithReplyAttempt(t, engine, sub, sub.ID+"-sent-old",
		sentReplyAttempt("a1", "remote-sent", "早就发出的回复", ActionDeliverySent, old))
	// Delivery reconciliation downgraded this one out of `sent`, so it left the
	// content-fingerprint echo set — but the remote id we recorded is still ours.
	itemWithReplyAttempt(t, engine, sub, sub.ID+"-downgraded",
		sentReplyAttempt("a2", "remote-unknown", "对账降级的那条", ActionDeliveryUnknown, old))

	ids := engine.subscriptionOutboundMessageIDs(sub.ID)
	for _, want := range []string{"remote-sent", "remote-unknown"} {
		if _, ok := ids[want]; !ok {
			t.Fatalf("recorded remote ids = %v, want %q (any delivery status counts)", ids, want)
		}
	}

	// A message whose content matches nothing is still positively ours by id.
	msg := platformapi.Message{
		ID: "m-unknown", OpenMessageID: "remote-unknown", Content: "披露文案改过之后完全不同的正文",
		AgentSent: platformapi.AgentSentYes,
	}
	if got := matchesLocalOutbound(msg, ids, roundReplyEchoEvidence{}, nil); got != localOutboundByID {
		t.Fatalf("match = %v, want ID-level: a recorded remote message id must identify our own outbound without the content fingerprint", got)
	}
	if origin := classifyOutboundOrigin(msg, localOutboundByID); origin != originSelfInstance {
		t.Fatalf("origin = %q, want %q", origin, originSelfInstance)
	}
}

func TestOwnerReplyGuardDoesNotBlamePeerForOwnEscapedOutbound(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	old := beyondEchoGuardWindow(time.Now())

	itemWithReplyAttempt(t, engine, sub, sub.ID+"-own-escape",
		sentReplyAttempt("a1", "open-own-escape", "早已发出的回复", ActionDeliverySent, old))

	// Same message as the recorded outbound, but the content no longer matches the
	// fingerprint and the echo window has closed: only the remote id identifies it.
	engine.store.AppendMessages(sub.ID, []platformapi.Message{{
		ID: "own-escape", OpenMessageID: "open-own-escape",
		Sender: "我", SenderUserID: "self-uid", SenderOpenID: "self-open",
		Content:             "披露文案改过之后完全不同的正文",
		CreateTimeUnixMilli: triggerTs + 1000,
		AgentSent:           platformapi.AgentSentYes,
	}})

	item := engine.store.Item(itemID)
	if evidence, fired := engine.ownerRepliedSinceTriggerLocal(sub, item); fired {
		t.Fatalf("our own outbound must not fire the pre-round guard, evidence = %+v", evidence)
	}
	if engine.ownerRepliedSinceTrigger(context.Background(), sub, item) {
		t.Fatal("our own outbound must not fire the send-time guard either")
	}

	// And it must be attributed to us, not to a peer instance.
	ids := engine.subscriptionOutboundMessageIDs(sub.ID)
	msg := platformapi.Message{ID: "own-escape", OpenMessageID: "open-own-escape", AgentSent: platformapi.AgentSentYes}
	if got := matchesLocalOutbound(msg, ids, currentRoundReplyEchoEvidence(item), nil); got != localOutboundByID {
		t.Fatalf("match = %v, want ID-level recognition of the escaped outbound", got)
	}
	if origin := classifyOutboundOrigin(msg, localOutboundByID); origin != originSelfInstance {
		t.Fatalf("origin = %q, want %q (misattributing our own send to a peer is what the operator-facing label asserts)", origin, originSelfInstance)
	}
}

// TestOutboundProvenanceConflictIsTheDingTalkF3Signal pins the only observation
// that proves the platform's AI-send marker has moved or disappeared. Without it
// F3 is undetectable on DingTalk: a renamed or dropped flag maps to AgentSentNo,
// i.e. to the same verdict, label and silence as a genuine human reply.
func TestOutboundProvenanceConflictIsTheDingTalkF3Signal(t *testing.T) {
	cases := []struct {
		name  string
		msg   platformapi.Message
		match localOutboundMatch
		want  bool
	}{
		{"ours by id, platform says human-typed", platformapi.Message{AgentSent: platformapi.AgentSentNo}, localOutboundByID, true},
		{"ours by id, platform says agent", platformapi.Message{AgentSent: platformapi.AgentSentYes}, localOutboundByID, false},
		{"ours by id, platform silent", platformapi.Message{AgentSent: platformapi.AgentSentUnknown}, localOutboundByID, false},
		// The owner quoting our own reply back inside the echo window is
		// content-identical AND human-typed. Blaming the platform marker for that
		// would point an operator at an event that never happened.
		{"content match only, platform says human-typed", platformapi.Message{AgentSent: platformapi.AgentSentNo}, localOutboundByContent, false},
		{"content match only, platform says agent", platformapi.Message{AgentSent: platformapi.AgentSentYes}, localOutboundByContent, false},
		{"no local evidence, platform says human", platformapi.Message{AgentSent: platformapi.AgentSentNo}, localOutboundNone, false},
		{"no local evidence, platform says agent", platformapi.Message{AgentSent: platformapi.AgentSentYes}, localOutboundNone, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := outboundProvenanceConflict(tc.msg, tc.match); got != tc.want {
				t.Fatalf("outboundProvenanceConflict = %v, want %v", got, tc.want)
			}
		})
	}
}
