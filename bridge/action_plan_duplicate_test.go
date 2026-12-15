package bridge

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// The incident behind these tests, measured on 2026-09-16: one member conversation
// got two nearly identical replies six seconds apart from two different items —
// the round item and its execution sibling — each with its own Action Plan, both
// batch-approved. 12 of the 18 adapted subscriptions here are `approval`, so that
// is the normal path, not an edge case.

const duplicateTestConversation = "conversation-plan"

func seedPendingReplyPlan(t *testing.T, engine *Engine, itemID, actionID, anchor string, approved bool) Action {
	t.Helper()
	action := Action{ActionID: actionID, ActionRequest: ActionRequest{
		Ref: "reply", Type: ActionTypeReply, AnchorMessageID: anchor, Content: "第二条回复",
	}}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.ActionPlan = &ActionPlan{ItemID: itemID, PlanID: "plan-dup", Revision: i.Revision, Actions: []Action{action}}
		i.ActionAttempts = []ActionAttempt{{
			PlanID: "plan-dup", ActionID: actionID, Type: ActionTypeReply, Status: ActionDeliveryPending,
		}}
		i.ActionPlanApproved = approved
		i.Status = StatusProcessing
	})
	return action
}

func seedSiblingReply(t *testing.T, engine *Engine, sub dingconfig.SubscriptionConfig, id, originItemID, actionID string, opts func(*InboxItem, *ActionAttempt)) *InboxItem {
	t.Helper()
	sibling := newRoundItem(sub, nil, nil)
	sibling.ID = id
	sibling.OriginItemID = originItemID
	sibling.Status = StatusSent
	sibling.ActionPlan = &ActionPlan{PlanID: "plan-sib", Actions: []Action{{
		ActionID: actionID, ActionRequest: ActionRequest{Type: ActionTypeReply, AnchorMessageID: "m-a", Content: "第一条回复"},
	}}}
	sentAt := time.Now().Add(-6 * time.Second)
	sibling.ActionAttempts = []ActionAttempt{{
		PlanID: "plan-sib", ActionID: actionID, Type: ActionTypeReply,
		Status: ActionDeliverySent, SentAt: &sentAt, StartedAt: &sentAt,
		RemoteConversationID: duplicateTestConversation, RemoteMessageID: "msg-first",
	}}
	if opts != nil {
		opts(sibling, &sibling.ActionAttempts[0])
	}
	if err := engine.store.UpsertItem(sibling); err != nil {
		t.Fatal(err)
	}
	return engine.store.ItemSnapshot(id)
}

// duplicateGateBasis exposes which judgement linked the two items. Basis only
// reaches the WARN log today (it is not persisted on the attempt), so an in-package
// read is the only way a test can tell the origin link from the fallback.
func duplicateGateBasis(t *testing.T, engine *Engine, sub dingconfig.SubscriptionConfig, itemID string, action Action) (sameTurnDuplicate, bool) {
	t.Helper()
	return engine.findSameTurnDeliveredReply(sub, engine.store.ItemSnapshot(itemID), action)
}

func runDuplicateGate(t *testing.T, engine *Engine, sub dingconfig.SubscriptionConfig, itemID string, action Action) bool {
	t.Helper()
	skipped, err := engine.skipActionPlanReplyForDuplicateTurn(context.Background(), sub, engine.store.ItemSnapshot(itemID), action)
	if err != nil {
		t.Fatalf("skipActionPlanReplyForDuplicateTurn: %v", err)
	}
	return skipped
}

