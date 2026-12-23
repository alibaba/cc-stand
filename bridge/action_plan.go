package bridge

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

type ActionType string

const (
	ActionTypeReply      ActionType = "reply"
	ActionTypeReact      ActionType = "react"
	ActionTypeReactText  ActionType = "react_text"
	ActionTypeUnreact    ActionType = "unreact"
	ActionTypeTodoCreate ActionType = "todo_create"
	ActionTypeTodoUpdate ActionType = "todo_update"
	ActionTypeTodoDone   ActionType = "todo_done"
	ActionTypeRecall     ActionType = "recall"
	ActionTypeAttachment ActionType = "attachment"
)

type RecallTargetRequest struct {
	ItemID   string `json:"target_item_id"`
	PlanID   string `json:"target_plan_id"`
	ActionID string `json:"target_action_id"`
}

type TodoAssigneeKind string

const (
	TodoAssigneeSelf          TodoAssigneeKind = "self"
	TodoAssigneeMessageSender TodoAssigneeKind = "message_sender"
	TodoAssigneeContactQuery  TodoAssigneeKind = "contact_query"
)

type TodoAssigneeRequest struct {
	Kind      TodoAssigneeKind `json:"kind"`
	MessageID string           `json:"message_id,omitempty"`
	Query     string           `json:"query,omitempty"`
}

type TodoTargetRequest struct {
	TaskID     string `json:"task_id,omitempty"`
	TitleQuery string `json:"title_query,omitempty"`
}

type TodoReminderKind string

const (
	TodoReminderBeforeDue TodoReminderKind = "before_due"
	TodoReminderAtTime    TodoReminderKind = "at_time"
)

type TodoReminderRequest struct {
	Kind          TodoReminderKind `json:"kind"`
	OffsetMinutes int              `json:"offset_minutes,omitempty"`
	At            string           `json:"at,omitempty"`
}

type TodoRecurrenceRequest struct {
	Frequency string `json:"frequency"`
	Interval  int    `json:"interval,omitempty"`
	Weekday   string `json:"weekday,omitempty"`
	MonthDay  int    `json:"month_day,omitempty"`
}

type TodoPatchRequest struct {
	Title    *string              `json:"title,omitempty"`
	DueAt    *string              `json:"due_at,omitempty"`
	Priority *int                 `json:"priority,omitempty"`
	Reminder *TodoReminderRequest `json:"reminder,omitempty"`
	// ClearReminder is separate from Reminder so omitted and explicit clear
	// remain distinguishable after strict JSON decoding.
	ClearReminder bool `json:"clear_reminder,omitempty"`
}

