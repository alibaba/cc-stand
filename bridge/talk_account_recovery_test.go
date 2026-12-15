package bridge

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// Identity and read failures are injected after the ordinary start/approval
// path. The underlying transport remains synthetic and never runs DWS.
type talkRecoveryTransport struct {
	*talkEngineTransport
	mu          sync.Mutex
	identityErr error
	readErr     error
	incomplete  bool
}

func (p *talkRecoveryTransport) Identity(ctx context.Context, profile string) (*platformapi.SelfInfo, error) {
	p.mu.Lock()
	err := p.identityErr
	p.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return p.talkEngineTransport.Identity(ctx, profile)
}

func (p *talkRecoveryTransport) Read(ctx context.Context, req platformapi.ReadRequest, consume func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
	p.mu.Lock()
	err, incomplete := p.readErr, p.incomplete
	p.mu.Unlock()
	if err != nil {
		return platformapi.ReadResult{}, err
	}
	if incomplete {
		return platformapi.ReadResult{Complete: false}, nil
	}
	return p.talkEngineTransport.Read(ctx, req, consume)
}

func TestTalkAccountUsesFrozenTypedProof(t *testing.T) {
	for _, tc := range []struct {
		name    string
		initial platformapi.SelfInfo
		current platformapi.SelfInfo
		prefix  string
		allowed bool
	}{
		{"optional open ID missing", platformapi.SelfInfo{UserID: "owner-user", OpenID: "owner-open"}, platformapi.SelfInfo{UserID: "owner-user"}, "v1:uid:", true},
		{"optional open ID changed", platformapi.SelfInfo{UserID: "owner-user", OpenID: "owner-open"}, platformapi.SelfInfo{UserID: "owner-user", OpenID: "new-supplement"}, "v1:uid:", true},
		{"same open ID cannot replace user proof", platformapi.SelfInfo{UserID: "owner-user", OpenID: "owner-open"}, platformapi.SelfInfo{OpenID: "owner-open"}, "v1:uid:", false},
		{"different user with same open ID", platformapi.SelfInfo{UserID: "owner-user", OpenID: "owner-open"}, platformapi.SelfInfo{UserID: "other-user", OpenID: "owner-open"}, "v1:uid:", false},
		{"sentinel is not user proof", platformapi.SelfInfo{UserID: "owner-user", OpenID: "owner-open"}, platformapi.SelfInfo{UserID: "PUBLIC-ACCOUNT", OpenID: "owner-open"}, "v1:uid:", false},
		{"open ID fallback", platformapi.SelfInfo{UserID: "PUBLIC-ACCOUNT", OpenID: "owner-open"}, platformapi.SelfInfo{OpenID: "owner-open"}, "v1:oid:", true},
		{"fallback proof later supplemented", platformapi.SelfInfo{OpenID: "owner-open"}, platformapi.SelfInfo{UserID: "owner-user", OpenID: "owner-open"}, "v1:oid:", true},
		{"fallback proof missing", platformapi.SelfInfo{OpenID: "owner-open"}, platformapi.SelfInfo{UserID: "owner-user"}, "v1:oid:", false},
		{"fallback proof changed", platformapi.SelfInfo{OpenID: "owner-open"}, platformapi.SelfInfo{OpenID: "other-open"}, "v1:oid:", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTalkEngineFixture(t, "")
			f.transport.mu.Lock()
			f.transport.identity = tc.initial
			f.transport.mu.Unlock()
			status := f.start(t)
			key := f.engine.store.Talk(status.TalkID).AccountKey
			if !strings.HasPrefix(key, tc.prefix) {
				t.Fatalf("identity proof is not versioned and typed: %q", key)
			}
			f.transport.mu.Lock()
			f.transport.identity = tc.current
			f.transport.mu.Unlock()
			item := f.startItem(t, status.TalkID)
			err := f.engine.ApproveExpected(context.Background(), item.ID, item.ActionPlan.PlanID)
			wantSends := 0
			if tc.allowed {
				wantSends = 1
			}
			if (err == nil) != tc.allowed || f.transport.sent() != wantSends {
				t.Fatalf("approval proof = %v, sends=%d; allowed=%v", err, f.transport.sent(), tc.allowed)
			}
			if got := f.engine.store.Talk(status.TalkID).AccountKey; got != key {
				t.Fatal("fresh identity silently changed the frozen proof")
			}
		})
	}
}

