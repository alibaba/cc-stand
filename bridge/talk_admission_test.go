package bridge

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

func talkAdmissionHistory(t *testing.T, f *talkEngineFixture, status InboxStatus) *InboxItem {
	t.Helper()
	item := newRoundItem(f.cfg.Subscriptions[0], nil, nil)
	item.ID, item.Status = "synthetic-historical-item", status
	item.CreatedAt, item.UpdatedAt = time.Now().Add(-60*24*time.Hour), time.Now().Add(-60*24*time.Hour)
	item.ReplyDraft = "仅用户可见的合成历史文本"
	if err := f.engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	return f.engine.store.ItemSnapshot(item.ID)
}

func TestTalkAdmissionHistoricalTextIsNotAnOwner(t *testing.T) {
	for _, status := range []InboxStatus{StatusPendingReply, StatusFailed, StatusIgnored, StatusSuperseded} {
		t.Run(string(status), func(t *testing.T) {
			f := newTalkEngineFixture(t, dingconfig.SendPolicyApproval)
			before := talkAdmissionHistory(t, f, status)
			if status == StatusIgnored || status == StatusSuperseded {
				if _, err := f.engine.store.MutateItem(before.ID, func(i *InboxItem) {
					i.ActionPlan = &ActionPlan{PlanID: "synthetic-cancelled-plan"}
					i.ActionAttempts = []ActionAttempt{{Status: ActionDeliveryPending}}
				}); err != nil {
					t.Fatal(err)
				}
				before = f.engine.store.ItemSnapshot(before.ID)
			}
			if _, err := f.engine.StartTalk(context.Background(), f.startRequest()); err != nil {
				t.Fatalf("inactive historical text prevented admission: %v", err)
			}
			if after := f.engine.store.ItemSnapshot(before.ID); !reflect.DeepEqual(before, after) {
				t.Fatal("talk admission changed the historical item")
			}
			if f.transport.sent() != 0 || f.app.backgroundStarts() != 0 {
				t.Fatal("admission bypassed approval or started a background Agent")
			}
		})
	}
}

func TestTalkAdmissionBlocksRealAndUncertainWork(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status InboxStatus
		mutate func(*InboxItem)
	}{
		{"queued", StatusQueued, nil},
		{"processing", StatusProcessing, nil},
		{"draft", StatusDraft, nil},
		{"unknown status", "future-status", nil},
		{"failed with plan", StatusFailed, func(i *InboxItem) { i.ActionPlan = &ActionPlan{PlanID: "synthetic-plan"} }},
		{"text with plan", StatusPendingReply, func(i *InboxItem) { i.ActionPlan = &ActionPlan{PlanID: "synthetic-plan"} }},
		{"failed with attempts", StatusFailed, func(i *InboxItem) { i.ActionAttempts = []ActionAttempt{{Status: ActionDeliveryFailed}} }},
		{"failed detached execution", StatusFailed, func(i *InboxItem) { i.AsyncExec = true }},
		{"text active execution", StatusPendingReply, func(i *InboxItem) { i.ActiveExecIDs = []string{"synthetic-exec"} }},
		{"sent unknown", StatusSent, func(i *InboxItem) { i.ActionAttempts = []ActionAttempt{{Status: ActionDeliveryUnknown}} }},
		{"ignored sending", StatusIgnored, func(i *InboxItem) { i.ActionAttempts = []ActionAttempt{{Status: ActionDeliverySending}} }},
		{"sent uncertain", StatusSent, func(i *InboxItem) {
			i.ActionAttempts = []ActionAttempt{{Status: ActionDeliverySent, DeliveryUncertain: true}}
		}},
		{"sent recall in flight", StatusSent, func(i *InboxItem) {
			i.ActionAttempts = []ActionAttempt{{Status: ActionDeliverySent, RecallStatus: ActionDeliveryRecalling}}
		}},
		{"sent todo unknown", StatusSent, func(i *InboxItem) {
			i.ActionAttempts = []ActionAttempt{{Status: ActionDeliverySent, Todo: &TodoActionProgress{Create: TodoActionSubstep{Status: ActionSubstepUnknown}}}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTalkEngineFixture(t, dingconfig.SendPolicyApproval)
			item := talkAdmissionHistory(t, f, tc.status)
			if tc.mutate != nil {
				if _, err := f.engine.store.MutateItem(item.ID, tc.mutate); err != nil {
					t.Fatal(err)
				}
			}
			before := f.engine.store.ItemSnapshot(item.ID)
			_, err := f.engine.StartTalk(context.Background(), f.startRequest())
			requireTalkEngineError(t, err, "route_conflict")
			if !reflect.DeepEqual(before, f.engine.store.ItemSnapshot(item.ID)) || len(f.engine.store.Talks()) != 0 || f.transport.sent() != 0 {
				t.Fatal("conflict mutated history, admitted an owner, or wrote externally")
			}
		})
	}
}