// UnmarshalJSON preserves the protocol distinction between an omitted
// reminder (leave unchanged) and an explicit null reminder (clear it).
func (p *TodoPatchRequest) UnmarshalJSON(data []byte) error {
	type plain TodoPatchRequest
	var raw map[string]json.RawMessage
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var decoded plain
	if err := decoder.Decode(&decoded); err != nil {
		return err
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*p = TodoPatchRequest(decoded)
	if reminder, present := raw["reminder"]; present && bytes.Equal(bytes.TrimSpace(reminder), []byte("null")) {
		p.Reminder = nil
		p.ClearReminder = true
	}
	return nil
}

type ActionPlanRequest struct {
	Revision         int64           `json:"revision"`
	ForceDraft       bool            `json:"force_draft,omitempty"`
	ContinueTurn     bool            `json:"continue_turn,omitempty"`
	SupersedesPlanID string          `json:"supersedes_plan_id,omitempty"`
	Actions          []ActionRequest `json:"actions"`
}

type ActionRequest struct {
	Ref                     string                 `json:"ref"`
	Type                    ActionType             `json:"type"`
	DependsOn               []string               `json:"depends_on,omitempty"`
	AnchorMessageID         string                 `json:"anchor_message_id,omitempty"`
	MentionSenderMessageIDs []string               `json:"mention_sender_message_ids,omitempty"`
	AdditionalOpenIDs       []string               `json:"additional_open_ids,omitempty"`
	Quote                   bool                   `json:"quote,omitempty"`
	Content                 string                 `json:"content,omitempty"`
	ReviewBasis             ReviewBasis            `json:"review_basis,omitempty"`
	Emoji                   string                 `json:"emoji,omitempty"`
	MediaType               string                 `json:"media_type,omitempty"`
	FilePath                string                 `json:"file_path,omitempty"`
	SHA256                  string                 `json:"sha256,omitempty"`
	Assignee                *TodoAssigneeRequest   `json:"assignee,omitempty"`
	Target                  *TodoTargetRequest     `json:"target,omitempty"`
	Title                   string                 `json:"title,omitempty"`
	Background              string                 `json:"background,omitempty"`
	DueAt                   string                 `json:"due_at,omitempty"`
	Reminder                *TodoReminderRequest   `json:"reminder,omitempty"`
	Recurrence              *TodoRecurrenceRequest `json:"recurrence,omitempty"`
	Priority                int                    `json:"priority,omitempty"`
	Patch                   *TodoPatchRequest      `json:"patch,omitempty"`
	Done                    *bool                  `json:"done,omitempty"`
	RecallTarget            *RecallTargetRequest   `json:"recall_target,omitempty"`
}

type ActionPlanSubmission struct {
	ItemID       string `json:"item_id"`
	ImplicitTurn bool   `json:"implicit_turn,omitempty"`
	ActionPlanRequest
}

type ActionPlan struct {
	ItemID           string   `json:"item_id"`
	Revision         int64    `json:"revision"`
	PlanID           string   `json:"plan_id"`
	PlanHash         string   `json:"plan_hash"`
	ForceDraft       bool     `json:"force_draft,omitempty"`
	SupersedesPlanID string   `json:"supersedes_plan_id,omitempty"`
	ContinueTurn     bool     `json:"continue_turn,omitempty"`
	Actions          []Action `json:"actions"`
	// MessageTargets is populated by bridge, never accepted in model requests.
	MessageTargets []platformapi.Message `json:"message_targets,omitempty"`
	// MissionID 是这条回复关联的事项，MissionVia 是怎么关联上的；由 bridge 定，不进 PlanHash。
	MissionID  string `json:"mission_id,omitempty"`
	MissionVia string `json:"mission_via,omitempty"`
}

type Action struct {
	ActionID string `json:"action_id"`
	ActionRequest
	ResolvedExecutorUserID       string `json:"resolved_executor_user_id,omitempty"`
	TodoIntentKey                string `json:"todo_intent_key,omitempty"`
	ReuseTodoTaskID              string `json:"reuse_todo_task_id,omitempty"`
	ResolvedTodoTaskID           string `json:"resolved_todo_task_id,omitempty"`
	ResolvedRecallMessageID      string `json:"resolved_recall_message_id,omitempty"`
	ResolvedRecallConversationID string `json:"resolved_recall_conversation_id,omitempty"`
	ResolvedRecallProfile        string `json:"resolved_recall_profile,omitempty"`
}

type ActionSubstepStatus string

const (
	ActionSubstepPending ActionSubstepStatus = "pending"
	ActionSubstepSending ActionSubstepStatus = "sending"
	ActionSubstepSent    ActionSubstepStatus = "sent"
	ActionSubstepFailed  ActionSubstepStatus = "failed"
	ActionSubstepUnknown ActionSubstepStatus = "unknown"
	ActionSubstepSkipped ActionSubstepStatus = "skipped"
)

type TodoActionSubstep struct {
	Status ActionSubstepStatus `json:"status"`
	Error  string              `json:"error,omitempty"`
}

type TodoActionProgress struct {
	Create            TodoActionSubstep `json:"create"`
	BackgroundComment TodoActionSubstep `json:"background_comment"`
	Reminder          TodoActionSubstep `json:"reminder"`
}

type ActionDeliveryStatus string

const (
	ActionDeliveryPending       ActionDeliveryStatus = "pending"
	ActionDeliverySending       ActionDeliveryStatus = "sending"
	ActionDeliverySent          ActionDeliveryStatus = "sent"
	ActionDeliveryFailed        ActionDeliveryStatus = "failed"
	ActionDeliveryPartialFailed ActionDeliveryStatus = "partial_failed"
	ActionDeliveryUnknown       ActionDeliveryStatus = "unknown"
	ActionDeliveryRecalling     ActionDeliveryStatus = "recalling"
	ActionDeliveryRecalled      ActionDeliveryStatus = "recalled"
	ActionDeliverySkipped       ActionDeliveryStatus = "skipped"
)

// SendRetryRecord is one failed attempt inside the bounded outbound send retry
// sequence. It is audit-only: replaying a delivery never happens automatically.
type SendRetryRecord = platformapi.RetryRecord

type ActionAttempt struct {
	PlanID            string               `json:"plan_id"`
	ActionID          string               `json:"action_id"`
	Type              ActionType           `json:"type"`
	PayloadHash       string               `json:"payload_hash"`
	Status            ActionDeliveryStatus `json:"status"`
	DeliveryUncertain bool                 `json:"delivery_uncertain,omitempty"`
	RetryHistory      []SendRetryRecord    `json:"retry_history,omitempty"`
	StartedAt         *time.Time           `json:"started_at,omitempty"`
	SentAt            *time.Time           `json:"sent_at,omitempty"`
	ResourceID        string               `json:"resource_id,omitempty"`
	Error             string               `json:"error,omitempty"`
	Todo              *TodoActionProgress  `json:"todo,omitempty"`
	DeliveryUUID      string               `json:"delivery_uuid,omitempty"`
	RemoteTaskID      string               `json:"remote_task_id,omitempty"`
	RemoteMessageID   string               `json:"remote_message_id,omitempty"`
	// PlatformAuditRef is the strongest identifier the send path actually
	// obtained. It is a platform message id only when PlatformAuditRefKind is
	// open_message_id. open_task_id and delivery_uuid are not message ids.
	PlatformAuditRef     string `json:"platform_audit_ref,omitempty"`
	PlatformAuditRefKind string `json:"platform_audit_ref_kind,omitempty"`
	RemoteConversationID string `json:"remote_conversation_id,omitempty"`
	RemoteProfile        string `json:"remote_profile,omitempty"`
	RemoteProfileTag     string `json:"remote_profile_tag,omitempty"`
	OutboundContentHash  string `json:"outbound_content_hash,omitempty"`
	// DeliveryBlockedReason is the machine-readable reason this reply was not
	// delivered even though its plan was committed (R8 / DO6). Scripts and the
	// console read this enum; the prose in Error is a label for humans only. The
	// alternative was measured on 2026-09-16: an events entry asserted a cause the
	// store contradicted (decision NULL, real cause supersedeExecutionProgressRounds).
	DeliveryBlockedReason DeliveryBlockReason `json:"delivery_blocked_reason,omitempty"`
	// DeliveryBlockedRef identifies what caused the block (for
	// duplicate_outbound_same_turn: the sibling `<item id>#<action id>`), so an
	// operator can verify it without reading prose. Identifiers only, never content.
	DeliveryBlockedRef string `json:"delivery_blocked_ref,omitempty"`
	// DeliveryBlockedOverrideAt records the operator authorization that re-armed
	// this attempt after the same-turn duplicate gate stopped it (R2 / DO3).
	// RetryActionPlan sets it and skipActionPlanReplyForDuplicateTurn honours it;
	// nothing else does. Approval state is deliberately not an override — batch
	// approving two plans is the incident that gate exists for.
	DeliveryBlockedOverrideAt *time.Time           `json:"delivery_blocked_override_at,omitempty"`
	RecallStatus              ActionDeliveryStatus `json:"recall_status,omitempty"`
	RecallStartedAt           *time.Time           `json:"recall_started_at,omitempty"`
	RecalledAt                *time.Time           `json:"recalled_at,omitempty"`
	RecallError               string               `json:"recall_error,omitempty"`
}

type ActionPlanProblem struct {
	Path    string   `json:"path"`
	Reason  string   `json:"reason"`
	Allowed []string `json:"allowed,omitempty"`
}

type ActionPlanValidationError struct {
	CurrentRevision int64               `json:"current_revision"`
	Problems        []ActionPlanProblem `json:"errors"`
}

func (e *ActionPlanValidationError) Error() string {
	if e == nil || len(e.Problems) == 0 {
		return "action plan validation failed"
	}
	return fmt.Sprintf("action plan validation failed: %s: %s", e.Problems[0].Path, e.Problems[0].Reason)
}

type ActionPlanResult struct {
	Status          string              `json:"status"`
	CurrentRevision int64               `json:"current_revision"`
	CurrentMessages []TurnMessage       `json:"current_messages,omitempty"`
	Errors          []ActionPlanProblem `json:"errors,omitempty"`
}

type TurnMessage struct {
	MessageID string `json:"message_id"`
	SenderRef string `json:"sender_ref"`
	Sender    string `json:"sender"`
	Content   string `json:"content"`
}

func CanonicalActionPlanHash(request ActionPlanRequest) (string, error) {
	canonical := request
	continueTurn := canonical.ContinueTurn
	// Preserve the persisted continuation identity used before continue_turn
	// became part of the public Action Plan request. The base plan hash omits
	// the flag, then the continuation marker derives a distinct final hash.
	canonical.ContinueTurn = false
	canonical.SupersedesPlanID = strings.TrimSpace(canonical.SupersedesPlanID)
	canonical.Actions = append([]ActionRequest(nil), request.Actions...)
	for index := range canonical.Actions {
		action := &canonical.Actions[index]
		basis, err := NormalizeReviewBasis(string(action.ReviewBasis))
		if err != nil {
			return "", fmt.Errorf("actions[%d]: %w", index, err)
		}
		if action.Type != ActionTypeReply && basis != "" {
			return "", fmt.Errorf("actions[%d].review_basis: only reply supports review basis", index)
		}
		action.ReviewBasis = basis
		action.Ref = strings.TrimSpace(action.Ref)
		action.DueAt = canonicalRFC3339(action.DueAt)
		action.DependsOn = trimStrings(action.DependsOn)
		action.MentionSenderMessageIDs = trimStrings(action.MentionSenderMessageIDs)
		action.AdditionalOpenIDs = trimStrings(action.AdditionalOpenIDs)
		if action.Reminder != nil {
			reminder := *action.Reminder
			reminder.At = canonicalRFC3339(reminder.At)
			action.Reminder = &reminder
		}
		if action.Patch != nil {
			patch := *action.Patch
			if patch.DueAt != nil {
				due := canonicalRFC3339(*patch.DueAt)
				patch.DueAt = &due
			}
			if patch.Reminder != nil {
				reminder := *patch.Reminder
				reminder.At = canonicalRFC3339(reminder.At)
				patch.Reminder = &reminder
			}
			action.Patch = &patch
		}
	}
	payload, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("marshal canonical action plan: %w", err)
	}
	digest := sha256.Sum256(payload)
	hash := hex.EncodeToString(digest[:])
	if continueTurn {
		continuationDigest := sha256.Sum256([]byte(hash + "\x00continue_turn=true"))
		hash = hex.EncodeToString(continuationDigest[:])
	}
	return hash, nil
}

