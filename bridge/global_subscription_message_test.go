package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

func globalMessageFixture(t *testing.T) (*Engine, dingconfig.SubscriptionConfig, dingconfig.SubscriptionConfig, dingconfig.SubscriptionConfig, string, string) {
	t.Helper()
	e, a, b, c, origin := newMissionFlowTestEngine(t)
	off := false
	a.AgentRole = dingconfig.AgentRoleGlobal
	a.AllowCrossSubscriptionCoordination = &off
	b.AllowCrossSubscriptionCoordination = &off
	c.AllowCrossSubscriptionCoordination = &off
	e.cfg.Subscriptions = []dingconfig.SubscriptionConfig{a, b, c}
	return e, a, b, c, origin, installMissionTestTurn(t, e, a.ID, origin)
}

func TestGlobalSubscriptionMessageDelegationAndScopedReplies(t *testing.T) {
	for _, withMission := range []bool{false, true} {
		t.Run(map[bool]string{false: "simple", true: "mission"}[withMission], func(t *testing.T) {
			e, a, b, c, _, capA := globalMessageFixture(t)
			mission := ""
			if withMission {
				mission = startRecord(t, e, a.ID, capA).ID
			}
			ab := sendRecordMessage(t, e, a.ID, capA, b.ID, mission, "请核对测试结果，只通过内部消息回传")
			raw, _ := json.Marshal(ab)
			if bytes.Contains(raw, []byte("global_authority")) {
				t.Fatal("internal authorization fact leaked through CLI response")
			}
			item := internalItem(t, e, ab.ID)
			if err := e.subscriptionMessagePolicy(item); err != nil {
				t.Fatalf("accepted administrator request cannot execute: %v", err)
			}
			capB := installMissionTestTurn(t, e, b.ID, item.ID)
			reply := SubscriptionMessageRequest{ProxySubscriptionID: b.ID, To: a.ID, MissionID: mission, Content: "测试已通过"}
			if !withMission {
				reply.InReplyTo = ab.ID
			}
			ba, err := e.SendSubscriptionMessage(context.Background(), reply, capB, false)
			if err != nil {
				t.Fatalf("administrator request cannot receive a scoped reply: %v", err)
			}
			if err := e.subscriptionMessagePolicy(internalItem(t, e, ba.ID)); err != nil {
				t.Fatalf("accepted reply cannot execute: %v", err)
			}
			for _, to := range []string{a.ID, c.ID} {
				_, err := e.SendSubscriptionMessage(context.Background(), SubscriptionMessageRequest{ProxySubscriptionID: b.ID, To: to, Content: "另一个未经授权的请求"}, capB, false)
				if err == nil {
					t.Fatalf("administrator request granted unrelated permission to %s", to)
				}
			}
			if withMission {
				_, err := e.SendSubscriptionMessage(context.Background(), SubscriptionMessageRequest{ProxySubscriptionID: b.ID, To: c.ID, MissionID: mission, Content: "继续转交给第三方"}, capB, false)
				if err == nil {
					t.Fatal("Mission membership inherited administrator delegation authority")
				}
			}
			if len(e.store.ListInbox()) != 3 {
				t.Fatal("unexpected extra work or duplicate delivery")
			}
			for _, sub := range e.cfg.Subscriptions {
				if sub.AllowCrossSubscriptionCoordination == nil || *sub.AllowCrossSubscriptionCoordination {
					t.Fatal("administrator delegation rewrote subscription switches")
				}
			}
			// Requests recheck initiation eligibility; established reply relations
			// survive both restart and the origin leaving the administrator role.
			if err := e.store.Save(); err != nil {
				t.Fatal(err)
			}
			dir := e.store.dataDir
			if err := e.store.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			recovered := NewEngine(e.cfg, reopened)
			for _, id := range []string{ab.ID, ba.ID} {
				if err := recovered.subscriptionMessagePolicy(internalItem(t, recovered, id)); err != nil {
					t.Fatalf("reopened authorization lost: %v", err)
				}
			}
			e.cfg.Subscriptions[0].AgentRole = dingconfig.AgentRoleStandard
			if err := recovered.subscriptionMessagePolicy(internalItem(t, recovered, ab.ID)); err == nil {
				t.Fatal("revoked initiation remained usable")
			}
			if err := recovered.subscriptionMessagePolicy(internalItem(t, recovered, ba.ID)); err != nil {
				t.Fatalf("passive reply lost after role change: %v", err)
			}
		})
	}
}

