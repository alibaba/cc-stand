package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
)

// Metadata-only projection of inbox items.
//
// `inbox list -json` and `inbox show -json` return the full InboxItem, which
// carries the DWS `raw` payload of every message (openConversationId,
// openMessageId, senderOpenDingTalkId, emotionReplyList, …) plus message
// bodies, agent reasoning, drafts and tool transcripts. Any operator script
// that logs or forwards that output therefore persists private message content
// by accident. This projection is an allowlist: it keeps only identifiers,
// status, timestamps, counters and action-delivery state, so it is safe to
// pipe into logs, tickets or an agent prompt.
//
// Allowlist (not denylist) on purpose: a new payload field added to InboxItem
// must not silently become part of the "safe" view.

// inboxMessageMetadata is a message stripped of body, attachments payload and
// the raw DWS envelope. Sender display name is dropped as well: it is a real
// person's name in a corporate directory. The opaque sender ids stay because
// correlating a round against a binding table is the main metadata use case.
type inboxMessageMetadata struct {
	ID                  string `json:"id,omitempty"`
	OpenMessageID       string `json:"open_message_id,omitempty"`
	ConversationID      string `json:"conversation_id,omitempty"`
	SenderUserID        string `json:"sender_user_id,omitempty"`
	SenderOpenID        string `json:"sender_open_id,omitempty"`
	IsSelf              bool   `json:"is_self,omitempty"`
	CreateTime          string `json:"create_time,omitempty"`
	CreateTimeUnixMilli int64  `json:"create_time_unix_milli,omitempty"`
	Profile             string `json:"profile,omitempty"`
	AttachmentCount     int    `json:"attachment_count,omitempty"`
	RichRefCount        int    `json:"rich_ref_count,omitempty"`
	// ContentBytes records the body length so a triage script can still tell an
	// empty ping from a long report without carrying the text.
	ContentBytes int `json:"content_bytes,omitempty"`
}

// inboxActionMetadata is one planned action reduced to its identity and
// delivery state: enough to answer "did anything actually go out?" without the
// content that was sent.
type inboxActionMetadata struct {
	ActionID     string `json:"action_id,omitempty"`
	Type         string `json:"type,omitempty"`
	Status       string `json:"status,omitempty"`
	RemoteTaskID string `json:"remote_task_id,omitempty"`
	RemoteMsgID  string `json:"remote_message_id,omitempty"`
	// PlatformAuditRef is an identifier, never message text. Kind says whether
	// it is a platform message id.
	PlatformAuditRef     string `json:"platform_audit_ref,omitempty"`
	PlatformAuditRefKind string `json:"platform_audit_ref_kind,omitempty"`
	DeliveryUncert       bool   `json:"delivery_uncertain,omitempty"`
	// BlockedReason is the machine-readable reason a reply was not delivered
	// although its plan was committed (e.g. duplicate_outbound_same_turn). It is an
	// enum plus an identifier reference, never prose: the point of exposing it in the
	// safe view is that an operator or an agent can answer "why didn't this go out?"
	// without reading a model's narration of it.
	BlockedReason string     `json:"blocked_reason,omitempty"`
	BlockedRef    string     `json:"blocked_ref,omitempty"`
	StartedAt     *time.Time `json:"started_at,omitempty"`
	SentAt        *time.Time `json:"sent_at,omitempty"`
	RecalledAt    *time.Time `json:"recalled_at,omitempty"`
	HasError      bool       `json:"has_error,omitempty"`
}

