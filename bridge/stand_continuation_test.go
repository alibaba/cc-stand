package bridge

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/eventinbox"
	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
)

func continuationFixture(t *testing.T) (*Engine, CCRule, CCRule, CCRule) {
	t.Helper()
	s, store, ws := newCCEnsureServer(t, "", func(cfg *dingconfig.Config, _ tree.Workspace, _ *Store) {
		cfg.Subscriptions = []dingconfig.SubscriptionConfig{
			ccTestSubscription("launch", "项目群", "group"),
			ccTestSubscription("other", "其他群", "group"),
		}
		cfg.Subscriptions[0].SetAllowExtendedSend(true)
		cfg.Runtime.AllowCrossSubscriptionCoordination = false
	})
	e := s.engine
	e.skipProactiveProcessingForTest = true
	a := mustTakeoverCC(t, store, "launch")
	b, err := ws.CreateStand("", "评审", "")
	if err != nil {
		t.Fatal(err)
	}
	side := mustPutCCRule(t, store, CCRule{
		ID: "review", StandID: b.ID, Source: a.Source, Folder: "项目",
		Boundary: &CCBoundary{SendPolicy: dingconfig.SendPolicyAlways},
	})
	e.reloadCCs()
	return e, a, side, mustTakeoverCC(t, store, "other")
}

func continuationDo(t *testing.T, e *Engine, op string, r ContinuationRequest) ContinuationReceipt {
	t.Helper()
	receipt, err := e.SubmitContinuation(context.Background(), op, r, "", true)
	if err != nil {
		t.Fatalf("%s: %v", op, err)
	}
	return receipt
}

func TestStandContinuationDelegateAndReturn(t *testing.T) {
	for _, target := range []string{"stand", "cc"} {
		t.Run(target, func(t *testing.T) {
			e, a, b, c := continuationFixture(t)
			request := ContinuationRequest{FromCC: a.ID, RequestID: "check", Content: "复核支付变更"}
			if target == "stand" {
				request.StandID = b.StandID
			} else {
				request.CCID = b.ID
			}
			sent := continuationDo(t, e, "send", request)
			if sent.Status != eventinbox.StatusDone || sent.Kind != "delegate" || !strings.HasPrefix(sent.ID, "cont_") {
				t.Fatalf("missing receipt: %+v", sent)
			}
			item := internalItem(t, e, sent.ID)
			if item.StandID != b.StandID || item.EventID == 0 || !item.continuationInternalOnly() || item.Status != StatusQueued {
				t.Fatalf("invalid delegation, status=%s", item.Status)
			}
			if target == "stand" && (item.SubscriptionID != standChatScopeID(b.StandID) || item.ChatSession == "" || itemLane(item) != "") {
				t.Fatal("stand delegation must use its own chat scope")
			}
			if target == "cc" && (item.SubscriptionID != "launch" || item.CCID != b.ID || itemLane(item) == "" || item.ChatSession != "") {
				t.Fatal("explicit delegation lost the side CC")
			}
			if err := e.ccActionAllowed(item, ActionTypeReply); err == nil {
				t.Fatal("internal-only recipient can publish to chat")
			}
			again := continuationDo(t, e, "send", request)
			if !again.Duplicate || again.ID != sent.ID || len(e.store.ListInbox()) != 1 {
				t.Fatal("duplicate request delivered twice")
			}
			request.Content = "different"
			if _, err := e.SubmitContinuation(context.Background(), "send", request, "", true); !errors.Is(err, eventinbox.ErrConflict) {
				t.Fatalf("conflict = %v", err)
			}
			reply := ContinuationRequest{FromCC: c.ID, InReplyTo: sent.ID, Content: "已复核"}
			if _, err := e.SubmitContinuation(context.Background(), "reply", reply, "", true); err == nil {
				t.Fatal("unrelated CC answered")
			}
			reply.FromCC = request.CCID
			reply.FromStand = request.StandID
			returned := continuationDo(t, e, "reply", reply)
			if returned.Kind != "result" || !strings.HasPrefix(returned.ID, "cont_") {
				t.Fatalf("unexpected result receipt: %+v", returned)
			}
			back := internalItem(t, e, returned.ID)
			if back.CCID != a.ID || back.StandID != a.StandID || back.SubscriptionMessage.InReplyTo != sent.ID || back.continuationInternalOnly() || back.CCStacked {
				t.Fatal("return was not delivered to the original CC")
			}
			if len(e.store.ListInbox()) != 2 || e.RecoverEvents(context.Background()) != 0 {
				t.Fatal("unexpected replay")
			}
		})
	}
}

func TestStandContinuationWakeAndCancel(t *testing.T) {
	e, _, b, _ := continuationFixture(t)
	start := time.Now()
	r := ContinuationRequest{FromCC: b.ID, After: "24h", RequestID: "ci", Content: "核对 CI 的结果"}
	one := continuationDo(t, e, "wake", r)
	again := continuationDo(t, e, "wake", r)
	if one.Status != eventinbox.StatusScheduled || !again.Duplicate || again.ID != one.ID || one.NotBeforeMS != again.NotBeforeMS {
		t.Fatal("the same request changed the wake time")
	}
	r.RequestID, r.Content = "approval", "核对审批状态"
	two := continuationDo(t, e, "wake", r)
	if one.ID == two.ID || len(e.store.ListInbox()) > 0 || e.RecoverEvents(context.Background()) != 0 {
		t.Fatal("unrelated waits collapsed or fired early")
	}
	if err := e.CancelContinuationWake(ContinuationRequest{FromCC: b.ID, ID: two.ID}, "", true); err != nil {
		t.Fatal(err)
	}
	e.deliverContinuationWakes(context.Background(), start.Add(25*time.Hour))
	e.deliverContinuationWakes(context.Background(), start.Add(26*time.Hour))
	i := internalItem(t, e, one.ID)
	if i.CCID != b.ID || i.StandID != b.StandID || !i.CCStacked || i.continuationInternalOnly() || len(e.store.ListInbox()) != 1 {
		t.Fatal("wake lost origin or ran more than once")
	}
	if err := e.CancelContinuationWake(ContinuationRequest{FromCC: b.ID, ID: one.ID}, "", true); err == nil {
		t.Fatal("cancelled an already delivered event")
	}
}
