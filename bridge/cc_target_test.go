package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func consoleTargetFixture(t *testing.T) (*Server, *Store, dingconfig.SubscriptionConfig, CCRule) {
	t.Helper()
	s, store, _ := newCCEnsureServer(t, "", func(cfg *dingconfig.Config, _ tree.Workspace, _ *Store) {
		cfg.Subscriptions = []dingconfig.SubscriptionConfig{ccTestSubscription("g1", "Group", "group"), ccTestSubscription("d1", "Direct", "user")}
	})
	s.engine.skipProactiveProcessingForTest = true
	sub, _ := s.engine.rawSubscription("g1")
	return s, store, sub, mustTakeoverCC(t, store, sub.ID)
}

func TestConsoleTargetScopeAndVersion(t *testing.T) {
	s, store, sub, r := consoleTargetFixture(t)
	r.ID, r.Folder, r.Takeover = "cc_side", "side", false
	r.When = CCWhen{TriggerScope: "none"}
	r = mustPutCCRule(t, store, r)
	s.engine.reloadCCs()
	target := &consoleTarget{CCID: r.ID, StandID: r.StandID, Version: ccVersion(r)}
	in := consoleSubmission{Target: target, Content: "synthetic"}
	if _, err := s.engine.targetedConsoleRound(context.Background(), "d1", in); err == nil {
		t.Fatal("foreign target accepted")
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	data, _ := json.Marshal(target)
	_ = form.WriteField("target", string(data))
	_ = form.WriteField("content", "synthetic")
	_ = form.Close()
	req := httptest.NewRequest("POST", "/", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	res, err := s.handleConsoleSubmission(httptest.NewRecorder(), req, sub.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	item := res.(*InboxItem)
	if !item.ConsoleOrigin || !item.CCStacked || item.CCID != r.ID || item.CCVersion != target.Version || len(item.AllMessages()) > 0 {
		t.Fatalf("incorrect target: %v", item.CCID)
	}
	data, _ = json.Marshal(in)
	if _, err = s.handleConsoleSubmission(httptest.NewRecorder(), httptest.NewRequest("POST", "/", bytes.NewReader(data)), sub.ID, true); err == nil {
		t.Fatal("direct accepted target")
	}
	r.Folder = "rebound"
	mustPutCCRule(t, store, r)
	s.engine.reloadCCs()
	if _, err = s.engine.targetedConsoleRound(context.Background(), sub.ID, in); err == nil {
		t.Fatal("stale target accepted")
	}
	if _, state, _ := s.engine.beginCCRound(sub.ID, item.ID); state != ccRoundBlocked {
		t.Fatal("queued target silently rebound")
	}
	if mustTakeoverCC(t, store, sub.ID).ID == r.ID {
		t.Fatal("changed takeover")
	}
}

func TestConsoleTargetOnlyAppliesOnce(t *testing.T) {
	const agentType = "synthetic-directed-stand"
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "仅在控制台显示" }}}}
	registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) { return agent, nil })
	s, store, ws := newCCEnsureServer(t, "", func(cfg *dingconfig.Config, _ tree.Workspace, _ *Store) {
		cfg.Agents = map[string]dingconfig.AgentConfig{"subscription_proxy": {Type: agentType}, "execution": {Type: agentType}}
		cfg.Subscriptions = []dingconfig.SubscriptionConfig{ccTestSubscription("g1", "Group", "group")}
	})
	e := s.engine
	t.Cleanup(func() { drainEngine(e) })
	e.skipProactiveProcessingForTest = true
	sub, _ := e.subscription("g1")
	main := mustTakeoverCC(t, store, sub.ID)
	stand, err := ws.CreateStand("", "日程", "# 日程")
	if err != nil {
		t.Fatal(err)
	}
	side := mustPutCCRule(t, store, CCRule{ID: "cc_side", StandID: stand.ID, Folder: "日程", Source: main.Source, When: CCWhen{TriggerScope: "none"}})
	e.reloadCCs()
	store.AppendMessages(sub.ID, []platformapi.Message{{ID: "m", Content: "上文示例", CreateTimeUnixMilli: time.Now().UnixMilli()}})
	item, err := e.targetedConsoleRound(context.Background(), sub.ID, consoleSubmission{Content: "这条怎么看", Target: &consoleTarget{CCID: side.ID, StandID: stand.ID, Version: ccVersion(side)}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err = e.ProcessRound(ctx, sub, item.ID); err != nil {
		t.Fatal(err)
	}
	got := store.ItemSnapshot(item.ID)
	if got.CCID != side.ID || got.StandID != stand.ID || got.SentAt != nil || got.ChatSession != "" || agent.promptCount() != 1 || !strings.Contains(agent.prompts[0], "上文示例") {
		t.Fatalf("directed round: status %s, cc %q, prompts %d", got.Status, got.CCID, agent.promptCount())
	}
	next, err := e.StartConsoleInstruction(ctx, sub.ID, "下一条")
	if err != nil {
		t.Fatal(err)
	}
	if err = e.ProcessRound(ctx, sub, next.ID); err != nil {
		t.Fatal(err)
	}
	got = store.ItemSnapshot(next.ID)
	if got.CCID != main.ID || got.StandID != main.StandID || got.SentAt != nil || got.CCVersion != "" || agent.promptCount() != 2 {
		t.Fatalf("ordinary round: status %s, cc %q, prompts %d", got.Status, got.CCID, agent.promptCount())
	}
}

func TestConsoleTargetStrictFields(t *testing.T) {
	s, _, sub, _ := consoleTargetFixture(t)
	for _, body := range []string{
		`{"content":"test","target":null}`,
		`{"content":"test","target":{},"target":{}}`,
		`{"content":"test","target":{"cc_id":"1","cc_id":"2"}}`,
		`{"content":"test","target":{"send_policy":"always"}}`,
		`{"content":"test","context_message_ids":["m1"]}`,
	} {
		req := httptest.NewRequest("POST", "/", strings.NewReader(body))
		if _, err := s.handleConsoleSubmission(httptest.NewRecorder(), req, sub.ID, false); err == nil {
			t.Fatalf("accepted invalid request %s", body)
		}
	}
	if len(s.engine.store.ListInbox()) != 0 {
		t.Fatal("invalid target fell back to the default stand")
	}
}

func TestConsoleTargetEventFreezesContextAndDoesNotReplay(t *testing.T) {
	s, store, sub, rule := consoleTargetFixture(t)
	e := s.engine
	target := &consoleTarget{CCID: rule.ID, StandID: rule.StandID, Version: ccVersion(rule)}
	store.AppendMessages(sub.ID, []platformapi.Message{testMessage("m1", "已有背景")})
	store.AppendMessages("d1", []platformapi.Message{testMessage("other", "其他对话")})
	for _, ids := range [][]string{{"other"}, {"m1", "m1"}} {
		if _, err := e.targetedConsoleRound(context.Background(), sub.ID, consoleSubmission{Content: "测试", Target: target, ContextIDs: ids}); err == nil {
			t.Fatal("invalid or duplicate reference accepted")
		}
	}
	item, err := e.targetedConsoleRound(context.Background(), sub.ID, consoleSubmission{Content: "继续", Target: target})
	if err != nil {
		t.Fatal(err)
	}
	if item.CCStacked || itemLane(item) != "" || item.CCID != rule.ID || item.EventID == 0 || !slices.Equal(item.ConsoleContext, []string{"已有背景"}) {
		t.Fatalf("unexpected targeted takeover metadata: %+v", item)
	}
	ev, found, err := store.EventInbox().Get(item.EventID)
	if err != nil || !found || ev.Kind != eventKindInstruction || ev.Outcome != item.ID {
		t.Fatalf("expected completed instruction event: %v", err)
	}
	store.AppendMessages(sub.ID, []platformapi.Message{testMessage("m2", "后来的消息")})
	prompt := buildIncomingUserMessage(sub, item, []map[string]any{{"content": "刚刚发出的回复"}})
	bootstrap := e.proxySessionStartMessage(sub.ID, item.ID, prompt)
	if !strings.Contains(bootstrap, "已有背景") || strings.Contains(bootstrap, "后来的消息") || strings.Contains(bootstrap, "刚刚发出的回复") {
		t.Fatal("explicit takeover received unfrozen history during cold start")
	}
	out, err := e.handleInstructionEvent(context.Background(), ev)
	if err != nil || eventItem(out).ID != item.ID || len(store.ListInbox()) != 1 {
		t.Fatalf("replay created new item: %v", err)
	}
	// A recovered event created before m2 must resolve only the IDs frozen on submission.
	ev.ID = 0
	ev.Payload, err = encodeEventPayload(instructionEventPayload{Content: "冻结输入", SubscriptionID: sub.ID, Target: target, ContextIDs: []string{"m1"}, ContextHash: routingFingerprint(item.ConsoleContext)})
	if err != nil {
		t.Fatal(err)
	}
	out, err = e.handleInstructionEvent(context.Background(), ev)
	if err != nil || !slices.Equal(eventItem(out).ConsoleContext, item.ConsoleContext) {
		t.Fatalf("late messages leaked into replay: %v", err)
	}
}

func TestConsoleTargetSteerAcrossTriggerKinds(t *testing.T) {
	for _, kind := range []string{"rule", "semantic", "directed", "takeover"} {
		t.Run(kind, func(t *testing.T) {
			s, store, sub, main := consoleTargetFixture(t)
			e := s.engine
			rule := main
			if kind != "takeover" {
				rule.ID, rule.Folder, rule.Takeover = "selected", "selected", false
				rule = mustPutCCRule(t, store, rule)
			}
			other := main
			// 同一个 Stand 同时处理多条 CC，分别覆盖默认通道和另一条额外通道。
			if kind != "rule" {
				other.ID, other.Folder, other.Takeover = "other", "other", false
				other = mustPutCCRule(t, store, other)
			}
			e.reloadCCs()
			running := func(r CCRule) *InboxItem {
				m := testMessage("msg-"+r.ID, "当前任务")
				item := newRoundItem(sub, []platformapi.Message{m}, nil)
				item.Status = StatusProcessing
				item.CCID, item.StandID, item.CCStacked = r.ID, r.StandID, !r.Takeover
				if kind == "semantic" || kind == "directed" {
					item.CCVersion = ccVersion(r)
				}
				if kind == "directed" {
					item.ConsoleOrigin = true
					item.Messages = nil
					item.Message = platformapi.Message{}
					item.Instructions = []UserInstruction{{Content: "当前任务", OwnerAuthored: true}}
					item.DeliveredInstrCount = 1
				}
				if err := store.UpsertItem(item); err != nil {
					t.Fatal(err)
				}
				w := e.workerForItem(sub, item.ID)
				if !w.beginRound(item.ID) {
					t.Fatal("could not claim independent lane")
				}
				w.setActiveProxy(item.ID, 1, len(item.AllMessages()), len(item.Instructions), 0)
				t.Cleanup(func() { w.clearActiveProxy(item.ID); w.endRound(item.ID) })
				return item
			}
			want := running(rule)
			newer := running(other)
			choice := e.consoleCCChoice(rule)
			if choice.ActiveTask == nil || choice.ActiveTask.ID != want.ID || choice.ActiveTask.Summary != "当前任务" {
				t.Fatalf("wrong active task %+v", choice.ActiveTask)
			}
			target := &consoleTarget{CCID: rule.ID, StandID: rule.StandID, Version: choice.Version, TaskID: newer.ID}
			input := consoleSubmission{Content: "只看本周", Target: target}
			if _, err := e.targetedConsoleRound(context.Background(), sub.ID, input); err == nil {
				t.Fatal("foreign task accepted")
			}
			target.TaskID = want.ID
			store.AppendMessages(sub.ID, []platformapi.Message{testMessage("quoted", "引导的背景")})
			input.ContextIDs = []string{"quoted"}
			q, err := e.targetedConsoleRound(context.Background(), sub.ID, input)
			if err != nil {
				t.Fatal(err)
			}
			if q.Status != StatusSuperseded || q.SteeredTo != want.ID || q.ConsoleTargetTaskID != want.ID || itemLane(q) != itemLane(want) {
				t.Fatalf("auto steer returned %s / %q, want %q", q.Status, q.SteeredTo, want.ID)
			}
			// 事件重放和迟到的手动重试都不能重复注入。
			ev, found, err := store.EventInbox().Get(q.EventID)
			if err != nil || !found || ev.Outcome != q.ID {
				t.Fatalf("missing source event: %v", err)
			}
			if out, err := e.handleInstructionEvent(t.Context(), ev); err != nil || out.Ref != q.ID {
				t.Fatalf("unexpected replay: %v", err)
			}
			if err = e.SteerQueuedConsoleInstruction(q.ID, want.ID); err != nil {
				t.Fatal(err)
			}
			got := store.ItemSnapshot(want.ID)
			if len(got.Instructions) != len(want.Instructions)+1 || got.SendPolicy != want.SendPolicy || len(store.ItemSnapshot(newer.ID).Instructions) != len(newer.Instructions) {
				t.Fatal("lost, duplicated or misdirected owner instruction")
			}
			prompt := buildIncomingUserMessage(sub, got)
			if !strings.Contains(prompt, "引导的背景") || !strings.Contains(prompt, "只看本周") {
				t.Fatal("lost context on steer")
			}

			// 从提交到派发之间，原任务暂时退出 Proxy。引导失败后仍排在选定 CC，不能改投。
			w := e.workerForItem(sub, want.ID)
			w.clearActiveProxy(want.ID)
			changed, err := e.submitConsoleInstruction(t.Context(), instructionEventPayload{
				SubscriptionID: sub.ID, Content: "补充要求", Target: target,
				ContextIDs: input.ContextIDs, ContextHash: routingFingerprint(q.ConsoleContext),
			})
			if err != nil {
				t.Fatal(err)
			}
			if changed.Status != StatusQueued || changed.SteeredTo != "" || changed.ConsoleTargetTaskID != want.ID || itemLane(changed) != itemLane(want) {
				t.Fatal("failed steer lost the original task or lane")
			}
			if err = e.SteerQueuedConsoleInstruction(changed.ID, newer.ID); !errors.Is(err, errQueuedInstructionChanged) {
				t.Fatal("steered a different CC")
			}
			w.setActiveProxy(want.ID, got.CurrentRevision(), len(got.AllMessages()), len(got.Instructions), 0)
			rule.Folder = "rebound"
			mustPutCCRule(t, store, rule)
			if err = e.SteerQueuedConsoleInstruction(changed.ID, want.ID); !errors.Is(err, errQueuedInstructionChanged) {
				t.Fatal("stale target accepted")
			}
		})
	}
}

func TestConsoleTargetSteersRunningRuleRound(t *testing.T) {
	const agentType = "synthetic-running-rule-stand"
	agent := &stubAgent{behaviors: []stubBehavior{
		{hang: true},
		{respond: func(string) string { return "已按引导处理" }},
	}}
	registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) { return agent, nil })
	s, store, _ := newCCEnsureServer(t, "", func(cfg *dingconfig.Config, _ tree.Workspace, _ *Store) {
		cfg.Agents = map[string]dingconfig.AgentConfig{"subscription_proxy": {Type: agentType}, "execution": {Type: agentType}}
		cfg.Subscriptions = []dingconfig.SubscriptionConfig{ccTestSubscription("g1", "Group", "group")}
	})
	e := s.engine
	t.Cleanup(func() { drainEngine(e) })
	sub, _ := e.rawSubscription("g1")
	main := mustTakeoverCC(t, store, sub.ID)
	main.When = CCWhen{TriggerScope: dingconfig.TriggerScopeNone}
	mustPutCCRule(t, store, main)
	side := mustPutCCRule(t, store, CCRule{ID: "cc_steer_rule", StandID: main.StandID, Folder: "评审", Source: main.Source,
		When: CCWhen{TriggerScope: dingconfig.TriggerScopeAll, TriggerKeywords: []string{"评审"}}})
	e.reloadCCs()
	e.EnqueueMessage(sub, testMessage("review", "评审这份计划"))
	waitFor(t, roundTestTimeout, func() bool { return agent.promptCount() == 1 }, "rule-triggered round")
	choice := e.consoleCCChoice(side)
	if choice.ActiveTask == nil {
		t.Fatal("no running rule task")
	}
	taskID := choice.ActiveTask.ID
	queued, err := e.targetedConsoleRound(context.Background(), sub.ID, consoleSubmission{Content: "只看第二章", Target: &consoleTarget{CCID: side.ID, StandID: side.StandID, Version: choice.Version}})
	if err != nil {
		t.Fatal(err)
	}
	if queued.ConsoleTargetTaskID != taskID || queued.SteeredTo != taskID || queued.Status != StatusSuperseded {
		t.Fatalf("auto steer returned %s / %q, want %q", queued.Status, queued.SteeredTo, taskID)
	}
	waitFor(t, roundTestTimeout, func() bool { return store.ItemSnapshot(taskID).Status == StatusPendingReply }, "targeted re-entry")
	if got := store.ItemSnapshot(taskID); got.ConsoleOrigin || got.CCID != side.ID || got.DeliveredInstrCount != 1 || store.ItemSnapshot(queued.ID).Status != StatusSuperseded {
		t.Fatal("lost original automatic round or queued owner input")
	}
	agent.mu.Lock()
	defer agent.mu.Unlock()
	if len(agent.prompts) != 2 || !strings.Contains(agent.prompts[1], "只看第二章") {
		t.Fatal("owner input did not reach the rule task exactly once")
	}
}