// inboxItemMetadata is the safe projection of one InboxItem.
type inboxItemMetadata struct {
	ID             string    `json:"id"`
	SubscriptionID string    `json:"subscription_id"`
	Subscription   string    `json:"subscription"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`

	Source        dingconfig.SourceConfig `json:"source"`
	Mode          string                  `json:"mode,omitempty"`
	SendPolicy    string                  `json:"send_policy,omitempty"`
	Direct        bool                    `json:"direct,omitempty"`
	ControlOnly   bool                    `json:"control_only,omitempty"`
	ConsoleOrigin bool                    `json:"console_origin,omitempty"`

	// Round linkage: ParentID joins draft children, OriginItemID joins an
	// execution-result / progress round back to the round that started it.
	ParentID     string `json:"parent_id,omitempty"`
	OriginItemID string `json:"origin_item_id,omitempty"`

	Revision         int64      `json:"revision,omitempty"`
	SentAt           *time.Time `json:"sent_at,omitempty"`
	ReactionSentAt   *time.Time `json:"reaction_sent_at,omitempty"`
	UserInterrupted  bool       `json:"user_interrupted,omitempty"`
	AsyncExec        bool       `json:"async_exec,omitempty"`
	ActiveExecIDs    []string   `json:"active_exec_ids,omitempty"`
	TriggeredMsgIDs  []string   `json:"triggered_message_ids,omitempty"`
	RoundEventOffset int        `json:"round_event_offset,omitempty"`
	// AgentInputMsgCount is InboxItem.DeliveredMsgCount under an unambiguous
	// name. That counter is the turn-input cursor — how many inbound messages
	// have already been handed to the agent — and has nothing to do with how
	// many messages went out to DingTalk. Read from a delivery-state view the
	// original name invites exactly that misreading (a `sent` round carrying
	// `delivered_msg_count: 3` next to one action attempt), which cost a peer
	// team a false "silently failed send" investigation. Outbound delivery is
	// reconciled from ActionPlan / ActionAttemptCount, never from this field.
	// The stored InboxItem field keeps its name: it is persisted state.
	AgentInputMsgCount int `json:"agent_input_msg_count,omitempty"`

	// Decision action without its reasoning text; reasoning routinely quotes
	// the incoming message.
	DecisionAction string `json:"decision_action,omitempty"`
	// HasError replaces the raw error string, which can embed message content.
	HasError bool `json:"has_error,omitempty"`

	MessageCount       int                      `json:"message_count,omitempty"`
	Messages           []inboxMessageMetadata   `json:"messages,omitempty"`
	EventCount         int                      `json:"event_count,omitempty"`
	InstructionCount   int                      `json:"instruction_count,omitempty"`
	ExecResultCount    int                      `json:"exec_result_count,omitempty"`
	ExecProgressCount  int                      `json:"execution_progress_count,omitempty"`
	ActionPlan         *inboxActionPlanMetadata `json:"action_plan,omitempty"`
	ActionPlanApproved bool                     `json:"action_plan_approved,omitempty"`
	ActionAttemptCount int                      `json:"action_attempt_count,omitempty"`
	// RelatedItems are the rounds cross-linked to this one through
	// origin_item_id. Carrying them in the projection (not just in the
	// human-readable view) is the point: "did this round send anything?" is
	// answered by the *other* item of the pair, and a script or an agent reading
	// JSON must not have to re-derive that by scanning siblings or parsing the
	// deterministic result-round ID.
	RelatedItems []relatedRound `json:"related_items,omitempty"`
}

// relatedRound is one cross-linked round, reduced to identity and outcome.
type relatedRound struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	// DecisionAction is the round's terminal decision, without its reasoning
	// text. This is the field that resolves the contradiction P8 was filed about:
	// the result round carries the decision while the origin round may still read
	// pending_reply.
	DecisionAction string `json:"decision_action,omitempty"`
	// Direction is "origin" (the round that started this execution) or "derived"
	// (a result/progress round spawned from the item being shown).
	Direction string `json:"direction"`
}

// inboxShowJSON is `inbox show -json`: the API object verbatim, plus the
// resolved cross-links. The embedded struct flattens, so every original key is
// preserved unchanged and related_items is purely additive.
type inboxShowJSON struct {
	bridge.InboxItem
	RelatedItems []relatedRound `json:"related_items,omitempty"`
}

type inboxActionPlanMetadata struct {
	PlanID       string                `json:"plan_id,omitempty"`
	Revision     int64                 `json:"revision,omitempty"`
	ContinueTurn bool                  `json:"continue_turn,omitempty"`
	ForceDraft   bool                  `json:"force_draft,omitempty"`
	Actions      []inboxActionMetadata `json:"actions,omitempty"`
}

