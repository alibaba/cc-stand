package bridge

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// Tests for the structured trigger matcher (docs/trigger-matcher-design.md), the
// pre-LLM gate. Three layers:
//
//   - matcher level: Engine.matchesTrigger over a synthetic message — operators,
//     groups, the {me} token, and every failure direction.
//   - gate level: Engine.enqueueMessage, observed the same way the agent sees it
//     (hasTrigger / pending context / pendingTriggerIDs), so the new condition
//     cannot quietly become a storage, batching or reaction filter.
//   - cost level: the bounded regex cache, including under -race.
//
// Every engine here comes from newRoundTestEngine, which registers no platform
// transport at all. That is the structural part of "zero external calls": the
// matcher is exercised on an engine that could not reach DWS, an LLM or a socket
// even if it tried, and it only ever reads fields already present on the message.

func triggerMatchEngine(t *testing.T, scope string, keywords []string, match *dingconfig.TriggerMatch) (*Engine, dingconfig.SubscriptionConfig) {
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
	sub.TriggerMatch = match
	return engine, sub
}

// syntheticCRNotice is the shape this feature exists to filter: a card whose
// body is boilerplate except for the review owner, so the discriminating
// conditions are the repository and whether the owner is this account.
func syntheticCRNotice(id, repo, reviewOwner string) platformapi.Message {
	body := "新建CR 通知\n标题：补充下单校验\n仓库：" + repo + "\n评审人：" + reviewOwner
	msg := peerMessage(id, body)
	msg.Platform = "dingtalkdws"
	return msg
}

func peerMessageFrom(id, sender, content string) platformapi.Message {
	msg := peerMessage(id, content)
	msg.Sender = sender
	return msg
}

func pendingReactionState(t *testing.T, engine *Engine, sub dingconfig.SubscriptionConfig) (queued, inflight int) {
	t.Helper()
	w := engine.workerFor(sub)
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.pendingReactions), w.pendingReactionAdds
}

// TestMatchesTriggerReducesToLegacyKeywordGate pins hard constraint 1 at the
// unit level: with no trigger_match configured, matchesTrigger must agree with
// the exact expression it replaced, for every combination of keyword list,
// message and mention verdict. The reference below is the old gate's formula
// copied verbatim from worker.go, so a change in the keyword leg has to change
// this test too.
func TestMatchesTriggerReducesToLegacyKeywordGate(t *testing.T) {
	engine, _ := triggerMatchEngine(t, "others", nil, nil)
	keywordLists := [][]string{
		nil, {}, {"帮忙"}, {"{me}"}, {"{me}", "帮忙"}, {"Code Review"}, {"", "帮忙"},
	}
	messages := []platformapi.Message{
		peerMessage("legacy-1", "帮我看下这个"),
		peerMessage("legacy-2", "CODE REVIEW 请安排"),
		peerMessage("legacy-3", "@本人甲 请看"),
		peerMessage("legacy-4", "普通群消息"),
		peerMessage("legacy-5", ""),
	}
	for _, keywords := range keywordLists {
		for _, verifiedMention := range []bool{false, true} {
			_, sub := triggerMatchEngine(t, "others", keywords, nil)
			for _, msg := range messages {
				verifiedMe := verifiedMention && subscriptionHasMeKeyword(sub)
				want := !(sub.HasTriggerKeywords() && !verifiedMe && !engine.matchesTriggerKeyword(sub, msg))
				if got := engine.matchesTrigger(sub, msg, verifiedMention); got != want {
					t.Fatalf("matchesTrigger(keywords=%v, mention=%v, content=%q) = %v, want %v",
						keywords, verifiedMention, msg.Content, got, want)
				}
			}
		}
	}
}

