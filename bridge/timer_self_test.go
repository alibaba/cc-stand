package bridge

import (
	"net/http"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func TestTimerCommandSelfChatIngestion(t *testing.T) {
	s, store, _ := newCCEnsureServer(t, "", func(cfg *dingconfig.Config, _ tree.Workspace, _ *Store) {
		sub := ccTestSubscription("self", "我自己", "user")
		sub.OwnerName, sub.TriggerScope = "我", "all"
		sub.Source.Target, sub.Source.TargetOpenID, sub.Source.ConversationID = "self-uid", "self-open", "cid-self"
		cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
	})
	e := s.engine
	e.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-uid", OpenID: "self-open", Nick: "我"})
	e.SetBatchWindow(time.Hour)
	sub, _ := e.rawSubscription("self")
	echo := agentSentSelfMessage("echo", platformapi.AgentSentNo)
	echo.Content = "已给你设置提醒"
	e.recordOutboundEcho(sub.ID, echo.Content)
	human := agentSentSelfMessage("human", platformapi.AgentSentNo)
	human.Content = "每天 18 点提醒我开会"
	page := platformapi.ConversationMessages{ConversationID: sub.Source.ConversationID, SingleChat: true, Messages: []platformapi.Message{echo, human}}
	if _, err := e.ingestProfileConversationForSubscription(t.Context(), e.beginPollCycle(), 0, "", e.platformFor(sub.Platform), page, downloadOpts{}, false); err != nil {
		t.Fatal(err)
	}
	w := e.workerFor(sub)
	w.mu.Lock()
	item := newRoundItem(sub, w.pendingMsgs, nil)
	item.TriggeredMessageIDs = w.pendingTriggerIDs
	w.clearPendingEpisodeLocked()
	w.mu.Unlock()
	if len(item.Messages) != 1 || item.Messages[0].ID != human.ID || !item.Messages[0].IsSelf {
		t.Fatal("expected only the owner's new message after echo filtering")
	}
	h := timerCommandTurn(t, s, mustTakeoverCC(t, store, sub.ID), item, 1, 0)
	rec := standAPIRequest(s.Handler(), http.MethodPost, "/api/internal/timer/create", `{"cron":"0 18 * * *","prompt":"提醒我开会"}`, h)
	requireStandAPIStatus(t, rec, 200)
}

func TestTimerOwnerInputSelfChatScope(t *testing.T) {
	self := ccTestSubscription("self", "我自己", "user")
	self.OwnerName = "我"
	human := agentSentSelfMessage("m", platformapi.AgentSentNo)
	human.IsSelf = true
	for _, tc := range []struct {
		name   string
		change func(*dingconfig.SubscriptionConfig, *InboxItem, *ProxyTurnContext)
	}{
		{"other direct", func(s *dingconfig.SubscriptionConfig, _ *InboxItem, _ *ProxyTurnContext) { s.OwnerName = "" }},
		{"group", func(s *dingconfig.SubscriptionConfig, _ *InboxItem, _ *ProxyTurnContext) { s.Source.Type = "group" }},
		{"history", func(_ *dingconfig.SubscriptionConfig, i *InboxItem, _ *ProxyTurnContext) { i.DeliveredMsgCount = 1 }},
		{"queued", func(_ *dingconfig.SubscriptionConfig, _ *InboxItem, p *ProxyTurnContext) { p.msgEnd = 0 }},
		{"background", func(_ *dingconfig.SubscriptionConfig, i *InboxItem, _ *ProxyTurnContext) { i.TriggeredMessageIDs = nil }},
		{"agent", func(_ *dingconfig.SubscriptionConfig, i *InboxItem, _ *ProxyTurnContext) {
			i.Messages[0].AgentSent = platformapi.AgentSentYes
		}},
		{"unknown", func(_ *dingconfig.SubscriptionConfig, i *InboxItem, _ *ProxyTurnContext) {
			i.Messages[0].AgentSent = platformapi.AgentSentUnknown
		}},
		{"peer", func(_ *dingconfig.SubscriptionConfig, i *InboxItem, _ *ProxyTurnContext) {
			i.Messages[0].IsSelf = false
		}},
	} {
		sub, turn := self, ProxyTurnContext{msgEnd: 1}
		item := newRoundItem(sub, []platformapi.Message{human}, nil)
		item.TriggeredMessageIDs = []string{human.ID}
		tc.change(&sub, item, &turn)
		if timerOwnerInput(sub, item, turn) {
			t.Errorf("%s: unexpected owner evidence", tc.name)
		}
	}
}
