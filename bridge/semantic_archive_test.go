package bridge

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/dispatch"
	"github.com/alibaba/cc-stand/bridge/eventinbox"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// 语义匹配和消息归档、历史查询、接力之间的衔接。

func liveRoutePage(verified bool, msgs ...platformapi.Message) liveMessagePage {
	page := liveMessagePage{archive: msgs}
	for _, m := range msgs {
		page.inputs = append(page.inputs, profileIngestMessage{message: m, verifiedMention: verified})
	}
	return page
}

// 消息已经由默认 Stand 开了轮次，之后才确认 @ 了本人：语义 CC 带着这个事实再判断一次，默认通道不重复处理。
func TestLateMentionIsJudgedAgainAfterTheRoundOpened(t *testing.T) {
	e, sub, side := routeFixture(t)
	var mentioned []bool
	e.semantic.matcher = routeMatcherFunc(func(_ context.Context, ev MatchEvent, cs []MatchCondition) (MatchResult, error) {
		mentioned = append(mentioned, ev.Mentioned)
		if !ev.Mentioned {
			return MatchResult{}, nil
		}
		return MatchResult{Matches: []MatchHit{{Ref: cs[0].Ref}}}, nil
	})
	m := platformapi.Message{ID: "m", Content: "default-trigger", ConversationID: sub.Source.Target, SenderUserID: "peer", CreateTimeUnixMilli: time.Now().UnixMilli()}
	ingest := func(verified bool, want int) {
		t.Helper()
		n, err := e.ingestLivePage(t.Context(), sub, liveRoutePage(verified, m))
		if err != nil || n != want {
			t.Fatalf("handled %d messages, want %d: %v", n, want, err)
		}
		e.semantic.wg.Wait()
	}
	ingest(false, 1)
	if err := e.store.UpsertItem(newRoundItem(sub, []platformapi.Message{m}, nil)); err != nil {
		t.Fatal(err)
	}
	e.settleMessageEvents(sub.ID, []platformapi.Message{m}, "main-round")
	ingest(true, 0) // 不是新消息，不计入新收的条数
	ingest(true, 0)
	if !slices.Equal(mentioned, []bool{false, true}) {
		t.Fatalf("matcher saw mention facts %v", mentioned)
	}
	if ids := routePending(routedWorker(e, sub, side)); !slices.Equal(ids, []string{"m"}) {
		t.Fatalf("side inputs %v", ids)
	}
	if len(e.store.ListInbox()) != 1 || eventCounts(t, e)[eventinbox.StatusPending] != 0 {
		t.Fatal("late mention reopened the default round or left an unfinished event")
	}
}

// 没有语义 CC 的对话保持原来的规则；本人的命令已经单独开过轮次，也不再参与匹配。
func TestLateMentionIsNotRejudgedWithoutNeed(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		self, rule    bool
	}{
		{"rule only", "default-trigger", false, true},
		{"owner command", "/cc-stand 继续", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, sub, side := routeFixture(t)
			if tc.rule {
				side.When.Semantic = nil
				mustPutCCRule(t, e.store, side)
				e.reloadCCs()
			}
			if tc.self {
				if _, ok := parseCCStandDingTalkCommand(tc.content); !ok {
					t.Skip("command syntax changed")
				}
			}
			m := platformapi.Message{ID: "m", Content: tc.content, IsSelf: tc.self, ConversationID: sub.Source.Target, CreateTimeUnixMilli: time.Now().UnixMilli()}
			if err := e.store.UpsertItem(newRoundItem(sub, []platformapi.Message{m}, nil)); err != nil {
				t.Fatal(err)
			}
			page := liveRoutePage(true, m)
			page.rejudgeMentions = e.hasSemanticCC(sub.ID)
			receipt, err := e.store.commitLivePage(t.Context(), sub.ID, page, e.store.EventInbox(), true)
			if err != nil || receipt.handled != 0 || len(receipt.events) != 0 {
				t.Fatalf("handled=%d events=%d err=%v", receipt.handled, len(receipt.events), err)
			}
		})
	}
}