func TestDuplicateGateBlocksOriginLinkedSibling(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
	action := seedPendingReplyPlan(t, engine, itemID, "action-second", "m-a", false)
	// The execution sibling of this round, linked ONLY by P8's stored origin link: its
	// anchor differs, its attempt carries no conversation and its trigger set is
	// disjoint, so the conversation/anchor fallback cannot fire. Without that this case
	// does not test what its name claims — the shared fixture used to satisfy both
	// judgements, so breaking the origin link left it green (measured: mutating both
	// `==` operands in findSameTurnDeliveredReply kept this test passing and only
	// reddened the window/state case and the archived-basis assertion).
	siblingID := sub.ID + "-exec-abc"
	seedSiblingReply(t, engine, sub, siblingID, itemID, "action-first", func(i *InboxItem, a *ActionAttempt) {
		i.ActionPlan.Actions[0].AnchorMessageID = "m-unrelated"
		i.TriggeredMessageIDs = []string{"m-nothing-in-common"}
		a.RemoteConversationID = ""
	})

	// Control first: with the origin link gone nothing may block, which is what makes
	// the assertion below about the link rather than about the fixture.
	engine.updateItem(siblingID, func(i *InboxItem) { i.OriginItemID = "" })
	if runDuplicateGate(t, engine, sub, itemID, action) {
		t.Fatal("without the origin link this pair shares no anchor, no conversation and no trigger id, so the gate must not block")
	}
	if got := engine.store.ItemSnapshot(itemID).ActionAttempts[0]; got.Status != ActionDeliveryPending {
		t.Fatalf("attempt status = %q after the unlinked control run, want it left alone", got.Status)
	}
	engine.updateItem(siblingID, func(i *InboxItem) { i.OriginItemID = itemID })

	if !runDuplicateGate(t, engine, sub, itemID, action) {
		t.Fatal("a same-turn sibling that already delivered must block the second reply")
	}
	if duplicate, ok := duplicateGateBasis(t, engine, sub, itemID, action); !ok || duplicate.Basis != "origin_link" || duplicate.Archived {
		t.Fatalf("findSameTurnDeliveredReply = %+v, %v; want basis origin_link from the current view", duplicate, ok)
	}
	got := engine.store.ItemSnapshot(itemID)
	attempt := got.ActionAttempts[0]
	if attempt.Status != ActionDeliverySkipped {
		t.Fatalf("attempt status = %q, want skipped", attempt.Status)
	}
	// DO6 / R8: the reason must be machine-readable, and the reference must let an
	// operator verify it without reading prose.
	if attempt.DeliveryBlockedReason != DeliveryBlockedDuplicateSameTurn {
		t.Fatalf("DeliveryBlockedReason = %q, want %q", attempt.DeliveryBlockedReason, DeliveryBlockedDuplicateSameTurn)
	}
	if attempt.DeliveryBlockedRef != sub.ID+"-exec-abc#action-first" {
		t.Fatalf("DeliveryBlockedRef = %q, want the sibling item#action", attempt.DeliveryBlockedRef)
	}
	// Unlike the owner-reply gate this must NOT ignore the round: the round did
	// produce an answer, it just must not be the second voice.
	if got.Status == StatusIgnored {
		t.Fatalf("item status = %q, the duplicate gate must not ignore the round", got.Status)
	}
	if got.Decision != nil && got.Decision.Action == "ignore" {
		t.Fatalf("decision = %+v, the duplicate gate must not fabricate an ignore decision", got.Decision)
	}
}

// TestDuplicateGateOriginLinkIsBidirectional covers the OTHER direction of the origin
// link: the current item pointing at an already-delivered sibling. Production writes it
// (bridge/worker.go sets item.OriginItemID for execution-result and progress rounds, and
// execution_sessions.go carries it across sessions), and findSameTurnDeliveredReply's own
// comment names both directions — but until this case existed no gate test exercised the
// second one: every fixture in this family sets OriginItemID on the SIBLING (or clears it),
// so the disjunct was permanently false in the sample.
//
// Measured on both sides of that change, and both rows carry their tree because the first
// one reads as a licence to delete this case and means the opposite (same shape as
// echo_window_invariant_test.go). Mutation = drop the item→sibling disjunct
// (`item.OriginItemID == sibling.ID` → false); scoped suite = the command listed under the
// origin-link mutation red-list table in docs/duplicate-outbound-gate-design.md:
//   - before this case existed — any tree where
//     `git grep -q TestDuplicateGateOriginLinkIsBidirectional -- bridge` is false, e.g.
//     3a693c185 — the mutation left the whole scoped suite green;
//   - since this case was added, the same mutation reddens exactly this test (1 leaf), and
//     the first-direction control reddens 4. This case is that mutation's only catch.
//
// Same defect family as the fixture-sharing one this file already fixed twice — a claim of
// coverage the fixture cannot actually reach.
func TestDuplicateGateOriginLinkIsBidirectional(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
	siblingID := sub.ID + "-rdl-first"

	// The current item carries the link; the sibling does not. Everything the fallback
	// judgement could use is made disjoint (anchor, trigger set, conversation) so a block
	// can only come from the item→sibling direction.
	engine.updateItem(itemID, func(i *InboxItem) {
		i.OriginItemID = siblingID
		i.TriggeredMessageIDs = []string{"m-later"}
	})
	action := seedPendingReplyPlan(t, engine, itemID, "action-second", "m-a", false)
	seedSiblingReply(t, engine, sub, siblingID, "", "action-first", func(i *InboxItem, a *ActionAttempt) {
		i.OriginItemID = ""
		i.ActionPlan.Actions[0].AnchorMessageID = "m-unrelated"
		i.TriggeredMessageIDs = []string{"m-nothing-in-common"}
		a.RemoteConversationID = ""
	})

	// Control: with the link removed nothing may block, which is what makes the
	// assertion below about the item→sibling direction rather than about the fixture.
	engine.updateItem(itemID, func(i *InboxItem) { i.OriginItemID = "" })
	if runDuplicateGate(t, engine, sub, itemID, action) {
		t.Fatal("without any origin link this pair shares no anchor, no conversation and no trigger id, so the gate must not block")
	}
	if got := engine.store.ItemSnapshot(itemID).ActionAttempts[0]; got.Status != ActionDeliveryPending {
		t.Fatalf("attempt status = %q after the unlinked control run, want it left alone", got.Status)
	}

	engine.updateItem(itemID, func(i *InboxItem) { i.OriginItemID = siblingID })
	if !runDuplicateGate(t, engine, sub, itemID, action) {
		t.Fatal("an origin link from the CURRENT item to a delivered sibling must block the second reply")
	}
	if duplicate, ok := duplicateGateBasis(t, engine, sub, itemID, action); !ok || duplicate.Basis != "origin_link" || duplicate.Archived {
		t.Fatalf("findSameTurnDeliveredReply = %+v, %v; want basis origin_link from the current view", duplicate, ok)
	}
	attempt := engine.store.ItemSnapshot(itemID).ActionAttempts[0]
	if attempt.Status != ActionDeliverySkipped || attempt.DeliveryBlockedReason != DeliveryBlockedDuplicateSameTurn {
		t.Fatalf("attempt = %+v, want skipped with the machine-readable duplicate reason", attempt)
	}
	if attempt.DeliveryBlockedRef != siblingID+"#action-first" {
		t.Fatalf("DeliveryBlockedRef = %q, want the sibling item#action", attempt.DeliveryBlockedRef)
	}
}

