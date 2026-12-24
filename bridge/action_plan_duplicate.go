package bridge

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

// Same-turn duplicate outbound gate (docs/duplicate-outbound-gate-design.md, P1).
//
// The incident this exists for, measured on 2026-09-16: one member conversation
// received two nearly identical replies six seconds apart, from two different inbox
// items — the round item (…-rdl…) and its execution sibling (…-exec-…) — each
// carrying its own Action Plan. Both were pending at the same time, the owner
// batch-approved, and both went out. 12 of the 18 adapted subscriptions on this
// machine are `approval`, so batch approval is the normal path, not an edge case.
//
// What this file deliberately does NOT do:
//   - it never blocks anything but ActionTypeReply (DO2);
//   - it never lets the model override itself (DO3) — an approved plan is not an
//     override, because batch-approving two plans is exactly the incident;
//   - it never recalls a message that already went out (DO7);
//   - it does not deduplicate by content: the platform rewrites outbound text
//     (the single measurement this repo cites, 2026-09-17 on production build
//     636c8f008: 123 chars containing "1)" came back as 142 chars starting "1."
//     plus a signature), so any content-equality key is unreliable.

// duplicateOutboundWindow bounds how far apart two reply deliveries may be and
// still count as the same turn answering twice.
//
// The value has measurements behind it, but they do not add up to a "coverage"
// guarantee, and the earlier wording here claimed one. Two corrections:
//
//   - The dimension this constant bounds is the gap between two reply DELIVERIES.
//     L4 probes on 2026-09-17 measured whole-turn trigger→outbound of 106s / 120s,
//     so 600s is 5.0x that — not "more than an order of magnitude". (The 18s / 43s /
//     46s figures are trigger→round latencies, a different dimension, where the
//     ratio is 13-33x.)
//   - The sampled quantity has no code-imposed upper bound. "trigger→round" is a
//     rolling quiet window: subWorker.resetTimerLocked stops and re-arms
//     time.AfterFunc(batchWindow, flush) on every trigger (7 call sites across 4
//     files), and a pending reaction add parks the timer entirely until the
//     acknowledgement completes. So those three numbers are observations of one
//     random variable, not a bound on it, and while triggers keep arriving the
//     latency is decided by the arrival process.
//
// It is NOT "equal to the existing echo/receipt windows" either: replyBindingWindow is
// 15 minutes (bridge/action_plan_recall.go), and engine.go relies on that 10-15
// minute gap as one of the ways outbound text escapes the echo window.
//
// The value it does share is dingconfig.EchoGuardWindow, and since 2026-09-18 that is
// a derivation rather than a coincidence: this constant, the echo filter's content leg
// and the owner-reply guard all take the same exported constant, so on THIS window
// chain there is one literal instead of six. Unrelated `10 * time.Minute` values
// elsewhere in the tree (backoff caps, the dream timeout, DefaultHandoffWait, the
// provider proxy timeouts) are not part of the chain and are deliberately untouched —
// the guard TestEchoGuardWindowIsTheOnlyWindowLiteral is scoped to the chain for the
// same reason. That matters because this gate's scan is resident-only, so
// the invariant it depends on is "a round this gate may still reference is still
// resident" — i.e. duplicateOutboundWindow <= minInboxTerminalRetention, which
// dingconfig defines as EchoGuardWindow and enforces as the floor of a positive
// runtime.inbox_terminal_retention. Deriving keeps that true by construction;
// TestDuplicateOutboundWindowStaysWithinResidencyFloor is the guard against someone
// re-introducing an independent literal, which no test caught before (mutating this
// constant to 30 minutes left the whole suite green, because the only test that
// references it uses a relative offset).
//
// P4 of the design moves the value into dingconfig as a configurable field; until then
// it is this named constant so the trade-off is reviewable. When P4 lands it must keep
// deriving from (or be validated against) EchoGuardWindow rather than adding a second
// independent value.
const duplicateOutboundWindow = dingconfig.EchoGuardWindow

