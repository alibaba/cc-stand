package bridge

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const testUICreate = `{"version":"1.0","createSurface":{"surfaceId":"plan","catalogId":"cc-stand","sendDataModel":true,"components":[{"id":"root","component":"Button","child":"label","action":{"event":{"name":"choose"}}},{"id":"label","component":"Text","text":{"@path":"/title"}}],"dataModel":{"title":"周五","list":[3,5]}}}`
const testUIChoose = `{"version":"1.0","action":{"surfaceId":"plan","name":"choose","sourceComponentId":"root","context":{"value":"周六"}}}`

func submitUI(t *testing.T, s *Server, endpoint string, req any, headers map[string]string, status int) uiReceipt {
	t.Helper()
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	rec := standAPIRequest(s.Handler(), http.MethodPost, "/api/ui/"+endpoint, string(raw), headers)
	requireStandAPIStatus(t, rec, status)
	if status != 200 {
		return uiReceipt{}
	}
	return decodeStandAPIResponse[uiReceipt](t, rec)
}

func TestUISnapshotRestartActionAndExpiry(t *testing.T) {
	f := newStandChatFixture(t, false)
	publish := UIEmitRequest{StandID: f.stand.ID, Summary: "日期", OperationID: "create", Message: json.RawMessage(testUICreate)}
	first := submitUI(t, f.server, "emit", publish, ownerOrigin, 200)
	if first.InstanceID == "" || first.Version != 1 {
		t.Fatal(first)
	}
	if retry := submitUI(t, f.server, "emit", publish, ownerOrigin, 200); retry != first {
		t.Fatalf("create retried: %+v", retry)
	}
	publish.OperationID = ""
	submitUI(t, f.server, "emit", publish, ownerOrigin, 409)
	update := UIEmitRequest{InstanceID: first.InstanceID, Version: 1, Message: json.RawMessage(`{"version":"1.0","updateDataModel":{"surfaceId":"plan","path":"/list/1","value":7}}`)}
	submitUI(t, f.server, "emit", update, ownerOrigin, 200)
	submitUI(t, f.server, "emit", update, ownerOrigin, 409)
	update.Version++
	update.Message = json.RawMessage(`{"version":"1.0","updateComponents":{"surfaceId":"plan","components":[{"id":"label","component":"Text","text":"新标题"}]}}`)
	submitUI(t, f.server, "emit", update, ownerOrigin, 200)
	f.restart(t, false)
	u, err := f.engine.uiInstance(first.InstanceID)
	if err != nil || u.Version != 3 || len(u.Messages) != 1 ||
		!strings.Contains(string(u.Messages[0]), "新标题") || !strings.Contains(string(u.Messages[0]), "[3,7]") {
		t.Fatalf("restore: %+v %v", u, err)
	}
	f.agent.behaviors = answering("选好了")
	req := UIActionRequest{InstanceID: u.InstanceID, Version: u.Version, OperationID: "click", Message: json.RawMessage(testUIChoose), DataModel: json.RawMessage(`{"title":"周六"}`)}
	action := submitUI(t, f.server, "action", req, ownerOrigin, 200)
	got := f.waitItem(t, action.ItemID, StatusPendingReply)
	if !got.ConsoleOrigin || !got.Instructions[0].OwnerAuthored || !strings.Contains(got.Instructions[0].Content, "周六") || got.ChatSession != u.ChatSession || got.EventID != action.EventID {
		t.Fatalf("wrong owner input: %+v", got)
	}
	if retry := submitUI(t, f.server, "action", req, ownerOrigin, 200); retry != action || f.agent.promptCount() != 1 {
		t.Fatalf("duplicate action: %+v", retry)
	}
	req.OperationID = "different"
	submitUI(t, f.server, "action", req, ownerOrigin, 409)
	if _, err := f.engine.NewStandChatSession(f.stand.ID); err != nil {
		t.Fatal(err)
	}
	submitUI(t, f.server, "action", req, ownerOrigin, 410)
	if _, err := f.engine.uiInstance(u.InstanceID); err == nil {
		t.Fatal("old surface survived a new session")
	}
	if next := submitUI(t, f.server, "emit", publish, ownerOrigin, 200); next.InstanceID == u.InstanceID {
		t.Fatal("instance ID reused")
	}
}