// 消息已经标为收过，平台不会再给一次：写匹配记录失败时事件要留着，不用等重启就能重新交付。
func TestDeferredMessageIsRedeliveredWhileRunning(t *testing.T) {
	e, sub, side := routeFixture(t)
	db := e.store.db.db
	if _, err := db.Exec(`CREATE TRIGGER fail_register BEFORE INSERT ON cc_routes
 BEGIN SELECT RAISE(ABORT,'registration failure'); END`); err != nil {
		t.Fatal(err)
	}
	m := platformapi.Message{ID: "m", Content: "review", ConversationID: sub.Source.Target, SenderUserID: "peer", CreateTimeUnixMilli: time.Now().UnixMilli()}
	if _, err := e.ingestLivePage(t.Context(), sub, liveRoutePage(false, m)); !errors.Is(err, dispatch.ErrDeferred) {
		t.Fatalf("expected a deferred delivery, got %v", err)
	}
	if !e.store.Seen(sub.ID, m.ID) || eventCounts(t, e)[eventinbox.StatusPending] != 1 {
		t.Fatal("the message must stay received with a pending event")
	}
	if _, err := db.Exec("DROP TRIGGER fail_register"); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(6 * time.Second)
	for range 2 {
		e.retryPendingMessages(t.Context(), later)
	}
	if ids := routePending(routedWorker(e, sub, side)); !slices.Equal(ids, []string{"m"}) || eventCounts(t, e)[eventinbox.StatusPending] != 0 {
		t.Fatalf("redelivered inputs %v", ids)
	}
}

// 归档没有条数上限：前文只取五分钟内、当前消息之前收到的最近十条；引用和在办输入可以更早。
func TestRoutingHistoryReadsTheArchive(t *testing.T) {
	e, sub, _ := routeFixture(t)
	base := time.Now().Add(-time.Hour).UnixMilli()
	msg := func(id string, offset time.Duration) platformapi.Message {
		return platformapi.Message{ID: id, Content: "正文 " + id, Platform: sub.Platform, ConversationID: sub.Source.Target, CreateTimeUnixMilli: base + offset.Milliseconds()}
	}
	stored := []platformapi.Message{msg("quoted", -time.Hour), msg("active", -30*time.Minute), msg("old", -6*time.Minute)}
	for i := range 12 {
		stored = append(stored, msg(fmt.Sprintf("n%02d", i), time.Duration(i-20)*time.Second))
	}
	current := msg("current", 0)
	current.QuotedMessage = &platformapi.QuotedMessage{ID: "quoted", Content: "正文 quoted"}
	stored = append(stored, current, msg("late-arrival", -time.Second))
	if _, err := e.store.PersistMessages(sub.ID, stored, 0); err != nil {
		t.Fatal(err)
	}
	history, quote, err := e.store.routingHistory(sub, current, []string{"active"}, true)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range history {
		ids = append(ids, m.ID)
	}
	want := []string{"active", "n02", "n03", "n04", "n05", "n06", "n07", "n08", "n09", "n10", "n11"}
	if !slices.Equal(ids, want) || quote.ID != "quoted" {
		t.Fatalf("history %v quote %q", ids, quote.ID)
	}
	if history, quote, err = e.store.routingHistory(sub, current, nil, false); err != nil || len(history) != 0 || quote.ID != "quoted" {
		t.Fatalf("quote-only read returned %d messages and quote %q, %v", len(history), quote.ID, err)
	}
}