func TestDuplicateGateFallbackNeedsSharedAnchorOrTrigger(t *testing.T) {
	t.Run("shared trigger messages block", func(t *testing.T) {
		engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
		engine.updateItem(itemID, func(i *InboxItem) { i.TriggeredMessageIDs = []string{"m-a"} })
		action := seedPendingReplyPlan(t, engine, itemID, "action-second", "m-a", false)
		// No origin link (pre-P8 item or a recovery path), but the same conversation
		// and an overlapping trigger set.
		seedSiblingReply(t, engine, sub, sub.ID+"-rdl-old", "", "action-first", func(i *InboxItem, _ *ActionAttempt) {
			i.TriggeredMessageIDs = []string{"m-a"}
		})

		if !runDuplicateGate(t, engine, sub, itemID, action) {
			t.Fatal("same conversation plus a shared trigger must block the second reply")
		}
		if got := engine.store.ItemSnapshot(itemID).ActionAttempts[0]; got.DeliveryBlockedRef != sub.ID+"-rdl-old#action-first" {
			t.Fatalf("DeliveryBlockedRef = %q, want the fallback sibling", got.DeliveryBlockedRef)
		}
	})

	t.Run("unrelated follow-up in the same conversation does not block", func(t *testing.T) {
		engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
		engine.updateItem(itemID, func(i *InboxItem) { i.TriggeredMessageIDs = []string{"m-later"} })
		action := seedPendingReplyPlan(t, engine, itemID, "action-second", "m-later", false)
		seedSiblingReply(t, engine, sub, sub.ID+"-rdl-earlier", "", "action-first", func(i *InboxItem, a *ActionAttempt) {
			i.TriggeredMessageIDs = []string{"m-a"}
			// A different anchor on the sibling's own action, so neither judgement
			// links the two: this is a follow-up answer, not a duplicate (DF1).
			i.ActionPlan.Actions[0].AnchorMessageID = "m-a"
			_ = a
		})

		if runDuplicateGate(t, engine, sub, itemID, action) {
			t.Fatal("a later turn in the same conversation must not be blocked")
		}
		if got := engine.store.ItemSnapshot(itemID).ActionAttempts[0]; got.Status != ActionDeliveryPending {
			t.Fatalf("attempt status = %q, want it left alone", got.Status)
		}
	})
}

