package bridge

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestUIFunctionExchange(t *testing.T) {
	f := newStandChatFixture(t, false)
	f.engine.skipProactiveProcessingForTest = true
	first := submitUI(t, f.server, "emit", UIEmitRequest{StandID: f.stand.ID, Summary: "时间", Message: json.RawMessage(testUICreate)}, ownerOrigin, 200)
	call := UIEmitRequest{InstanceID: first.InstanceID, Version: 1, OperationID: "call", Message: json.RawMessage(`{"version":"1.0","callRendererFunction":{"functionCallId":"a","callFunction":{"@call":"viewportWidth","catalogId":"cc-stand","args":{}}}}`)}
	second := submitUI(t, f.server, "emit", call, ownerOrigin, 200)
	if retry := submitUI(t, f.server, "emit", call, ownerOrigin, 200); retry != second {
		t.Fatalf("重试生成了新函数调用 %+v", retry)
	}
	respond := UIActionRequest{InstanceID: first.InstanceID, Version: second.Version, OperationID: "return", Message: json.RawMessage(`{"version":"1.0","rendererFunctionResponse":{"functionCallId":"a","value":960}}`)}
	third := submitUI(t, f.server, "action", respond, ownerOrigin, 200)
	item := f.store.ItemSnapshot(third.ItemID)
	if item.UIActor != "renderer" || !item.ControlOnly || !strings.Contains(item.Instructions[0].Content, "960") {
		t.Fatalf("renderer response: %+v", item)
	}
	if retry := submitUI(t, f.server, "action", respond, ownerOrigin, 200); retry != third {
		t.Fatalf("重复派发了渲染器回执 %+v", retry)
	}
	respond.Version = third.Version
	respond.OperationID = "duplicate"
	submitUI(t, f.server, "action", respond, ownerOrigin, 409)
	u, err := f.engine.uiInstance(first.InstanceID)
	if err != nil || len(u.Messages) != 1 {
		t.Fatal("completed RPC still on surface")
	}
	query := UIActionRequest{InstanceID: first.InstanceID, Version: third.Version, OperationID: "call", Message: json.RawMessage(`{"version":"1.0","callAgentFunction":{"surfaceId":"plan","functionCallId":"b","callFunction":{"@call":"askStand","catalogId":"cc-stand","args":{"question":"几点"}}}}`)}
	fourth := submitUI(t, f.server, "action", query, ownerOrigin, 200)
	if i := f.store.ItemSnapshot(fourth.ItemID); !i.ControlOnly || i.ConsoleOrigin || !strings.Contains(i.Instructions[0].Content, "几点") {
		t.Fatalf("agent function: %+v", i)
	}
	answer := UIEmitRequest{InstanceID: first.InstanceID, Version: fourth.Version, Message: json.RawMessage(`{"version":"1.0","agentFunctionResponse":{"functionCallId":"b","value":"10:00"}}`)}
	submitUI(t, f.server, "emit", answer, ownerOrigin, 200)
	submitUI(t, f.server, "emit", answer, ownerOrigin, 409)
	u, err = f.engine.uiInstance(first.InstanceID)
	if err != nil || len(u.Messages) != 2 || !strings.Contains(string(u.Messages[1]), "10:00") {
		t.Fatalf("missing reply: %+v %v", u, err)
	}
}

func TestUIRendererControlOnlyOnSelfWithAndWithoutCC(t *testing.T) {
	for _, withCC := range []bool{false, true} {
		name := "无 CC"
		if withCC {
			name = "接管 CC"
		}
		t.Run(name, func(t *testing.T) {
			f := newStandChatFixture(t, true)
			f.engine.skipProactiveProcessingForTest = true
			const id = "sub-self"
			if !withCC {
				if err := f.store.DeleteCC(mustTakeoverCC(t, f.store, id).ID); err != nil {
					t.Fatal(err)
				}
				f.engine.reloadCCs()
			}
			publish := UIEmitRequest{SubscriptionID: id, Summary: "问题", Message: json.RawMessage(testUICreate)}
			u := submitUI(t, f.server, "emit", publish, ownerOrigin, 200)
			publish.Message = json.RawMessage(strings.Replace(testUICreate, `"plan"`, `"other"`, 1))
			other := submitUI(t, f.server, "emit", publish, ownerOrigin, 200)
			query := UIActionRequest{InstanceID: u.InstanceID, Version: 1, OperationID: "ask", Message: json.RawMessage(`{"version":"1.0","callAgentFunction":{"surfaceId":"plan","functionCallId":"b","callFunction":{"@call":"askStand","args":{"question":"几点"}}}}`)}
			call := submitUI(t, f.server, "action", query, ownerOrigin, 200)
			i := f.store.ItemSnapshot(call.ItemID)
			sub, ok := f.engine.subscriptionForItem(i)
			if !ok || sub.IsGlobalAgent() || !i.ControlOnly || i.ConsoleOrigin || i.Instructions[0].OwnerAuthored || !blocksAutomaticInput(i) {
				t.Fatal("渲染器继承了本人管理权或可合入其他消息")
			}
			prompt := buildIncomingUserMessage(sub, i)
			if !strings.Contains(prompt, "ui_input") || !strings.Contains(prompt, "ui emit") || strings.Contains(prompt, `"source":"operator"`) {
				t.Fatal("回传数据未与本人指令隔离")
			}
			agent, _ := activeUIProxy(t, f.engine, i)
			read := standAPIRequest(f.server.Handler(), "GET", "/api/ui/surfaces", "", agent)
			requireStandAPIStatus(t, read, 200)
			if strings.Contains(read.Body.String(), other.InstanceID) || !strings.Contains(read.Body.String(), u.InstanceID) {
				t.Fatal("读取范围超出原实例")
			}
			if _, err := f.engine.ResolveProxyTurnContext(id); err == nil {
				t.Fatal("受限回传取得了普通轮次权限")
			}
			if _, err := f.engine.InternalReply(t.Context(), i.ID, "禁止发送", false, nil); err == nil || f.dwsSends(t) != 0 {
				t.Fatal("受限回传允许对外回复")
			}
			answer := UIEmitRequest{InstanceID: other.InstanceID, Version: 1, Message: json.RawMessage(`{"version":"1.0","updateDataModel":{"path":"/title","value":"新标题"}}`)}
			submitUI(t, f.server, "emit", answer, agent, 403)
			answer.InstanceID, answer.Version = u.InstanceID, call.Version
			answer.Message = json.RawMessage(`{"version":"1.0","agentFunctionResponse":{"functionCallId":"b","value":"十点"}}`)
			submitUI(t, f.server, "emit", answer, agent, 200)
			if !withCC {
				if _, state, _ := f.engine.beginCCRound(id, i.ID); state != ccRoundLegacy {
					t.Fatal("无 CC 的卡片被改投")
				}
			}
		})
	}
}