// duplicateOutboundFutureTolerance is the forward half of the reference-time gate,
// so the accepted interval is [-duplicateOutboundWindow, +this]. It exists to survive
// a backwards clock step: after one, an older attempt's timestamp lies in the future,
// `now.Sub(refTime)` goes negative, and a negative duration is always inside the
// window — which would treat a long-finished round as the same turn and block a
// legitimate follow-up. The tolerance therefore protects against a false BLOCK (the
// DF1 direction), not against a miss.
//
// Note what that costs, recorded rather than hidden: the check runs before the
// origin-link branch, so the deterministic judgement is gated by a wall-clock
// comparison too, and an attempt whose reference time is zero (status sending or
// unknown with neither SentAt nor StartedAt) is skipped entirely even when the origin
// link is present — the opposite direction from DF4's "treat unknown as possibly
// delivered". Whether the origin-link leg should be time-gated at all is an owner
// decision (MR 30025996); until then this is the documented behaviour.
const duplicateOutboundFutureTolerance = time.Minute

// DeliveryBlockReason is the machine-readable reason a reply was not delivered
// even though its plan was committed.
//
// R8: a blocked or terminal transition must carry a reason a script can read. The
// alternative was measured on 2026-09-16 — an events entry asserted "owner_reply
// 卡片导致 bridge 提前关闭该轮次" while the item's decision was NULL and the real
// cause was supersedeExecutionProgressRounds. Prose written by a model is not a
// diagnosis; an enum plus a reference is.
type DeliveryBlockReason string

const (
	// DeliveryBlockedDuplicateSameTurn means another item of the same turn already
	// delivered (or is delivering) a reply in the same conversation.
	DeliveryBlockedDuplicateSameTurn DeliveryBlockReason = "duplicate_outbound_same_turn"
)

// duplicateOutboundBlockReasonText is the operator-facing sentence stored in the
// attempt's Error field. It is a label, not the authority: the authority is
// DeliveryBlockedReason + DeliveryBlockedRef.
const duplicateOutboundBlockReasonText = "同一轮已有另一条回复外发，本条已拦下（需人工显式重发）"

// sameTurnDuplicate describes the sibling delivery that caused a block. RefTime is
// the sibling's delivery reference (SentAt, or StartedAt while sending), Basis
// records which judgement linked the two items, so an operator can tell a stored
// origin link from the conversation/anchor fallback, and Archived records that the
// delivering attempt was found in the sibling's ActionPlanHistory rather than its
// current attempts — the distinction an operator needs to resolve blocked_ref,
// because the inbox metadata view projects the current plan only.
type sameTurnDuplicate struct {
	ItemID   string
	ActionID string
	Status   ActionDeliveryStatus
	RefTime  time.Time
	Basis    string
	Archived bool
}

func (d sameTurnDuplicate) ref() string {
	if d.ActionID == "" {
		return d.ItemID
	}
	return d.ItemID + "#" + d.ActionID
}