// 语义 CC 的自动轮次从开轮到查询：只返回本轮输入，不请求平台；
// 凭证、通道、对话任一不符，或 CC 改过之后都拒绝。
func TestHistoryFollowsOnlyAuthenticatedProxyLane(t *testing.T) {
	release := make(chan struct{})
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { <-release; return "已处理" }}}}
	e, sub, rule, w := routeWorkerFixture(t, agent)
	defer close(release)
	server := &Server{engine: e}
	transport := completeHistoryTransport([]platformapi.Message{historyContext(time.Now())})
	e.platforms[sub.Platform] = transport
	earlier := testMessage("m0", "对话里的其他消息")
	earlier.CreateTimeUnixMilli = time.Now().UnixMilli()
	e.store.AppendMessages(sub.ID, []platformapi.Message{earlier})
	m := testMessage("m1", "改期到周五")
	m.CreateTimeUnixMilli = earlier.CreateTimeUnixMilli + 1
	if err := e.submitMessage(t.Context(), sub, m, false); err != nil {
		t.Fatal(err)
	}
	e.semantic.wg.Wait()
	routeWorkerTick(t, w, "m1")
	waitFor(t, roundTestTimeout, func() bool { return agent.promptCount() == 1 }, "active CC lane")
	agent.mu.Lock()
	prompt := agent.prompts[0]
	agent.mu.Unlock()
	if strings.Contains(prompt, earlier.Content) {
		t.Fatal("the recent conversation was attached to an extra cc round")
	}
	binding := sub.ID + "~cc:" + rule.ID
	turn, err := e.ResolveProxyTurnContext(binding)
	if err != nil {
		t.Fatal(err)
	}
	query := func(requested, scope, capability string, want int) {
		t.Helper()
		rec := standAPIRequest(server.json(server.handleInternalHistory), "POST", "/api/internal/history", fmt.Sprintf(`{"subscription_id":%q}`, requested), map[string]string{ProxySubscriptionHeader: scope, ProxyTurnCapabilityHeader: capability})
		requireStandAPIStatus(t, rec, want)
		body := rec.Body.String()
		if (want == 200) != strings.Contains(body, m.Content) || strings.Contains(body, earlier.Content) || strings.Contains(body, "材料来自公开档案") {
			t.Fatal("unexpected history visibility")
		}
	}
	query("other", binding, turn.Capability, 403)
	query(sub.ID+"~cc:other", binding, turn.Capability, 403)
	query(sub.ID, sub.ID, turn.Capability, 403)
	query(sub.ID, binding, "stale", 403)
	query(sub.ID, binding, "", 403)
	query(sub.ID, "", turn.Capability, 403)
	query(sub.ID, binding, turn.Capability, 200)
	if transport.calls.Load() != 0 || agent.promptCount() != 1 || len(e.store.ListInbox()) != 1 {
		t.Fatal("history reached the platform or restarted the conversation")
	}
	rule.Folder = "rebound"
	mustPutCCRule(t, e.store, rule)
	query(sub.ID, binding, turn.Capability, 403)
}