func TestGlobalSubscriptionMessageDoesNotUpgradeOldTurnsOrRequests(t *testing.T) {
	e, a, b, _, origin := newMissionFlowTestEngine(t)
	capA := installMissionTestTurn(t, e, a.ID, origin)
	r := startRecord(t, e, a.ID, capA)
	ab := sendRecordMessage(t, e, a.ID, capA, b.ID, r.ID, "普通订阅发出的旧请求")
	capB := installMissionTestTurn(t, e, b.ID, internalItem(t, e, ab.ID).ID)
	off := false
	e.cfg.Subscriptions[0].AgentRole = dingconfig.AgentRoleGlobal
	for i := range e.cfg.Subscriptions {
		e.cfg.Subscriptions[i].AllowCrossSubscriptionCoordination = &off
	}
	if _, err := e.SendSubscriptionMessage(context.Background(), SubscriptionMessageRequest{ProxySubscriptionID: a.ID, To: b.ID, Content: "旧 Turn 不可借配置升权"}, capA, false); err == nil {
		t.Fatal("old standard Turn gained administrator messaging authority")
	}
	for _, replyID := range []string{"", ab.ID} {
		if _, err := e.SendSubscriptionMessage(context.Background(), SubscriptionMessageRequest{ProxySubscriptionID: b.ID, To: a.ID, MissionID: r.ID, InReplyTo: replyID, Content: "普通请求关联回传"}, capB, false); err != nil {
			t.Fatalf("ordinary passive reply should not depend on administrator role: %v", err)
		}
	}
}

func TestGlobalSubscriptionMessageRejectsChangedRoutesAndRevokedClaims(t *testing.T) {
	e, a, b, _, _, capA := globalMessageFixture(t)
	ab := sendRecordMessage(t, e, a.ID, capA, b.ID, "", "请确认")
	item := internalItem(t, e, ab.ID)
	capB := installMissionTestTurn(t, e, b.ID, item.ID)
	e.cfg.Subscriptions[0].Source.Profile = "replacement-org"
	if _, err := e.SendSubscriptionMessage(context.Background(), SubscriptionMessageRequest{ProxySubscriptionID: b.ID, To: a.ID, InReplyTo: ab.ID, Content: "不可回传到新组织"}, capB, false); err == nil || err.Error() != "reply_message_scope_mismatch" {
		t.Fatalf("reply followed a changed route: %v", err)
	}
	e.cfg.Subscriptions[0].Source.Profile = a.Source.Profile
	e.cfg.Subscriptions[0].AgentRole = dingconfig.AgentRoleStandard
	_, _, blocked, err := e.claimActionForDelivery(item.ID, "synthetic-action")
	if err != nil || !blocked || e.store.ItemSnapshot(item.ID).Status != StatusDraft {
		t.Fatalf("revoked administrator request escaped the action claim fence: blocked=%v err=%v", blocked, err)
	}
}

