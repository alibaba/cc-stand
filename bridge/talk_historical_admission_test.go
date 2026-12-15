package bridge

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func TestTalkHistoricalInactiveRecordsAllowAdmissionWithoutMutation(t *testing.T) {
	for _, status := range []InboxStatus{StatusPendingReply, StatusFailed} {
		t.Run(string(status), func(t *testing.T) {
			f := newTalkEngineFixture(t, dingconfig.SendPolicyApproval)
			old := talkHistoricalItem(f, status)
			if err := f.engine.store.UpsertItem(old); err != nil {
				t.Fatal(err)
			}
			before := f.engine.store.ItemSnapshot(old.ID)
			status, err := f.engine.StartTalk(context.Background(), f.startRequest())
			talkHistoricalRequireUnchanged(t, f, before)
			if err != nil {
				t.Fatalf("inactive historical %s must permit a new talk: %v", old.Status, err)
			}
			if status.TalkID == "" || status.SendStatus != "pending_approval" || len(f.engine.store.Talks()) != 1 {
				t.Fatalf("new talk was not admitted under approval policy: %+v", status)
			}
			if f.transport.sent() != 0 || len(f.app.deliveries()) != 0 || f.app.backgroundStarts() != 0 {
				t.Fatal("admission sent a message or started an Agent")
			}
		})
	}
}

func TestTalkHistoricalExistingWorkStillBlocksAdmission(t *testing.T) {
	cases := []struct {
		name   string
		status InboxStatus
		mutate func(*InboxItem)
	}{
		{name: "queued", status: StatusQueued},
		{name: "processing", status: StatusProcessing},
		{name: "draft", status: StatusDraft},
		{name: "unclassified_status", status: InboxStatus("synthetic-unclassified")},
		{name: "failed_with_plan", status: StatusFailed, mutate: func(item *InboxItem) {
			item.ActionPlan = &ActionPlan{PlanID: "historical-plan", Actions: []Action{{ActionID: "historical-reply", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "合成旧计划正文"}}}}
		}},
		{name: "failed_with_attempt_without_plan", status: StatusFailed, mutate: func(item *InboxItem) {
			item.ActionAttempts = []ActionAttempt{{ActionID: "historical-reply", Type: ActionTypeReply, Status: ActionDeliveryFailed}}
		}},
	}
	for _, status := range []InboxStatus{StatusPendingReply, StatusFailed, StatusSent, StatusIgnored, StatusSuperseded} {
		cases = append(cases, struct {
			name   string
			status InboxStatus
			mutate func(*InboxItem)
		}{name: string(status) + "_active_execution", status: status, mutate: func(item *InboxItem) {
			item.ActiveExecIDs = []string{"synthetic-active-execution"}
		}})
		cases = append(cases, struct {
			name   string
			status InboxStatus
			mutate func(*InboxItem)
		}{name: string(status) + "_async_execution", status: status, mutate: func(item *InboxItem) {
			item.AsyncExec = true
		}})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newTalkEngineFixture(t, dingconfig.SendPolicyApproval)
			old := talkHistoricalItem(f, tc.status)
			if tc.mutate != nil {
				tc.mutate(old)
			}
			talkHistoricalRequireConflict(t, f, old)
		})
	}
}

func TestTalkHistoricalUncertainSendingBlocksEveryOuterStatus(t *testing.T) {
	for _, status := range []InboxStatus{StatusQueued, StatusProcessing, StatusDraft, StatusPendingReply, StatusFailed, StatusSent, StatusIgnored, StatusSuperseded} {
		for _, delivery := range []ActionDeliveryStatus{ActionDeliveryUnknown, ActionDeliverySending} {
			t.Run(fmt.Sprintf("%s/%s", status, delivery), func(t *testing.T) {
				f := newTalkEngineFixture(t, dingconfig.SendPolicyApproval)
				old := talkHistoricalItem(f, status)
				// The delivery fact must remain authoritative even if a historical
				// record has lost its current plan or has a terminal outer status.
				old.ActionAttempts = []ActionAttempt{{ActionID: "historical-unresolved-reply", Type: ActionTypeReply, Status: delivery}}
				talkHistoricalRequireConflict(t, f, old)
			})
		}
	}
}

func talkHistoricalItem(f *talkEngineFixture, status InboxStatus) *InboxItem {
	sub := f.cfg.Subscriptions[0]
	message := f.peerMessage("synthetic-historical-message", "合成历史提问，必须保持原样")
	message.CreateTimeUnixMilli = time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC).UnixMilli()
	item := newRoundItem(sub, []platformapi.Message{message}, nil)
	item.Status = status
	item.CreatedAt = time.UnixMilli(message.CreateTimeUnixMilli)
	item.UpdatedAt = item.CreatedAt.Add(time.Minute)
	item.ReplyDraft = "合成历史 Agent 文本，不能因新建 Talk 被忽略、删除或改写"
	item.DeliveredMsgCount = len(item.Messages)
	if status == StatusFailed {
		item.Error = "合成历史执行失败，保留供用户查询"
	}
	return item
}

func talkHistoricalRequireConflict(t *testing.T, f *talkEngineFixture, old *InboxItem) {
	t.Helper()
	if err := f.engine.store.UpsertItem(old); err != nil {
		t.Fatal(err)
	}
	before := f.engine.store.ItemSnapshot(old.ID)
	_, err := f.engine.StartTalk(context.Background(), f.startRequest())
	talkHistoricalRequireUnchanged(t, f, before)
	requireTalkEngineError(t, err, "route_conflict")
	if len(f.engine.store.Talks()) != 0 || f.transport.sent() != 0 || len(f.app.deliveries()) != 0 || f.app.backgroundStarts() != 0 {
		t.Fatal("rejected source acquired a Talk lease, sent a message, or started an Agent")
	}
}

func talkHistoricalRequireUnchanged(t *testing.T, f *talkEngineFixture, before *InboxItem) {
	t.Helper()
	if after := f.engine.store.ItemSnapshot(before.ID); !reflect.DeepEqual(after, before) {
		t.Fatalf("Talk admission changed the historical record: before=%+v after=%+v", before, after)
	}
}