// 额外 CC 的轮次不论怎么来的，历史查询都只返回本轮输入，派生的执行、结果、进度和引导也一样。
// 点名接管 CC 的轮次仍能查整段对话。随轮附带的背景能送达，但不从查询结果里返回。
func TestHistoryExtraCCRoundsSeeOnlyTheirInput(t *testing.T) {
	const selected = "随轮附带的背景"
	directed := func(i *InboxItem, r CCRule) {
		i.ConsoleOrigin, i.CCVersion, i.ConsoleContext = true, ccVersion(r), []string{selected}
	}
	for _, tc := range []struct {
		name               string
		semantic, takeover bool
		setup              func(*InboxItem, CCRule)
		background         bool
	}{
		{"semantic match", true, false, func(i *InboxItem, r CCRule) {
			i.RouteIDs, i.CCVersion = []string{"r1"}, ccVersion(r)
			i.RoutedContext = []routeBackground{{MessageID: "other", TriggerID: "own", Text: selected}}
		}, true},
		{"directed to a semantic cc", true, false, directed, true},
		{"directed to a rule-only cc", false, false, directed, true},
		{"directed to the takeover cc", false, true, directed, true},
		{"rule only", false, false, func(*InboxItem, CCRule) {}, false},
		{"delegated to a semantic cc", true, false, func(i *InboxItem, r CCRule) {
			i.Continuation = &Continuation{ID: "cont_test", Kind: continuationDelegate, Hops: 1, ReturnID: "cont_test",
				To: continuationAddress{Scope: i.SubscriptionID, CCID: r.ID, StandID: r.StandID, Binding: continuationRuleVersion(r)}}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, sub, rule := routeFixture(t)
			if !tc.semantic {
				rule.When.Semantic = nil
				rule = mustPutCCRule(t, e.store, rule)
				e.reloadCCs()
			}
			if tc.takeover {
				rule = mustTakeoverCC(t, e.store, sub.ID)
			}
			s := &Server{engine: e, config: e.cfg}
			now := time.Now().Add(-time.Minute).UnixMilli()
			own := platformapi.Message{ID: "own", Content: "本轮消息", CreateTimeUnixMilli: now}
			other := platformapi.Message{ID: "other", Content: "没有命中的前文", CreateTimeUnixMilli: now}
			e.store.AppendMessages(sub.ID, []platformapi.Message{other, own})
			origin := newRoundItem(sub, []platformapi.Message{own}, nil)
			origin.Status, origin.TriggeredMessageIDs = StatusProcessing, []string{own.ID}
			origin.CCID, origin.StandID, origin.CCStacked = rule.ID, rule.StandID, !rule.Takeover
			tc.setup(origin, rule)
			if strings.Contains(buildIncomingUserMessage(sub, origin), selected) != tc.background {
				t.Fatal("the selected background did not reach the round")
			}
			// 语义轮次的匹配记录这里没有真实建立，落库按诊断记录已过期处理。
			if err := e.store.UpsertItem(origin); err != nil {
				t.Fatal(err)
			}
			w := e.workerForItem(sub, origin.ID)
			result := w.newExecutionResultRound(sub, w.resultRoundInput(ExecResultEvent{ItemID: origin.ID, ExecID: "e1"}))
			progress := w.newExecutionProgressRound(sub, ExecutionProgressEvent{ItemID: origin.ID, ExecID: "e1", Sequence: 1}, origin)
			// 从执行结果再派生一次，不能多出权限。
			if err := e.store.UpsertItem(result); err != nil {
				t.Fatal(err)
			}
			nested := w.newExecutionResultRound(sub, w.resultRoundInput(ExecResultEvent{ItemID: result.ID, ExecID: "e2"}))
			guide := newRoundItem(sub, []platformapi.Message{own}, nil)
			guide.ConsoleOrigin = true
			e.continueStandChat(guide, result)

			req := historyRequest{SubscriptionID: sub.ID, Format: "jsonl", LocalOnly: true, Limit: 20}
			for name, item := range map[string]*InboxItem{"origin": origin, "result": result, "progress": progress, "nested": nested, "guide": guide} {
				item.Status, item.ActiveExecIDs = StatusProcessing, []string{"run-" + name}
				if err := e.store.UpsertItem(item); err != nil {
					t.Fatal(err)
				}
				binding, capability := installContinuationTurn(t, e, item)
				start := &ExternalExecuteStart{ItemID: item.ID, ExecID: "run-" + name, SubscriptionID: sub.ID}
				e.registerExternalExecuteLease(start)
				proxy := map[string]string{ProxySubscriptionHeader: binding, ProxyTurnCapabilityHeader: capability}
				exec := map[string]string{HistoryExecItemHeader: item.ID, HistoryExecIDHeader: start.ExecID, HistoryExecCapabilityHeader: start.HistoryCapability}
				for caller, headers := range map[string]map[string]string{"proxy": proxy, "execution": exec} {
					page := historyCall(t, s, req, headers, 200)
					var ids []string
					for _, r := range page.Records {
						ids = append(ids, r.MessageID)
					}
					if slices.Contains(ids, other.ID) != tc.takeover || !slices.Contains(ids, own.ID) {
						t.Fatalf("%s via %s read %v, want whole conversation=%v", name, caller, ids, tc.takeover)
					}
					cross := req
					cross.Also = []string{"d1"}
					historyCall(t, s, cross, headers, 403)
				}
				historyCall(t, s, req, map[string]string{ProxySubscriptionHeader: binding, ProxyTurnCapabilityHeader: "stale"}, 403)
			}
		})
	}
}