func NormalizeActionPlan(itemID string, item *InboxItem, request ActionPlanRequest) (*ActionPlan, error) {
	hash, err := CanonicalActionPlanHash(request)
	if err != nil {
		return nil, err
	}
	plan := &ActionPlan{
		ItemID:           strings.TrimSpace(itemID),
		Revision:         request.Revision,
		PlanID:           actionPlanID(itemID, hash),
		PlanHash:         hash,
		ForceDraft:       request.ForceDraft,
		ContinueTurn:     request.ContinueTurn,
		SupersedesPlanID: strings.TrimSpace(request.SupersedesPlanID),
		Actions:          make([]Action, len(request.Actions)),
	}
	for index, requestAction := range request.Actions {
		requestAction.ReviewBasis, _ = NormalizeReviewBasis(string(requestAction.ReviewBasis))
		plan.Actions[index] = Action{
			ActionID:      fmt.Sprintf("action-%d", index+1),
			ActionRequest: requestAction,
		}
	}
	return plan, nil
}

func actionPlanID(itemID, planHash string) string {
	digest := sha256.Sum256([]byte(strings.TrimSpace(itemID) + "\x00" + planHash))
	return "plan-" + hex.EncodeToString(digest[:8])
}

func ValidateActionPlan(sub dingconfig.SubscriptionConfig, item *InboxItem, plan *ActionPlan) *ActionPlanValidationError {
	currentRevision := int64(1)
	if item != nil {
		currentRevision = item.CurrentRevision()
	}
	validation := &ActionPlanValidationError{CurrentRevision: currentRevision}
	add := func(path, reason string, allowed ...string) {
		validation.Problems = append(validation.Problems, ActionPlanProblem{Path: path, Reason: reason, Allowed: allowed})
	}
	if item == nil {
		add("item_id", "unknown_item")
		return validation
	}
	if plan == nil {
		add("plan", "required")
		return validation
	}
	if plan.ItemID != item.ID {
		add("item_id", "item_mismatch", item.ID)
	}
	if plan.Revision != currentRevision {
		add("revision", "stale_revision", fmt.Sprintf("%d", currentRevision))
	}
	if len(plan.Actions) == 0 {
		add("actions", "required")
	}
	// Retired workflow rounds cannot create new actions. New internal messages
	// use the ordinary permission and send-policy checks below; historical
	// assignment/projection fields no longer grant or restrict authority.
	if item.MissionLink != nil || item.LegacyMissionRetired {
		add("plan", "legacy_mission_retired")
	}
	if item.ControlOnly {
		add("plan", "control_only_requires_manual_send")
	}

	if item.ProgramNotification != nil && !sub.IsEnabled() {
		add("plan", "subscription_disabled")
	}

	if isProactiveItem(item) && !sub.AllowExtendedSend {
		add("plan", "allow_extended_send_disabled_for_proactive")
	}

	if sub.Source.Type == "group" && strings.TrimSpace(sub.Source.Target) == "" {
		add("plan", "group_target_unavailable")
	}
	messageByID := actionPlanMessages(item, plan)
	allowedMessageIDs := make([]string, 0, len(messageByID))
	currentSenderOpenIDs := make(map[string]struct{}, len(messageByID))
	for id, message := range messageByID {
		allowedMessageIDs = append(allowedMessageIDs, id)
		if openID := strings.TrimSpace(message.SenderOpenID); openID != "" {
			currentSenderOpenIDs[openID] = struct{}{}
		}
	}
	sort.Strings(allowedMessageIDs)
	seenRefs := make(map[string]int, len(plan.Actions))
	allTodoRefs := make(map[string]int)
	for index, action := range plan.Actions {
		if item.SubscriptionMessage != nil && missionActionLeaksInternalMetadata(action) {
			add(fmt.Sprintf("actions[%d]", index), "internal_metadata_in_visible_content")
		}
		if action.Type == ActionTypeTodoCreate || action.Type == ActionTypeTodoUpdate || action.Type == ActionTypeTodoDone {
			if ref := strings.TrimSpace(action.Ref); ref != "" {
				allTodoRefs[ref] = index
			}
		}
	}
	for index, action := range plan.Actions {
		base := fmt.Sprintf("actions[%d]", index)
		ref := strings.TrimSpace(action.Ref)
		if ref == "" {
			add(base+".ref", "required")
		} else if _, exists := seenRefs[ref]; exists {
			add(base+".ref", "duplicate")
		} else {
			seenRefs[ref] = index
		}
		for dependencyIndex, rawDependency := range action.DependsOn {
			dependency := strings.TrimSpace(rawDependency)
			path := fmt.Sprintf("%s.depends_on[%d]", base, dependencyIndex)
			dependencyActionIndex, exists := seenRefs[dependency]
			if !exists || dependencyActionIndex >= index {
				add(path, "dependency_must_precede_action")
			}
		}
		validateActionShape(add, base, action)

		if action.Type == ActionTypeReply || action.Type == ActionTypeReact || action.Type == ActionTypeReactText || action.Type == ActionTypeUnreact {
			anchor := strings.TrimSpace(action.AnchorMessageID)
			allowAnchorless := action.Type == ActionTypeReply && anchor == ""
			if _, exists := messageByID[anchor]; !exists && !allowAnchorless {
				add(base+".anchor_message_id", "unknown_message_id", allowedMessageIDs...)
			}
		}
		if action.Type == ActionTypeReact || action.Type == ActionTypeReactText || action.Type == ActionTypeUnreact {
			anchor := strings.TrimSpace(action.AnchorMessageID)
			anchorMessage, anchorExists := messageByID[anchor]
			if anchorExists && strings.TrimSpace(anchorMessage.OpenMessageID) == "" {
				add(base+".anchor_message_id", "reaction_message_reference_unavailable")
			}
			if anchorExists && strings.TrimSpace(anchorMessage.ConversationID) == "" && strings.TrimSpace(sub.Source.Target) == "" {
				add(base+".anchor_message_id", "reaction_group_target_unavailable")
			}
		}
		if action.Type == ActionTypeReply {
			anchor := strings.TrimSpace(action.AnchorMessageID)
			anchorMessage, anchorExists := messageByID[anchor]
			switch sub.Source.Type {
			case "user":
				if resolveDirectReplyOpenID(sub, item, anchorMessage, anchorExists) == "" {
					add(base+".anchor_message_id", "direct_reply_target_unavailable")
				}
			case "group":
				if strings.TrimSpace(sub.Source.Target) == "" {
					add(base+".anchor_message_id", "group_reply_target_unavailable")
				}
			}
			if strings.Contains(action.Content, "<@") {
				add(base+".content", "raw_mention_placeholder_forbidden")
			}
			if action.Quote {
				if !anchorExists || strings.TrimSpace(anchorMessage.OpenMessageID) == "" || strings.TrimSpace(anchorMessage.SenderOpenID) == "" {
					add(base+".quote", "quote_reference_unavailable")
				}
			}
		}
		if action.Type == ActionTypeAttachment && sub.Source.Type == "user" {
			if resolveDirectReplyOpenID(sub, item, item.Message, strings.TrimSpace(item.Message.ID) != "") == "" {
				add(base+".file_path", "direct_attachment_target_unavailable")
			}
		}
		seenMentions := make(map[string]struct{}, len(action.MentionSenderMessageIDs))
		for mentionIndex, rawID := range action.MentionSenderMessageIDs {
			messageID := strings.TrimSpace(rawID)
			if _, duplicate := seenMentions[messageID]; duplicate {
				add(fmt.Sprintf("%s.mention_sender_message_ids[%d]", base, mentionIndex), "duplicate")
			}
			seenMentions[messageID] = struct{}{}
			if _, exists := messageByID[messageID]; !exists {
				add(fmt.Sprintf("%s.mention_sender_message_ids[%d]", base, mentionIndex), "unknown_message_id", allowedMessageIDs...)
				continue
			}
			if message, exists := messageByID[messageID]; exists && strings.TrimSpace(message.SenderOpenID) == "" {
				add(fmt.Sprintf("%s.mention_sender_message_ids[%d]", base, mentionIndex), "sender_open_id_unavailable")
			}
		}
		if len(action.MentionSenderMessageIDs) > 0 && sub.Source.Type != "group" {
			add(base+".mention_sender_message_ids", "mentions_require_group")
		}
		if len(action.AdditionalOpenIDs) > 0 && !sub.AllowExtendedSend {
			add(base+".additional_open_ids", "allow_extended_send_disabled")
		}
		seenOpenIDs := make(map[string]struct{}, len(action.AdditionalOpenIDs))
		for openIDIndex, rawID := range action.AdditionalOpenIDs {
			openID := strings.TrimSpace(rawID)
			if openID == "" {
				add(fmt.Sprintf("%s.additional_open_ids[%d]", base, openIDIndex), "empty")
			} else if _, duplicate := seenOpenIDs[openID]; duplicate {
				add(fmt.Sprintf("%s.additional_open_ids[%d]", base, openIDIndex), "duplicate")
			}
			seenOpenIDs[openID] = struct{}{}
			if _, exists := currentSenderOpenIDs[openID]; exists {
				add(fmt.Sprintf("%s.additional_open_ids[%d]", base, openIDIndex), "current_sender_requires_message_id")
			}
		}
		if len(action.AdditionalOpenIDs) > 0 && sub.Source.Type != "group" {
			add(base+".additional_open_ids", "mentions_require_group")
		}
		if action.Type == ActionTypeReply && len(allTodoRefs) > 0 {
			dependencies := make(map[string]struct{}, len(action.DependsOn))
			for _, dependency := range action.DependsOn {
				dependencies[strings.TrimSpace(dependency)] = struct{}{}
			}
			for todoRef, todoIndex := range allTodoRefs {
				if todoIndex >= index {
					add(base+".depends_on", "todo_must_precede_confirmation", todoRef)
					continue
				}
				if _, exists := dependencies[todoRef]; !exists {
					add(base+".depends_on", "todo_confirmation_requires_dependency", todoRef)
				}
			}
		}
		if action.Type == ActionTypeTodoCreate && action.Assignee != nil && action.Assignee.Kind == TodoAssigneeMessageSender {
			messageID := strings.TrimSpace(action.Assignee.MessageID)
			message, exists := messageByID[messageID]
			if !exists {
				add(base+".assignee.message_id", "unknown_message_id", allowedMessageIDs...)
			} else if strings.TrimSpace(message.SenderUserID) == "" {
				add(base+".assignee.message_id", "sender_user_id_unavailable")
			}
		}
	}
	if len(validation.Problems) == 0 {
		return nil
	}
	return validation
}