// skipActionPlanReplyForDuplicateTurn is the pre-delivery gate (G3). It mirrors
// skipActionPlanReplyForOwner's shape — check, then atomically mark the attempt
// skipped — but writes a machine-readable reason instead of a prose Decision, and
// it does not ignore the round: the round did produce an answer, it just must not
// be the second voice in the same conversation for the same turn.
//
// An approved plan is NOT an override. Batch-approving both plans is precisely how
// the 2026-09-16 duplicate happened, so approval state is deliberately not
// consulted here. The only override is DeliveryBlockedOverrideAt, an explicit stamp
// an operator action writes (RetryActionPlan) — DO3's "operator-explicit override",
// which a model cannot reach on its own.
//
// What the operator can do after a block, verified 2026-09-22 (F batch L2,
// /tmp/herdr-handoff/F-e2e-report.md §4.1): RetryActionPlan on the blocked round. The
// round keeps its own item, so the resend stays part of its own turn, and the frozen
// handoff vocabulary keeps its meaning — the block is 已确认未送达 (failed), never
// `sent`, and only a platform-accepted delivery turns it into `sent`. The paths that
// remain closed on purpose: the model's own reply channel (`cc-stand reply` →
// appendReplyToActionPlan / CommitTurn) is not an override, and recoverActionPlan's
// skipped branch still requires the owner-reply Decision this gate deliberately does
// not write — a restart must not turn a block into an automatic second voice.
func (e *Engine) skipActionPlanReplyForDuplicateTurn(ctx context.Context, sub dingconfig.SubscriptionConfig, item *InboxItem, action Action) (bool, error) {
	if item == nil || item.ActionPlan == nil || action.Type != ActionTypeReply {
		return false, nil
	}
	if isUserFinalStatus(item.Status) {
		return false, nil
	}
	if index := actionAttemptIndex(item, action.ActionID); index >= 0 && item.ActionAttempts[index].DeliveryBlockedOverrideAt != nil {
		// An operator already authorized exactly this attempt's delivery. Log it: the
		// block the operator is overriding is the kind of thing an audit trail should
		// show twice rather than once.
		slog.Info("duplicate outbound gate overridden by an operator-authorized retry",
			"subscription", sub.ID, "item", item.ID, "action", action.ActionID,
			"override_at_unix_milli", item.ActionAttempts[index].DeliveryBlockedOverrideAt.UnixMilli())
		return false, nil
	}
	planID := item.ActionPlan.PlanID
	duplicate, ok := e.findSameTurnDeliveredReply(sub, item, action)
	if !ok {
		return false, nil
	}

	committed := false
	updated, err := e.store.MutateItem(item.ID, func(i *InboxItem) {
		if i.ActionPlan == nil || i.ActionPlan.PlanID != planID || i.UserInterrupted || isUserFinalStatus(i.Status) {
			return
		}
		index := actionAttemptIndex(i, action.ActionID)
		if index < 0 || i.ActionAttempts[index].Status != ActionDeliveryPending {
			return
		}
		i.ActionAttempts[index].Status = ActionDeliverySkipped
		i.ActionAttempts[index].DeliveryBlockedReason = DeliveryBlockedDuplicateSameTurn
		i.ActionAttempts[index].DeliveryBlockedRef = duplicate.ref()
		i.ActionAttempts[index].Error = duplicateOutboundBlockReasonText
		i.UpdatedAt = time.Now()
		committed = true
	})
	if err != nil {
		return false, fmt.Errorf("apply duplicate-outbound gate: %w", err)
	}
	if !committed {
		return false, nil
	}
	e.appendEvent(item.ID, EventRecord{
		At: time.Now(), Role: "system", Type: agentruntime.EventText,
		Content: "duplicate_outbound_blocked: " + string(DeliveryBlockedDuplicateSameTurn) + " " + duplicate.ref(),
	})
	// Identifiers and timestamps only: never the reply text, which is exactly what
	// this gate is trying to keep out of the conversation a second time.
	slog.Warn("duplicate outbound blocked: same turn already delivered a reply",
		"subscription", sub.ID, "item", item.ID, "action", action.ActionID,
		"reason", string(DeliveryBlockedDuplicateSameTurn),
		"duplicate_item", duplicate.ItemID, "duplicate_action", duplicate.ActionID,
		"duplicate_status", string(duplicate.Status), "basis", duplicate.Basis,
		"duplicate_archived", duplicate.Archived,
		"duplicate_ref_time_unix_milli", duplicate.RefTime.UnixMilli())
	e.emit("inbox_updated", updated)
	return true, nil
}

// duplicateBlockedReplyAction reports the action id of a reply that this item
// committed but did not deliver because this gate stopped it. It is the attempt-level
// judgement every reader needs, because the round's own status is not evidence: the
// shipped build finalised such a round to `sent` (see skipActionPlanReplyForDuplicateTurn),
// and that record is permanent. DO6/R8 already gives the judgement a machine-readable
// form — DeliveryBlockedReason — so this reads that, not prose.
func duplicateBlockedReplyAction(item *InboxItem) (string, bool) {
	if item == nil || item.ActionPlan == nil {
		return "", false
	}
	for _, action := range item.ActionPlan.Actions {
		if action.Type != ActionTypeReply {
			continue
		}
		index := actionAttemptIndex(item, action.ActionID)
		if index < 0 {
			continue
		}
		attempt := item.ActionAttempts[index]
		if attempt.Status == ActionDeliverySkipped && attempt.DeliveryBlockedReason == DeliveryBlockedDuplicateSameTurn {
			return action.ActionID, true
		}
	}
	return "", false
}

