package dingtalkdws

import (
	"context"
	"encoding/json"
	"time"
)

// ComparableUserID excludes the shared placeholder used by public accounts.
// Their OpenID, rather than this placeholder or a display name, proves identity.

// recoverSelfFromUnread uses the unique common participant of distinct direct
// conversations owned by the current DWS profile. Each qualifying conversation
// must contain both participants; one-way messages cannot identify the owner.
// This does not trust names or infer identity from group participants.
func (a *Adapter) recoverSelfFromUnread(ctx context.Context, unread []byte) *SelfInfo {
	var root map[string]any
	if json.Unmarshal(unread, &root) != nil {
		return nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	seen := make(map[string]bool)
	var common map[string]string
	qualified, attempted := 0, 0
	for _, raw := range unreadConversationItems(root) {
		conv, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		direct, known := firstBool(conv, "singleChat", "single_chat", "isSingleChat", "is_single_chat")
		cid := firstString(conv, "openConversationId", "open_conversation_id", "conversationId", "conversation_id", "cid")
		if !known || !direct || cid == "" || seen[cid] {
			continue
		}
		seen[cid] = true
		if attempted == 4 || probeCtx.Err() != nil {
			break
		}
		attempted++
		participants := a.selfProbeParticipants(probeCtx, cid)
		if len(participants) != 2 {
			continue
		}
		qualified++
		if common == nil {
			common = participants
			continue
		}
		for id, name := range common {
			otherName, exists := participants[id]
			if !exists {
				delete(common, id)
			} else if name == "" {
				common[id] = otherName
			}
		}
		if len(common) == 0 {
			return nil
		}
	}
	if qualified < 2 || len(common) != 1 || probeCtx.Err() != nil {
		return nil
	}
	for id, name := range common {
		return &SelfInfo{OpenID: id, Name: name, Source: "conversations"}
	}
	return nil
}

func (a *Adapter) selfProbeParticipants(ctx context.Context, cid string) map[string]string {
	callCtx, cancel := context.WithTimeout(ctx, a.searchResolveTimeout())
	defer cancel()
	out, err := a.run(callCtx, "chat", "+chat-messages", "--conversation-id", cid, "--limit", "20", "--format", "json")
	if err != nil {
		return nil
	}
	var root map[string]any
	if json.Unmarshal(out, &root) != nil {
		return nil
	}
	if success, present := root["success"]; present && !successTrue(success) {
		return nil
	}
	data := root
	if result, ok := root["result"].(map[string]any); ok {
		data = result
	}
	if got := firstString(data, "conversationId", "openConversationId", "conversation_id"); got != "" && got != cid {
		return nil
	}
	participants := make(map[string]string)
	for _, raw := range asSlice(data["messages"]) {
		msg, ok := raw.(map[string]any)
		if !ok {
			return nil
		}
		if got := firstString(msg, "conversationId", "openConversationId", "conversation_id"); got != "" && got != cid {
			return nil
		}
		// +chat-messages defines senderId as openDingTalkId. Do not apply
		// this field interpretation to generic message-list responses.
		id := firstString(msg, "senderId", "sender_id", "senderOpenDingTalkId", "senderOpenDingtalkId")
		if id == "" {
			return nil
		}
		participants[id] = firstString(msg, "senderName", "sender", "senderNick")
		if len(participants) > 2 {
			return nil
		}
	}
	return participants
}