// inboxItemMetadataOf projects one item. It never mutates its input.
func inboxItemMetadataOf(it bridge.InboxItem) inboxItemMetadata {
	out := inboxItemMetadata{
		ID:                 it.ID,
		SubscriptionID:     it.SubscriptionID,
		Subscription:       it.Subscription,
		Status:             string(it.Status),
		CreatedAt:          it.CreatedAt,
		UpdatedAt:          it.UpdatedAt,
		Source:             it.Source,
		Mode:               it.Mode,
		SendPolicy:         it.SendPolicy,
		Direct:             it.Direct,
		ControlOnly:        it.ControlOnly,
		ConsoleOrigin:      it.ConsoleOrigin,
		ParentID:           it.ParentID,
		OriginItemID:       it.OriginItemID,
		Revision:           it.Revision,
		SentAt:             it.SentAt,
		ReactionSentAt:     it.ReactionSentAt,
		UserInterrupted:    it.UserInterrupted,
		AsyncExec:          it.AsyncExec,
		ActiveExecIDs:      append([]string(nil), it.ActiveExecIDs...),
		TriggeredMsgIDs:    append([]string(nil), it.TriggeredMessageIDs...),
		RoundEventOffset:   it.RoundEventOffset,
		AgentInputMsgCount: it.DeliveredMsgCount,
		HasError:           it.Error != "",
		EventCount:         len(it.Events),
		InstructionCount:   len(it.Instructions),
		ExecResultCount:    len(it.ExecResults),
		ExecProgressCount:  len(it.ExecutionProgress),
		ActionPlanApproved: it.ActionPlanApproved,
		ActionAttemptCount: len(it.ActionAttempts),
	}
	if it.Decision != nil {
		out.DecisionAction = it.Decision.Action
	}
	for _, m := range it.AllMessages() {
		out.Messages = append(out.Messages, inboxMessageMetadata{
			ID:                  m.ID,
			OpenMessageID:       m.OpenMessageID,
			ConversationID:      m.ConversationID,
			SenderUserID:        m.SenderUserID,
			SenderOpenID:        m.SenderOpenID,
			IsSelf:              m.IsSelf,
			CreateTime:          m.CreateTime,
			CreateTimeUnixMilli: m.CreateTimeUnixMilli,
			Profile:             m.Profile,
			AttachmentCount:     len(m.Attachments),
			RichRefCount:        len(m.RichRefs),
			ContentBytes:        len(m.Content),
		})
	}
	out.MessageCount = len(out.Messages)
	if it.ActionPlan != nil {
		statuses := map[string]string{}
		for _, attempt := range it.ActionAttempts {
			if attempt.ActionID != "" {
				statuses[attempt.ActionID] = string(attempt.Status)
			}
		}
		plan := &inboxActionPlanMetadata{
			PlanID:       it.ActionPlan.PlanID,
			Revision:     it.ActionPlan.Revision,
			ContinueTurn: it.ActionPlan.ContinueTurn,
			ForceDraft:   it.ActionPlan.ForceDraft,
		}
		for _, action := range it.ActionPlan.Actions {
			attempt := attemptForAction(it.ActionAttempts, action.ActionID)
			plan.Actions = append(plan.Actions, inboxActionMetadata{
				ActionID:             action.ActionID,
				Type:                 string(action.Type),
				Status:               statuses[action.ActionID],
				RemoteTaskID:         attempt.RemoteTaskID,
				RemoteMsgID:          attempt.RemoteMessageID,
				PlatformAuditRef:     attempt.PlatformAuditRef,
				PlatformAuditRefKind: attempt.PlatformAuditRefKind,
				DeliveryUncert:       attempt.DeliveryUncertain,
				BlockedReason:        string(attempt.DeliveryBlockedReason),
				BlockedRef:           attempt.DeliveryBlockedRef,
				StartedAt:            attempt.StartedAt,
				SentAt:               attempt.SentAt,
				RecalledAt:           attempt.RecalledAt,
				HasError:             attempt.Error != "",
			})
		}
		out.ActionPlan = plan
	}
	return out
}

func attemptForAction(attempts []bridge.ActionAttempt, actionID string) bridge.ActionAttempt {
	for i := len(attempts) - 1; i >= 0; i-- {
		if attempts[i].ActionID == actionID {
			return attempts[i]
		}
	}
	return bridge.ActionAttempt{}
}

func inboxItemsMetadataOf(items []bridge.InboxItem) []inboxItemMetadata {
	out := make([]inboxItemMetadata, 0, len(items))
	for i := range items {
		out = append(out, inboxItemMetadataOf(items[i]))
	}
	return out
}