func missionActionLeaksInternalMetadata(action Action) bool {
	content := strings.Join([]string{
		action.Content, action.Title, action.Background, action.FilePath, action.Emoji,
	}, "\n")
	if action.Assignee != nil {
		content += "\n" + action.Assignee.Query + "\n" + action.Assignee.MessageID
	}
	if action.Target != nil {
		content += "\n" + action.Target.TaskID + "\n" + action.Target.TitleQuery
	}
	if action.Patch != nil && action.Patch.Title != nil {
		content += "\n" + *action.Patch.Title
	}
	content = strings.ToLower(content)
	// Chat actions are plain text. Any XML-like element in a Mission-sensitive
	// output is therefore an internal-envelope leak, regardless of which schema
	// tag a future protocol version adds.
	for offset := 0; offset < len(content); offset++ {
		if content[offset] != '<' {
			continue
		}
		index := offset + 1
		if index < len(content) && content[index] == '/' {
			index++
		}
		if index < len(content) && ((content[index] >= 'a' && content[index] <= 'z') || content[index] == '_') {
			if end := strings.IndexByte(content[index:], '>'); end >= 0 && end <= 128 {
				return true
			}
		}
	}
	if strings.Contains(content, "cc-stand mission") || strings.Contains(content, "<cc_stand") {
		return true
	}
	exactMarkers := []string{
		"mission", "assignment_ref", "mission_ref", "mission_context", "occurrence_ref",
		"source_updates", "target_assignments", "session_bootstrap", "bridge_state",
		"turn_directives", "recent_outbound", "conversation_messages", "execution_events", "attention_message",
		"required_input", "deliverable_ready", "details_truncated", "coordinator_failed", "projection_truncated",
		"delivery_unknown", "delivery_failed", "policy_blocked", "target_disabled", "endpoint_changed", "child_not_sent",
		"mission_lane_closed", "missing_requester_identity", "identity_ambiguous", "target_not_subscribed",
		"no_progress", "proposal_too_large", "goal>", "completion_criteria", "relevant_context", "source_requester",
		"missing_information", "evidence_summary", "next_actions", "recovery_context", "memory_snapshot",
	}
	tokens := strings.FieldsFunc(content, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '-'
	})
	for _, token := range tokens {
		if missionOpaqueRefToken(token) {
			return true
		}
		for _, marker := range exactMarkers {
			if token == marker {
				return true
			}
		}
	}
	return false
}