func TestUIProxyScopeAndSubscription(t *testing.T) {
	s, store, sub, rule := consoleTargetFixture(t)
	item, err := s.engine.targetedConsoleRound(t.Context(), sub.ID, consoleSubmission{Content: "创建界面", Target: &consoleTarget{
		CCID: rule.ID, StandID: rule.StandID, Version: ccVersion(rule),
	}})
	if err != nil {
		t.Fatal(err)
	}
	asAgent, stop := activeUIProxy(t, s.engine, item)
	req := UIEmitRequest{Summary: "测试", Message: json.RawMessage(testUICreate)}
	first := submitUI(t, s, "emit", req, asAgent, 200)
	req.StandID = rule.StandID
	submitUI(t, s, "emit", req, asAgent, 403)
	rec := standAPIRequest(s.Handler(), "GET", "/api/ui/surfaces", "", asAgent)
	requireStandAPIStatus(t, rec, 200)
	if !strings.Contains(rec.Body.String(), first.InstanceID) {
		t.Fatal("missing surface")
	}
	rec = standAPIRequest(s.Handler(), "GET", "/api/ui/surfaces?subscription_id=d1", "", asAgent)
	requireStandAPIStatus(t, rec, 403)
	action := UIActionRequest{InstanceID: first.InstanceID, Version: 1, OperationID: "choose", Message: json.RawMessage(testUIChoose)}
	submitUI(t, s, "action", action, asAgent, 403)
	if _, err := store.MutateItem(item.ID, func(i *InboxItem) { i.Revision++ }); err != nil {
		t.Fatal(err)
	}
	requireStandAPIStatus(t, standAPIRequest(s.Handler(), "GET", "/api/ui/surfaces", "", asAgent), 403)
	req.StandID = ""
	submitUI(t, s, "emit", req, asAgent, 403)
	asAgent[ProxyTurnCapabilityHeader] = "stale"
	submitUI(t, s, "emit", req, asAgent, 403)
	stop()
	res := submitUI(t, s, "action", action, ownerOrigin, 200)
	received := store.ItemSnapshot(res.ItemID)
	if received.SubscriptionID != sub.ID || received.CCID != rule.ID || received.StandID != rule.StandID || !received.ConsoleOrigin {
		t.Fatalf("wrong subscription or CC: %+v", received)
	}
	surface, err := s.engine.uiInstance(first.InstanceID)
	if err != nil || surface.ItemID != item.ID || received.ID == item.ID || received.UIInstanceID != first.InstanceID {
		t.Fatalf("创建轮次与点击轮次未分别关联到同一实例：%v", err)
	}
	del := UIEmitRequest{InstanceID: first.InstanceID, Version: res.Version, Message: json.RawMessage(`{"version":"1.0","deleteSurface":{"surfaceId":"plan"}}`)}
	submitUI(t, s, "emit", del, ownerOrigin, 200)
	submitUI(t, s, "action", action, ownerOrigin, 410)
}

func TestUIVersionedInstanceRequired(t *testing.T) {
	f := newStandChatFixture(t, false)
	first := submitUI(t, f.server, "emit", UIEmitRequest{StandID: f.stand.ID, Summary: "原界面", Message: json.RawMessage(testUICreate)}, ownerOrigin, 200)
	del := UIEmitRequest{StandID: f.stand.ID, Message: json.RawMessage(`{"version":"1.0","deleteSurface":{"surfaceId":"plan"}}`)}
	submitUI(t, f.server, "emit", del, ownerOrigin, 400)
	del.StandID, del.InstanceID = "", first.InstanceID
	submitUI(t, f.server, "emit", del, ownerOrigin, 400)
	del.Version = 1
	del.Message = json.RawMessage(`{"version":"1.0","deleteSurface":{"surfaceId":"other"}}`)
	submitUI(t, f.server, "emit", del, ownerOrigin, 409)
}

func TestUIRebindOnlyRemovesOriginalChannel(t *testing.T) {
	s, store, sub, r := consoleTargetFixture(t)
	primary := submitUI(t, s, "emit", UIEmitRequest{SubscriptionID: sub.ID, Summary: "接管", Message: json.RawMessage(testUICreate)}, ownerOrigin, 200)
	r.ID, r.Folder, r.Takeover = "cc_side", "side", false
	r.When = CCWhen{TriggerScope: "none"}
	r = mustPutCCRule(t, store, r)
	s.engine.reloadCCs()
	item, err := s.engine.targetedConsoleRound(t.Context(), sub.ID, consoleSubmission{Content: "创建叠加卡片", Target: &consoleTarget{
		CCID: r.ID, StandID: r.StandID, Version: ccVersion(r),
	}})
	if err != nil {
		t.Fatal(err)
	}
	agent, stop := activeUIProxy(t, s.engine, item)
	second := submitUI(t, s, "emit", UIEmitRequest{Summary: "叠加", Message: json.RawMessage(testUICreate)}, agent, 200)
	stop()
	act := UIActionRequest{InstanceID: second.InstanceID, Version: 1, OperationID: "pick", Message: json.RawMessage(testUIChoose)}
	received := submitUI(t, s, "action", act, ownerOrigin, 200)
	if got := store.ItemSnapshot(received.ItemID); got.CCID != r.ID || !got.CCStacked {
		t.Fatal("叠加交互被改投")
	}
	r.State = CCStatePaused
	r = mustPutCCRule(t, store, r)
	s.engine.reloadCCs()
	submitUI(t, s, "action", act, ownerOrigin, 410)
	r.State = CCStateActive
	r = mustPutCCRule(t, store, r)
	s.engine.reloadCCs()
	if _, err := s.engine.uiInstance(second.InstanceID); err != nil {
		t.Fatal(err)
	}
	r.Folder = "another"
	mustPutCCRule(t, store, r)
	s.engine.reloadCCs()
	got, err := store.uiSurfaces(sub.ID, "", "")
	if err != nil || len(got) != 1 || got[0].InstanceID != primary.InstanceID {
		t.Fatalf("改绑后未按通道清理 %+v %v", got, err)
	}
}

