package bridge

import (
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// An agent-sent self message is either our own outbound coming back or a peer
// instance of the same account. Neither is the owner asking for something, so it
// must not wake the agent — but it must still enter context, which is the existing
// context-vs-trigger split in enqueueMessage.
//
// The measured case (2026-09-17, self-chat, production build 636c8f008): a reply
// sent at 22:30:07 came back at 22:32:10 as is_self + messageAiSendFlag=DWS with the
// platform's rewrite applied, the echo filter's content leg missed it and its ID leg
// had no input yet, so our own reply created a round that only the model's own
// judgement stopped. These tests pin the deterministic rule that replaces that.

func agentSentTriggerEngine(t *testing.T, scope string) (*Engine, dingconfig.SubscriptionConfig) {
	t.Helper()
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-uid", OpenID: "self-open", Nick: "我"})
	// A long batch window keeps the message pending so the test can inspect the
	// trigger decision instead of racing a round.
	engine.SetBatchWindow(time.Hour)
	sub.Source = dingconfig.SourceConfig{Type: "user", Target: "self-uid", TargetOpenID: "self-open"}
	sub.TriggerScope = scope
	return engine, sub
}

func agentSentSelfMessage(id string, agentSent platformapi.AgentSentState) platformapi.Message {
	return platformapi.Message{
		ID: id, OpenMessageID: id, Sender: "我",
		SenderUserID: "self-uid", SenderOpenID: "self-open",
		Content: "已经处理", AgentSent: agentSent,
		CreateTimeUnixMilli: time.Now().UnixMilli(),
	}
}

func triggerState(t *testing.T, engine *Engine, sub dingconfig.SubscriptionConfig) (hasTrigger bool, pending int, triggerIDs []string) {
	t.Helper()
	w := engine.workerFor(sub)
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.hasTrigger, len(w.pendingMsgs), append([]string(nil), w.pendingTriggerIDs...)
}

func TestAgentSentSelfMessageDoesNotTrigger(t *testing.T) {
	cases := []struct {
		name        string
		scope       string
		msg         platformapi.Message
		wantTrigger bool
	}{
		{
			name: "our own echo in an all-scope subscription", scope: "all",
			msg:         agentSentSelfMessage("echo-1", platformapi.AgentSentYes),
			wantTrigger: false,
		},
		{
			name: "peer instance in an all-scope subscription", scope: "all",
			msg:         agentSentSelfMessage("peer-1", platformapi.AgentSentYes),
			wantTrigger: false,
		},
		{
			name: "agent-sent self message under others scope", scope: "others",
			msg:         agentSentSelfMessage("others-1", platformapi.AgentSentYes),
			wantTrigger: false,
		},
		{
			name: "owner opted into self-triggering", scope: "me",
			msg:         agentSentSelfMessage("me-1", platformapi.AgentSentYes),
			wantTrigger: true,
		},
		{
			name: "human-typed self message under me scope", scope: "me",
			msg:         agentSentSelfMessage("me-2", platformapi.AgentSentNo),
			wantTrigger: true,
		},
		{
			name: "human-typed self message under all scope", scope: "all",
			msg:         agentSentSelfMessage("all-human", platformapi.AgentSentNo),
			wantTrigger: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine, sub := agentSentTriggerEngine(t, tc.scope)
			engine.enqueueMessage(sub, tc.msg, false)

			hasTrigger, pending, triggerIDs := triggerState(t, engine, sub)
			if hasTrigger != tc.wantTrigger {
				t.Fatalf("hasTrigger = %v, want %v (triggerIDs=%v)", hasTrigger, tc.wantTrigger, triggerIDs)
			}
			// Context is preserved either way: suppressing the trigger must not drop
			// the message from the round's input.
			if pending != 1 {
				t.Fatalf("pending context messages = %d, want 1 (the message must still enter context)", pending)
			}
			if tc.wantTrigger && len(triggerIDs) == 0 {
				t.Fatal("a triggering message must be recorded in pendingTriggerIDs")
			}
			if !tc.wantTrigger && len(triggerIDs) != 0 {
				t.Fatalf("pendingTriggerIDs = %v, want none", triggerIDs)
			}
		})
	}
}

// TestAgentSentPeerMessageStillTriggers guards the other direction: the rule is
// about *self* messages. A message from somebody else that happens to be
// agent-sent (their own digital employee, a bot notification) is a normal trigger.
func TestAgentSentPeerMessageStillTriggers(t *testing.T) {
	engine, sub := agentSentTriggerEngine(t, "all")
	msg := platformapi.Message{
		ID: "peer-msg", OpenMessageID: "peer-msg", Sender: "对方",
		SenderUserID: "peer-uid", SenderOpenID: "peer-open",
		Content: "帮我查一下", AgentSent: platformapi.AgentSentYes,
		CreateTimeUnixMilli: time.Now().UnixMilli(),
	}
	engine.enqueueMessage(sub, msg, false)

	hasTrigger, pending, _ := triggerState(t, engine, sub)
	if !hasTrigger {
		t.Fatal("a non-self message must still trigger even when it is agent-sent")
	}
	if pending != 1 {
		t.Fatalf("pending = %d, want 1", pending)
	}
}

