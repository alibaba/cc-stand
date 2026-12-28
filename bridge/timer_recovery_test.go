package bridge

import (
	"testing"
	"time"
)

func TestTimerReportFollowupRecovery(t *testing.T) {
	for _, tc := range []struct {
		name      string
		delivered int
	}{
		{"before_cursor_advance", 0},
		{"after_cursor_advance", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStandChatFixture(t, true)
			f.agent.behaviors = answering("原日报")
			_, id := startTimerReport(t, f)
			f.waitItem(t, id, StatusPendingReply)
			// 追问已开轮，但新答复尚未落库时进程退出。
			if _, err := f.store.MutateItem(id, func(i *InboxItem) {
				i.Instructions = append(i.Instructions, UserInstruction{At: time.Now(), Content: "展开说明", OwnerAuthored: true})
				i.DeliveredInstrCount = tc.delivered
				i.Status = StatusProcessing
			}); err != nil {
				t.Fatal(err)
			}
			f.restart(t, true)
			it := f.store.ItemSnapshot(id)
			if it.Status != StatusPendingReply || it.ReplyDraft != "原日报" || it.Error == "" || it.ActionPlan != nil ||
				it.DeliveredInstrCount != tc.delivered || f.agent.promptCount() != 1 || f.dwsSends(t) != 0 {
				t.Fatalf("重启应保留私报和追问游标，不转草稿或重放: status=%s error=%q", it.Status, it.Error)
			}
		})
	}
}

func TestTimerReportReentryWithoutInput(t *testing.T) {
	f := newStandChatFixture(t, true)
	f.agent.behaviors = answering("原日报")
	_, id := startTimerReport(t, f)
	it := f.waitItem(t, id, StatusPendingReply)
	sub, _ := f.engine.subscriptionForItem(it)
	if err := f.engine.ProcessRound(t.Context(), sub, id); err != nil {
		t.Fatal(err)
	}
	it = f.store.ItemSnapshot(id)
	if it.Status != StatusPendingReply || it.ReplyDraft != "原日报" || f.agent.promptCount() != 1 || f.dwsSends(t) != 0 {
		t.Fatalf("无输入重入不应将私报变成草稿: status=%s", it.Status)
	}
}