func missionOpaqueRefToken(token string) bool {
	for _, prefix := range []string{"mref_", "asg_", "obs_", "step_", "att_"} {
		if !strings.HasPrefix(token, prefix) || len(token) < len(prefix)+16 {
			continue
		}
		for _, r := range token[len(prefix):] {
			if !unicode.IsDigit(r) && (r < 'a' || r > 'f') {
				return false
			}
		}
		return true
	}
	return false
}

// resolveDirectReplyOpenID binds an anchorless direct reply to the subscription
// peer without making the Action Plan depend on one triggering message. Older
// target-only subscriptions learn the peer open ID from the messages already
// persisted in the active Round.
func resolveDirectReplyOpenID(sub dingconfig.SubscriptionConfig, item *InboxItem, anchor platformapi.Message, anchorExists bool) string {
	if openID := strings.TrimSpace(sub.Source.TargetOpenID); openID != "" {
		return openID
	}
	if anchorExists && !anchor.IsSelf {
		if openID := strings.TrimSpace(anchor.SenderOpenID); openID != "" {
			return openID
		}
	}
	if item == nil {
		return ""
	}
	targetUserID := strings.TrimSpace(sub.Source.Target)
	unique := ""
	ambiguous := false
	messages := append([]platformapi.Message(nil), item.AllMessages()...)
	messages = append(messages, item.Message)
	for _, message := range messages {
		openID := strings.TrimSpace(message.SenderOpenID)
		if message.IsSelf || openID == "" {
			continue
		}
		if targetUserID != "" && strings.TrimSpace(message.SenderUserID) == targetUserID {
			return openID
		}
		if unique == "" {
			unique = openID
		} else if unique != openID {
			ambiguous = true
		}
	}
	if ambiguous {
		return ""
	}
	return unique
}