func TestTalkAdmissionLeaseBlocksHistoricalExecuteWithoutRegistry(t *testing.T) {
	for _, status := range []InboxStatus{StatusPendingReply, StatusFailed} {
		t.Run(string(status), func(t *testing.T) {
			f := newTalkEngineFixture(t, dingconfig.SendPolicyApproval)
			f.start(t)
			item := talkAdmissionHistory(t, f, status)
			_, err := f.engine.BeginExternalExecuteContext(context.Background(), item.ID, "合成旧条目的新执行", ExecutionStartOptions{Mode: ExecutionStartNew, Name: "synthetic-denied-execution"})
			requireTalkEngineError(t, err, "route_conflict")
			workspace := executionWorkspaceForSubscription(f.cfg.Runtime.DataDir, f.cfg.Subscriptions[0])
			if _, err := os.Stat(filepath.Join(workspace, executionRegistryFile)); !os.IsNotExist(err) {
				t.Fatalf("rejected execution created or changed a registry: %v", err)
			}
			if !reflect.DeepEqual(item, f.engine.store.ItemSnapshot(item.ID)) || f.app.backgroundStarts() != 0 || len(f.engine.executionProcesses) != 0 {
				t.Fatal("rejected historical execution changed the item or started a process")
			}
		})
	}
}

func TestTalkAdmissionLeaseBlocksHistoricalProxyAndLegacyExecute(t *testing.T) {
	f := newTalkEngineFixture(t, dingconfig.SendPolicyApproval)
	f.start(t)
	item := talkAdmissionHistory(t, f, StatusPendingReply)
	if err := f.engine.ProcessRound(context.Background(), f.cfg.Subscriptions[0], item.ID); err != nil {
		t.Fatal(err)
	}
	_, err := f.engine.InternalExecute(context.Background(), item.ID, "合成旧兼容入口执行")
	requireTalkEngineError(t, err, "route_conflict")
	if !reflect.DeepEqual(item, f.engine.store.ItemSnapshot(item.ID)) || f.app.backgroundStarts() != 0 || f.transport.sent() != 0 {
		t.Fatal("active talk allowed an old item to start Proxy/Execution or changed history")
	}
}

func TestTalkAdmissionWorkerBufferedEffectsHoldRoute(t *testing.T) {
	for _, kind := range []string{"execution result", "reaction in flight", "deferred reaction"} {
		t.Run(kind, func(t *testing.T) {
			f := newTalkEngineFixture(t, dingconfig.SendPolicyApproval)
			w := f.engine.workerFor(f.cfg.Subscriptions[0])
			w.mu.Lock()
			switch kind {
			case "execution result":
				w.pendingExecResults = []ExecResultEvent{{ExecID: "synthetic-pending-result"}}
			case "reaction in flight":
				w.pendingReactionAdds = 1
			case "deferred reaction":
				w.deferredReactionAdds = []deferredTriggerReactionAdd{{sub: f.cfg.Subscriptions[0]}}
			}
			w.mu.Unlock()
			_, err := f.engine.StartTalk(context.Background(), f.startRequest())
			// Release synthetic counters before asserting so fixture teardown does
			// not wait for an intentionally nonexistent reaction goroutine.
			w.mu.Lock()
			w.pendingReactionAdds = 0
			w.mu.Unlock()
			requireTalkEngineError(t, err, "route_conflict")
			if len(f.engine.store.Talks()) != 0 || f.transport.sent() != 0 {
				t.Fatal("buffered effects lost their route ownership")
			}
		})
	}
}