func TestDuplicateGateRespectsWindowAndDeliveryState(t *testing.T) {
	cases := []struct {
		name string
		// noOriginLink drops P8's cross-link so the case exercises the
		// conversation/anchor fallback instead of the primary judgement.
		noOriginLink bool
		mutate       func(*InboxItem, *ActionAttempt)
		wantBlock    bool
	}{
		{
			name:      "sent six seconds ago",
			mutate:    nil,
			wantBlock: true,
		},
		{
			name: "outside the window",
			mutate: func(_ *InboxItem, a *ActionAttempt) {
				old := time.Now().Add(-duplicateOutboundWindow - time.Minute)
				a.SentAt = &old
				a.StartedAt = &old
			},
			wantBlock: false,
		},
		{
			name: "still sending",
			mutate: func(_ *InboxItem, a *ActionAttempt) {
				a.Status = ActionDeliverySending
				a.SentAt = nil
			},
			wantBlock: true,
		},
		{
			// DF4: after an interrupted send the truth is unknowable locally, and a
			// duplicate is worse than a blocked resend the operator can retry.
			name: "degraded to unknown",
			mutate: func(_ *InboxItem, a *ActionAttempt) {
				a.Status = ActionDeliveryUnknown
				a.SentAt = nil
				a.RemoteMessageID = ""
			},
			wantBlock: true,
		},
		{
			name: "failed delivery never went out",
			mutate: func(_ *InboxItem, a *ActionAttempt) {
				a.Status = ActionDeliveryFailed
				a.RemoteMessageID = ""
			},
			wantBlock: false,
		},
		{
			// DO2: only reply deliveries are gated.
			name: "sibling action is a todo, not a reply",
			mutate: func(i *InboxItem, a *ActionAttempt) {
				a.Type = ActionTypeTodoCreate
				i.ActionPlan.Actions[0].Type = ActionTypeTodoCreate
			},
			wantBlock: false,
		},
		{
			// The fallback judgement is the one that needs the conversation to match;
			// see the origin-link case below for why the primary judgement does not.
			name:         "different conversation without an origin link",
			noOriginLink: true,
			mutate: func(_ *InboxItem, a *ActionAttempt) {
				a.RemoteConversationID = "conversation-other"
			},
			wantBlock: false,
		},
		{
			// The origin link is P8's stored cross-link between a round and its own
			// execution result, so it already implies "same turn, same conversation".
			// Requiring RemoteConversationID on top would weaken it for no reason — and
			// a freshly sent attempt may not have that field bound yet.
			name:      "origin link holds even when the sibling conversation is unset",
			wantBlock: true,
			mutate: func(_ *InboxItem, a *ActionAttempt) {
				a.RemoteConversationID = ""
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
			engine.updateItem(itemID, func(i *InboxItem) { i.TriggeredMessageIDs = []string{"m-a"} })
			action := seedPendingReplyPlan(t, engine, itemID, "action-second", "m-a", false)
			origin := itemID
			if tc.noOriginLink {
				origin = ""
			}
			seedSiblingReply(t, engine, sub, sub.ID+"-exec-x", origin, "action-first", tc.mutate)

			if got := runDuplicateGate(t, engine, sub, itemID, action); got != tc.wantBlock {
				t.Fatalf("gate blocked = %v, want %v", got, tc.wantBlock)
			}
		})
	}
}

// DO3: an approved plan is not an override. Batch-approving both plans is exactly
// how the duplicate happened, so approval state must not bypass the gate.
func TestDuplicateGateApprovalIsNotAnOverride(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
	action := seedPendingReplyPlan(t, engine, itemID, "action-second", "m-a", true)
	seedSiblingReply(t, engine, sub, sub.ID+"-exec-abc", itemID, "action-first", nil)

	if !runDuplicateGate(t, engine, sub, itemID, action) {
		t.Fatal("an approved plan must still be gated; batch approval is the incident, not the override")
	}
}

func TestDeliveryCountsAsOutbound(t *testing.T) {
	for status, want := range map[ActionDeliveryStatus]bool{
		ActionDeliverySent:          true,
		ActionDeliverySending:       true,
		ActionDeliveryUnknown:       true,
		ActionDeliveryPending:       false,
		ActionDeliveryFailed:        false,
		ActionDeliveryPartialFailed: false,
		ActionDeliverySkipped:       false,
		ActionDeliveryRecalled:      false,
	} {
		if got := deliveryCountsAsOutbound(status); got != want {
			t.Errorf("deliveryCountsAsOutbound(%q) = %v, want %v", status, got, want)
		}
	}
}

// TestSameTurnAnchorRequiresBothSides pins the bug this judgement is most exposed
// to: comparing an action's anchor with itself is trivially true and would degrade
// the fallback into "same conversation within ten minutes", which blocks legitimate
// follow-up answers.
func TestSameTurnAnchorRequiresBothSides(t *testing.T) {
	triggered := map[string]struct{}{"m-a": {}}
	sibling := &InboxItem{TriggeredMessageIDs: []string{"m-a"}}
	unrelated := &InboxItem{TriggeredMessageIDs: []string{"m-z"}}

	if !sameTurnAnchor("m-a", "m-a", sibling, nil) {
		t.Error("identical anchors on the two sides must match")
	}
	if sameTurnAnchor("m-a", "m-b", unrelated, nil) {
		t.Error("different anchors with no trigger overlap must not match")
	}
	if !sameTurnAnchor("", "", sibling, triggered) {
		t.Error("an overlapping trigger set must match even without anchors")
	}
	if sameTurnAnchor("", "", unrelated, triggered) {
		t.Error("a disjoint trigger set must not match")
	}
	if sameTurnAnchor("", "", unrelated, nil) {
		t.Error("no triggers and no anchors must not match")
	}
}

func TestItemConversationID(t *testing.T) {
	sub := dingconfig.SubscriptionConfig{Source: dingconfig.SourceConfig{Type: "group", Target: "t", ConversationID: "cid-from-sub"}}
	if got := itemConversationID(&InboxItem{}, sub); got != "cid-from-sub" {
		t.Fatalf("itemConversationID = %q, want the subscription conversation as the fallback", got)
	}
	item := &InboxItem{}
	item.Message.ConversationID = "cid-from-message"
	if got := itemConversationID(item, sub); got != "cid-from-message" {
		t.Fatalf("itemConversationID = %q, want the trigger message's conversation", got)
	}
	if got := itemConversationID(nil, dingconfig.SubscriptionConfig{}); got != "" {
		t.Fatalf("itemConversationID = %q, want empty when nothing is known", got)
	}
}

