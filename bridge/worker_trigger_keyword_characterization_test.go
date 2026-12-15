package bridge

import (
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// Characterization tests for the trigger_keywords gate in Engine.enqueueMessage.
//
// They were written before the structured trigger matcher landed and pin the
// existing wire-level behaviour that must stay byte-for-byte identical for
// subscriptions that only configure trigger_keywords (work order C2, hard
// constraint 1). They deliberately observe the same surface as
// worker_agent_sent_trigger_test.go — hasTrigger / pending context /
// pendingTriggerIDs — instead of the matcher internals, so a refactor of the
// matching code cannot silently change which messages wake an agent.
//
// Existing unit tests (engine_test.go) already pin matchesTriggerKeyword itself:
// case-insensitivity, {me} expansion, blank keyword skipping, per-profile
// identity and the empty-list case. What was not pinned is how the gate combines
// those primitives with trigger_scope, the DWS verified-mention signal and the
// context-vs-trigger split.

func triggerKeywordEngine(t *testing.T, scope string, keywords []string) (*Engine, dingconfig.SubscriptionConfig) {
	t.Helper()
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	engine.SetSelfInfo(&platformapi.SelfInfo{
		UserID: "self-uid", OpenID: "self-open", Name: "本人甲", Nick: "本人甲",
	})
	// A long batch window keeps messages pending so the test reads the trigger
	// verdict instead of racing a round.
	engine.SetBatchWindow(time.Hour)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-synthetic"}
	sub.TriggerScope = scope
	sub.TriggerKeywords = keywords
	return engine, sub
}

func peerMessage(id, content string) platformapi.Message {
	return platformapi.Message{
		ID: id, OpenMessageID: id, ConversationID: "cid-synthetic",
		Sender: "同学乙", SenderUserID: "peer-uid", SenderOpenID: "peer-open",
		Content: content, CreateTimeUnixMilli: time.Now().UnixMilli(),
	}
}

// TestTriggerKeywordGateCharacterization pins the gate outcomes that the
// structured matcher must not disturb.
func TestTriggerKeywordGateCharacterization(t *testing.T) {
	cases := []struct {
		name            string
		scope           string
		keywords        []string
		content         string
		verifiedMention bool
		wantTrigger     bool
		wantPending     int
	}{
		{
			name: "keyword hit triggers", scope: "others", keywords: []string{"帮忙", "看下"},
			content: "帮我看下这个", wantTrigger: true, wantPending: 1,
		},
		{
			name:  "no keyword hit keeps the message as context only",
			scope: "others", keywords: []string{"帮忙", "看下"},
			content: "CR已通过", wantTrigger: false, wantPending: 1,
		},
		{
			name: "keywords are case-insensitive", scope: "others", keywords: []string{"Code Review"},
			content: "code review 请安排", wantTrigger: true, wantPending: 1,
		},
		{
			name: "{me} expands to the account name", scope: "others", keywords: []string{"{me}"},
			content: "@本人甲 请看", wantTrigger: true, wantPending: 1,
		},
		{
			name: "{me} without mention text does not trigger", scope: "others", keywords: []string{"{me}"},
			content: "普通群消息", wantTrigger: false, wantPending: 1,
		},
		{
			name:  "verified mention satisfies {me} without mention text",
			scope: "others", keywords: []string{"{me}"},
			content: "卡片正文没有 @占位", verifiedMention: true, wantTrigger: true, wantPending: 1,
		},
		{
			name:  "verified mention does not bypass custom keywords",
			scope: "others", keywords: []string{"帮忙"},
			content: "无关消息", verifiedMention: true, wantTrigger: false, wantPending: 1,
		},
		{
			name:  "verified mention bypasses the keyword list only when {me} is configured",
			scope: "others", keywords: []string{"{me}", "帮忙"},
			content: "无关消息", verifiedMention: true, wantTrigger: true, wantPending: 1,
		},
		{
			name: "no keywords always triggers within scope", scope: "others", keywords: nil,
			content: "任意消息", wantTrigger: true, wantPending: 1,
		},
		{
			name: "scope none returns before the keyword gate", scope: "none", keywords: []string{"帮忙"},
			content: "帮忙", wantTrigger: false, wantPending: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine, sub := triggerKeywordEngine(t, tc.scope, tc.keywords)
			engine.enqueueMessage(sub, peerMessage("char-"+tc.name, tc.content), tc.verifiedMention)

			hasTrigger, pending, triggerIDs := triggerState(t, engine, sub)
			if hasTrigger != tc.wantTrigger {
				t.Fatalf("hasTrigger = %v, want %v (triggerIDs=%v)", hasTrigger, tc.wantTrigger, triggerIDs)
			}
			if pending != tc.wantPending {
				t.Fatalf("pending context messages = %d, want %d", pending, tc.wantPending)
			}
			if tc.wantTrigger && len(triggerIDs) != 1 {
				t.Fatalf("pendingTriggerIDs = %v, want exactly the triggering message", triggerIDs)
			}
			if !tc.wantTrigger && len(triggerIDs) != 0 {
				t.Fatalf("pendingTriggerIDs = %v, want none", triggerIDs)
			}
		})
	}
}