func TestTalkAccountLegacyCompositeProofFailsClosed(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	status := f.start(t)
	legacy := talkHash("owner-user", "owner-open")
	if _, err := f.engine.store.MutateTalk(status.TalkID, func(next *TalkRecord) error {
		next.AccountKey = legacy
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	item := f.startItem(t, status.TalkID)
	if err := f.engine.ApproveExpected(context.Background(), item.ID, item.ActionPlan.PlanID); err == nil {
		t.Fatal("unversioned identity proof was silently accepted or upgraded")
	}
	if f.transport.sent() != 0 || f.engine.store.Talk(status.TalkID).AccountKey != legacy {
		t.Fatal("legacy proof failure produced an external write or changed the binding")
	}
}

func TestTalkAccountTransientFailureRecoversWithoutPendingMessages(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	status := f.start(t)
	f.approve(t, f.startItem(t, status.TalkID).ID)
	p := &talkRecoveryTransport{talkEngineTransport: f.transport, identityErr: errors.New("synthetic identity temporarily unavailable")}
	f.engine.platforms["dingtalkdws"] = p
	f.poll(t)
	blocked := f.engine.store.Talk(status.TalkID)
	if blocked.BlockedReason != "本人账号无法确认或已变化" || len(blocked.Pending) != 0 {
		t.Fatalf("identity failure was not reported with an empty queue: %+v", blocked)
	}
	p.mu.Lock()
	p.identityErr = nil
	p.mu.Unlock()
	f.transport.mu.Lock()
	f.transport.identity.OpenID = "" // Optional supplement remains unavailable.
	f.transport.mu.Unlock()
	f.poll(t)
	recovered := f.engine.store.Talk(status.TalkID)
	if recovered.State != "active" || recovered.BlockedReason != "" || len(recovered.Pending) != 0 || len(f.app.deliveries()) != 0 || f.transport.sent() != 1 {
		t.Fatalf("healthy identity did not recover quietly: %+v", recovered)
	}
}

func TestTalkScanTransientFailureClearsOnlyAfterCompleteRead(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	status := f.start(t)
	f.approve(t, f.startItem(t, status.TalkID).ID)
	p := &talkRecoveryTransport{talkEngineTransport: f.transport, readErr: errors.New("synthetic read temporarily unavailable")}
	f.engine.platforms["dingtalkdws"] = p
	f.poll(t)
	reason := "单聊读取未完成，将从原扫描边界继续"
	if got := f.engine.store.Talk(status.TalkID); got.BlockedReason != reason || len(got.Pending) != 0 {
		t.Fatalf("scan failure was not reported: %+v", got)
	}
	p.mu.Lock()
	p.readErr, p.incomplete = nil, true
	p.mu.Unlock()
	f.poll(t)
	if got := f.engine.store.Talk(status.TalkID).BlockedReason; got != reason {
		t.Fatalf("incomplete read cleared the unresolved scan: %q", got)
	}
	p.mu.Lock()
	p.incomplete = false
	p.mu.Unlock()
	f.poll(t)
	if got := f.engine.store.Talk(status.TalkID); got.BlockedReason != "" || len(got.Pending) != 0 || len(f.app.deliveries()) != 0 {
		t.Fatalf("complete empty read did not recover: %+v", got)
	}
}

func TestTalkStageRecoveryPreservesOtherBlockers(t *testing.T) {
	t.Run("stale generation", func(t *testing.T) {
		f := newTalkEngineFixture(t, "")
		status := f.start(t)
		generation := f.engine.store.Talk(status.TalkID).Generation
		if _, err := f.engine.store.MutateTalk(status.TalkID, func(next *TalkRecord) error {
			next.Generation++
			next.BlockedReason = "本人账号无法确认或已变化"
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := f.engine.clearTalkBlocked(status.TalkID, generation, "本人账号无法确认或已变化"); err != nil {
			t.Fatal(err)
		}
		if got := f.engine.store.Talk(status.TalkID).BlockedReason; got == "" {
			t.Fatal("old generation retired the new generation's diagnostic")
		}
	})
	for _, reason := range []string{
		"长期订阅的路由或发送权限已变化",
		"发送计划需人工检查",
		"单聊读取未完成，将从原扫描边界继续",
		"原 App 不可达或回流结果待确认",
		"App 启动结果不明，只读对账中，不重复投递",
	} {
		t.Run(reason, func(t *testing.T) {
			f := newTalkEngineFixture(t, "")
			status := f.start(t)
			f.engine.setTalkBlocked(status.TalkID, reason)
			if err := f.engine.checkTalkAccount(context.Background(), f.startItem(t, status.TalkID)); err != nil {
				t.Fatal(err)
			}
			if got := f.engine.store.Talk(status.TalkID).BlockedReason; got != reason {
				t.Fatalf("identity proof cleared another stage's failure: %q", got)
			}
		})
	}
	for _, reason := range []string{"本人账号无法确认或已变化", "长期订阅的路由或发送权限已变化", "单聊读取未完成，将从原扫描边界继续"} {
		t.Run("late app receipt/"+reason, func(t *testing.T) {
			f := newTalkEngineFixture(t, "")
			status := f.start(t)
			talk := f.engine.store.Talk(status.TalkID)
			delivery := &TalkDelivery{EventID: "synthetic-recovery-event", Generation: talk.Generation, State: "unknown"}
			if _, err := f.engine.store.MutateTalk(talk.ID, func(next *TalkRecord) error {
				next.BlockedReason, next.Delivery = reason, delivery
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := f.engine.finishTalkDelivery(talk.ID, delivery, agentruntime.AppTurnReceipt{State: "accepted", TurnID: "synthetic-turn"}); err != nil {
				t.Fatal(err)
			}
			if got := f.engine.store.Talk(talk.ID).BlockedReason; got != reason {
				t.Fatalf("App receipt cleared another stage's failure: %q", got)
			}
		})
	}
}

func TestTalkCloseClearsObsoleteBlockerAndKeepsDecisions(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	status := f.start(t)
	f.engine.setTalkBlocked(status.TalkID, "单聊读取未完成，将从原扫描边界继续")
	rejected := f.closeRequest("synthetic-rejected-close", status.EventID)
	_, err := f.engine.CloseTalk(context.Background(), status.TalkID, rejected)
	requireTalkEngineError(t, err, "unresolved_send")
	f.approve(t, f.startItem(t, status.TalkID).ID)
	completed := f.closeRequest("synthetic-complete-close", status.EventID)
	closed, err := f.engine.CloseTalk(context.Background(), status.TalkID, completed)
	if err != nil || closed.ListenStatus != "closed" || closed.BlockedReason != "" {
		t.Fatalf("completed close retained an obsolete active blocker: %+v, %v", closed, err)
	}
	f.restart(t)
	again, err := f.engine.CloseTalk(context.Background(), status.TalkID, completed)
	if err != nil || again.ListenStatus != "closed" || again.BlockedReason != "" {
		t.Fatalf("reopened close replay changed the result: %+v, %v", again, err)
	}
	// Compatibility is a read projection, not a production data rewrite: older
	// closed records may retain the previous scanner diagnostic for audit.
	legacyReason := "单聊读取未完成，将从原扫描边界继续"
	if _, err := f.engine.store.MutateTalk(status.TalkID, func(next *TalkRecord) error {
		next.BlockedReason = legacyReason
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.restart(t)
	read, err := f.engine.TalkStatus(context.Background(), status.TalkID)
	if err != nil || read.BlockedReason != "" || f.engine.store.Talk(status.TalkID).BlockedReason != legacyReason {
		t.Fatalf("legacy closed status changed audit data or exposed an obsolete blocker: %+v, %v", read, err)
	}
	again, err = f.engine.CloseTalk(context.Background(), status.TalkID, completed)
	if err != nil || again.BlockedReason != "" {
		t.Fatalf("legacy closed replay exposed an obsolete blocker: %+v, %v", again, err)
	}
	_, err = f.engine.CloseTalk(context.Background(), status.TalkID, rejected)
	requireTalkEngineError(t, err, "unresolved_send")
}