// isOpenInboxItem is a thin alias over the bridge-owned predicate. The rule lives
// next to the InboxStatus constants (bridge.InboxStatus.IsOpen) so the CLI, the
// web console badge and any future caller share one definition; `inbox list -open`
// and the console used to carry one copy each, in two languages, and disagreed
// about pending_reply — which is what P9 was filed about.
func isOpenInboxItem(it bridge.InboxItem) bool {
	return it.Status.IsOpen()
}

// renderInboxMetadataDetail prints `inbox show --metadata-only` without `-json`.
//
// It renders the projection, never the InboxItem, so this view cannot grow a
// field the allowlist dropped: the full-text renderer (renderInboxDetail) prints
// message bodies, execution results, drafts, the raw error string and the whole
// Decision including its reasoning — all of which routinely quote the incoming
// private message. Related rounds are printed too, because they are exactly the
// safe part (id / status / decision action) and dropping them here is what made
// the flag a net loss in text mode.
func renderInboxMetadataDetail(meta inboxItemMetadata, related []relatedRound) {
	fmt.Print(inboxMetadataDetailString(meta))
	renderRelatedRounds(related)
}

// inboxMetadataDetailString renders one projected item as `label: value` lines.
// Empty optional values are skipped and item-level booleans print only when
// true, so the block stays scannable; the action plan keeps explicit true/false
// for its state fields, where an absent line would be ambiguous.
func inboxMetadataDetailString(meta inboxItemMetadata) string {
	var b strings.Builder
	line := func(label, value string) {
		if strings.TrimSpace(value) != "" {
			fmt.Fprintf(&b, "%-14s %s\n", label+":", value)
		}
	}
	line("id", meta.ID)
	line("status", meta.Status)
	line("subscription", fmt.Sprintf("%s (%s)", meta.Subscription, meta.SubscriptionID))
	line("mode", meta.Mode)
	line("send_policy", meta.SendPolicy)
	line("source", metadataSourceString(meta.Source))
	line("created", metadataStamp(meta.CreatedAt))
	line("updated", metadataStamp(meta.UpdatedAt))
	if meta.Direct {
		line("direct", "yes")
	}
	if meta.ControlOnly {
		line("control_only", "yes")
	}
	if meta.ConsoleOrigin {
		line("console_origin", "yes")
	}
	if meta.UserInterrupted {
		line("interrupted", "yes")
	}
	if meta.AsyncExec {
		line("async_exec", "yes")
	}
	line("sent", metadataStampPtr(meta.SentAt))
	line("reaction_sent", metadataStampPtr(meta.ReactionSentAt))
	line("origin_item", meta.OriginItemID)
	line("parent_item", meta.ParentID)
	if meta.Revision != 0 {
		line("revision", strconv.FormatInt(meta.Revision, 10))
	}
	line("decision", meta.DecisionAction)
	if meta.HasError {
		// The raw error string is dropped on purpose: gateway and DWS errors
		// echo the message they failed on.
		line("error", "yes (text withheld)")
	}
	line("active_execs", strings.Join(meta.ActiveExecIDs, ","))
	line("triggered_msgs", strings.Join(meta.TriggeredMsgIDs, ","))
	if meta.RoundEventOffset != 0 {
		line("event_offset", strconv.Itoa(meta.RoundEventOffset))
	}
	if meta.AgentInputMsgCount != 0 {
		line("agent_input_msgs", strconv.Itoa(meta.AgentInputMsgCount))
	}
	fmt.Fprintf(&b, "\ncounts:\n%s\n", indent(fmt.Sprintf(
		"messages=%d events=%d instructions=%d exec_results=%d exec_progress=%d action_attempts=%d",
		meta.MessageCount, meta.EventCount, meta.InstructionCount,
		meta.ExecResultCount, meta.ExecProgressCount, meta.ActionAttemptCount)))
	for i := range meta.Messages {
		fmt.Fprintf(&b, "\nmessage[%d]:\n%s\n", i, indent(metadataMessageString(meta.Messages[i])))
	}
	if meta.ActionPlan != nil {
		fmt.Fprintf(&b, "\naction_plan:\n%s\n", indent(metadataActionPlanString(*meta.ActionPlan, meta.ActionPlanApproved)))
	}
	return b.String()
}

func metadataStamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Local().Format("2006-01-02 15:04:05")
}

func metadataStampPtr(t *time.Time) string {
	if t == nil {
		return ""
	}
	return metadataStamp(*t)
}

func metadataSourceString(src dingconfig.SourceConfig) string {
	return metadataFields(" ",
		"type="+src.Type,
		"target="+src.Target,
		"open_id="+src.TargetOpenID,
		"conversation_id="+src.ConversationID,
		"profile="+src.Profile,
	)
}

// metadataFields joins key=value pairs with sep, dropping the ones whose value
// is empty: the safe view is meant to be scanned in a terminal or pasted into a
// ticket, so it must not print a wall of placeholders. Booleans and counters are
// always non-empty and therefore always shown.
func metadataFields(sep string, fields ...string) string {
	kept := make([]string, 0, len(fields))
	for _, f := range fields {
		if _, v, ok := strings.Cut(f, "="); ok && strings.TrimSpace(v) == "" {
			continue
		}
		kept = append(kept, f)
	}
	return strings.Join(kept, sep)
}

// metadataCount renders a counter that carries no information when zero as an
// empty value, so metadataFields drops the whole field.
func metadataCount(v int64) string {
	if v == 0 {
		return ""
	}
	return strconv.FormatInt(v, 10)
}

// metadataMessageString renders one projected message. The opaque sender ids
// stay (correlating a round against a binding table is the main metadata use
// case) while the display name and the body do not; content_bytes keeps the
// "empty ping or long report" signal without the text.
func metadataMessageString(m inboxMessageMetadata) string {
	return metadataFields("\n",
		"id="+m.ID,
		"open_message_id="+m.OpenMessageID,
		"conversation_id="+m.ConversationID,
		"sender_user_id="+m.SenderUserID,
		"sender_open_id="+m.SenderOpenID,
		"profile="+m.Profile,
		"created="+m.CreateTime,
		"created_ms="+metadataCount(m.CreateTimeUnixMilli),
		"self="+strconv.FormatBool(m.IsSelf),
		"content_bytes="+strconv.Itoa(m.ContentBytes),
		"attachments="+strconv.Itoa(m.AttachmentCount),
		"rich_refs="+strconv.Itoa(m.RichRefCount),
	)
}

// metadataActionPlanString renders the plan header plus one line per action,
// reduced to identity and delivery state: enough to answer "did anything
// actually go out?" without the content that was sent.
func metadataActionPlanString(plan inboxActionPlanMetadata, approved bool) string {
	var b strings.Builder
	b.WriteString(metadataFields("\n",
		"plan_id="+plan.PlanID,
		"revision="+strconv.FormatInt(plan.Revision, 10),
		"continue_turn="+strconv.FormatBool(plan.ContinueTurn),
		"force_draft="+strconv.FormatBool(plan.ForceDraft),
		"approved="+strconv.FormatBool(approved),
	))
	for _, action := range plan.Actions {
		fields := []string{
			"type=" + action.Type,
			"status=" + action.Status,
			"remote_task_id=" + action.RemoteTaskID,
			"remote_message_id=" + action.RemoteMsgID,
			"started=" + metadataStampPtr(action.StartedAt),
			"sent=" + metadataStampPtr(action.SentAt),
			"recalled=" + metadataStampPtr(action.RecalledAt),
		}
		// The two flags an operator must not miss are printed only when set; the
		// absence of a warning is the normal case and stays quiet.
		if action.PlatformAuditRef != "" {
			fields = append(fields, "platform_audit_ref="+action.PlatformAuditRef, "platform_audit_ref_kind="+action.PlatformAuditRefKind)
		}
		if action.DeliveryUncert {
			fields = append(fields, "delivery_uncertain=yes")
		}
		if action.BlockedReason != "" {
			fields = append(fields, "blocked_reason="+action.BlockedReason)
		}
		if action.BlockedRef != "" {
			fields = append(fields, "blocked_ref="+action.BlockedRef)
		}
		if action.HasError {
			fields = append(fields, "has_error=yes")
		}
		fmt.Fprintf(&b, "\n  %s %s", dash(action.ActionID), metadataFields(" ", fields...))
	}
	return b.String()
}