// TestExecuteActionPlanWiresTheDuplicateGate proves the gate is on the delivery
// path and not merely a function that passes its own unit tests — the difference
// this CR keeps having to learn the hard way. With a same-turn sibling already
// delivered, ExecuteActionPlan must never reach the platform send.
func TestExecuteActionPlanWiresTheDuplicateGate(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})

	seedPendingReplyPlan(t, engine, itemID, "action-second", "m-a", true)
	seedSiblingReply(t, engine, sub, sub.ID+"-exec-abc", itemID, "action-first", nil)

	if err := engine.ExecuteActionPlan(context.Background(), itemID); err != nil {
		t.Fatalf("ExecuteActionPlan: %v", err)
	}

	attempt := engine.store.ItemSnapshot(itemID).ActionAttempts[0]
	if attempt.Status != ActionDeliverySkipped {
		t.Fatalf("attempt status = %q, want skipped", attempt.Status)
	}
	if attempt.DeliveryBlockedReason != DeliveryBlockedDuplicateSameTurn {
		t.Fatalf("DeliveryBlockedReason = %q, want %q", attempt.DeliveryBlockedReason, DeliveryBlockedDuplicateSameTurn)
	}
	data, err := os.ReadFile(callsPath)
	if err == nil && strings.Contains(string(data), "message send") {
		t.Fatalf("the platform send was invoked despite the gate: %q", string(data))
	}
}

// archiveSiblingPlan moves the sibling's delivered plan into ActionPlanHistory and
// leaves a fresh, still-pending plan in the current view — the shape
// validateSupersedingPlan exists for: a reply went out, then the round was
// re-planned.
func archiveSiblingPlan(t *testing.T, engine *Engine, itemID string) {
	t.Helper()
	engine.updateItem(itemID, func(i *InboxItem) {
		i.ActionPlanHistory = append(i.ActionPlanHistory, ActionPlanRecord{
			Plan:       i.ActionPlan,
			Attempts:   i.ActionAttempts,
			ReplacedAt: time.Now(),
		})
		i.ActionPlan = &ActionPlan{PlanID: "plan-sib-next", Actions: []Action{{
			ActionID: "action-later", ActionRequest: ActionRequest{Type: ActionTypeTodoCreate, Content: "补一条待办"},
		}}}
		i.ActionAttempts = []ActionAttempt{{
			PlanID: "plan-sib-next", ActionID: "action-later", Type: ActionTypeTodoCreate, Status: ActionDeliveryPending,
		}}
	})
}