func TestHistoryStandaloneChatCannotReadPlatform(t *testing.T) {
	f := newStandChatFixture(t, true)
	release := make(chan struct{})
	defer close(release)
	f.agent.behaviors = []stubBehavior{{respond: func(string) string { <-release; return "已处理" }}}
	response := standAPIRequest(f.server.Handler(), "POST", f.chatPath(""), `{"content":"查历史"}`, ownerOrigin)
	requireStandAPIStatus(t, response, 200)
	item := decodeStandAPIResponse[InboxItem](t, response)
	waitFor(t, roundTestTimeout, func() bool { return f.agent.promptCount() == 1 }, "standalone chat")
	turn, err := f.engine.ResolveProxyTurnContext(item.SubscriptionID)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{item.SubscriptionID, "sub-self"} {
		rec := standAPIRequest(f.server.Handler(), "POST", "/api/internal/history", fmt.Sprintf(`{"subscription_id":%q}`, target), map[string]string{ProxySubscriptionHeader: item.SubscriptionID, ProxyTurnCapabilityHeader: turn.Capability})
		requireStandAPIStatus(t, rec, 403)
	}
	system, _ := f.captured.last()["system_prompt"].(string)
	if strings.Contains(system, " history <subscription_id>") || strings.Contains(system, " history "+item.SubscriptionID) || !strings.Contains(system, "独立 Stand 对话没有平台聊天历史") {
		t.Fatal("standalone system prompt offered platform history")
	}
}

// 提示词说的历史范围要和查询接口实际给的一致。
func TestHistoryHintsMatchWhatTheRoundCanRead(t *testing.T) {
	sub := ccTestSubscription("g1", "Group", "group")
	sub.CCID = "cc_main"
	system := func(sub dingconfig.SubscriptionConfig) string {
		return strings.ReplaceAll(buildSystemMessage(sub, t.TempDir(), ""), "'", "")
	}
	if !strings.Contains(system(sub), " history <subscription_id> --limit N") {
		t.Fatal("default stand lost its history hint")
	}
	sub.CCID, sub.Lane = "cc_side", dispatch.CCLane("cc_side")
	if got := system(sub); strings.Contains(got, " history <subscription_id>") || strings.Contains(got, "先用 history 查到真实 message_id") || strings.Contains(got, "必要时使用 history") || !strings.Contains(got, "你只能看到交给本轮的输入") {
		t.Fatal("extra cc was told it can read the whole conversation")
	}
	recent := []platformapi.Message{testMessage("other", "不相关的消息")}
	trigger := testMessage("trigger", "请核实")
	for _, tc := range []struct {
		name           string
		item           InboxItem
		selected       string
		ordinary, hint bool
	}{
		{"semantic", InboxItem{CCStacked: true, CCVersion: "v1", RouteIDs: []string{"r1"}, Message: trigger, RoutedContext: []routeBackground{{MessageID: "h1", TriggerID: trigger.ID, Text: "上周约定"}}}, "上周约定", false, false},
		{"directed", InboxItem{CCStacked: true, ConsoleOrigin: true, CCVersion: "v1", ConsoleContext: []string{"选中的材料"}}, "选中的材料", false, false},
		{"directed takeover", InboxItem{ConsoleOrigin: true, CCVersion: "v1", ConsoleContext: []string{"选中的材料"}}, "选中的材料", false, true},
		{"chat", InboxItem{CCStacked: true, ChatSession: "s1"}, "", false, false},
		{"rule only", InboxItem{CCStacked: true, Message: trigger}, "", true, false},
		{"default", InboxItem{Message: trigger}, "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prompt := executionTaskPrompt(sub, &tc.item, "完成任务", recent)
			if strings.Contains(prompt, "不相关的消息") != tc.ordinary || !strings.Contains(prompt, tc.selected) || strings.Contains(prompt, " history ") != tc.hint {
				t.Fatal("unexpected recent messages, selected context or history hint")
			}
		})
	}
}