// findSameTurnDeliveredReply looks for another item of the same turn that already
// delivered — or is delivering, or might have delivered — a reply.
//
// Two judgements, strongest first (DO5: deterministic code, no model, no prose):
//
//  1. origin link: the sibling's OriginItemID points at this item, or this item's
//     OriginItemID points at the sibling. This is P8's stored cross-link and it is
//     the only judgement that needs no heuristics at all.
//  2. fallback: same remote conversation AND (same anchor message OR intersecting
//     TriggeredMessageIDs) AND inside duplicateOutboundWindow. Used for items that
//     predate the origin link and for recovery paths where the event carried no
//     origin (worker.go leaves OriginItemID empty rather than guessing).
//
// Attempts in `sending` and `unknown` count as possibly delivered (DF4): after an
// interrupted send the truth is unknowable locally, and the cheaper mistake is a
// blocked second reply an operator can resend, not a duplicate the recipient
// cannot unsee.
func (e *Engine) findSameTurnDeliveredReply(sub dingconfig.SubscriptionConfig, item *InboxItem, action Action) (sameTurnDuplicate, bool) {
	if item == nil {
		return sameTurnDuplicate{}, false
	}
	now := time.Now()
	conversation := itemConversationID(item, sub)
	triggered := make(map[string]struct{}, len(item.TriggeredMessageIDs))
	for _, id := range item.TriggeredMessageIDs {
		if id = strings.TrimSpace(id); id != "" {
			triggered[id] = struct{}{}
		}
	}
	anchor := strings.TrimSpace(action.AnchorMessageID)

	var linked, fallback *sameTurnDuplicate
	// Latest delivery wins; on an exact tie prefer the current view, so the
	// reference an operator receives resolves without digging into history.
	keep := func(existing, candidate *sameTurnDuplicate) *sameTurnDuplicate {
		if existing == nil {
			return candidate
		}
		if candidate.RefTime.After(existing.RefTime) {
			return candidate
		}
		if candidate.RefTime.Equal(existing.RefTime) && existing.Archived && !candidate.Archived {
			return candidate
		}
		return existing
	}
	for _, sibling := range e.store.ListInboxForSubscriptionFor(sub.ID, InboxReadPurposeGuard) {
		if sibling.ID == item.ID {
			continue
		}
		originLinked := (sibling.OriginItemID != "" && sibling.OriginItemID == item.ID) ||
			(item.OriginItemID != "" && item.OriginItemID == sibling.ID)
		consider := func(plan *ActionPlan, attempts []ActionAttempt, archived bool) {
			for _, attempt := range attempts {
				if attempt.Type != ActionTypeReply {
					continue
				}
				if !deliveryCountsAsOutbound(attempt.Status) {
					continue
				}
				refTime := attemptReferenceTime(attempt)
				if refTime.IsZero() || now.Sub(refTime) > duplicateOutboundWindow || refTime.After(now.Add(duplicateOutboundFutureTolerance)) {
					continue
				}
				candidate := sameTurnDuplicate{
					ItemID:   sibling.ID,
					ActionID: attempt.ActionID,
					Status:   attempt.Status,
					RefTime:  refTime,
					Archived: archived,
				}
				if originLinked {
					candidate.Basis = "origin_link"
					latest := candidate
					linked = keep(linked, &latest)
					continue
				}
				// Fallback needs the conversation to match and one shared anchor of
				// reference, otherwise two unrelated turns in one conversation inside
				// ten minutes would block each other (DF1).
				if conversation == "" || strings.TrimSpace(attempt.RemoteConversationID) != conversation {
					continue
				}
				if !sameMissionReport(item, sibling) {
					continue
				}
				if !sameTurnAnchor(anchor, planActionAnchor(plan, attempt.ActionID), sibling, triggered) {
					continue
				}
				candidate.Basis = "conversation_anchor"
				latest := candidate
				fallback = keep(fallback, &latest)
			}
		}
		// Archived plans count. A sibling whose reply already went out and was then
		// re-planned moves that attempt into ActionPlanHistory, and "reply sent, then
		// a second plan" is a path this repo explicitly supports and validates
		// (validateSupersedingPlan / validatePreviouslySentActions). Every other
		// same-turn judgement here scans history for exactly that reason —
		// subscriptionOutboundMessageIDs (the echo filter's id leg),
		// submitActionPlan's duplicate-plan check, historicalActionPlanSent — so
		// reading only the current view let the second reply through precisely when
		// the first one had been superseded.
		for _, record := range sibling.ActionPlanHistory {
			consider(record.Plan, record.Attempts, true)
		}
		consider(sibling.ActionPlan, sibling.ActionAttempts, false)
	}
	if linked != nil {
		return *linked, true
	}
	if fallback != nil {
		return *fallback, true
	}
	return sameTurnDuplicate{}, false
}

