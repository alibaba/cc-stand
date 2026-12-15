package bridge

import (
	"context"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// selfChatFixtureEngine builds an engine whose first subscription is the owner
// self-subscription and whose second subscription targets a peer, mirroring
// the config order that let the self-subscription steal a peer chat
// (docs/bug-self-subscription-conversation-steal.md).
func selfChatFixtureEngine(t *testing.T) *Engine {
	t.Helper()
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	stubDWSConfig(t, cfg)
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{
		{
			ID: "sub-self", Name: "我", OwnerName: "订阅者本人", Platform: "dingtalkdws",
			Source: dingconfig.SourceConfig{Type: "user", Target: "owner-user", TargetOpenID: "owner-open"},
		},
		{
			ID: "sub-peer", Name: "同事甲", Platform: "dingtalkdws",
			Source: dingconfig.SourceConfig{Type: "user", Target: "peer-user", TargetOpenID: "peer-open"},
		},
	}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	engine := NewEngine(cfg, store)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "owner-user", OpenID: "owner-open", Name: "订阅者本人"})
	engine.SetBatchWindow(time.Hour)
	return engine
}

// TestSingleChatFallbackIgnoresOwnerEchoInPeerChat is the regression for the
// self-subscription conversation steal: a peer DM snapshot that contains the
// owner's own reply must still route to the peer subscription, even though
// the owner self-subscription sits earlier in config order and the owner's
// reply sender matches its target.
func TestSingleChatFallbackIgnoresOwnerEchoInPeerChat(t *testing.T) {
	engine := selfChatFixtureEngine(t)
	adapter := dingtalkdws.New(map[string]any{"discover_profiles": false})
	conversation := platformapi.ConversationMessages{
		ConversationID: "cid-peer-dm",
		SingleChat:     true,
		Messages: []platformapi.Message{
			{ID: "m-peer", ConversationID: "cid-peer-dm", SenderUserID: "peer-user", SenderOpenID: "peer-open", Content: "问题"},
			{ID: "m-owner", ConversationID: "cid-peer-dm", SenderUserID: "owner-user", SenderOpenID: "owner-open", Content: "回复"},
		},
	}
	index := engine.subscriptionIndexForConversation(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", adapter, conversation)
	if index != 1 {
		t.Fatalf("peer DM matched subscription index %d, want 1 (sub-peer)", index)
	}

	// A snapshot holding only the owner's echo (the peer has not spoken
	// inside the visible window) must not bind the self subscription either:
	// the peer DM's title names the peer, not the account.
	echoOnly := platformapi.ConversationMessages{
		ConversationID: "cid-peer-dm",
		Title:          "同事甲",
		SingleChat:     true,
		Messages: []platformapi.Message{
			{ID: "m-owner", ConversationID: "cid-peer-dm", SenderUserID: "owner-user", SenderOpenID: "owner-open", Content: "回复"},
		},
	}
	if index := engine.subscriptionIndexForConversation(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", adapter, echoOnly); index != -1 {
		t.Fatalf("owner-echo-only DM matched subscription index %d, want -1", index)
	}
}

// TestSelfSubscriptionStillMatchesPureSelfChat keeps the owner self-chat
// working: a titled snapshot where every message is provably self-sent binds to
// the self-subscription.
func TestSelfSubscriptionStillMatchesPureSelfChat(t *testing.T) {
	engine := selfChatFixtureEngine(t)
	adapter := dingtalkdws.New(map[string]any{"discover_profiles": false})
	conversation := platformapi.ConversationMessages{
		ConversationID: "cid-self-chat",
		Title:          "订阅者本人",
		SingleChat:     true,
		Messages: []platformapi.Message{
			{ID: "m-1", ConversationID: "cid-self-chat", SenderUserID: "owner-user", SenderOpenID: "owner-open", Content: "备忘一"},
			{ID: "m-2", ConversationID: "cid-self-chat", SenderUserID: "owner-user", SenderOpenID: "owner-open", Content: "备忘二"},
		},
	}
	index := engine.subscriptionIndexForConversation(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", adapter, conversation)
	if index != 0 {
		t.Fatalf("pure self chat matched subscription index %d, want 0 (sub-self)", index)
	}

	// sub.OwnerName alone is enough to recognise the title: a DWS profile whose
	// SelfInfo carries no display name must not cost the self subscription its
	// own chat.
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "owner-user", OpenID: "owner-open"})
	if index := engine.subscriptionIndexForConversation(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", adapter, conversation); index != 0 {
		t.Fatalf("self chat matched via owner_name = %d, want 0 (sub-self)", index)
	}
}