func TestTalkAdmissionRegistryOnlyRunningOrUnreadableFailsClosed(t *testing.T) {
	for _, malformed := range []bool{false, true} {
		t.Run(map[bool]string{false: "running without Inbox flags", true: "unreadable registry"}[malformed], func(t *testing.T) {
			f := newTalkEngineFixture(t, dingconfig.SendPolicyApproval)
			talkAdmissionHistory(t, f, StatusFailed)
			workspace := executionWorkspaceForSubscription(f.cfg.Runtime.DataDir, f.cfg.Subscriptions[0])
			path := filepath.Join(workspace, executionRegistryFile)
			if malformed {
				if err := os.WriteFile(path, []byte("{synthetic invalid json"), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				record := newExecutionSessionRecord("synthetic-orphan", "合成崩溃窗口", workspace, filepath.Join(workspace, "synthetic-orphan"), f.cfg.Subscriptions[0].ID, "synthetic-historical-item", "", "synthetic-orphan-exec", "合成任务", time.Now())
				if err := saveExecutionRegistry(&ExecutionRegistry{Version: 1, Workspace: workspace, Sessions: map[string]*ExecutionSessionRecord{record.ID: record}}); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.engine.StartTalk(context.Background(), f.startRequest())
			requireTalkEngineError(t, err, "route_conflict")
			after, err := os.ReadFile(path)
			if err != nil || !reflect.DeepEqual(before, after) || len(f.engine.store.Talks()) != 0 || f.transport.sent() != 0 {
				t.Fatal("admission repaired, replaced, or ignored an unresolved registry")
			}
		})
	}
}

func TestTalkAdmissionConcurrentExecuteAndTalkHaveOneOwner(t *testing.T) {
	for n := 0; n < 6; n++ {
		f := newTalkEngineFixture(t, dingconfig.SendPolicyApproval)
		item := talkAdmissionHistory(t, f, StatusPendingReply)
		start := make(chan struct{})
		talkDone, execDone := make(chan error, 1), make(chan error, 1)
		go func() { <-start; _, err := f.engine.StartTalk(context.Background(), f.startRequest()); talkDone <- err }()
		go func() {
			<-start
			_, err := f.engine.BeginExternalExecuteContext(context.Background(), item.ID, "合成并发执行", ExecutionStartOptions{Mode: ExecutionStartNew, Name: "synthetic-concurrent-exec"})
			execDone <- err
		}()
		close(start)
		var talkErr, execErr error
		select {
		case talkErr = <-talkDone:
		case <-time.After(3 * time.Second):
			t.Fatal("talk admission deadlocked")
		}
		select {
		case execErr = <-execDone:
		case <-time.After(3 * time.Second):
			t.Fatal("execute admission deadlocked")
		}
		if (talkErr == nil) == (execErr == nil) {
			t.Fatalf("expected one owner: talk=%v execute=%v", talkErr, execErr)
		}
		workspace := executionWorkspaceForSubscription(f.cfg.Runtime.DataDir, f.cfg.Subscriptions[0])
		if talkErr == nil {
			requireTalkEngineError(t, execErr, "route_conflict")
			if _, err := os.Stat(filepath.Join(workspace, executionRegistryFile)); !os.IsNotExist(err) {
				t.Fatal("losing execution leaked a registry")
			}
		} else {
			requireTalkEngineError(t, talkErr, "route_conflict")
			if len(f.engine.store.Talks()) != 0 {
				t.Fatal("losing talk left a second owner")
			}
		}
		if f.app.backgroundStarts() != 0 || f.transport.sent() != 0 {
			t.Fatal("admission test started an Agent or bypassed approval")
		}
	}
}

func TestTalkAdmissionExecuteConfigSnapshotDoesNotReenterQueuedWriter(t *testing.T) {
	f := newTalkEngineFixture(t, dingconfig.SendPolicyApproval)
	item := talkAdmissionHistory(t, f, StatusPendingReply)
	w := f.engine.workerFor(f.cfg.Subscriptions[0])
	f.engine.executionRegistryMu.Lock()
	var release sync.Once
	unlock := func() { release.Do(f.engine.executionRegistryMu.Unlock) }
	defer unlock()
	execDone, talkDone := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := f.engine.BeginExternalExecuteContext(context.Background(), item.ID, "合成有排队writer的执行", ExecutionStartOptions{Mode: ExecutionStartNew, Name: "synthetic-config-snapshot"})
		execDone <- err
	}()
	waitFor(t, time.Second, func() bool {
		if w.mu.TryLock() {
			w.mu.Unlock()
			return false
		}
		if f.engine.pollMu.TryLock() {
			f.engine.pollMu.Unlock()
			return false
		}
		return true
	}, "execution holds its read/worker admission while registry is gated")
	go func() { _, err := f.engine.StartTalk(context.Background(), f.startRequest()); talkDone <- err }()
	waitFor(t, time.Second, func() bool {
		if f.engine.pollMu.TryRLock() {
			f.engine.pollMu.RUnlock()
			return false
		}
		return true
	}, "talk writer is queued")
	unlock()
	select {
	case err := <-execDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("snapshot preparation recursively acquired a blocked config read lock")
	}
	select {
	case err := <-talkDone:
		requireTalkEngineError(t, err, "route_conflict")
	case <-time.After(3 * time.Second):
		t.Fatal("talk did not finish after execution admission")
	}
}