// TestDuplicateGateScansArchivedSiblingPlans covers the layer the gate was missing:
// a sibling whose reply already went out and was then re-planned keeps that attempt
// in ActionPlanHistory, and reading only the current view let the second reply
// through exactly in that case. Every other same-turn judgement in this repo scans
// history (the echo filter's id leg, submitActionPlan's duplicate-plan check,
// historicalActionPlanSent, validatePreviouslySentActions), so this one has to as
// well.
func TestDuplicateGateScansArchivedSiblingPlans(t *testing.T) {
	t.Run("origin-linked archived delivery still blocks", func(t *testing.T) {
		engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
		action := seedPendingReplyPlan(t, engine, itemID, "action-second", "m-a", false)
		siblingID := sub.ID + "-exec-abc"
		// Linked ONLY by the origin link, for the same reason as
		// TestDuplicateGateBlocksOriginLinkedSibling: with the shared fixture the
		// conversation/anchor fallback also fires, so breaking the origin link left this
		// case green (measured) while its name claimed to cover the link. Isolating it
		// does not duplicate that test — what is new here is that the delivering attempt
		// lives in ActionPlanHistory, and keep()'s tie-break sits on the archived path.
		seedSiblingReply(t, engine, sub, siblingID, itemID, "action-first", func(i *InboxItem, a *ActionAttempt) {
			i.ActionPlan.Actions[0].AnchorMessageID = "m-unrelated"
			i.TriggeredMessageIDs = []string{"m-nothing-in-common"}
			a.RemoteConversationID = ""
		})
		archiveSiblingPlan(t, engine, siblingID)

		if !runDuplicateGate(t, engine, sub, itemID, action) {
			t.Fatal("a same-turn delivery archived by a re-plan must still block the second reply")
		}
		attempt := engine.store.ItemSnapshot(itemID).ActionAttempts[0]
		if attempt.Status != ActionDeliverySkipped {
			t.Fatalf("attempt status = %q, want skipped", attempt.Status)
		}
		if attempt.DeliveryBlockedRef != siblingID+"#action-first" {
			t.Fatalf("DeliveryBlockedRef = %q, want the archived attempt's item#action", attempt.DeliveryBlockedRef)
		}
	})

	t.Run("the hit is reported as archived so blocked_ref stays interpretable", func(t *testing.T) {
		engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
		action := seedPendingReplyPlan(t, engine, itemID, "action-second", "m-a", false)
		siblingID := sub.ID + "-exec-abc"
		seedSiblingReply(t, engine, sub, siblingID, itemID, "action-first", nil)
		archiveSiblingPlan(t, engine, siblingID)

		duplicate, ok := engine.findSameTurnDeliveredReply(sub, engine.store.ItemSnapshot(itemID), action)
		if !ok {
			t.Fatal("findSameTurnDeliveredReply did not see the archived delivery")
		}
		if !duplicate.Archived {
			t.Fatal("Archived = false, want true: the inbox metadata view projects the current plan only, so the log must say the reference lives in history")
		}
		if duplicate.Basis != "origin_link" {
			t.Fatalf("Basis = %q, want origin_link", duplicate.Basis)
		}

		// Control: the same sibling before the re-plan is a current-view hit.
		engine2, sub2, itemID2 := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
		action2 := seedPendingReplyPlan(t, engine2, itemID2, "action-second", "m-a", false)
		seedSiblingReply(t, engine2, sub2, sub2.ID+"-exec-abc", itemID2, "action-first", nil)
		current, ok := engine2.findSameTurnDeliveredReply(sub2, engine2.store.ItemSnapshot(itemID2), action2)
		if !ok || current.Archived {
			t.Fatalf("findSameTurnDeliveredReply = %+v, %v; want a current-view hit", current, ok)
		}
	})

	t.Run("the anchor of an archived attempt comes from the archived plan", func(t *testing.T) {
		engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
		// No origin link: the fallback judgement has to resolve the sibling's anchor,
		// which after a re-plan only exists in the historical record's plan.
		action := seedPendingReplyPlan(t, engine, itemID, "action-second", "m-a", false)
		siblingID := sub.ID + "-rdl-xyz"
		seedSiblingReply(t, engine, sub, siblingID, "", "action-first", func(i *InboxItem, a *ActionAttempt) {
			i.Message.ConversationID = duplicateTestConversation
		})
		archiveSiblingPlan(t, engine, siblingID)

		duplicate, ok := engine.findSameTurnDeliveredReply(sub, engine.store.ItemSnapshot(itemID), action)
		if !ok {
			t.Fatal("the fallback judgement must resolve the anchor from the archived plan")
		}
		if duplicate.Basis != "conversation_anchor" || !duplicate.Archived {
			t.Fatalf("duplicate = %+v, want basis conversation_anchor from an archived plan", duplicate)
		}
	})

	// This case pins keep()'s tie-break, NOT the origin link: its fixture deliberately
	// satisfies both judgements (shared anchor and conversation), so it stays green when
	// the origin link is broken. Origin-link discrimination is covered by the two cases
	// above and by TestDuplicateGateBlocksOriginLinkedSibling; the red list for that
	// mutation is documented in docs/duplicate-outbound-gate-design.md.
	t.Run("a tie prefers the current view so the reference resolves", func(t *testing.T) {
		engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
		action := seedPendingReplyPlan(t, engine, itemID, "action-second", "m-a", false)
		sentAt := time.Now().Add(-30 * time.Second)
		archivedID, currentID := sub.ID+"-exec-old", sub.ID+"-exec-new"
		seedSiblingReply(t, engine, sub, archivedID, itemID, "action-first", func(_ *InboxItem, a *ActionAttempt) {
			a.SentAt = &sentAt
			a.StartedAt = &sentAt
		})
		archiveSiblingPlan(t, engine, archivedID)
		seedSiblingReply(t, engine, sub, currentID, itemID, "action-current", func(_ *InboxItem, a *ActionAttempt) {
			a.SentAt = &sentAt
			a.StartedAt = &sentAt
		})

		duplicate, ok := engine.findSameTurnDeliveredReply(sub, engine.store.ItemSnapshot(itemID), action)
		if !ok {
			t.Fatal("two same-turn deliveries must block")
		}
		if duplicate.Archived || duplicate.ItemID != currentID {
			t.Fatalf("duplicate = %+v, want the current-view sibling %q so blocked_ref is resolvable in the metadata view", duplicate, currentID)
		}
	})
}