func TestGlobalProxyConversationControlsRequireOwner(t *testing.T) {
	e, a, _, _, origin, _ := globalMessageFixture(t)
	server, err := NewServer("", e.cfg, e)
	if err != nil {
		t.Fatal(err)
	}
	// server 启动时给对话补接管 CC；在途轮次的归属要在那之后摆
	capability := installMissionTestTurn(t, e, a.ID, origin)
	server.ownerControlToken = strings.Repeat("o", 32)
	paths := []string{
		"/api/subscriptions/" + a.ID + "/proactive",
		"/api/subscriptions/" + a.ID + "/agent",
		"/api/subscriptions/" + a.ID + "/send",
		"/api/inbox/" + origin + "/instruction",
		"/api/inbox/" + origin + "/reply",
		"/api/execution-sessions/synthetic/command",
	}
	for _, path := range paths {
		for _, withHeaders := range []bool{true, false} {
			req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(`{"content":"synthetic control","subscription_id":"mission-source"}`))
			if withHeaders {
				req.Header.Set(ProxySubscriptionHeader, a.ID)
				req.Header.Set(ProxyTurnCapabilityHeader, capability)
			}
			response := httptest.NewRecorder()
			server.Handler().ServeHTTP(response, req)
			if response.Code != http.StatusForbidden {
				t.Errorf("%s headers=%v: got %d, want forbidden", path, withHeaders, response.Code)
			}
		}
	}
	if len(e.store.ListInbox()) != 1 || len(e.store.ItemSnapshot(origin).Instructions) != 0 {
		t.Fatal("rejected Agent control created work or instructions")
	}
	owner := httptest.NewRequest(http.MethodPost, "/api/subscriptions/"+a.ID+"/proactive", bytes.NewBufferString(`{"content":"explicit owner control"}`))
	owner.RemoteAddr = "127.0.0.1:1234"
	owner.Header.Set(OwnerControlTokenHeader, server.ownerControlToken)
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, owner)
	if response.Code != http.StatusOK || len(e.store.ListInbox()) != 2 {
		t.Fatalf("owner control rejected: %d", response.Code)
	}
	global := httptest.NewRequest(http.MethodPost, "/api/subscriptions", nil)
	global.Header.Set(ProxySubscriptionHeader, a.ID)
	global.Header.Set(ProxyTurnCapabilityHeader, capability)
	if err := server.authorizeManualOrGlobalSubscriptionControl(global); err != nil {
		t.Fatalf("administrator lost configuration management: %v", err)
	}
}

func TestGlobalSubscriptionMessagePromptAndProjection(t *testing.T) {
	e, a, _, _, _, _ := globalMessageFixture(t)
	prompt := buildSystemMessage(e.effectiveProxyPromptSubscription(a), t.TempDir(), "")
	for _, want := range []string{"全局管理", "subs message", "开启全局管理即具备主动", "--in-reply-to"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("global prompt missing %q", want)
		}
	}
	if strings.Contains(prompt, "只保留给用户明确要求、无需持续跟踪或汇总的一次性全局控制动作") {
		t.Fatal("global prompt still advertises a second messaging entry")
	}
	// The effective capability must not rewrite the saved preference.
	if !e.cfg.CrossSubscriptionCoordinationEnabled(a) {
		t.Fatal("global capability projection is disabled")
	}
	raw, err := json.Marshal(e.cfg.Subscriptions[0])
	if err != nil || !bytes.Contains(raw, []byte(`"allow_cross_subscription_coordination":false`)) {
		t.Fatal("saved preference changed during projection")
	}
}

func TestGlobalSubscriptionMessageReplyTurnReentersInsteadOfSteering(t *testing.T) {
	var engine *Engine
	var target dingconfig.SubscriptionConfig
	agent := &stubAgent{steerable: true, behaviors: []stubBehavior{
		{hang: true},
		{respond: func(string) string {
			_ = engine.IgnoreContext(context.Background(), engine.activeProxyItemIDForSubscription(target.ID))
			return "已记录补充"
		}},
	}}
	engine, target = newRoundTestEngine(t, agent)
	admin := target
	admin.ID = "global-message-admin"
	admin.AgentRole = dingconfig.AgentRoleGlobal
	admin.Source.Target = "synthetic-admin"
	off := false
	engine.pollMu.Lock()
	engine.cfg.Subscriptions[0].AllowCrossSubscriptionCoordination = &off
	engine.cfg.Subscriptions = append(engine.cfg.Subscriptions, admin)
	engine.pollMu.Unlock()
	message, err := engine.SendSubscriptionMessage(context.Background(), SubscriptionMessageRequest{ProxySubscriptionID: admin.ID, To: target.ID, Content: "核对测试结果"}, "", true)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return agent.promptCount() == 1 }, "administrator request turn to start")
	engine.EnqueueMessage(target, testMessage("follow-up-fact", "补充一个核验事实"))
	waitFor(t, 5*time.Second, func() bool { return internalItem(t, engine, message.ID).Status == StatusIgnored }, "fresh revision to finish")
	if agent.promptCount() != 2 || agent.steerCount() != 0 {
		t.Fatalf("scoped reply authority was steered in place: turns=%d steers=%d", agent.promptCount(), agent.steerCount())
	}
}