func validateActionShape(add func(string, string, ...string), base string, action Action) {
	if _, err := NormalizeReviewBasis(string(action.ReviewBasis)); err != nil {
		add(base+".review_basis", "invalid_review_basis")
	}
	if action.Type != ActionTypeReply && strings.TrimSpace(string(action.ReviewBasis)) != "" {
		add(base+".review_basis", "reply_only")
	}
	switch action.Type {
	case ActionTypeReply:
		if strings.TrimSpace(action.Content) == "" {
			add(base+".content", "required")
		}
	case ActionTypeReact, ActionTypeUnreact:
		if strings.TrimSpace(action.Emoji) == "" {
			add(base+".emoji", "required")
		}
	case ActionTypeReactText:
		if strings.TrimSpace(action.Content) == "" {
			add(base+".content", "required")
		}
	case ActionTypeTodoCreate:
		if strings.TrimSpace(action.Title) == "" {
			add(base+".title", "required")
		}
		if action.Assignee == nil {
			add(base+".assignee", "required")
		} else {
			validateTodoAssigneeShape(add, base+".assignee", *action.Assignee)
		}
		validateTodoScheduleShape(add, base, action.DueAt, action.Reminder, action.Recurrence, action.Priority)
	case ActionTypeTodoUpdate:
		if action.Target == nil {
			add(base+".target", "required")
		} else {
			validateTodoTargetShape(add, base+".target", *action.Target)
		}
		if action.Patch == nil {
			add(base+".patch", "required")
		} else {
			validateTodoPatchShape(add, base+".patch", *action.Patch)
		}
	case ActionTypeTodoDone:
		if action.Target == nil {
			add(base+".target", "required")
		} else {
			validateTodoTargetShape(add, base+".target", *action.Target)
		}
		if action.Done == nil {
			add(base+".done", "required")
		}
	case ActionTypeRecall:
		if action.RecallTarget == nil {
			add(base+".recall_target", "required")
		} else if strings.TrimSpace(action.RecallTarget.ItemID) == "" || strings.TrimSpace(action.RecallTarget.PlanID) == "" || strings.TrimSpace(action.RecallTarget.ActionID) == "" {
			add(base+".recall_target", "target_item_id_target_plan_id_target_action_id_required")
		}
	case ActionTypeAttachment:
		switch strings.ToLower(strings.TrimSpace(action.MediaType)) {
		case "file":
		default:
			add(base+".media_type", "unsupported", "file")
		}
		if path := strings.TrimSpace(action.FilePath); path == "" {
			add(base+".file_path", "required")
		} else if !filepath.IsAbs(path) {
			add(base+".file_path", "absolute_path_required")
		}
		digest := strings.TrimSpace(action.SHA256)
		decoded, err := hex.DecodeString(digest)
		if err != nil || len(decoded) != sha256.Size {
			add(base+".sha256", "invalid_sha256")
		}
	default:
		add(base+".type", "unsupported", supportedActionTypes()...)
	}
}