func activeUIProxy(t *testing.T, e *Engine, item *InboxItem) (map[string]string, func()) {
	t.Helper()
	if _, err := e.store.MutateItem(item.ID, func(i *InboxItem) { i.Status = StatusProcessing }); err != nil {
		t.Fatal(err)
	}
	sub, _ := e.subscriptionForItem(item)
	key := e.proxyRuntimeKey(sub.ID, item.ID)
	rt := &agentRuntime{subID: sub.ID, role: "proxy"}
	_, cancel := rt.beginTurn(t.Context(), item.ID)
	e.mu.Lock()
	e.runtimes[key] = rt
	e.mu.Unlock()
	w := e.workerFor(sub)
	w.setActiveProxy(item.ID, item.CurrentRevision(), 0, 1, 0)
	t.Cleanup(func() {
		w.clearActiveProxy(item.ID)
		rt.endTurn(cancel)
		e.mu.Lock()
		delete(e.runtimes, key)
		e.mu.Unlock()
	})
	return map[string]string{ProxySubscriptionHeader: processingKey(sub), ProxyTurnCapabilityHeader: rt.turnCapability}, func() { w.clearActiveProxy(item.ID) }
}

func TestUIDeleteRetryCannotTouchRecreation(t *testing.T) {
	f := newStandChatFixture(t, false)
	create := UIEmitRequest{StandID: f.stand.ID, Summary: "排期", Message: json.RawMessage(testUICreate)}
	first := submitUI(t, f.server, "emit", create, ownerOrigin, 200)
	del := UIEmitRequest{InstanceID: first.InstanceID, Version: 1, OperationID: "remove", Message: json.RawMessage(`{"version":"1.0","deleteSurface":{"surfaceId":"plan"}}`)}
	removed := submitUI(t, f.server, "emit", del, ownerOrigin, 200)
	second := submitUI(t, f.server, "emit", create, ownerOrigin, 200)
	if got := submitUI(t, f.server, "emit", del, ownerOrigin, 200); got != removed || second.InstanceID == first.InstanceID {
		t.Fatal("删除重试未复用原回执")
	}
	if _, err := f.engine.uiInstance(second.InstanceID); err != nil {
		t.Fatalf("删除了新界面 %v", err)
	}
}

func TestUIUnboundFormDoesNotFollowNewCC(t *testing.T) {
	s, store, sub, rule := consoleTargetFixture(t)
	if err := store.DeleteCC(rule.ID); err != nil {
		t.Fatal(err)
	}
	s.engine.reloadCCs()
	first := submitUI(t, s, "emit", UIEmitRequest{SubscriptionID: sub.ID, Summary: "选择日期", SubmitActions: []string{"choose"}, Message: json.RawMessage(testUICreate)}, ownerOrigin, 200)
	req := UIActionRequest{InstanceID: first.InstanceID, Version: 1, OperationID: "finish", Message: json.RawMessage(testUIChoose), DataModel: json.RawMessage(`{"title":"周三"}`)}
	receipt := submitUI(t, s, "action", req, ownerOrigin, 200)
	item := store.ItemForEvent(receipt.EventID)
	if item == nil || item.CCID != "" || item.SubscriptionID != sub.ID {
		t.Fatal("无 CC 的输入没有交给原订阅")
	}
	view, err := s.engine.uiView(first.InstanceID, "owner")
	if err != nil {
		t.Fatal(err)
	}
	checkUISubmission(t, *view, "周三", 1)
	mustPutCCRule(t, store, rule)
	s.engine.reloadCCs()
	if _, state, _ := s.engine.beginCCRound(sub.ID, item.ID); state != ccRoundBlocked {
		t.Fatal("旧输入转交给了新 CC")
	}
	submitUI(t, s, "action", req, ownerOrigin, 410)
	if _, err := store.DeleteCCBySource(CCSourceConversation, sub.ID); err != nil {
		t.Fatal(err)
	}
	if list, err := store.uiSurfaces(sub.ID, "", "owner"); err != nil || len(list) != 0 {
		t.Fatal("订阅清理后仍留有旧卡")
	}
}