// TestSelfSubscriptionRefusesUntitledSnapshot pins the closing half of the
// conversation-steal fix. "Every message is provably self-sent" is NOT proof of
// a self chat: a peer DM the owner opened and the peer has not answered yet has
// the identical shape, and the listAll conversationMessagesList payload has no
// title fallback, so an untitled snapshot is unprovable and must bind nothing.
// Cost of the trade-off, asserted here so it is a decision and not a surprise:
// an untitled genuine self chat also stays unbound until a titled snapshot
// arrives.
func TestSelfSubscriptionRefusesUntitledSnapshot(t *testing.T) {
	adapter := dingtalkdws.New(map[string]any{"discover_profiles": false})
	ownerBurst := func(cid string) []platformapi.Message {
		return []platformapi.Message{
			{ID: "m-owner-1", ConversationID: cid, SenderUserID: "owner-user", SenderOpenID: "owner-open", Content: "在吗"},
			{ID: "m-owner-2", ConversationID: cid, SenderUserID: "owner-user", SenderOpenID: "owner-open", Content: "帮我看下"},
		}
	}
	for _, tt := range []struct {
		name string
		cid  string
	}{
		{name: "peer dm awaiting reply", cid: "cid-peer-dm"},
		{name: "self chat without title", cid: "cid-self-chat"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			engine := selfChatFixtureEngine(t)
			conversation := platformapi.ConversationMessages{
				ConversationID: tt.cid,
				SingleChat:     true,
				Messages:       ownerBurst(tt.cid),
			}
			if index := engine.subscriptionIndexForConversation(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", adapter, conversation); index != -1 {
				t.Fatalf("untitled owner-only snapshot matched subscription index %d, want -1", index)
			}
		})
	}
}

// TestSelfSubscriptionRefusesPeerTitledOwnerBurst covers the shape that
// originally caused the steal: the peer's own DM title plus a window holding
// only the owner's messages.
func TestSelfSubscriptionRefusesPeerTitledOwnerBurst(t *testing.T) {
	engine := selfChatFixtureEngine(t)
	adapter := dingtalkdws.New(map[string]any{"discover_profiles": false})
	conversation := platformapi.ConversationMessages{
		ConversationID: "cid-peer-dm",
		Title:          "同事甲",
		SingleChat:     true,
		Messages: []platformapi.Message{
			{ID: "m-owner-1", ConversationID: "cid-peer-dm", SenderUserID: "owner-user", SenderOpenID: "owner-open", Content: "在吗"},
		},
	}
	if index := engine.subscriptionIndexForConversation(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", adapter, conversation); index != -1 {
		t.Fatalf("peer-titled owner burst matched subscription index %d, want -1", index)
	}
}

// TestSelfSubscriptionRefusesPeerTitleContainingOwnerName pins the title layer
// against a peer whose display name merely contains the owner's. The message
// half of the proof is already satisfied here — a peer DM the owner opened
// before the peer replied holds only owner messages — so a substring title test
// would let both layers pass at once and permanently bind the peer's
// conversation to the self subscription.
func TestSelfSubscriptionRefusesPeerTitleContainingOwnerName(t *testing.T) {
	engine := selfChatFixtureEngine(t)
	adapter := dingtalkdws.New(map[string]any{"discover_profiles": false})
	peerDM := platformapi.ConversationMessages{
		ConversationID: "cid-peer-dm",
		Title:          "订阅者本人的同事",
		SingleChat:     true,
		Messages: []platformapi.Message{
			{ID: "m-owner-1", ConversationID: "cid-peer-dm", SenderUserID: "owner-user", SenderOpenID: "owner-open", Content: "在吗"},
		},
	}
	if index := engine.subscriptionIndexForConversation(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", adapter, peerDM); index != -1 {
		t.Fatalf("peer title containing the owner name matched subscription index %d, want -1", index)
	}

	// Tightening the title test must not cost the self subscription its own chat:
	// a title that equals the owner's name still binds.
	selfChat := platformapi.ConversationMessages{
		ConversationID: "cid-self-chat",
		Title:          "订阅者本人",
		SingleChat:     true,
		Messages: []platformapi.Message{
			{ID: "m-self-1", ConversationID: "cid-self-chat", SenderUserID: "owner-user", SenderOpenID: "owner-open", Content: "备忘"},
		},
	}
	if index := engine.subscriptionIndexForConversation(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", adapter, selfChat); index != 0 {
		t.Fatalf("exact-title self chat matched subscription index %d, want 0 (sub-self)", index)
	}
}