// TestTriggerMatchTargetShape is the configuration the work order is aimed at:
// 「正文含『新建CR』且 含『仓库：…』且 评审人含我」, so that a burst of CR
// notifications is filtered before any LLM call.
func TestTriggerMatchTargetShape(t *testing.T) {
	match := &dingconfig.TriggerMatch{All: []dingconfig.TriggerMatch{
		{Contains: "新建CR"},
		{Contains: "仓库：example-org/payments-service"},
		{Contains: "评审人：{me}"},
	}}
	cases := []struct {
		name        string
		msg         platformapi.Message
		wantTrigger bool
	}{
		{
			name:        "all three conditions hold",
			msg:         syntheticCRNotice("target-hit", "example-org/payments-service", "@本人甲"),
			wantTrigger: true,
		},
		{
			name:        "another reviewer is not my business",
			msg:         syntheticCRNotice("target-other-reviewer", "example-org/payments-service", "@同学乙"),
			wantTrigger: false,
		},
		{
			name:        "another repository is not my business",
			msg:         syntheticCRNotice("target-other-repo", "example-org/search-service", "@本人甲"),
			wantTrigger: false,
		},
		{
			name:        "not a new-CR notification",
			msg:         peerMessage("target-merged", "CR 已合并\n仓库：example-org/payments-service\n评审人：@本人甲"),
			wantTrigger: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine, sub := triggerMatchEngine(t, "others", nil, match)
			engine.enqueueMessage(sub, tc.msg, false)

			hasTrigger, pending, triggerIDs := triggerState(t, engine, sub)
			if hasTrigger != tc.wantTrigger {
				t.Fatalf("hasTrigger = %v, want %v (triggerIDs=%v)", hasTrigger, tc.wantTrigger, triggerIDs)
			}
			// The context-vs-trigger split is unchanged: a filtered notification is
			// still available to the round that a later legal trigger opens.
			if pending != 1 {
				t.Fatalf("pending context messages = %d, want 1", pending)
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

// TestTriggerMatchFilteredBurstStillFeedsContext models the measured motivation:
// many notifications arrive, one is mine. Only that one may open a round, and the
// rest must be in the round's input rather than dropped.
func TestTriggerMatchFilteredBurstStillFeedsContext(t *testing.T) {
	match := &dingconfig.TriggerMatch{All: []dingconfig.TriggerMatch{
		{Contains: "新建CR"},
		{Contains: "仓库：example-org/payments-service"},
		{Contains: "评审人：{me}"},
	}}
	engine, sub := triggerMatchEngine(t, "others", nil, match)

	for i := 0; i < 5; i++ {
		engine.enqueueMessage(sub, syntheticCRNotice(fmt.Sprintf("noise-%d", i), "example-org/payments-service", "@同学乙"), false)
	}
	hasTrigger, pending, triggerIDs := triggerState(t, engine, sub)
	if hasTrigger || len(triggerIDs) != 0 {
		t.Fatalf("notifications for other reviewers must not trigger: hasTrigger=%v triggerIDs=%v", hasTrigger, triggerIDs)
	}
	if pending != 5 {
		t.Fatalf("pending = %d, want 5 filtered notifications kept as context", pending)
	}

	engine.enqueueMessage(sub, syntheticCRNotice("mine", "example-org/payments-service", "@本人甲"), false)
	hasTrigger, pending, triggerIDs = triggerState(t, engine, sub)
	if !hasTrigger || len(triggerIDs) != 1 || triggerIDs[0] != "mine" {
		t.Fatalf("the notification addressed to this account must trigger exactly itself: hasTrigger=%v triggerIDs=%v", hasTrigger, triggerIDs)
	}
	if pending != 6 {
		t.Fatalf("pending = %d, want 6 (filtered burst plus the trigger)", pending)
	}
}

// TestTriggerMatchComposesWithKeywordsByAnd pins the composition rule: the two
// mechanisms are ANDed, so neither can widen the other. (They are not a
// replacement pair — an author who wants "keywords OR structured" would get a
// silently narrower subscription, which is why OR is not offered.)
func TestTriggerMatchComposesWithKeywordsByAnd(t *testing.T) {
	match := &dingconfig.TriggerMatch{Contains: "仓库：example-org/payments-service"}
	cases := []struct {
		name        string
		keywords    []string
		content     string
		wantTrigger bool
	}{
		{
			name: "keyword hit and structured hit trigger", keywords: []string{"新建CR"},
			content: "新建CR 仓库：example-org/payments-service", wantTrigger: true,
		},
		{
			name: "keyword hit alone is not enough", keywords: []string{"新建CR"},
			content: "新建CR 仓库：example-org/search-service", wantTrigger: false,
		},
		{
			name: "structured hit alone is not enough", keywords: []string{"新建CR"},
			content: "CR 已合并 仓库：example-org/payments-service", wantTrigger: false,
		},
		{
			name: "no keywords leaves the structured condition as the only gate", keywords: nil,
			content: "任意正文 仓库：example-org/payments-service", wantTrigger: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine, sub := triggerMatchEngine(t, "others", tc.keywords, match)
			engine.enqueueMessage(sub, peerMessage("compose-"+tc.name, tc.content), false)

			hasTrigger, pending, triggerIDs := triggerState(t, engine, sub)
			if hasTrigger != tc.wantTrigger {
				t.Fatalf("hasTrigger = %v, want %v (triggerIDs=%v)", hasTrigger, tc.wantTrigger, triggerIDs)
			}
			if pending != 1 {
				t.Fatalf("pending = %d, want 1: composing conditions must not filter storage", pending)
			}
		})
	}
}

// TestTriggerMatchGroups covers the group forms: all / any / one nesting level,
// each evaluated only over fields of the already-ingested message.
func TestTriggerMatchGroups(t *testing.T) {
	sender := func(values ...string) dingconfig.TriggerMatch {
		return dingconfig.TriggerMatch{Field: dingconfig.TriggerMatchFieldSender, In: values}
	}
	nested := &dingconfig.TriggerMatch{All: []dingconfig.TriggerMatch{
		{Contains: "新建CR"},
		{Any: []dingconfig.TriggerMatch{
			{Contains: "仓库：example-org/payments-service"},
			{Contains: "仓库：example-org/order-service"},
		}},
	}}
	cases := []struct {
		name  string
		match *dingconfig.TriggerMatch
		msg   platformapi.Message
		want  bool
	}{
		{
			name:  "nested any accepts the second alternative",
			match: nested,
			msg:   peerMessage("grp-1", "新建CR 仓库：example-org/order-service"), want: true,
		},
		{
			name:  "nested any rejects a third repository",
			match: nested,
			msg:   peerMessage("grp-2", "新建CR 仓库：example-org/search-service"), want: false,
		},
		{
			name:  "any over senders",
			match: &dingconfig.TriggerMatch{Any: []dingconfig.TriggerMatch{sender("同学乙"), sender("同学丙")}},
			msg:   peerMessageFrom("grp-3", "同学丙", "任意正文"), want: true,
		},
		{
			name:  "any over senders that are not listed",
			match: &dingconfig.TriggerMatch{Any: []dingconfig.TriggerMatch{sender("同学乙"), sender("同学丙")}},
			msg:   peerMessageFrom("grp-4", "同学丁", "任意正文"), want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine, sub := triggerMatchEngine(t, "others", nil, tc.match)
			got, reason := engine.evaluateTriggerNode(*tc.match, tc.msg, false)
			if got != tc.want {
				t.Fatalf("evaluateTriggerNode = %v, want %v", got, tc.want)
			}
			if reason != "" {
				t.Fatalf("unexpected undecidable condition: %s", reason)
			}

			engine.enqueueMessage(sub, tc.msg, false)
			hasTrigger, pending, _ := triggerState(t, engine, sub)
			if hasTrigger != tc.want || pending != 1 {
				t.Fatalf("gate hasTrigger=%v pending=%d, want %v/1", hasTrigger, pending, tc.want)
			}
		})
	}
}

// TestTriggerMatchOperators pins each operator's semantics, including the two
// that are easy to get wrong: contains is case-insensitive (matching the existing
// keyword leg) while matches is a raw RE2 pattern that defaults to case-sensitive
// (the author writes (?i) when they want otherwise), and not_in is a blacklist
// whose empty field value is not in the list.
func TestTriggerMatchOperators(t *testing.T) {
	cases := []struct {
		name  string
		match dingconfig.TriggerMatch
		msg   platformapi.Message
		want  bool
	}{
		{
			name:  "contains is case-insensitive on content",
			match: dingconfig.TriggerMatch{Contains: "task-intake"},
			msg:   peerMessage("op-1", "TASK-INTAKE 有新任务"), want: true,
		},
		{
			name:  "contains on content does not cover sender",
			match: dingconfig.TriggerMatch{Contains: "同学乙"},
			msg:   peerMessage("op-2", "正文里没有这个名字"), want: false,
		},
		{
			name:  "contains on sender",
			match: dingconfig.TriggerMatch{Field: dingconfig.TriggerMatchFieldSender, Contains: "同学"},
			msg:   peerMessage("op-3", "任意正文"), want: true,
		},
		{
			name:  "contains on sender_user_id",
			match: dingconfig.TriggerMatch{Field: dingconfig.TriggerMatchFieldSenderUserID, Contains: "peer-uid"},
			msg:   peerMessage("op-4", "任意正文"), want: true,
		},
		{
			name:  "matches is case-sensitive RE2 by default",
			match: dingconfig.TriggerMatch{Matches: `^CR-\d+ `},
			msg:   peerMessage("op-5", "CR-1024 请评审"), want: true,
		},
		{
			name:  "matches rejects the other case without (?i)",
			match: dingconfig.TriggerMatch{Matches: `^cr-\d+ `},
			msg:   peerMessage("op-6", "CR-1024 请评审"), want: false,
		},
		{
			name:  "matches with (?i) opt-in",
			match: dingconfig.TriggerMatch{Matches: `(?i)^cr-\d+ `},
			msg:   peerMessage("op-7", "CR-1024 请评审"), want: true,
		},
		{
			name:  "matches runs against the raw field value",
			match: dingconfig.TriggerMatch{Field: dingconfig.TriggerMatchFieldOpenMessageID, Matches: `^omid-`},
			msg: func() platformapi.Message {
				m := peerMessage("op-8", "任意正文")
				m.OpenMessageID = "omid-77"
				return m
			}(), want: true,
		},
		{
			name:  "in is an exact case-insensitive comparison, not a substring",
			match: dingconfig.TriggerMatch{Field: dingconfig.TriggerMatchFieldSender, In: []string{"同学乙"}},
			msg:   peerMessage("op-9", "任意正文"), want: true,
		},
		{
			name:  "in rejects a substring of a listed value",
			match: dingconfig.TriggerMatch{Field: dingconfig.TriggerMatchFieldSender, In: []string{"同学乙的助手"}},
			msg:   peerMessage("op-10", "任意正文"), want: false,
		},
		{
			name:  "in on platform",
			match: dingconfig.TriggerMatch{Field: dingconfig.TriggerMatchFieldPlatform, In: []string{"dingtalkdws"}},
			msg: func() platformapi.Message {
				m := peerMessage("op-11", "任意正文")
				m.Platform = "dingtalkdws"
				return m
			}(), want: true,
		},
		{
			name:  "not_in rejects a listed sender",
			match: dingconfig.TriggerMatch{Field: dingconfig.TriggerMatchFieldSenderUserID, NotIn: []string{"peer-uid"}},
			msg:   peerMessage("op-12", "任意正文"), want: false,
		},
		{
			name:  "not_in admits an unlisted sender",
			match: dingconfig.TriggerMatch{Field: dingconfig.TriggerMatchFieldSenderUserID, NotIn: []string{"other-uid"}},
			msg:   peerMessage("op-13", "任意正文"), want: true,
		},
		{
			// A blacklist is not a whitelist: an absent field value is not a listed
			// value, so it passes. Configurations that must not admit unknown senders
			// need the in form instead.
			name:  "not_in admits an empty field value",
			match: dingconfig.TriggerMatch{Field: dingconfig.TriggerMatchFieldSenderUserID, NotIn: []string{"other-uid"}},
			msg:   func() platformapi.Message { m := peerMessage("op-14", "任意正文"); m.SenderUserID = ""; return m }(), want: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine, _ := triggerMatchEngine(t, "others", nil, nil)
			got, reason := engine.evaluateTriggerNode(tc.match, tc.msg, false)
			if reason != "" {
				t.Fatalf("unexpected undecidable condition: %s", reason)
			}
			if got != tc.want {
				t.Fatalf("evaluateTriggerNode = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestTriggerMatchMeToken pins the {me} identity expansion and its interaction
// with the DWS verified-mention verdict.
//
// The rule is deliberately narrower than "a verified mention satisfies any
// condition": a verified mention is the witness only for a condition that IS the
// token. For a compound condition such as 评审人：{me} the mention verdict says
// nothing about the surrounding text, and accepting it would widen the condition
// — the opposite of what a pre-LLM filter is for.
func TestTriggerMatchMeToken(t *testing.T) {
	meOnly := &dingconfig.TriggerMatch{Contains: dingconfig.TriggerMatchMeToken}
	reviewerIsMe := &dingconfig.TriggerMatch{Contains: "评审人：" + dingconfig.TriggerMatchMeToken}
	cases := []struct {
		name            string
		match           *dingconfig.TriggerMatch
		content         string
		verifiedMention bool
		want            bool
		wantReason      string
	}{
		{
			name: "expands to the account name in the body", match: meOnly,
			content: "@本人甲 请看", want: true,
		},
		{
			name: "no mention text and no verdict does not match", match: meOnly,
			content: "普通群消息", want: false,
		},
		{
			name: "a verified mention is the witness for a bare token", match: meOnly,
			content: "卡片正文没有 @占位", verifiedMention: true, want: true,
		},
		{
			name: "a verified mention does not satisfy a compound condition", match: reviewerIsMe,
			content: "新建CR 评审人：@同学乙", verifiedMention: true, want: false,
		},
		{
			name: "a compound condition still matches on the expanded name", match: reviewerIsMe,
			content: "新建CR 评审人：@本人甲", want: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine, _ := triggerMatchEngine(t, "others", nil, nil)
			got, reason := engine.evaluateTriggerNode(*tc.match, peerMessage("me-"+tc.name, tc.content), tc.verifiedMention)
			if reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q", reason, tc.wantReason)
			}
			if got != tc.want {
				t.Fatalf("evaluateTriggerNode = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestTriggerMatchMeTokenWithoutIdentity pins the one condition that cannot be
// decided at runtime: {me} with no self identity for the message's profile. It
// must not silently match (widening) nor silently vanish — it reports a reason,
// matchesTrigger logs it, and the deterministic direction is "not matching".
func TestTriggerMatchMeTokenWithoutIdentity(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	engine.SetBatchWindow(time.Hour)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-synthetic"}
	sub.TriggerScope = "others"
	sub.TriggerMatch = &dingconfig.TriggerMatch{Contains: dingconfig.TriggerMatchMeToken}

	msg := peerMessage("no-identity-me", "@任何人 请看")
	matched, reason := engine.evaluateTriggerNode(*sub.TriggerMatch, msg, false)
	if matched {
		t.Fatal("without self identity {me} must not match")
	}
	if !strings.Contains(reason, "no self identity") {
		t.Fatalf("reason = %q, want the missing-identity reason", reason)
	}

	engine.enqueueMessage(sub, msg, false)
	hasTrigger, pending, triggerIDs := triggerState(t, engine, sub)
	if hasTrigger || len(triggerIDs) != 0 {
		t.Fatalf("undecidable condition must fail closed: hasTrigger=%v triggerIDs=%v", hasTrigger, triggerIDs)
	}
	if pending != 1 {
		t.Fatalf("pending = %d, want 1: the message still enters context", pending)
	}

	// A bare token without identity, but with a DWS verified mention, is still
	// decidable: the platform answered the question the expansion would have.
	if matched, reason := engine.evaluateTriggerNode(*sub.TriggerMatch, msg, true); !matched || reason != "" {
		t.Fatalf("verified mention must decide a bare token without identity: matched=%v reason=%q", matched, reason)
	}
}

// TestTriggerMatchMeOnlySubscriptionReachesTheWitnessBranch is the regression
// test for a call-site defect found on review of the change adding this file:
// matchesTrigger's third parameter must be the RAW DWS verdict, and
// enqueueMessage passed a verifiedMe (the verdict already conjoined with
// subscriptionHasMeKeyword) instead. The two legs need different things from
// that value, so the conjunction inside the keyword leg leaked into the
// trigger_match leg and the witness branch — "a verified mention decides a bare
// {me} condition" — became unreachable for any subscription whose keyword list
// does not contain {me}. A subscription with no keyword list at all is the
// cleanest instance: it has nothing to conjoin with, so its {me} condition
// could only ever be satisfied by text in the body, never by the platform's own
// verdict.
//
// The matcher-level tests cannot catch this: they call matchesTrigger directly
// with the raw verdict, which IS the contract the production call site broke.
// So this test goes only through the gate and reads the outcome the way the
// agent does (hasTrigger / pending context / pendingTriggerIDs).
func TestTriggerMatchMeOnlySubscriptionReachesTheWitnessBranch(t *testing.T) {
	meOnly := &dingconfig.TriggerMatch{Contains: dingconfig.TriggerMatchMeToken}
	// A card whose body never spells the account name: the mention exists only
	// in DWS's list-mentions verdict, which is the whole reason the witness
	// branch is needed.
	const bodyWithoutMention = "新建CR 通知\n标题：补充下单校验\n仓库：example-org/payments-service"

	t.Run("a verified mention decides the bare token", func(t *testing.T) {
		engine, sub := triggerMatchEngine(t, "others", nil, meOnly)
		engine.enqueueMessage(sub, peerMessage("me-only-verified", bodyWithoutMention), true)

		hasTrigger, pending, triggerIDs := triggerState(t, engine, sub)
		if !hasTrigger || len(triggerIDs) != 1 || triggerIDs[0] != "me-only-verified" {
			t.Fatalf("the platform verdict must reach the witness branch: hasTrigger=%v triggerIDs=%v", hasTrigger, triggerIDs)
		}
		if pending != 1 {
			t.Fatalf("pending context messages = %d, want 1", pending)
		}
	})

	t.Run("identity without a verdict is not a witness", func(t *testing.T) {
		// The engine knows the account's name (triggerMatchEngine sets it), so
		// {me} is expandable — but with no mention in the body and no verdict
		// there is nothing for it to expand into.
		engine, sub := triggerMatchEngine(t, "others", nil, meOnly)
		engine.enqueueMessage(sub, peerMessage("me-only-unverified", bodyWithoutMention), false)

		hasTrigger, pending, triggerIDs := triggerState(t, engine, sub)
		if hasTrigger || len(triggerIDs) != 0 {
			t.Fatalf("an expandable identity alone must not match: hasTrigger=%v triggerIDs=%v", hasTrigger, triggerIDs)
		}
		if pending != 1 {
			t.Fatalf("pending = %d, want 1: a non-triggering message still enters context", pending)
		}
	})

	t.Run("a keyword list without {me} keeps its own gate", func(t *testing.T) {
		// The other direction of the same contract: the raw verdict must not
		// leak into the keyword leg either. Verified mention cannot stand in for
		// a custom keyword, so the keyword leg alone blocks this message even
		// though the trigger_match leg would accept it.
		engine, sub := triggerMatchEngine(t, "others", []string{"帮忙"}, meOnly)
		engine.enqueueMessage(sub, peerMessage("me-only-keyword-miss", bodyWithoutMention), true)

		hasTrigger, _, triggerIDs := triggerState(t, engine, sub)
		if hasTrigger || len(triggerIDs) != 0 {
			t.Fatalf("verified mention must not bypass the keyword leg: hasTrigger=%v triggerIDs=%v", hasTrigger, triggerIDs)
		}
	})
}

// TestTriggerMatchUnvalidatedConfigFailsClosed covers the paths that Validate
// rejects at save time but that a hand-edited config file or a future caller
// could still reach. Every one of them must return a definite "not matching"
// plus a reason, never a panic and never a silent pass.
func TestTriggerMatchUnvalidatedConfigFailsClosed(t *testing.T) {
	cases := []struct {
		name       string
		match      dingconfig.TriggerMatch
		wantReason string
	}{
		{
			name:       "uncompilable regex",
			match:      dingconfig.TriggerMatch{Matches: "([unclosed"},
			wantReason: "invalid regular expression",
		},
		{
			name:       "unknown field",
			match:      dingconfig.TriggerMatch{Field: "sender_nick", Contains: "同学乙"},
			wantReason: "unknown field",
		},
		{
			name:       "condition node with no operator",
			match:      dingconfig.TriggerMatch{},
			wantReason: "empty condition",
		},
		{
			name:       "empty group node",
			match:      dingconfig.TriggerMatch{All: []dingconfig.TriggerMatch{}},
			wantReason: "empty condition",
		},
		{
			name:       "empty in list",
			match:      dingconfig.TriggerMatch{In: []string{}},
			wantReason: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine, _ := triggerMatchEngine(t, "others", nil, nil)
			got, reason := engine.evaluateTriggerNode(tc.match, peerMessage("unvalidated-"+tc.name, "新建CR 仓库：example-org/payments-service"), false)
			if got {
				t.Fatalf("an undecidable or empty condition must not match")
			}
			if tc.wantReason != "" && !strings.Contains(reason, tc.wantReason) {
				t.Fatalf("reason = %q, want it to contain %q", reason, tc.wantReason)
			}
		})
	}
}

// TestTriggerMatchSuppressionAlsoSuppressesReactions pins the knock-on effect on
// the neighbouring gate: reaction_scope: triggered is derived from the trigger
// verdict, so a message filtered by trigger_match cannot be acknowledged with a
// reaction either. Nothing new is invented here — the point is that the new
// condition sits upstream of shouldReact rather than beside it.
func TestTriggerMatchSuppressionAlsoSuppressesReactions(t *testing.T) {
	match := &dingconfig.TriggerMatch{Contains: "仓库：example-org/payments-service"}
	engine, sub := triggerMatchEngine(t, "others", nil, match)
	sub.ReactionScope = dingconfig.ReactionScopeTriggered
	sub.ReactionEmoji = "DONE"

	engine.enqueueMessage(sub, peerMessage("react-suppressed", "新建CR 仓库：example-org/search-service"), false)
	if hasTrigger, _, _ := triggerState(t, engine, sub); hasTrigger {
		t.Fatal("precondition: the message must be filtered by trigger_match")
	}
	if queued, inflight := pendingReactionState(t, engine, sub); queued != 0 || inflight != 0 {
		t.Fatalf("queued=%d inflight=%d, want no reaction for a filtered message", queued, inflight)
	}

	engine.enqueueMessage(sub, peerMessage("react-allowed", "新建CR 仓库：example-org/payments-service"), false)
	if hasTrigger, _, _ := triggerState(t, engine, sub); !hasTrigger {
		t.Fatal("precondition: the matching message must trigger")
	}
}

// TestTriggerRegexCacheIsBounded pins hard constraint 4 for the cache: it is
// capped, a reset leaves it working, and a pattern that failed to compile is
// never stored as if it had succeeded.
func TestTriggerRegexCacheIsBounded(t *testing.T) {
	var cache triggerRegexCache
	for i := 0; i < maxTriggerRegexCacheEntries*2; i++ {
		pattern := fmt.Sprintf("^pattern-%d$", i)
		compiled, ok := cache.compile(pattern)
		if !ok || !compiled.MatchString(strings.Trim(pattern, "^$")) {
			t.Fatalf("pattern %q did not compile or did not match", pattern)
		}
	}
	cache.mu.Lock()
	size := len(cache.entries)
	cache.mu.Unlock()
	if size > maxTriggerRegexCacheEntries {
		t.Fatalf("cache holds %d entries, want at most %d", size, maxTriggerRegexCacheEntries)
	}
	if _, ok := cache.compile("([unclosed"); ok {
		t.Fatal("an uncompilable pattern must never be reported as compiled")
	}
}

// TestTriggerMatchConcurrentEvaluation runs the matcher from several goroutines
// so `go test ./bridge -race` exercises the shared regex cache. Polling and
// tests can both reach it, and the cache is the only mutable state in the path.
func TestTriggerMatchConcurrentEvaluation(t *testing.T) {
	match := &dingconfig.TriggerMatch{All: []dingconfig.TriggerMatch{
		{Matches: `^CR-\d+ `},
		{Field: dingconfig.TriggerMatchFieldSender, In: []string{"同学乙"}},
	}}
	engine, sub := triggerMatchEngine(t, "others", nil, match)

	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 32; i++ {
				msg := peerMessage(fmt.Sprintf("concurrent-%d-%d", worker, i), fmt.Sprintf("CR-%d 请评审", i))
				if !engine.matchesTrigger(sub, msg, false) {
					t.Errorf("worker %d: matching message was filtered", worker)
					return
				}
				if engine.matchesTrigger(sub, peerMessage("concurrent-miss", "无关正文"), false) {
					t.Errorf("worker %d: non-matching message passed", worker)
					return
				}
			}
		}(worker)
	}
	wg.Wait()
}

// An undecidable condition inside an `all` group must keep its reason. The group
// verdict is already false either way, but "false because the body lacks X" and
// "false because nobody could decide" are different facts and only the second is
// actionable: matchesTrigger logs exactly that reason, so dropping it turned a
// missing self identity into a silent non-trigger with zero log lines
// (review 248312467).
func TestTriggerMatchAllGroupKeepsUndecidableReason(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	engine.SetBatchWindow(time.Hour)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-synthetic"}
	sub.TriggerScope = "others"
	msg := peerMessage("all-group-me", "新建CR 通知：请看")
	me := dingconfig.TriggerMatchMeToken

	trees := map[string]*dingconfig.TriggerMatch{
		"bare":   {Contains: me},
		"all":    {All: []dingconfig.TriggerMatch{{Contains: "新建CR"}, {Contains: me}}},
		"any":    {Any: []dingconfig.TriggerMatch{{Contains: "不存在的字样"}, {Contains: me}}},
		"nested": {All: []dingconfig.TriggerMatch{{Contains: "新建CR"}, {Any: []dingconfig.TriggerMatch{{Contains: "也不存在"}, {Contains: me}}}}},
	}
	for name, tree := range trees {
		t.Run(name, func(t *testing.T) {
			matched, reason := engine.evaluateTriggerNode(*tree, msg, false)
			if matched {
				t.Fatal("without self identity {me} must not match")
			}
			if !strings.Contains(reason, "no self identity") {
				t.Fatalf("reason = %q, want the missing-identity reason", reason)
			}
			// The reason is only useful if it reaches the log.
			sub.TriggerMatch = tree
			logged := captureWarnLog(t, func() {
				if engine.matchesTrigger(sub, msg, false) {
					t.Fatal("matchesTrigger reported a match")
				}
			})
			if !strings.Contains(logged, "no self identity") {
				t.Fatalf("nothing logged for an undecidable condition: %q", logged)
			}
		})
	}

	// An ordinary non-match must stay quiet, or the warning stops being a signal.
	t.Run("ordinary non-match is not logged", func(t *testing.T) {
		sub.TriggerMatch = &dingconfig.TriggerMatch{All: []dingconfig.TriggerMatch{{Contains: "新建CR"}, {Contains: "别的字样"}}}
		logged := captureWarnLog(t, func() {
			if engine.matchesTrigger(sub, msg, false) {
				t.Fatal("unexpected match")
			}
		})
		if logged != "" {
			t.Fatalf("ordinary non-match logged: %q", logged)
		}
	})
}

func captureWarnLog(t *testing.T, fn func()) string {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	defer slog.SetDefault(prev)
	fn()
	return buf.String()
}