// TestAgentSentSelfTriggerRuleNeedsIdentity documents the deliberate interaction
// with identity degradation: the rule fires on the classifier's verdict, so when
// self identity is unavailable the message is not classified as self and the rule
// cannot fire — the trigger outcome stays exactly as before. (Note `SetSelfInfo(nil)`
// is a no-op by design, so "no identity" has to be constructed by never setting it.)
// Pinned so a future change to isSelfMessage semantics shows up here instead of
// silently changing which messages wake the agent.
func TestAgentSentSelfTriggerRuleNeedsIdentity(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	engine.SetBatchWindow(time.Hour)
	sub.Source = dingconfig.SourceConfig{Type: "user", Target: "self-uid", TargetOpenID: "self-open"}
	sub.TriggerScope = "all"

	msg := agentSentSelfMessage("no-identity", platformapi.AgentSentYes)
	engine.enqueueMessage(sub, msg, false)

	hasTrigger, pending, _ := triggerState(t, engine, sub)
	if !hasTrigger {
		t.Fatal("without self identity the message is not classified as self, so the rule cannot fire and the trigger outcome must stay as before")
	}
	if pending != 1 {
		t.Fatalf("pending = %d, want 1", pending)
	}
}

// TestAgentSentSelfTriggerRuleIgnoresVerifiedMention pins the one dimension this
// rule was never asserted on. The other two conditional passes in enqueueMessage do
// carry a verifiedMention exemption (verifiedWithoutIdentity for a missing self
// identity, and the keyword leg of matchesTrigger accepting the verdict when the
// keyword list contains {me}), so a reader expects this one to as
// well; it does not. A message DingTalk verified as addressing this account *and*
// stamped as agent-sent is therefore demoted to context-only.
//
// Whether that is the right call is an owner decision (recorded on MR 30025996,
// comment 246615336); what must not happen is that it stays an undeclared behaviour
// change. Adding `&& !verifiedMention` to the rule used to leave every test in this
// file green, so the decision was invisible in review.
func TestAgentSentSelfTriggerRuleIgnoresVerifiedMention(t *testing.T) {
	cases := []struct {
		name            string
		scope           string
		verifiedMention bool
		agentSent       platformapi.AgentSentState
		wantTrigger     bool
	}{
		{"verified mention + agent-sent self is still suppressed", "all", true, platformapi.AgentSentYes, false},
		{"unverified + agent-sent self is suppressed", "all", false, platformapi.AgentSentYes, false},
		{"verified mention + human-typed self still triggers", "all", true, platformapi.AgentSentNo, true},
		{"verified mention + agent-sent self under the me opt-in triggers", "me", true, platformapi.AgentSentYes, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine, sub := agentSentTriggerEngine(t, tc.scope)
			engine.enqueueMessage(sub, agentSentSelfMessage("vm-"+tc.scope, tc.agentSent), tc.verifiedMention)

			hasTrigger, pending, _ := triggerState(t, engine, sub)
			if hasTrigger != tc.wantTrigger {
				t.Fatalf("hasTrigger = %v, want %v (verifiedMention=%v, agentSent=%q, scope=%q)",
					hasTrigger, tc.wantTrigger, tc.verifiedMention, tc.agentSent, tc.scope)
			}
			if pending != 1 {
				t.Fatalf("pending context messages = %d, want 1: suppressing the trigger must not drop the message from context", pending)
			}
		})
	}
}

// TestAgentSentSelfRuleReachabilityByScope documents where the rule can actually
// fire, which is narrower than its comment reads. Only trigger_scope=all ever
// reaches it: "none" returns before the rule (and queues nothing), "others" already
// refuses every self message at shouldTrigger = !isSelf, and "me" is exempted by the
// rule itself as the owner's explicit opt-in. So on a deployment whose subscriptions
// are mostly the default "others", this rule changes nothing — which matters when
// reasoning about what the echo fix does and does not cover.
func TestAgentSentSelfRuleReachabilityByScope(t *testing.T) {
	cases := []struct {
		scope         string
		wantTrigger   bool
		wantPending   int
		wantReachable bool
	}{
		{scope: "none", wantTrigger: false, wantPending: 0, wantReachable: false},
		{scope: "others", wantTrigger: false, wantPending: 1, wantReachable: false},
		{scope: "me", wantTrigger: true, wantPending: 1, wantReachable: false},
		{scope: "all", wantTrigger: false, wantPending: 1, wantReachable: true},
	}
	for _, tc := range cases {
		t.Run("scope="+tc.scope, func(t *testing.T) {
			engine, sub := agentSentTriggerEngine(t, tc.scope)
			msg := agentSentSelfMessage("reach-"+tc.scope, platformapi.AgentSentYes)
			engine.enqueueMessage(sub, msg, false)

			hasTrigger, pending, _ := triggerState(t, engine, sub)
			if hasTrigger != tc.wantTrigger || pending != tc.wantPending {
				t.Fatalf("hasTrigger=%v pending=%v, want %v/%v", hasTrigger, pending, tc.wantTrigger, tc.wantPending)
			}

			// Reachability, not outcome: in the scopes where the rule cannot fire, a
			// human-typed self message must produce the same verdict, which is what
			// proves the agent-sent bit decided nothing there.
			engine2, sub2 := agentSentTriggerEngine(t, tc.scope)
			engine2.enqueueMessage(sub2, agentSentSelfMessage("reach-human-"+tc.scope, platformapi.AgentSentNo), false)
			humanTrigger, _, _ := triggerState(t, engine2, sub2)
			if got := humanTrigger == tc.wantTrigger; got != !tc.wantReachable {
				t.Fatalf("scope %q: agent-sent and human-typed self messages agree = %v, want %v "+
					"(agreement means the rule is not what decided the outcome)",
					tc.scope, got, !tc.wantReachable)
			}
		})
	}
}