// 接力轮次只做委托的事：语义命中的消息和 @Stand 的交办都另开一轮，等它结束后再处理。
func TestContinuationRoundTakesNoOtherInput(t *testing.T) {
	for _, takeover := range []bool{false, true} {
		t.Run(fmt.Sprintf("takeover=%v", takeover), func(t *testing.T) {
			e, sub, rule := routeFixture(t)
			if takeover {
				rule = mustTakeoverCC(t, e.store, sub.ID)
				rule.When.Semantic = &dingconfig.SemanticTrigger{Description: "review request"}
				rule.When.TriggerKeywords = []string{"review"}
				rule = mustPutCCRule(t, e.store, rule)
				e.reloadCCs()
			}
			item := newRoundItem(sub, nil, nil)
			item.Status = StatusProcessing
			item.CCID, item.StandID, item.CCStacked = rule.ID, rule.StandID, !rule.Takeover
			item.Continuation = &Continuation{ID: "cont_test", Kind: continuationDelegate, Hops: 1, ReturnID: "cont_test",
				To: continuationAddress{Scope: sub.ID, CCID: rule.ID, StandID: rule.StandID, Binding: continuationRuleVersion(rule)}}
			if err := e.store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
			w := e.workerForItem(sub, item.ID)
			if !w.beginRound(item.ID) {
				t.Fatal("could not claim the lane")
			}
			w.setActiveProxy(item.ID, 1, 0, 0, 0)
			t.Cleanup(func() { w.clearActiveProxy(item.ID); w.endRound(item.ID) })

			enqueueRoute(t, e, sub, "m", "review")
			e.semantic.wg.Wait()
			if !slices.Equal(routePending(w), []string{"m"}) {
				t.Fatal("the matched message did not reach this lane")
			}
			if !takeover {
				w.flush()
			}
			if w.steerPending(item.ID) || w.adoptPending(item.ID) {
				t.Fatal("continuation adopted a matched message")
			}
			choice := e.consoleCCChoice(rule)
			if choice.ActiveTask != nil {
				t.Fatal("a continuation was offered as a task to steer")
			}
			if takeover {
				plain, err := e.StartConsoleInstruction(t.Context(), sub.ID, "另一件事")
				if err != nil || plain.Status != StatusQueued || plain.SteeredTo != "" {
					t.Fatalf("ordinary console input must queue behind a continuation: %v", err)
				}
			}
			queued, err := e.targetedConsoleRound(t.Context(), sub.ID, consoleSubmission{Content: "顺便看一下", Target: &consoleTarget{CCID: rule.ID, StandID: rule.StandID, Version: choice.Version}})
			if err != nil {
				t.Fatal(err)
			}
			if err := e.SteerQueuedConsoleInstruction(queued.ID, item.ID); !errors.Is(err, errQueuedInstructionChanged) {
				t.Fatalf("steered into a continuation: %v", err)
			}
			got := e.store.ItemSnapshot(item.ID)
			if len(got.AllMessages()) != 0 || len(got.Instructions) != 0 || got.CurrentRevision() != item.CurrentRevision() {
				t.Fatal("continuation round changed")
			}
			if !slices.Equal(routePending(w), []string{"m"}) {
				t.Fatal("the matched message was lost")
			}
		})
	}
}

// 点名和语义匹配按 CCVersion 核对，接力按 Continuation 核对：换绑之后都不能改由当前的接管 CC 处理。
func TestFixedRoundsNeverFallBackToTheTakeover(t *testing.T) {
	for _, kind := range []string{"directed", "continuation"} {
		t.Run(kind, func(t *testing.T) {
			s, store, sub, rule := consoleTargetFixture(t)
			e := s.engine
			item := newRoundItem(sub, nil, []UserInstruction{{Content: "核对", OwnerAuthored: true}})
			item.CCID, item.StandID = rule.ID, rule.StandID
			if kind == "directed" {
				item.ConsoleOrigin, item.CCVersion = true, ccVersion(rule)
			} else {
				item.Continuation = &Continuation{ID: "cont_test", Kind: continuationResult,
					To: continuationAddress{Scope: sub.ID, CCID: rule.ID, StandID: rule.StandID, Binding: continuationRuleVersion(rule)}}
			}
			if err := store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
			if _, state, reason := e.beginCCRound(sub.ID, item.ID); state != ccRoundActive {
				t.Fatalf("valid target blocked: %s", reason)
			}
			if err := e.ccActionAllowed(item, ActionTypeReply); err != nil {
				t.Fatal(err)
			}
			rule.Folder = "rebound"
			mustPutCCRule(t, store, rule)
			e.reloadCCs()
			if _, state, _ := e.beginCCRound(sub.ID, item.ID); state != ccRoundBlocked {
				t.Fatal("changed target still runs")
			}
			if err := e.ccActionAllowed(item, ActionTypeReply); err == nil {
				t.Fatal("changed target can still act")
			}
		})
	}
}
