package bridge

import (
	"encoding/hex"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// The execution dispatch context (ExecSubscriptionEnv / ExecSourceEnv /
// ExecSenderEnv) exists because the only supported way for an execution agent to
// learn who a task came from used to be parsing the subscription id back out of
// `<sub_id>-<round>-<seq>` / `<sub_id>-exec-<hash>`. That is an implementation
// detail of round ID construction: if the format changes, a per-sender
// authorization gate built on it fails silently — either refusing everything or,
// worse, matching the wrong prefix.

func executionSenderTestItem(sub dingconfig.SubscriptionConfig, msgs []platformapi.Message, triggered []string) *InboxItem {
	item := newRoundItem(sub, msgs, nil)
	item.TriggeredMessageIDs = triggered
	return item
}

func TestExecutionSenderRefIsStableAndScoped(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	peer := platformapi.Message{
		ID: "m1", SenderUserID: "peer-uid", SenderOpenID: "peer-open", Content: "查一下我的数据",
	}
	item := executionSenderTestItem(sub, []platformapi.Message{peer}, []string{"m1"})

	ref := engine.executionSenderRef(sub.ID, item)
	if ref == "" {
		t.Fatal("a single-sender direct round must produce a sender handle")
	}
	if ref != engine.executionSenderRef(sub.ID, item) {
		t.Fatal("the handle must be stable across calls")
	}
	// Same person, later round, different message ids: same handle.
	later := executionSenderTestItem(sub, []platformapi.Message{
		{ID: "m2", SenderUserID: "peer-uid", SenderOpenID: "peer-open", Content: "再查一次"},
	}, []string{"m2"})
	if got := engine.executionSenderRef(sub.ID, later); got != ref {
		t.Fatalf("handle = %q, want %q for the same sender in a later round", got, ref)
	}
	// Subscription-scoped: the same person under another subscription id maps to
	// a different handle, so one subscription's binding table cannot be replayed
	// against another.
	if got := engine.executionSenderRef("sub_other", item); got == ref {
		t.Fatal("the handle must be scoped to the subscription")
	}
	// Non-reversible and not the raw identifier: cc-stand must not hand contact
	// identifiers to a third-party model.
	if strings.Contains(ref, "peer-open") || strings.Contains(ref, "peer-uid") {
		t.Fatalf("handle %q leaks the raw sender identifier", ref)
	}
	// Fixed width, so a binding table can validate the shape before trusting it.
	if len(ref) != senderRefDigestBytes*2 {
		t.Fatalf("handle %q has length %d, want %d hex chars", ref, len(ref), senderRefDigestBytes*2)
	}
	if _, err := hex.DecodeString(ref); err != nil {
		t.Fatalf("handle %q is not hex: %v", ref, err)
	}
}

// TestExecutionSenderRefRequiresHighEntropyID pins the privacy invariant behind
// the handle: it is derived only from the high-entropy openId. The corporate
// userId must NOT produce a handle even though it identifies the same person,
// because the digest is unkeyed and its salt (subscription_id) is public — a
// low-entropy input space would make the handle reversible by dictionary attack,
// defeating the "never hand contact identifiers to a third-party model" claim.
func TestExecutionSenderRefRequiresHighEntropyID(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	both := executionSenderTestItem(sub, []platformapi.Message{
		{ID: "m1", SenderUserID: "peer-uid", SenderOpenID: "peer-open"},
	}, []string{"m1"})
	openIDOnly := executionSenderTestItem(sub, []platformapi.Message{
		{ID: "m1", SenderOpenID: "peer-open"},
	}, []string{"m1"})
	if got, want := engine.executionSenderRef(sub.ID, both), engine.executionSenderRef(sub.ID, openIDOnly); got != want {
		t.Fatalf("handle with userId present = %q, want %q: userId must not influence the digest", got, want)
	}
	if got := engine.executionSenderRef(sub.ID, both); got == "" {
		t.Fatal("an openId-bearing message must produce a handle")
	}

	// userId alone is not enough: fail closed with no handle rather than emit a
	// reversible one.
	userIDOnly := executionSenderTestItem(sub, []platformapi.Message{
		{ID: "m1", SenderUserID: "peer-uid"},
	}, []string{"m1"})
	if got := engine.executionSenderRef(sub.ID, userIDOnly); got != "" {
		t.Fatalf("handle = %q, want empty: a low-entropy userId must not be digestible into an authorization key", got)
	}

	// A round whose candidates disagree on identity still yields nothing.
	mixed := executionSenderTestItem(sub, []platformapi.Message{
		{ID: "m1", SenderOpenID: "peer-open"},
		{ID: "m2", SenderUserID: "other-uid"},
	}, []string{"m1", "m2"})
	if got := engine.executionSenderRef(sub.ID, mixed); got != "" {
		t.Fatalf("handle = %q, want empty for an unattributable round", got)
	}
}

func TestExecutionSenderRefEmptyWhenUnattributable(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	groupSub := dingconfig.SubscriptionConfig{
		ID:       "sub_group",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "group", Target: "g1"},
	}
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-uid", OpenID: "self-open"})

	cases := []struct {
		name string
		sub  dingconfig.SubscriptionConfig
		item *InboxItem
	}{
		{
			name: "group round with two senders",
			sub:  groupSub,
			item: executionSenderTestItem(groupSub, []platformapi.Message{
				{ID: "g1", SenderUserID: "a", SenderOpenID: "open-a"},
				{ID: "g2", SenderUserID: "b", SenderOpenID: "open-b"},
			}, []string{"g1", "g2"}),
		},
		{
			name: "proactive round with no incoming message",
			sub:  groupSub,
			item: executionSenderTestItem(groupSub, nil, nil),
		},
		{
			name: "only the account owner spoke",
			sub:  groupSub,
			item: executionSenderTestItem(groupSub, []platformapi.Message{
				{ID: "s1", SenderUserID: "self-uid", SenderOpenID: "self-open"},
			}, nil),
		},
		{
			name: "sender without a high-entropy openId",
			sub:  groupSub,
			item: executionSenderTestItem(groupSub, []platformapi.Message{
				{ID: "n1", Sender: "只显示昵称", SenderUserID: "low-entropy-uid"},
			}, []string{"n1"}),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := engine.executionSenderRef(tc.sub.ID, tc.item); got != "" {
				t.Fatalf("handle = %q, want empty so a per-sender gate fails closed", got)
			}
		})
	}
	if got := engine.executionSenderRef(sub.ID, nil); got != "" {
		t.Fatalf("nil item must yield an empty handle, got %q", got)
	}
}

