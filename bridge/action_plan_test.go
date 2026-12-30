package bridge

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func TestMissionMetadataLeakGateUsesTokenBoundaries(t *testing.T) {
	for _, content := range []string{
		"Please confirm the submission deadline and permission scope.",
		"The commission calculation is ready for review.",
		"Please check the continuation of the release notes.",
	} {
		if missionActionLeaksInternalMetadata(Action{ActionRequest: ActionRequest{Content: content}}) {
			t.Fatalf("ordinary content was classified as Mission metadata: %q", content)
		}
	}
	for _, content := range []string{
		"回传 cont_0123456789abcdef0123456789abcdef",
		"内部消息 sm_0123456789abcdef0123456789abcdef",
		"cc-stand continuation send",
		"stand_continuation",
		"关联事项 mission_0123456789abcdef0123456789abcdef",
		"请查看 <mission_context>internal</mission_context>",
		"cc-stand mission show",
	} {
		if !missionActionLeaksInternalMetadata(Action{ActionRequest: ActionRequest{Content: content}}) {
			t.Fatalf("internal Mission metadata was not rejected: %q", content)
		}
	}
}

func TestValidateActionPlanAcceptsImmutableAttachment(t *testing.T) {
	item := &InboxItem{ID: "item-1", Revision: 1}
	sub := dingconfig.SubscriptionConfig{
		Source:            dingconfig.SourceConfig{Type: "group", Target: "cid-1"},
		AllowExtendedSend: true,
	}
	plan, err := NormalizeActionPlan(item.ID, item, ActionPlanRequest{Revision: 1, Actions: []ActionRequest{{
		Ref:       "bundle",
		Type:      ActionTypeAttachment,
		MediaType: "file",
		FilePath:  "/tmp/bundle.zip",
		SHA256:    strings.Repeat("a", 64),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if validation := ValidateActionPlan(sub, item, plan); validation != nil {
		t.Fatalf("validation = %#v", validation)
	}
}

func TestValidateActionPlanRejectsMutableOrUnsupportedAttachment(t *testing.T) {
	item := &InboxItem{ID: "item-1", Revision: 1}
	sub := dingconfig.SubscriptionConfig{
		Source:            dingconfig.SourceConfig{Type: "group", Target: "cid-1"},
		AllowExtendedSend: true,
	}
	plan, err := NormalizeActionPlan(item.ID, item, ActionPlanRequest{Revision: 1, Actions: []ActionRequest{{
		Ref:       "image",
		Type:      ActionTypeAttachment,
		MediaType: "image",
		FilePath:  "relative.png",
		SHA256:    "not-a-digest",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	validation := ValidateActionPlan(sub, item, plan)
	if validation == nil ||
		!hasActionPlanProblem(validation.Problems, "actions[0].media_type", "unsupported") ||
		!hasActionPlanProblem(validation.Problems, "actions[0].file_path", "absolute_path_required") ||
		!hasActionPlanProblem(validation.Problems, "actions[0].sha256", "invalid_sha256") {
		t.Fatalf("validation = %#v", validation)
	}
}

func TestValidateActionPlanPreflightsAttachmentDeliveryTarget(t *testing.T) {
	request := ActionPlanRequest{Revision: 1, Actions: []ActionRequest{{
		Ref:       "bundle",
		Type:      ActionTypeAttachment,
		MediaType: "file",
		FilePath:  "/tmp/bundle.zip",
		SHA256:    strings.Repeat("a", 64),
	}}}
	tests := []struct {
		name       string
		sub        dingconfig.SubscriptionConfig
		item       *InboxItem
		wantPath   string
		wantReason string
	}{
		{
			name:       "group target unavailable",
			sub:        dingconfig.SubscriptionConfig{Source: dingconfig.SourceConfig{Type: "group"}, AllowExtendedSend: true},
			item:       &InboxItem{ID: "item-group", Revision: 1},
			wantPath:   "plan",
			wantReason: "group_target_unavailable",
		},
		{
			name:       "direct target unavailable",
			sub:        dingconfig.SubscriptionConfig{Source: dingconfig.SourceConfig{Type: "user"}, AllowExtendedSend: true},
			item:       &InboxItem{ID: "item-direct-missing", Revision: 1},
			wantPath:   "actions[0].file_path",
			wantReason: "direct_attachment_target_unavailable",
		},
		{
			name: "direct sender available",
			sub:  dingconfig.SubscriptionConfig{Source: dingconfig.SourceConfig{Type: "user"}, AllowExtendedSend: true},
			item: &InboxItem{
				ID:       "item-direct",
				Revision: 1,
				Message:  platformapi.Message{ID: "m-direct", SenderOpenID: "open-peer"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan, err := NormalizeActionPlan(tt.item.ID, tt.item, request)
			if err != nil {
				t.Fatal(err)
			}
			validation := ValidateActionPlan(tt.sub, tt.item, plan)
			if tt.wantReason == "" {
				if validation != nil {
					t.Fatalf("validation = %#v, want nil", validation)
				}
				return
			}
			if validation == nil || !hasActionPlanProblem(validation.Problems, tt.wantPath, tt.wantReason) {
				t.Fatalf("validation = %#v, want %s", validation, tt.wantReason)
			}
		})
	}
}

func TestCanonicalActionPlanHashNormalizesRFC3339(t *testing.T) {
	a := ActionPlanRequest{
		Revision: 2,
		Actions: []ActionRequest{{
			Ref:      "todo",
			Type:     ActionTypeTodoCreate,
			Title:    "提交周报",
			DueAt:    "2026-07-24T09:00:00+08:00",
			Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeSelf},
		}},
	}
	b := ActionPlanRequest{
		Revision: 2,
		Actions: []ActionRequest{{
			Ref:      "todo",
			Type:     ActionTypeTodoCreate,
			Title:    "提交周报",
			DueAt:    "2026-07-24T01:00:00Z",
			Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeSelf},
		}},
	}

	ah, err := CanonicalActionPlanHash(a)
	if err != nil {
		t.Fatal(err)
	}
	bh, err := CanonicalActionPlanHash(b)
	if err != nil {
		t.Fatal(err)
	}
	if ah != bh {
		t.Fatalf("hash mismatch: %s != %s", ah, bh)
	}
}

func TestNormalizeActionPlanScopesPlanIDToItem(t *testing.T) {
	request := ActionPlanRequest{Revision: 1, Actions: []ActionRequest{{Ref: "reply", Type: ActionTypeReply, Content: "收到"}}}
	first, err := NormalizeActionPlan("item-a", nil, request)
	if err != nil {
		t.Fatal(err)
	}
	second, err := NormalizeActionPlan("item-b", nil, request)
	if err != nil {
		t.Fatal(err)
	}
	if first.PlanID == second.PlanID || first.PlanHash != second.PlanHash {
		t.Fatalf("plans = %#v %#v", first, second)
	}
}

func TestNormalizeActionPlanIncludesContinuationInWireIdentity(t *testing.T) {
	request := ActionPlanRequest{
		Revision: 1, ContinueTurn: true,
		Actions: []ActionRequest{{Ref: "progress", Type: ActionTypeReply, Content: "我先确认"}},
	}
	continued, err := NormalizeActionPlan("item-a", nil, request)
	if err != nil {
		t.Fatal(err)
	}
	request.ContinueTurn = false
	final, err := NormalizeActionPlan("item-a", nil, request)
	if err != nil {
		t.Fatal(err)
	}
	if !continued.ContinueTurn || final.ContinueTurn || continued.PlanHash == final.PlanHash || continued.PlanID == final.PlanID {
		t.Fatalf("continued/final plans = %#v / %#v", continued, final)
	}
	encoded, err := json.Marshal(continued)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"continue_turn":true`) {
		t.Fatalf("continued wire response = %s", encoded)
	}

	request.ContinueTurn = false
	baseHash, err := CanonicalActionPlanHash(request)
	if err != nil {
		t.Fatal(err)
	}
	legacyHash := fmt.Sprintf("%x", sha256.Sum256([]byte(baseHash+"\x00continue_turn=true")))
	if continued.PlanHash != legacyHash {
		t.Fatalf("continued hash = %s, want legacy identity %s", continued.PlanHash, legacyHash)
	}
}

func TestValidateActionPlanPreflightsReplyDeliveryRequirements(t *testing.T) {
	item := &InboxItem{ID: "item-1", Revision: 1, Message: platformapi.Message{ID: "m-a", OpenMessageID: "m-a"}}
	sub := dingconfig.SubscriptionConfig{Source: dingconfig.SourceConfig{Type: "group"}, AllowExtendedSend: true}
	plan, err := NormalizeActionPlan(item.ID, item, ActionPlanRequest{Revision: 1, Actions: []ActionRequest{{
		Ref: "reply", Type: ActionTypeReply, AnchorMessageID: "m-a", MentionSenderMessageIDs: []string{"m-a"}, Content: "<@raw> 收到",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	validation := ValidateActionPlan(sub, item, plan)
	if validation == nil || !hasActionPlanProblem(validation.Problems, "actions[0].content", "raw_mention_placeholder_forbidden") ||
		!hasActionPlanProblem(validation.Problems, "actions[0].mention_sender_message_ids[0]", "sender_open_id_unavailable") {
		t.Fatalf("validation = %#v", validation)
	}
}

func TestValidateActionPlanRejectsAnchorlessReactionAndMissingDirectRoute(t *testing.T) {
	item := &InboxItem{ID: "item-1", Revision: 1, Instructions: []UserInstruction{{Content: "主动提醒我"}}}
	sub := dingconfig.SubscriptionConfig{Source: dingconfig.SourceConfig{Type: "user"}, AllowExtendedSend: true}
	plan, err := NormalizeActionPlan(item.ID, item, ActionPlanRequest{Revision: 1, Actions: []ActionRequest{
		{Ref: "react", Type: ActionTypeReact, Emoji: "赞"},
		{Ref: "reply", Type: ActionTypeReply, Content: "已处理"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	validation := ValidateActionPlan(sub, item, plan)
	if validation == nil || !hasActionPlanProblem(validation.Problems, "actions[0].anchor_message_id", "unknown_message_id") ||
		!hasActionPlanProblem(validation.Problems, "actions[1].anchor_message_id", "direct_reply_target_unavailable") {
		t.Fatalf("validation = %#v", validation)
	}
}

func TestValidateActionPlanAcceptsAnchorlessReplyForTargetOnlyDirectSubscription(t *testing.T) {
	item := &InboxItem{
		ID:       "item-1",
		Revision: 1,
		Message: platformapi.Message{
			ID:           "m-peer",
			SenderUserID: "peer-user",
			SenderOpenID: "peer-open",
		},
	}
	item.Messages = []platformapi.Message{item.Message}
	sub := dingconfig.SubscriptionConfig{
		Source:            dingconfig.SourceConfig{Type: "user", Target: "peer-user"},
		SendPolicy:        dingconfig.SendPolicyAuto,
		AllowExtendedSend: true,
	}
	plan, err := NormalizeActionPlan(item.ID, item, ActionPlanRequest{Revision: 1, Actions: []ActionRequest{{
		Ref: "reply", Type: ActionTypeReply, Content: "收到",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if validation := ValidateActionPlan(sub, item, plan); validation != nil {
		t.Fatalf("validation = %#v", validation)
	}
}

func TestValidateActionPlanPreflightsReactionReferences(t *testing.T) {
	item := &InboxItem{ID: "item-1", Revision: 1, Message: platformapi.Message{ID: "m1"}}
	plan, err := NormalizeActionPlan(item.ID, item, ActionPlanRequest{Revision: 1, Actions: []ActionRequest{{Ref: "react", Type: ActionTypeReact, AnchorMessageID: "m1", Emoji: "not-an-emoji"}}})
	if err != nil {
		t.Fatal(err)
	}
	validation := ValidateActionPlan(dingconfig.SubscriptionConfig{Source: dingconfig.SourceConfig{Type: "user"}}, item, plan)
	if validation == nil || !hasActionPlanProblem(validation.Problems, "actions[0].anchor_message_id", "reaction_message_reference_unavailable") {
		t.Fatalf("validation = %#v", validation)
	}
	if !hasActionPlanProblem(validation.Problems, "actions[0].anchor_message_id", "reaction_group_target_unavailable") {
		t.Fatalf("group route validation = %#v", validation)
	}
}

func TestValidateActionPlanRequiresDependencyToPrecedeAction(t *testing.T) {
	item := &InboxItem{
		ID:       "item-1",
		Revision: 1,
		Message: platformapi.Message{
			ID:             "m-a",
			Sender:         "张三",
			SenderUserID:   "user-1",
			SenderOpenID:   "open-1",
			ConversationID: "cid-1",
		},
	}
	plan := &ActionPlan{
		ItemID:   item.ID,
		Revision: 1,
		PlanID:   "plan-1",
		Actions: []Action{
			{
				ActionID: "action-1",
				ActionRequest: ActionRequest{
					Ref:             "reply",
					Type:            ActionTypeReply,
					DependsOn:       []string{"todo"},
					AnchorMessageID: "m-a",
					Content:         "已经设置好了",
				},
			},
			{
				ActionID: "action-2",
				ActionRequest: ActionRequest{
					Ref:      "todo",
					Type:     ActionTypeTodoCreate,
					Title:    "提交周报",
					Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeSelf},
				},
			},
		},
	}
	sub := dingconfig.SubscriptionConfig{
		ID:       "sub-1",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "group", Target: "cid-1"},
	}

	got := ValidateActionPlan(sub, item, plan)
	if got == nil || !hasActionPlanProblem(got.Problems, "actions[0].depends_on[0]", "dependency_must_precede_action") {
		t.Fatalf("validation = %#v", got)
	}
}

func TestValidateActionPlanRejectsInvalidTodoShapes(t *testing.T) {
	empty := ""
	item := &InboxItem{ID: "item-1", Revision: 1, Message: platformapi.Message{ID: "m-a"}}
	tests := []struct {
		name   string
		action ActionRequest
		path   string
		reason string
	}{
		{
			name: "sender without message id",
			action: ActionRequest{Ref: "todo", Type: ActionTypeTodoCreate, Title: "提交周报",
				Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeMessageSender}},
			path: "actions[0].assignee.message_id", reason: "required",
		},
		{
			name: "reminder before missing due",
			action: ActionRequest{Ref: "todo", Type: ActionTypeTodoCreate, Title: "提交周报",
				Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeSelf}, Reminder: &TodoReminderRequest{Kind: TodoReminderBeforeDue, OffsetMinutes: 30}},
			path: "actions[0].due_at", reason: "required_for_before_due_reminder",
		},
		{
			name: "invalid due",
			action: ActionRequest{Ref: "todo", Type: ActionTypeTodoCreate, Title: "提交周报", DueAt: "明天下午",
				Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeSelf}},
			path: "actions[0].due_at", reason: "invalid_rfc3339",
		},
		{
			name: "empty update patch",
			action: ActionRequest{Ref: "todo", Type: ActionTypeTodoUpdate,
				Target: &TodoTargetRequest{TaskID: "task-1"}, Patch: &TodoPatchRequest{}},
			path: "actions[0].patch", reason: "empty",
		},
		{
			name: "clear due unsupported",
			action: ActionRequest{Ref: "todo", Type: ActionTypeTodoUpdate,
				Target: &TodoTargetRequest{TaskID: "task-1"}, Patch: &TodoPatchRequest{DueAt: &empty}},
			path: "actions[0].patch.due_at", reason: "clearing_not_supported",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan, err := NormalizeActionPlan(item.ID, item, ActionPlanRequest{Revision: 1, Actions: []ActionRequest{tt.action}})
			if err != nil {
				t.Fatal(err)
			}
			got := ValidateActionPlan(dingconfig.SubscriptionConfig{}, item, plan)
			if got == nil || !hasActionPlanProblem(got.Problems, tt.path, tt.reason) {
				t.Fatalf("validation = %#v", got)
			}
		})
	}
}

func hasActionPlanProblem(problems []ActionPlanProblem, path, reason string) bool {
	for _, problem := range problems {
		if problem.Path == path && problem.Reason == reason {
			return true
		}
	}
	return false
}

func quoteMentionFixture() *InboxItem {
	item := &InboxItem{ID: "item-1", Revision: 1, Message: platformapi.Message{
		ID:            "m-a",
		OpenMessageID: "open-msg-a",
		SenderUserID:  "member-1",
		SenderOpenID:  "open-member-1",
		Sender:        "成员甲",
	}}
	item.Messages = []platformapi.Message{
		item.Message,
		{
			ID:            "m-b",
			OpenMessageID: "open-msg-b",
			SenderUserID:  "member-2",
			SenderOpenID:  "open-member-2",
			Sender:        "成员乙",
		},
	}
	return item
}

func TestValidateActionPlanAllowsQuotingOneMemberWhileMentioningAnother(t *testing.T) {
	item := quoteMentionFixture()
	sub := dingconfig.SubscriptionConfig{
		Source:            dingconfig.SourceConfig{Type: "group", Target: "cid-synthetic"},
		AllowExtendedSend: true,
	}
	plan, err := NormalizeActionPlan(item.ID, item, ActionPlanRequest{Revision: 1, Actions: []ActionRequest{{
		Ref: "reply", Type: ActionTypeReply, AnchorMessageID: "m-a", Quote: true,
		MentionSenderMessageIDs: []string{"m-b"}, Content: "帮忙看下这条",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if validation := ValidateActionPlan(sub, item, plan); validation != nil {
		t.Fatalf("validation = %#v", validation)
	}
}

func TestValidateActionPlanQuoteWithAdditionalOpenIDsStillRequiresExtendedSend(t *testing.T) {
	item := quoteMentionFixture()
	sub := dingconfig.SubscriptionConfig{Source: dingconfig.SourceConfig{Type: "group", Target: "cid-synthetic"}}
	plan, err := NormalizeActionPlan(item.ID, item, ActionPlanRequest{Revision: 1, Actions: []ActionRequest{{
		Ref: "reply", Type: ActionTypeReply, AnchorMessageID: "m-a", Quote: true,
		AdditionalOpenIDs: []string{"open-member-3"}, Content: "帮忙看下这条",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	validation := ValidateActionPlan(sub, item, plan)
	if validation == nil || !hasActionPlanProblem(validation.Problems, "actions[0].additional_open_ids", "allow_extended_send_disabled") {
		t.Fatalf("validation = %#v", validation)
	}
}

func TestValidateActionPlanQuoteStillRequiresUsableReference(t *testing.T) {
	item := quoteMentionFixture()
	item.Message.OpenMessageID = ""
	item.Messages[0] = item.Message
	sub := dingconfig.SubscriptionConfig{
		Source:            dingconfig.SourceConfig{Type: "group", Target: "cid-synthetic"},
		AllowExtendedSend: true,
	}
	plan, err := NormalizeActionPlan(item.ID, item, ActionPlanRequest{Revision: 1, Actions: []ActionRequest{{
		Ref: "reply", Type: ActionTypeReply, AnchorMessageID: "m-a", Quote: true,
		MentionSenderMessageIDs: []string{"m-b"}, Content: "帮忙看下这条",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	validation := ValidateActionPlan(sub, item, plan)
	if validation == nil || !hasActionPlanProblem(validation.Problems, "actions[0].quote", "quote_reference_unavailable") {
		t.Fatalf("validation = %#v", validation)
	}
}

func TestReplyOutboundQuotesAnchorWhileMentioningAnotherMember(t *testing.T) {
	item := quoteMentionFixture()
	sub := dingconfig.SubscriptionConfig{Source: dingconfig.SourceConfig{Type: "group", Target: "cid-synthetic"}}
	engine := &Engine{store: newTestStore(t), cfg: &dingconfig.Config{}}
	out, err := engine.replyOutbound(sub, item, Action{ActionID: "reply", ActionRequest: ActionRequest{
		Type: ActionTypeReply, AnchorMessageID: "m-a", Quote: true,
		MentionSenderMessageIDs: []string{"m-b"}, Content: "帮忙看下这条",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Quote {
		t.Fatalf("Quote = false, want true")
	}
	if out.Original.OpenMessageID != "open-msg-a" || out.Original.SenderOpenID != "open-member-1" {
		t.Fatalf("Original = %#v", out.Original)
	}
	if len(out.Mentions) != 1 || out.Mentions[0] != "open-member-2" {
		t.Fatalf("Mentions = %#v", out.Mentions)
	}
}