func validateTodoAssigneeShape(add func(string, string, ...string), base string, assignee TodoAssigneeRequest) {
	switch assignee.Kind {
	case TodoAssigneeSelf:
	case TodoAssigneeMessageSender:
		if strings.TrimSpace(assignee.MessageID) == "" {
			add(base+".message_id", "required")
		}
	case TodoAssigneeContactQuery:
		if strings.TrimSpace(assignee.Query) == "" {
			add(base+".query", "required")
		}
	default:
		add(base+".kind", "unsupported", string(TodoAssigneeSelf), string(TodoAssigneeMessageSender), string(TodoAssigneeContactQuery))
	}
}

func validateTodoTargetShape(add func(string, string, ...string), base string, target TodoTargetRequest) {
	hasID := strings.TrimSpace(target.TaskID) != ""
	hasTitle := strings.TrimSpace(target.TitleQuery) != ""
	if hasID == hasTitle {
		add(base, "require_exactly_one_of_task_id_or_title_query")
	}
}

func validateTodoScheduleShape(add func(string, string, ...string), base, dueAt string, reminder *TodoReminderRequest, recurrence *TodoRecurrenceRequest, priority int) {
	dueAt = strings.TrimSpace(dueAt)
	if dueAt != "" {
		if _, err := time.Parse(time.RFC3339, dueAt); err != nil {
			add(base+".due_at", "invalid_rfc3339")
		}
	}
	if priority != 0 && priority != 10 && priority != 20 && priority != 30 && priority != 40 {
		add(base+".priority", "unsupported", "10", "20", "30", "40")
	}
	if reminder != nil {
		switch reminder.Kind {
		case TodoReminderBeforeDue:
			if dueAt == "" {
				add(base+".due_at", "required_for_before_due_reminder")
			}
		case TodoReminderAtTime:
			if _, err := time.Parse(time.RFC3339, strings.TrimSpace(reminder.At)); err != nil {
				add(base+".reminder.at", "invalid_rfc3339")
			}
		default:
			add(base+".reminder.kind", "unsupported", string(TodoReminderBeforeDue), string(TodoReminderAtTime))
		}
	}
	if recurrence != nil {
		if dueAt == "" {
			add(base+".due_at", "required_for_recurrence")
		}
		switch strings.ToLower(strings.TrimSpace(recurrence.Frequency)) {
		case "daily", "weekly", "monthly":
		default:
			add(base+".recurrence.frequency", "unsupported", "daily", "weekly", "monthly")
		}
		if recurrence.Interval < 0 {
			add(base+".recurrence.interval", "must_be_positive")
		}
	}
}