// sameMissionReport keeps the fallback from mistaking the successive rounds of one
// mission for one turn: the executor's question, progress and result all quote the
// message that started the mission. A round raised by an executor report is only the
// same turn as another round raised by the same report. Rounds without such a mark
// are judged as before.
func sameMissionReport(item, sibling *InboxItem) bool {
	ours, theirs := item.MissionEvent, sibling.MissionEvent
	if ours == nil || theirs == nil {
		return ours == theirs
	}
	return ours.MissionID == theirs.MissionID && ours.Seq == theirs.Seq
}

// deliveryCountsAsOutbound reports whether an attempt must be treated as "a reply
// may already have gone out". sent is the definitive case; sending and unknown are
// included on purpose (DF4) — degrading to unknown is the documented fallback when
// delivery cannot be confirmed, and a duplicate is worse than a blocked resend.
func deliveryCountsAsOutbound(status ActionDeliveryStatus) bool {
	switch status {
	case ActionDeliverySent, ActionDeliverySending, ActionDeliveryUnknown:
		return true
	default:
		return false
	}
}

func attemptReferenceTime(attempt ActionAttempt) time.Time {
	if attempt.SentAt != nil {
		return *attempt.SentAt
	}
	if attempt.StartedAt != nil {
		return *attempt.StartedAt
	}
	return time.Time{}
}

// itemConversationID resolves the remote conversation an item's replies land in:
// the trigger message's conversation when known, otherwise the subscription's own
// source. Empty means "cannot tell", and the fallback judgement refuses to fire on
// an empty conversation rather than guessing.
func itemConversationID(item *InboxItem, sub dingconfig.SubscriptionConfig) string {
	if item != nil {
		if id := strings.TrimSpace(item.Message.ConversationID); id != "" {
			return id
		}
		for _, msg := range item.AllMessages() {
			if id := strings.TrimSpace(msg.ConversationID); id != "" {
				return id
			}
		}
	}
	return strings.TrimSpace(sub.Source.ConversationID)
}

// sameTurnAnchor reports whether the sibling round is anchored to the same request
// as this action: either the two actions name the same anchor message, or the two
// rounds were triggered by an overlapping message set. Both are stored facts, not
// text similarity. Note the anchors must come from the two different items —
// comparing an action's anchor with itself is trivially true and would turn the
// fallback into "same conversation within ten minutes", which blocks legitimate
// follow-up answers (DF1).
func sameTurnAnchor(ourAnchor, siblingAnchor string, sibling *InboxItem, triggered map[string]struct{}) bool {
	if ourAnchor != "" && ourAnchor == siblingAnchor {
		return true
	}
	if len(triggered) == 0 {
		return false
	}
	for _, id := range sibling.TriggeredMessageIDs {
		if id = strings.TrimSpace(id); id != "" {
			if _, ok := triggered[id]; ok {
				return true
			}
		}
	}
	return false
}

// siblingActionAnchor resolves the anchor message of one of the sibling's actions.
func siblingActionAnchor(sibling *InboxItem, actionID string) string {
	if sibling == nil {
		return ""
	}
	return planActionAnchor(sibling.ActionPlan, actionID)
}

// planActionAnchor resolves an action's anchor within the plan that owns it, which
// for an archived attempt is the historical record's plan rather than the item's
// current one.
func planActionAnchor(plan *ActionPlan, actionID string) string {
	if plan == nil {
		return ""
	}
	for _, action := range plan.Actions {
		if action.ActionID == actionID {
			return strings.TrimSpace(action.AnchorMessageID)
		}
	}
	return ""
}
