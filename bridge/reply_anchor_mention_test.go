package bridge

import (
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// 多客户同批时，mention 指向谁就锚到谁，避免投递层拿错提问人。
func TestReplyOutboundPrefersMentionAnchorForConcurrentAskers(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	item := &InboxItem{Messages: []platformapi.Message{
		{ID: "a1", ConversationID: "g1", Sender: "客户A", SenderOpenID: "ou_a", Content: "A 的问题 1", CreateTimeUnixMilli: 1000},
		{ID: "a2", ConversationID: "g1", Sender: "客户A", SenderOpenID: "ou_a", Content: "A 的问题 2", CreateTimeUnixMilli: 1100},
		{ID: "b1", ConversationID: "g1", Sender: "客户B", SenderOpenID: "ou_b", Content: "B 的问题", CreateTimeUnixMilli: 1200},
	}}
	rB := Action{ActionID: "rB", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "答 B", MentionSenderMessageIDs: []string{"b1"}}}
	rA := Action{ActionID: "rA", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "答 A", MentionSenderMessageIDs: []string{"a1"}}}
	item.ActionPlan = &ActionPlan{Actions: []Action{rB, rA}}

	outB, err := engine.replyOutbound(sub, item, rB)
	if err != nil {
		t.Fatal(err)
	}
	if outB.Original.ID != "b1" || outB.Original.Sender != "客户B" {
		t.Fatalf("reply B anchor = %+v, want b1/客户B", outB.Original)
	}
	outA, err := engine.replyOutbound(sub, item, rA)
	if err != nil {
		t.Fatal(err)
	}
	if outA.Original.ID != "a1" || outA.Original.Sender != "客户A" {
		t.Fatalf("reply A anchor = %+v, want a1/客户A", outA.Original)
	}
}

// 只回一条时，也按 mention 锚到对应提问人，而不是空锚点/最新消息。
func TestReplyOutboundMentionAnchorForSingleReply(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	item := &InboxItem{Messages: []platformapi.Message{
		{ID: "a1", ConversationID: "g1", Sender: "客户A", SenderOpenID: "ou_a", Content: "A 的问题", CreateTimeUnixMilli: 1000},
		{ID: "b1", ConversationID: "g1", Sender: "客户B", SenderOpenID: "ou_b", Content: "B 的问题", CreateTimeUnixMilli: 2000},
	}}
	action := Action{ActionID: "rA", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "答 A", MentionSenderMessageIDs: []string{"a1"}}}
	item.ActionPlan = &ActionPlan{Actions: []Action{action}}
	out, err := engine.replyOutbound(sub, item, action)
	if err != nil {
		t.Fatal(err)
	}
	if out.Original.ID != "a1" || out.Original.Sender != "客户A" {
		t.Fatalf("anchor = %+v, want a1/客户A", out.Original)
	}
}

// mention 指向订阅者自己的消息时不得锚定（owner-reply 场景防引用自己）。
func TestReplyOutboundMentionSkipsSelfMessage(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	item := &InboxItem{Messages: []platformapi.Message{
		{ID: "self1", ConversationID: "g1", Sender: "我", SenderOpenID: "ou_me", Content: "我自己的话", IsSelf: true, CreateTimeUnixMilli: 1000},
		{ID: "a1", ConversationID: "g1", Sender: "客户A", SenderOpenID: "ou_a", Content: "A 的问题", CreateTimeUnixMilli: 2000},
	}}
	action := Action{ActionID: "r1", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "答", MentionSenderMessageIDs: []string{"self1"}}}
	item.ActionPlan = &ActionPlan{Actions: []Action{action}}
	out, err := engine.replyOutbound(sub, item, action)
	if err != nil {
		t.Fatal(err)
	}
	if out.Original.ID != "" {
		t.Fatalf("mention 指向自己消息时不应锚定, got %+v", out.Original)
	}
}

// 空内容（系统/占位）消息跳过，回退到后续可用候选。
func TestReplyOutboundMentionSkipsEmptyContent(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	item := &InboxItem{Messages: []platformapi.Message{
		{ID: "empty1", ConversationID: "g1", Sender: "系统", SenderOpenID: "ou_sys", Content: "", CreateTimeUnixMilli: 1000},
		{ID: "a1", ConversationID: "g1", Sender: "客户A", SenderOpenID: "ou_a", Content: "A 的问题", CreateTimeUnixMilli: 2000},
	}}
	action := Action{ActionID: "r1", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "答", MentionSenderMessageIDs: []string{"empty1", "a1"}}}
	item.ActionPlan = &ActionPlan{Actions: []Action{action}}
	out, err := engine.replyOutbound(sub, item, action)
	if err != nil {
		t.Fatal(err)
	}
	if out.Original.ID != "a1" {
		t.Fatalf("空内容消息应跳过并锚到 a1, got %+v", out.Original)
	}
}