// TestSameTurnAnchorRejectsAnchorlessPair pins the empty-anchor reading the design
// doc had left undefined. Anchorless replies are the normal case in a 1:1
// conversation (the protocol omits the anchor), so if two empty anchors counted as
// "the same anchor" the fallback would degrade into "same conversation within ten
// minutes" and block legitimate independent replies (DF1) — the exact degradation
// TestSameTurnAnchorRequiresBothSides exists to prevent, reached by another route.
func TestSameTurnAnchorRejectsAnchorlessPair(t *testing.T) {
	if sameTurnAnchor("", "", &InboxItem{TriggeredMessageIDs: []string{"m-other"}}, nil) {
		t.Fatal("two empty anchors must not count as the same anchor")
	}

	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
	// This round: no origin link, no anchor, a trigger set disjoint from the sibling's.
	engine.updateItem(itemID, func(i *InboxItem) {
		i.OriginItemID = ""
		i.TriggeredMessageIDs = []string{"m-later"}
	})
	action := seedPendingReplyPlan(t, engine, itemID, "action-second", "", false)
	// The sibling: same conversation, delivered well inside the window, also anchorless,
	// also without an origin link. The offset is a fraction of the window on purpose:
	// this case asserts "does NOT block", so if the window shrank below a hardcoded
	// "three minutes ago" the attempt would fall out of the window and the test would
	// still pass — for the wrong reason, and silently (measured: at a 2m window this case
	// stayed green while its own comment's premise was already false). Deriving it keeps
	// "inside the window" true, so the only way to pass is the anchor judgement.
	seedSiblingReply(t, engine, sub, sub.ID+"-rdl-earlier", "", "action-first", func(i *InboxItem, a *ActionAttempt) {
		i.OriginItemID = ""
		i.TriggeredMessageIDs = []string{"m-earlier"}
		i.ActionPlan.Actions[0].AnchorMessageID = ""
		sentAt := time.Now().Add(-dingconfig.EchoGuardWindow / 3)
		a.SentAt = &sentAt
		a.StartedAt = &sentAt
		a.RemoteConversationID = duplicateTestConversation
	})

	if runDuplicateGate(t, engine, sub, itemID, action) {
		t.Fatal("an anchorless pair in one conversation must not block: with no origin link, no shared anchor and a disjoint trigger set there is no evidence they are the same turn")
	}
	if got := engine.store.ItemSnapshot(itemID).ActionAttempts[0]; got.Status != ActionDeliveryPending {
		t.Fatalf("attempt status = %q, want it left alone", got.Status)
	}
}

func countDWSSends(t *testing.T, callsPath, needle string) int {
	t.Helper()
	data, err := os.ReadFile(callsPath)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), needle)
}

// TestDuplicateGateBlockedRoundIsNotReportedAsSent is the observability half of the
// defect measured on 2026-09-22 (F batch L2, /tmp/herdr-handoff/F-e2e-report.md §4.1):
// the gate stopped the second reply exactly as designed, but the round was still
// finalised to `StatusSent` (finalize keyed off actionPlanHasReply, never off whether
// the attempt was skipped), so the reply CLI answered {"status":"sent"} for a message
// that never left, and the terminal item then closed every reply channel with
// `already_sent`. A reader that cannot tell "delivered" from "blocked" cannot resend
// the blocked one either — this test and its retry sibling pin both halves.
func TestDuplicateGateBlockedRoundIsNotReportedAsSent(t *testing.T) {
	t.Run("the reply CLI face reports the blocked delivery as failed", func(t *testing.T) {
		engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
		callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
		engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
			"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
		})
		seedSiblingReply(t, engine, sub, sub.ID+"-exec-abc", itemID, "action-first", nil)

		// InternalReply is the face `cc-stand reply` / /api/internal/reply reaches.
		status, err := engine.InternalReply(context.Background(), itemID, "已经受理了，进了处理队列。", false, nil)
		if err != nil {
			t.Fatalf("InternalReply: %v", err)
		}
		if status != "failed" {
			t.Fatalf("reply status = %q, want failed: the round's only outbound was stopped by the gate, and `sent` is reserved for a platform-accepted delivery", status)
		}

		item := engine.store.ItemSnapshot(itemID)
		if item.Status != StatusFailed || isTerminalStatus(item.Status) {
			t.Fatalf("item status = %q, want the non-terminal failed state so the round stays recoverable", item.Status)
		}
		if item.SentAt != nil {
			t.Fatalf("item SentAt = %v, want nil: nothing was delivered in this round", item.SentAt)
		}
		if !strings.Contains(item.Error, "人工显式重发") {
			t.Fatalf("item Error = %q, want it to name the block and the next step", item.Error)
		}
		attempt := item.ActionAttempts[0]
		if attempt.Status != ActionDeliverySkipped || attempt.DeliveryBlockedReason != DeliveryBlockedDuplicateSameTurn {
			t.Fatalf("attempt = %#v, want skipped with %q", attempt, DeliveryBlockedDuplicateSameTurn)
		}
		if attempt.DeliveryBlockedRef != sub.ID+"-exec-abc#action-first" {
			t.Fatalf("DeliveryBlockedRef = %q, want the sibling item#action", attempt.DeliveryBlockedRef)
		}
		if got := countDWSSends(t, callsPath, "chat message send"); got != 0 {
			t.Fatalf("platform sends = %d, want 0: the gate must stop the second outbound", got)
		}
		// The program-notification face shares existingActionPlanResult, so it must not
		// report a delivery the platform never accepted (docs/peer-handoff-epic.md
		// 交接契约·通知面: sent ⇔ 平台投递成功判据).
		if notifyStatus, _ := programNotifyStatusFromItem(item); notifyStatus == ProgramNotifyStatusSent {
			t.Fatalf("program notify status = %q, want it never to claim sent for a blocked reply", notifyStatus)
		}
	})

	t.Run("a record written before the fix is still not read as sent", func(t *testing.T) {
		// On-disk records from the shipped build carry item=sent with a blocked attempt
		// (that is the defect above), and the delivery record is permanent. The mapping
		// has to judge the attempt, not the round's stale status.
		sentAt := time.Now().Add(-time.Minute)
		item := &InboxItem{
			ID:     "item-legacy",
			Status: StatusSent,
			SentAt: &sentAt,
			ActionPlan: &ActionPlan{PlanID: "plan-legacy", Actions: []Action{{
				ActionID: "action-1", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "被拦下的回执"},
			}}},
			ActionAttempts: []ActionAttempt{{
				PlanID: "plan-legacy", ActionID: "action-1", Type: ActionTypeReply,
				Status: ActionDeliverySkipped, DeliveryBlockedReason: DeliveryBlockedDuplicateSameTurn,
				DeliveryBlockedRef: "item-sibling#action-first", Error: duplicateOutboundBlockReasonText,
			}},
		}
		if got := existingActionPlanResult(item).Status; got == "sent" {
			t.Fatalf("existingActionPlanResult = %q for a round whose only reply is blocked, want a non-sent judgement", got)
		}
		if status, _ := programNotifyStatusFromItem(item); status == ProgramNotifyStatusSent {
			t.Fatalf("program notify status = %q, want failed for a record whose delivery never happened", status)
		}
	})
}