func TestUIStandTurnPublishesAndRendererAnswersThroughDispatcher(t *testing.T) {
	f := newStandChatFixture(t, true)
	f.engine.skipProactiveProcessingForTest = true
	e, handler := f.engine, f.server.Handler()
	subID := standChatScopeID(f.stand.ID)
	var headers map[string]string
	e.proxyTurnCapabilityForTest = func(itemID, capability string) {
		headers = map[string]string{ProxySubscriptionHeader: subID, ProxyTurnCapabilityHeader: capability}
	}
	var cards []uiReceipt
	var answered int
	f.agent.behaviors = []stubBehavior{
		{respond: func(prompt string) string {
			if !strings.Contains(prompt, "ui catalog") {
				return "没有发布入口"
			}
			for _, name := range []string{"plan", "next"} {
				in, _ := json.Marshal(UIEmitRequest{Summary: "排期", Message: json.RawMessage(strings.Replace(testUICreate, `"plan"`, `"`+name+`"`, 1))})
				rec := standAPIRequest(handler, "POST", "/api/ui/emit", string(in), headers)
				var receipt uiReceipt
				if rec.Code == 200 && json.Unmarshal(rec.Body.Bytes(), &receipt) == nil {
					cards = append(cards, receipt)
				}
			}
			return "请查看排期"
		}},
		{respond: func(prompt string) string {
			if !strings.Contains(prompt, "ui_input") || !strings.Contains(prompt, "几点") {
				return "没有收到问题"
			}
			in, _ := json.Marshal(UIEmitRequest{InstanceID: cards[0].InstanceID, Version: 2, Message: json.RawMessage(`{"version":"1.0","agentFunctionResponse":{"functionCallId":"q","value":"十点"}}`)})
			answered = standAPIRequest(handler, "POST", "/api/ui/emit", string(in), headers).Code
			return "已答复"
		}},
	}
	start, err := e.StartStandChat(f.stand.ID, "发两张卡片")
	if err != nil {
		t.Fatal(err)
	}
	sub, _ := e.subscriptionForItem(start)
	if err := e.ProcessRound(t.Context(), sub, start.ID); err != nil {
		t.Fatal(err)
	}
	if len(cards) != 2 || cards[0].InstanceID == cards[1].InstanceID {
		t.Fatal("同轮未能发布两张独立的卡片")
	}
	for _, card := range cards {
		if u, err := e.uiInstance(card.InstanceID); err != nil || u.ItemID != start.ID {
			t.Fatal("未关联创建轮次")
		}
	}
	requireStandAPIStatus(t, standAPIRequest(handler, "GET", "/api/ui/surfaces", "", headers), 403)
	query := UIActionRequest{InstanceID: cards[0].InstanceID, Version: 1, OperationID: "ask", Message: json.RawMessage(`{"version":"1.0","callAgentFunction":{"surfaceId":"plan","functionCallId":"q","callFunction":{"@call":"askStand","args":{"question":"几点"}}}}`)}
	got := submitUI(t, f.server, "action", query, ownerOrigin, 200)
	if err := e.ProcessRound(t.Context(), sub, got.ItemID); err != nil {
		t.Fatal(err)
	}
	u, err := e.uiInstance(cards[0].InstanceID)
	if err != nil || answered != 200 || u.Version != 3 || len(u.PendingCalls) != 0 || len(u.Messages) != 2 || !strings.Contains(string(u.Messages[1]), "十点") || f.dwsSends(t) != 0 {
		t.Fatalf("无法在回传轮次答复 %d %v", answered, err)
	}
}