func TestExternalExecuteStartCarriesDispatchContext(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-uid", OpenID: "self-open"})
	// The shared fixture message carries no stable sender id; give it one so the
	// round is attributable.
	if _, err := engine.store.MutateItem(itemID, func(i *InboxItem) {
		if len(i.Messages) > 0 {
			i.Messages[0].SenderUserID = "peer-uid"
			i.Messages[0].SenderOpenID = "peer-open"
			return
		}
		i.Message.SenderUserID = "peer-uid"
		i.Message.SenderOpenID = "peer-open"
	}); err != nil {
		t.Fatal(err)
	}
	if engine.store.Item(itemID) == nil {
		t.Fatal("missing round item")
	}

	start, err := engine.BeginExternalExecute(itemID, "查询本人上报数据")
	if err != nil {
		t.Fatalf("BeginExternalExecute: %v", err)
	}
	if start.SubscriptionID != sub.ID {
		t.Fatalf("subscription_id = %q, want %q", start.SubscriptionID, sub.ID)
	}
	if start.SourceType != sub.Source.Type {
		t.Fatalf("source_type = %q, want %q", start.SourceType, sub.Source.Type)
	}
	if strings.TrimSpace(start.SenderRef) == "" {
		t.Fatal("sender_ref must be populated for an attributable direct-chat round")
	}
}

// TestExecutionRoundCrossLinksOrigin covers the round cross-link: a detached
// execution produces a deterministic result round that carries the terminal
// decision, while the origin round carries the messages. Without an explicit
// link the two views contradict each other and the only join was parsing the
// result round ID.
func TestExecutionRoundCrossLinksOrigin(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	worker := engine.workerFor(sub)

	result := worker.newExecutionResultRound(sub, ResultRoundInput{Event: ExecResultEvent{
		ExecID: "exec-1", ItemID: itemID, Result: "完成",
	}})
	if result.OriginItemID != itemID {
		t.Fatalf("result round origin_item_id = %q, want %q", result.OriginItemID, itemID)
	}
	if !strings.HasPrefix(result.ID, sub.ID+"-exec-") {
		t.Fatalf("result round id = %q, want the deterministic -exec- shape", result.ID)
	}

	progress := worker.newExecutionProgressRound(sub, ExecutionProgressEvent{
		ExecID: "exec-1", ItemID: itemID, Sequence: 1, Kind: ExecutionProgressMilestone,
	}, engine.store.Item(itemID))
	if progress.OriginItemID != itemID {
		t.Fatalf("progress round origin_item_id = %q, want %q", progress.OriginItemID, itemID)
	}

	// The event carries no origin (recovery path with a missing snapshot): the
	// link degrades to empty rather than to a wrong item.
	orphan := worker.newExecutionResultRound(sub, ResultRoundInput{Event: ExecResultEvent{
		ExecID: "exec-2", Result: "完成",
	}})
	if orphan.OriginItemID != "" {
		t.Fatalf("orphan result round origin_item_id = %q, want empty", orphan.OriginItemID)
	}
}