// TestActiveConversationFallbackIgnoresOwnerEcho covers the ActiveConversation
// route: a last message sent by the owner is not peer-identity evidence, and
// the self-subscription never matches through a sender.
func TestActiveConversationFallbackIgnoresOwnerEcho(t *testing.T) {
	engine := selfChatFixtureEngine(t)
	adapter := dingtalkdws.New(map[string]any{"discover_profiles": false})
	conversation := platformapi.ActiveConversation{
		ID:   "cid-peer-dm",
		Type: "user",
		Source: dingconfig.SourceConfig{
			Type: "user", Target: "peer-user", TargetOpenID: "peer-open", ConversationID: "cid-peer-dm",
		},
		LastMessage: platformapi.Message{ID: "m-owner", SenderUserID: "owner-user", SenderOpenID: "owner-open"},
	}
	if index := engine.subscriptionIndexForActiveConversation(context.Background(), engine.beginPollCycle(), "dingtalkdws", adapter, conversation); index != 1 {
		t.Fatalf("active conversation matched subscription index %d, want 1 (sub-peer)", index)
	}
	// Strip the resolved peer identity: only the owner's echo remains, so the
	// conversation must stay unmatched instead of binding the self sub.
	conversation.Source = dingconfig.SourceConfig{Type: "user"}
	if index := engine.subscriptionIndexForActiveConversation(context.Background(), engine.beginPollCycle(), "dingtalkdws", adapter, conversation); index != -1 {
		t.Fatalf("owner-echo active conversation matched subscription index %d, want -1", index)
	}
}

// TestCommitLearnedConversationIDsRejectsDuplicate pins the second fence: a
// learned conversation ID that is already bound to another subscription must
// not be committed, otherwise conversation-ID routing becomes ambiguous and
// config order decides who steals the chat.
func TestCommitLearnedConversationIDsRejectsDuplicate(t *testing.T) {
	engine := selfChatFixtureEngine(t)
	var saved *dingconfig.Config
	engine.SetConfigSaver(func(cfg *dingconfig.Config) error {
		saved = cfg.Clone()
		return nil
	})
	// Peer sub legitimately learns the conversation first.
	if changed, err := engine.commitLearnedConversationIDs(map[string]string{"sub-peer": "cid-peer-dm"}); err != nil || !changed {
		t.Fatalf("first learn = %v, %v; want true, nil", changed, err)
	}
	// The self sub must not learn the same conversation ID.
	if changed, err := engine.commitLearnedConversationIDs(map[string]string{"sub-self": "cid-peer-dm"}); err != nil || changed {
		t.Fatalf("duplicate learn = %v, %v; want false, nil", changed, err)
	}
	if saved == nil {
		t.Fatal("config saver never invoked")
	}
	for _, sub := range saved.Subscriptions {
		switch sub.ID {
		case "sub-peer":
			if sub.Source.ConversationID != "cid-peer-dm" {
				t.Fatalf("sub-peer conversation ID = %q, want cid-peer-dm", sub.Source.ConversationID)
			}
		case "sub-self":
			if sub.Source.ConversationID != "" {
				t.Fatalf("sub-self conversation ID = %q, want empty", sub.Source.ConversationID)
			}
		}
	}
	// A distinct conversation ID still commits for the self sub.
	if changed, err := engine.commitLearnedConversationIDs(map[string]string{"sub-self": "cid-self-chat"}); err != nil || !changed {
		t.Fatalf("distinct learn = %v, %v; want true, nil", changed, err)
	}
}