func validateTodoPatchShape(add func(string, string, ...string), base string, patch TodoPatchRequest) {
	if patch.Title == nil && patch.DueAt == nil && patch.Priority == nil && patch.Reminder == nil && !patch.ClearReminder {
		add(base, "empty")
	}
	if patch.Title != nil && strings.TrimSpace(*patch.Title) == "" {
		add(base+".title", "empty")
	}
	if patch.DueAt != nil {
		if strings.TrimSpace(*patch.DueAt) == "" {
			add(base+".due_at", "clearing_not_supported")
		} else if _, err := time.Parse(time.RFC3339, strings.TrimSpace(*patch.DueAt)); err != nil {
			add(base+".due_at", "invalid_rfc3339")
		}
	}
	if patch.Priority != nil && *patch.Priority != 10 && *patch.Priority != 20 && *patch.Priority != 30 && *patch.Priority != 40 {
		add(base+".priority", "unsupported", "10", "20", "30", "40")
	}
	if patch.Reminder != nil && patch.ClearReminder {
		add(base+".reminder", "conflicts_with_clear_reminder")
	}
	if patch.Reminder != nil {
		switch patch.Reminder.Kind {
		case TodoReminderBeforeDue:
		case TodoReminderAtTime:
			if _, err := time.Parse(time.RFC3339, strings.TrimSpace(patch.Reminder.At)); err != nil {
				add(base+".reminder.at", "invalid_rfc3339")
			}
		default:
			add(base+".reminder.kind", "unsupported", string(TodoReminderBeforeDue), string(TodoReminderAtTime))
		}
	}
}

func supportedActionTypes() []string {
	types := []string{
		string(ActionTypeReply), string(ActionTypeReact), string(ActionTypeReactText), string(ActionTypeUnreact),
		string(ActionTypeTodoCreate), string(ActionTypeTodoUpdate), string(ActionTypeTodoDone),
		string(ActionTypeRecall), string(ActionTypeAttachment),
	}
	sort.Strings(types)
	return types
}

func canonicalRFC3339(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return value
	}
	return parsed.UTC().Format(time.RFC3339)
}

func trimStrings(values []string) []string {
	if values == nil {
		return nil
	}
	trimmed := make([]string, len(values))
	for index, value := range values {
		trimmed[index] = strings.TrimSpace(value)
	}
	return trimmed
}
