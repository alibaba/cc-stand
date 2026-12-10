package bridge

import (
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// ── Unit tests: normalizeContent ──

func TestNormalizeContent(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"spaces only", "   ", ""},
		{"single line", "hello world", "hello world"},
		{"collapse spaces", "hello   world", "hello world"},
		{"collapse newlines", "hello\n\nworld", "hello world"},
		{"mixed whitespace", "  hello \t world\n\n  foo  ", "hello world foo"},
		{"tabs and returns", "a\t\tb\r\nc", "a b c"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := normalizeContent(tt.in)
			if got != tt.want {
				t.Errorf("normalizeContent(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// ── Unit tests: isOutboundEcho ──

func TestIsOutboundEcho(t *testing.T) {
	echoes := []string{
		"hello world",
		"@成员甲 this is a reply AI 声明",
	}

	tests := []struct {
		name   string
		msg    string
		echoes []string
		want   bool
	}{
		{"exact match", "hello world", echoes, true},
		{"with normalized whitespace", "hello   world", echoes, true},
		{"exact wrapped match", "@成员甲 this is a reply\n\nAI 声明", echoes, true},
		{"unrecorded mention wrapper", "@成员甲 hello world", echoes, false},
		{"unrecorded disclaimer wrapper", "hello world\n\nAI 声明", echoes, false},
		{"short draft inside manual message", "@助手 你在哪个分支", []string{"在"}, false},
		{"draft inside longer message", "你说的是的那个问题吗", []string{"是的"}, false},
		{"no match", "something else entirely", echoes, false},
		{"partial word overlap", "hello", echoes, false},
		{"empty message", "", echoes, false},
		{"empty echoes", "hello world", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isOutboundEcho(tt.msg, tt.echoes)
			if got != tt.want {
				t.Errorf("isOutboundEcho(%q, ...) = %v, want %v", tt.msg, got, tt.want)
			}
		})
	}
}

// ── Unit test: outboundEchoes (content leg) ──

func TestRecentOutboundEchoes(t *testing.T) {
	store := newTestStore(t)
	sub := dingconfig.SubscriptionConfig{
		ID:     "sub1",
		Source: dingconfig.SourceConfig{Type: "group", Target: "group-1"},
	}
	engine := &Engine{
		store: store,
		cfg: &dingconfig.Config{Runtime: dingconfig.RuntimeConfig{
			ReplyDisclaimer:     true,
			ReplyDisclaimerText: "AI 声明",
		}},
	}

	now := time.Now()
	recent := now.Add(-30 * time.Second)
	old := beyondEchoGuardWindow(now)

	// Recent sent item — should be included.
	upsert(t, store, &InboxItem{
		ID:             "sub1-r1",
		SubscriptionID: "sub1",
		Status:         StatusSent,
		CreatedAt:      recent,
		SentAt:         &recent,
		ReplyDraft:     "回复内容 A",
		ReplyAtOpenIDs: []string{"open-member"},
		Message: platformapi.Message{
			Sender:       "成员甲",
			SenderOpenID: "open-member",
		},
	})
	// Direct sends bypass textual disclosures and should use the draft verbatim.
	upsert(t, store, &InboxItem{
		ID:             "sub1-direct",
		SubscriptionID: "sub1",
		Status:         StatusSent,
		Direct:         true,
		CreatedAt:      recent,
		SentAt:         &recent,
		ReplyDraft:     "直发内容",
	})
	// Old sent item — should be excluded.
	upsert(t, store, &InboxItem{
		ID:             "sub1-r2",
		SubscriptionID: "sub1",
		Status:         StatusSent,
		CreatedAt:      old,
		SentAt:         &old,
		ReplyDraft:     "旧的回复",
	})
	// Recent but different subscription — should be excluded.
	upsert(t, store, &InboxItem{
		ID:             "sub2-r1",
		SubscriptionID: "sub2",
		Status:         StatusSent,
		CreatedAt:      recent,
		SentAt:         &recent,
		ReplyDraft:     "别人的回复",
	})
	// Recent but not sent status — should be excluded.
	upsert(t, store, &InboxItem{
		ID:             "sub1-r3",
		SubscriptionID: "sub1",
		Status:         StatusQueued,
		CreatedAt:      recent,
		ReplyDraft:     "还没发",
	})

	echoes := engine.outboundEchoes(sub, dingconfig.EchoGuardWindow, true, engine.runtimeConfigSnapshot())
	if len(echoes) != 3 {
		t.Fatalf("expected 3 echoes, got %d: %v", len(echoes), echoes)
	}
	wants := []string{
		normalizeContent("<@open-member> 回复内容 A\n\nAI 声明"),
		normalizeContent("@成员甲 回复内容 A\n\nAI 声明"),
		normalizeContent("直发内容"),
	}
	got := make(map[string]bool, len(echoes))
	for _, echo := range echoes {
		got[echo] = true
	}
	for _, want := range wants {
		if !got[want] {
			t.Errorf("echoes = %v, missing %q", echoes, want)
		}
	}
}

func TestRecentOutboundEchoesMatchesRenderedActionPlanMentions(t *testing.T) {
	store := newTestStore(t)
	sub := dingconfig.SubscriptionConfig{
		ID:     "sub1",
		Source: dingconfig.SourceConfig{Type: "group", Target: "group-1"},
	}
	engine := &Engine{
		store: store,
		cfg:   &dingconfig.Config{},
	}

	sentAt := time.Now().Add(-30 * time.Second)
	upsert(t, store, &InboxItem{
		ID:             "sub1-action-plan-multiple-mentions",
		SubscriptionID: sub.ID,
		Message: platformapi.Message{
			ID:           "message-1",
			Sender:       "成员甲",
			SenderOpenID: "open-member-1",
		},
		Messages: []platformapi.Message{
			{
				ID:           "message-1",
				Sender:       "成员甲",
				SenderOpenID: "open-member-1",
			},
			{
				ID:           "message-2",
				Sender:       "成员乙",
				SenderOpenID: "open-member-2",
			},
		},
		ActionPlan: &ActionPlan{
			Actions: []Action{{
				ActionID: "reply-1",
				ActionRequest: ActionRequest{
					Ref:                     "reply",
					Type:                    ActionTypeReply,
					MentionSenderMessageIDs: []string{"message-1", "message-2"},
					Content:                 "回复内容",
				},
			}},
		},
		ActionAttempts: []ActionAttempt{{
			ActionID: "reply-1",
			Type:     ActionTypeReply,
			Status:   ActionDeliverySent,
			SentAt:   &sentAt,
		}},
	})

	echoes := engine.outboundEchoes(sub, dingconfig.EchoGuardWindow, true, engine.runtimeConfigSnapshot())
	if !isOutboundEcho("@成员甲 @成员乙 回复内容", echoes) {
		t.Fatalf("rendered action-plan mentions were not recognized as an echo: %#v", echoes)
	}
}

func TestRecentOutboundEchoesMatchesRenderedActionPlanMention(t *testing.T) {
	store := newTestStore(t)
	sub := dingconfig.SubscriptionConfig{
		ID:     "sub1",
		Source: dingconfig.SourceConfig{Type: "group", Target: "group-1"},
	}
	engine := &Engine{
		store: store,
		cfg:   &dingconfig.Config{},
	}

	sentAt := time.Now().Add(-30 * time.Second)
	upsert(t, store, &InboxItem{
		ID:             "sub1-action-plan",
		SubscriptionID: sub.ID,
		Message: platformapi.Message{
			ID:           "message-1",
			Sender:       "成员甲",
			SenderOpenID: "open-member",
		},
		ActionPlan: &ActionPlan{
			Actions: []Action{{
				ActionID: "reply-1",
				ActionRequest: ActionRequest{
					Ref:                     "reply",
					Type:                    ActionTypeReply,
					MentionSenderMessageIDs: []string{"message-1"},
					Content:                 "回复内容",
				},
			}},
		},
		ActionAttempts: []ActionAttempt{{
			ActionID: "reply-1",
			Type:     ActionTypeReply,
			Status:   ActionDeliverySent,
			SentAt:   &sentAt,
		}},
	})

	echoes := engine.outboundEchoes(sub, dingconfig.EchoGuardWindow, true, engine.runtimeConfigSnapshot())
	if !isOutboundEcho("@成员甲 回复内容", echoes) {
		t.Fatalf("rendered action-plan mention was not recognized as an echo: %#v", echoes)
	}
}

func TestResponseActionEchoesOmitsEmptyFingerprint(t *testing.T) {
	if echoes := responseActionEchoes("", "", nil, nil, ""); len(echoes) != 0 {
		t.Fatalf("empty response action produced echo fingerprints: %#v", echoes)
	}
}

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func upsert(t *testing.T, s *Store, item *InboxItem) {
	t.Helper()
	if err := s.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
}

func TestRecentOutboundEchoesMatchesQuotedReplyMentioningAnotherMember(t *testing.T) {
	store := newTestStore(t)
	sub := dingconfig.SubscriptionConfig{
		ID:     "sub1",
		Source: dingconfig.SourceConfig{Type: "group", Target: "group-1"},
	}
	engine := &Engine{
		store: store,
		cfg:   &dingconfig.Config{},
	}

	sentAt := time.Now().Add(-30 * time.Second)
	upsert(t, store, &InboxItem{
		ID:             "sub1-quoted-reply-with-mention",
		SubscriptionID: sub.ID,
		Message: platformapi.Message{
			ID:            "message-1",
			OpenMessageID: "open-msg-1",
			Sender:        "成员甲",
			SenderOpenID:  "open-member-1",
		},
		Messages: []platformapi.Message{
			{
				ID:            "message-1",
				OpenMessageID: "open-msg-1",
				Sender:        "成员甲",
				SenderOpenID:  "open-member-1",
			},
			{
				ID:            "message-2",
				OpenMessageID: "open-msg-2",
				Sender:        "成员乙",
				SenderOpenID:  "open-member-2",
			},
		},
		ActionPlan: &ActionPlan{
			Actions: []Action{{
				ActionID: "reply-1",
				ActionRequest: ActionRequest{
					Ref:                     "reply",
					Type:                    ActionTypeReply,
					AnchorMessageID:         "message-1",
					Quote:                   true,
					MentionSenderMessageIDs: []string{"message-2"},
					Content:                 "回复内容",
				},
			}},
		},
		ActionAttempts: []ActionAttempt{{
			ActionID: "reply-1",
			Type:     ActionTypeReply,
			Status:   ActionDeliverySent,
			SentAt:   &sentAt,
		}},
	})

	echoes := engine.outboundEchoes(sub, dingconfig.EchoGuardWindow, true, engine.runtimeConfigSnapshot())
	for _, want := range []string{"<@open-member-2> 回复内容", "@成员乙 回复内容"} {
		if !isOutboundEcho(want, echoes) {
			t.Fatalf("quoted reply mentioning another member missed echo %q: %#v", want, echoes)
		}
	}
	if isOutboundEcho("回复内容", echoes) {
		t.Fatal("a different message without the mention was treated as the sent reply")
	}
}

// ── ID-level echo evidence ──

// TestMatchesRecordedOutboundID pins the ID leg on its own: a remote message id
// this instance recorded from a delivery receipt identifies our own outbound no
// matter what the platform did to the text.
func TestMatchesRecordedOutboundID(t *testing.T) {
	ids := map[string]struct{}{"remote-1": {}}
	cases := []struct {
		name string
		msg  platformapi.Message
		want bool
	}{
		// On the DWS path these first two are the SAME value: normalizeMessage
		// assigns one id to both fields (platform/dingtalkdws/dws.go, `id :=
		// firstString(mm, "openMessageId", ...)`) so only the first case has
		// discriminating power there. The second exists for platform adapters that
		// keep a per-conversation id distinct from the global open id — matchesRecordedOutboundID
		// is bridge code and must not assume one platform's collapsing.
		{"by open message id", platformapi.Message{OpenMessageID: "remote-1"}, true},
		{"by message id", platformapi.Message{ID: "remote-1"}, true},
		{"padded id still matches", platformapi.Message{OpenMessageID: "  remote-1  "}, true},
		{"unknown id", platformapi.Message{ID: "remote-2", OpenMessageID: "remote-2"}, false},
		{"empty ids", platformapi.Message{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := matchesRecordedOutboundID(tc.msg, ids); got != tc.want {
				t.Fatalf("matchesRecordedOutboundID = %v, want %v", got, tc.want)
			}
		})
	}
	if matchesRecordedOutboundID(platformapi.Message{OpenMessageID: "remote-1"}, nil) {
		t.Fatal("an empty id set must never match")
	}
}

// TestOutboundEchoFilterMatchesRewrittenSelfReply reproduces a real miss measured
// on 2026-09-17 during the authorized R5′ L3 probe (self-chat round
// sub_6c14aefc…-rdlhk7svc956g-…): cc-stand sent a 275-char reply and DingTalk
// polled the same message back as 293 chars — ordered-list markers renumbered
// ("1)" → "1.") and a signature line appended. The content fingerprint therefore
// could not match, the echo filter let our own reply through, and it created a new
// round (19:39:35) that spent a proxy turn and was stopped only by the model
// deciding to ignore it. The receipt's remote_message_id equalled the polled
// open_message_id exactly, which is what the ID leg uses.
func TestOutboundEchoFilterMatchesRewrittenSelfReply(t *testing.T) {
	store := newTestStore(t)
	sub := dingconfig.SubscriptionConfig{
		ID:     "sub_echo",
		Source: dingconfig.SourceConfig{Type: "user", Target: "self"},
	}
	engine := &Engine{store: store, cfg: &dingconfig.Config{}}

	const sent = "1) 指令原文：通道连通性验证\n2) 订阅 id：sub_echo\n3) 探针：存在"
	// What came back: renumbered list markers plus an appended signature line.
	delivered := "1. 指令原文：通道连通性验证\n2. 订阅 id：sub_echo\n3. 探针：存在  \n来自小数（power by 秦粤）"

	sentAt := time.Now().Add(-90 * time.Second)
	upsert(t, store, &InboxItem{
		ID: "sub_echo-round-1", SubscriptionID: sub.ID, Status: StatusSent, SentAt: &sentAt,
		ReplyDraft: sent,
		ActionPlan: &ActionPlan{PlanID: "plan-1", Actions: []Action{{
			ActionID:      "reply-1",
			ActionRequest: ActionRequest{Ref: "reply", Type: ActionTypeReply, Content: sent},
		}}},
		ActionAttempts: []ActionAttempt{{
			PlanID: "plan-1", ActionID: "reply-1", Type: ActionTypeReply,
			Status: ActionDeliverySent, SentAt: &sentAt,
			RemoteMessageID:     "msgEcho1",
			OutboundContentHash: outboundContentHash(sent),
		}},
	})

	echo := platformapi.Message{
		ID: "msgEcho1", OpenMessageID: "msgEcho1", IsSelf: true,
		Content: delivered, AgentSent: platformapi.AgentSentYes,
		CreateTimeUnixMilli: sentAt.UnixMilli(),
	}

	filter := engine.outboundEchoFilterFor(sub, dingconfig.EchoGuardWindow, true, dingconfig.RuntimeConfig{})

	// Precondition: the content leg really cannot carry this case. Without this
	// assertion the test would pass for the wrong reason.
	if isOutboundEcho(echo.Content, filter.contents) {
		t.Fatal("the content fingerprint unexpectedly matched a platform-rewritten reply; this test is meant to exercise the ID leg")
	}
	if !filter.matches(echo) {
		t.Fatal("our own reply must be recognised as an echo via the recorded remote message id")
	}

	// And it must not swallow a genuine inbound message.
	fresh := platformapi.Message{
		ID: "msgNew", OpenMessageID: "msgNew", Content: "一个新的问题",
		CreateTimeUnixMilli: sentAt.UnixMilli() + 1000,
	}
	if filter.matches(fresh) {
		t.Fatal("an unrelated inbound message must not be suppressed as an echo")
	}
}

// TestOutboundEchoFilterEmptyCoversBothLegs keeps the cheap-path guard honest:
// site 2 in syncMessages skips the filtering loop entirely when the filter is
// empty, so "empty" must mean both legs are empty — otherwise a subscription whose
// only evidence is a recorded remote id would bypass the filter.
func TestOutboundEchoFilterEmptyCoversBothLegs(t *testing.T) {
	if !(outboundEchoFilter{}).empty() {
		t.Fatal("a zero filter must report empty")
	}
	if (outboundEchoFilter{contents: []string{"x"}}).empty() {
		t.Fatal("a filter with content fingerprints is not empty")
	}
	if (outboundEchoFilter{remoteIDs: map[string]struct{}{"r1": {}}}).empty() {
		t.Fatal("a filter with recorded remote ids is not empty")
	}
}