// TestTriggerKeywordGateFailsClosedWithoutIdentity pins the identity-loss path:
// a {me} keyword cannot be expanded without self identity, so the message does
// not trigger — and, per the context-vs-trigger split, it still enters pending
// context instead of being dropped.
func TestTriggerKeywordGateFailsClosedWithoutIdentity(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	engine.SetBatchWindow(time.Hour)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-synthetic"}
	sub.TriggerScope = "others"
	sub.TriggerKeywords = []string{"{me}"}

	engine.enqueueMessage(sub, peerMessage("no-identity-me", "@任何人 请看"), false)

	hasTrigger, pending, triggerIDs := triggerState(t, engine, sub)
	if hasTrigger || len(triggerIDs) != 0 {
		t.Fatalf("missing self identity must not expand {me}: hasTrigger=%v triggerIDs=%v", hasTrigger, triggerIDs)
	}
	if pending != 1 {
		t.Fatalf("pending = %d, want 1: a non-triggering message must still enter context", pending)
	}
}

// TestTriggerKeywordGateOnlyFiltersTriggering pins that the keyword filter is a
// trigger gate, not a storage or batching filter: non-triggering messages still
// join the pending mailbox that the next legal trigger adopts, and they never
// open a round on their own.
func TestTriggerKeywordGateOnlyFiltersTriggering(t *testing.T) {
	engine, sub := triggerKeywordEngine(t, "others", []string{"新建CR"})

	for i, content := range []string{"CR已通过", "CR已合并", "CR中有新增commits"} {
		engine.enqueueMessage(sub, peerMessage("noise-"+string(rune('a'+i)), content), false)
	}
	hasTrigger, pending, triggerIDs := triggerState(t, engine, sub)
	if hasTrigger || len(triggerIDs) != 0 {
		t.Fatalf("noise messages must not trigger: hasTrigger=%v triggerIDs=%v", hasTrigger, triggerIDs)
	}
	if pending != 3 {
		t.Fatalf("pending = %d, want 3 noise messages kept as context", pending)
	}

	engine.enqueueMessage(sub, peerMessage("hit", "新建CR 请评审"), false)
	hasTrigger, pending, triggerIDs = triggerState(t, engine, sub)
	if !hasTrigger || len(triggerIDs) != 1 || triggerIDs[0] != "hit" {
		t.Fatalf("keyword hit must trigger exactly its own message: hasTrigger=%v triggerIDs=%v", hasTrigger, triggerIDs)
	}
	if pending != 4 {
		t.Fatalf("pending = %d, want 4 (noise plus the trigger)", pending)
	}
}