// TestDuplicateGateBlockedRoundResendsThroughRetryActionPlan covers the other half of
// the 2026-09-22 defect: with the round terminal the only working remedy was a console
// DirectSend that lands as a NEW item with no origin link, so the resent receipt stopped
// being part of its own turn. The operator's explicit resend has to reuse the blocked
// round — same item, same origin link, one new outbound, no new round — and it must
// bypass the gate only because an operator asked for it (DO3), never on its own.
func TestDuplicateGateBlockedRoundResendsThroughRetryActionPlan(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	// The incident shape: the execution sibling links back to this round through P8's
	// stored origin link, and the human approved this round's plan (that is how an
	// approval-policy round reaches the delivery path at all).
	engine.updateItem(itemID, func(i *InboxItem) { i.OriginItemID = sub.ID + "-rdl-origin" })
	seedSiblingReply(t, engine, sub, sub.ID+"-exec-abc", itemID, "action-first", nil)
	item := engine.store.ItemSnapshot(itemID)
	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions: []ActionRequest{{
			Ref: "reply", Type: ActionTypeReply, AnchorMessageID: "m-a", Content: "已经受理了，进了处理队列。",
		}},
	}, ActionPlanAuthorization{HumanAuthorized: true})
	if err != nil {
		t.Fatalf("SubmitActionPlan: %v", err)
	}
	if result.Status != "failed" {
		t.Fatalf("submit status = %q, want failed for the blocked delivery", result.Status)
	}
	if len(result.Errors) != 1 || result.Errors[0].Reason != string(DeliveryBlockedDuplicateSameTurn) {
		t.Fatalf("submit errors = %+v, want one machine-readable %q problem", result.Errors, DeliveryBlockedDuplicateSameTurn)
	}
	if blocked := engine.store.ItemSnapshot(itemID); blocked.Status == StatusSent {
		t.Fatalf("item status = %q, want the blocked round left open for an explicit resend", blocked.Status)
	}
	itemsBefore := len(engine.store.ListInboxForSubscription(sub.ID))

	if err := engine.RetryActionPlan(context.Background(), itemID); err != nil {
		t.Fatalf("RetryActionPlan on the blocked round: %v", err)
	}

	after := engine.store.ItemSnapshot(itemID)
	if after.Status != StatusSent {
		t.Fatalf("item status after resend = %q, want sent", after.Status)
	}
	if after.ID != itemID || after.OriginItemID != sub.ID+"-rdl-origin" {
		t.Fatalf("resend item = %q origin = %q, want the original item and its origin link", after.ID, after.OriginItemID)
	}
	if len(engine.store.ListInboxForSubscription(sub.ID)) != itemsBefore {
		t.Fatal("the resend created another item: it must reuse the blocked round instead of landing an unlinked duplicate")
	}
	if got := countDWSSends(t, callsPath, "chat message send"); got != 1 {
		t.Fatalf("platform sends = %d, want exactly 1 for the explicit resend", got)
	}
	attempt := after.ActionAttempts[0]
	if attempt.Status != ActionDeliverySent || attempt.SentAt == nil {
		t.Fatalf("attempt after resend = %#v, want a platform-accepted delivery", attempt)
	}
	if attempt.DeliveryBlockedOverrideAt == nil {
		t.Fatal("the attempt carries no operator-override record: the gate was bypassed without an auditable authorization")
	}
	sibling := engine.store.ItemSnapshot(sub.ID + "-exec-abc")
	if sibling.Status != StatusSent || sibling.ActionAttempts[0].Status != ActionDeliverySent {
		t.Fatalf("the sibling round was touched by the resend: status %q attempt %q", sibling.Status, sibling.ActionAttempts[0].Status)
	}
}
