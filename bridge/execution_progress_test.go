package bridge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func blockProgressWorker(t *testing.T, engine *Engine, sub dingconfig.SubscriptionConfig) {
	t.Helper()
	w := engine.workerFor(sub)
	w.mu.Lock()
	w.running["progress-test-blocker"] = true
	w.mu.Unlock()
	t.Cleanup(func() {
		w.mu.Lock()
		delete(w.running, "progress-test-blocker")
		w.waiting = nil
		w.mu.Unlock()
	})
}

func TestExecutionProgressSessionFallbackUsesActiveLease(t *testing.T) {
	for _, ephemeral := range []bool{false, true} {
		t.Run(fmt.Sprintf("ephemeral=%t", ephemeral), func(t *testing.T) {
			engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
			blockProgressWorker(t, engine, sub)
			start, err := engine.BeginExternalExecute(itemID, "synthetic task", ExecutionStartOptions{Ephemeral: ephemeral})
			if err != nil {
				t.Fatal(err)
			}
			request := ExternalExecuteProgressRequest{SessionID: start.SessionID, Kind: ExecutionProgressMilestone, Summary: "synthetic fact"}
			result, err := engine.RecordExternalExecuteProgress(request)
			if err != nil || result.Status != "accepted" {
				t.Fatalf("progress = %#v, %v", result, err)
			}
			event := engine.store.ItemSnapshot(itemID).ExecutionProgressStates[0].LastEvent
			if event.ItemID != itemID || event.ExecID != start.ExecID {
				t.Fatalf("wrong lease: %#v", event)
			}
			// Inject an invariant violation: a second live lease with the same
			// business ID. The resolver must refuse to choose the first map entry.
			engine.mu.Lock()
			copy := *engine.executionProcesses[start.ExecID]
			copy.ExecID, copy.watchdog = "duplicate-exec", nil
			engine.executionProcesses[copy.ExecID] = &copy
			engine.mu.Unlock()
			engine.store.MutateItem(itemID, func(item *InboxItem) { item.ActiveExecIDs = append(item.ActiveExecIDs, copy.ExecID) })
			if _, err := engine.RecordExternalExecuteProgress(request); err == nil {
				t.Fatal("ambiguous active leases accepted")
			}
			engine.store.MutateItem(itemID, func(item *InboxItem) { item.ActiveExecIDs = nil })
			if _, err := engine.RecordExternalExecuteProgress(request); err == nil {
				t.Fatal("finished lease accepted by session fallback")
			}
			request.ItemID = itemID
			if _, err := engine.RecordExternalExecuteProgress(request); err == nil {
				t.Fatal("partial identity fell back")
			}
		})
	}
}

func TestExecutionProgressAllocatesSequenceAndDeduplicatesExactRetry(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	blockProgressWorker(t, engine, sub)
	start, err := engine.BeginExternalExecute(itemID, "复现问题")
	if err != nil {
		t.Fatal(err)
	}
	request := ExternalExecuteProgressRequest{
		ItemID: itemID, ExecID: start.ExecID, SessionID: start.SessionID,
		Kind: ExecutionProgressMilestone, Summary: "已复现",
	}
	first, err := engine.RecordExternalExecuteProgress(request)
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := engine.RecordExternalExecuteProgress(request)
	if err != nil {
		t.Fatal(err)
	}
	request.Summary = "已定位到回调记账窗口"
	second, err := engine.RecordExternalExecuteProgress(request)
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != "accepted" || first.CurrentSequence != 1 || duplicate.Status != "duplicate" || duplicate.CurrentSequence != 1 || second.CurrentSequence != 2 {
		t.Fatalf("progress results first=%+v duplicate=%+v second=%+v", first, duplicate, second)
	}
	origin := engine.Store().ItemSnapshot(itemID)
	if len(origin.ExecutionProgressStates) != 1 || origin.ExecutionProgressStates[0].LastSequence != 2 {
		t.Fatalf("origin progress state = %+v", origin.ExecutionProgressStates)
	}
}

func TestExecutionProgressAllocatesSequenceAtomically(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	blockProgressWorker(t, engine, sub)
	start, err := engine.BeginExternalExecute(itemID, "并行收集进度")
	if err != nil {
		t.Fatal(err)
	}

	const count = 8
	sequences := make(chan int64, count)
	errors := make(chan error, count)
	var wg sync.WaitGroup
	for index := 0; index < count; index++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			result, recordErr := engine.RecordExternalExecuteProgress(ExternalExecuteProgressRequest{
				ItemID: itemID, ExecID: start.ExecID, SessionID: start.SessionID,
				Kind: ExecutionProgressMilestone, Summary: fmt.Sprintf("已完成阶段 %d", index),
			})
			if recordErr != nil {
				errors <- recordErr
				return
			}
			sequences <- result.CurrentSequence
		}(index)
	}
	wg.Wait()
	close(errors)
	close(sequences)
	for recordErr := range errors {
		t.Fatal(recordErr)
	}
	seen := make(map[int64]bool, count)
	for sequence := range sequences {
		seen[sequence] = true
	}
	for sequence := int64(1); sequence <= count; sequence++ {
		if !seen[sequence] {
			t.Fatalf("allocated sequences = %+v, missing %d", seen, sequence)
		}
	}
	origin := engine.Store().ItemSnapshot(itemID)
	if origin.ExecutionProgressStates[0].LastSequence != count {
		t.Fatalf("last sequence = %d, want %d", origin.ExecutionProgressStates[0].LastSequence, count)
	}
}

func TestExecutionProgressCreatesDurableRoundWithOriginSnapshot(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	blockProgressWorker(t, engine, sub)
	start, err := engine.BeginExternalExecute(itemID, "复现并定位问题")
	if err != nil {
		t.Fatal(err)
	}

	result, err := engine.RecordExternalExecuteProgress(ExternalExecuteProgressRequest{
		ItemID: itemID, ExecID: start.ExecID, SessionID: start.SessionID,
		Sequence: 1, Kind: ExecutionProgressMilestone, Summary: "已复现重复发送，并定位到回调记账窗口",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "accepted" || result.RoundID == "" {
		t.Fatalf("progress result = %+v", result)
	}
	round := engine.Store().ItemSnapshot(result.RoundID)
	if round == nil || len(round.ExecutionProgress) != 1 {
		t.Fatalf("progress round = %+v", round)
	}
	if got := round.ExecutionProgress[0]; got.ExecID != start.ExecID || got.Sequence != 1 || got.Kind != ExecutionProgressMilestone {
		t.Fatalf("progress event = %+v", got)
	}
	if len(round.AllMessages()) != 1 || round.DeliveredMsgCount != 1 {
		t.Fatalf("origin snapshot not carried: messages=%+v delivered=%d", round.AllMessages(), round.DeliveredMsgCount)
	}
	origin := engine.Store().ItemSnapshot(itemID)
	if len(origin.ExecutionProgressStates) != 1 || origin.ExecutionProgressStates[0].LastSequence != 1 {
		t.Fatalf("origin progress state = %+v", origin.ExecutionProgressStates)
	}
}

func TestExecutionProgressDeduplicatesAndRejectsOutOfOrderSequence(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	blockProgressWorker(t, engine, sub)
	start, err := engine.BeginExternalExecute(itemID, "复现问题")
	if err != nil {
		t.Fatal(err)
	}
	request := ExternalExecuteProgressRequest{
		ItemID: itemID, ExecID: start.ExecID, SessionID: start.SessionID,
		Sequence: 1, Kind: ExecutionProgressMilestone, Summary: "已复现",
	}
	first, err := engine.RecordExternalExecuteProgress(request)
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := engine.RecordExternalExecuteProgress(request)
	if err != nil {
		t.Fatal(err)
	}
	request.Summary = "同序号的不同内容"
	stale, err := engine.RecordExternalExecuteProgress(request)
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != "accepted" || duplicate.Status != "duplicate" || stale.Status != "stale" {
		t.Fatalf("statuses first=%+v duplicate=%+v stale=%+v", first, duplicate, stale)
	}
	if engine.Store().ItemSnapshot(first.RoundID) == nil {
		t.Fatal("accepted progress round disappeared")
	}
}

func TestExecutionProgressCoalescesQueuedMilestonesButNotInputRequired(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	blockProgressWorker(t, engine, sub)
	start, err := engine.BeginExternalExecute(itemID, "执行长任务")
	if err != nil {
		t.Fatal(err)
	}
	first, err := engine.RecordExternalExecuteProgress(ExternalExecuteProgressRequest{
		ItemID: itemID, ExecID: start.ExecID, SessionID: start.SessionID,
		Sequence: 1, Kind: ExecutionProgressMilestone, Summary: "已完成复现",
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := engine.RecordExternalExecuteProgress(ExternalExecuteProgressRequest{
		ItemID: itemID, ExecID: start.ExecID, SessionID: start.SessionID,
		Sequence: 2, Kind: ExecutionProgressMilestone, Summary: "已开始定位",
	})
	if err != nil {
		t.Fatal(err)
	}
	input, err := engine.RecordExternalExecuteProgress(ExternalExecuteProgressRequest{
		ItemID: itemID, ExecID: start.ExecID, SessionID: start.SessionID,
		Sequence: 3, Kind: ExecutionProgressInputRequired, Summary: "需要确认目标环境是预发还是正式",
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != "accepted" || second.Status != "coalesced" || input.Status != "accepted" || input.Control != "stop" {
		t.Fatalf("statuses first=%+v second=%+v input=%+v", first, second, input)
	}
	if oldRound := engine.Store().ItemSnapshot(first.RoundID); oldRound == nil || oldRound.Status != StatusSuperseded {
		t.Fatalf("coalesced milestone did not supersede old queued round: %+v", oldRound)
	}
	if second.RoundID == "" || engine.Store().ItemSnapshot(second.RoundID) == nil {
		t.Fatalf("coalesced milestone round = %+v", second)
	}
	if input.RoundID == "" || input.RoundID == first.RoundID {
		t.Fatalf("input round = %+v", input)
	}
	afterInput, err := engine.RecordExternalExecuteProgress(ExternalExecuteProgressRequest{
		ItemID: itemID, ExecID: start.ExecID, SessionID: start.SessionID,
		Sequence: 4, Kind: ExecutionProgressMilestone, Summary: "不应继续执行",
	})
	if err != nil {
		t.Fatal(err)
	}
	if afterInput.Status != "waiting_input" || afterInput.CurrentSequence != 3 || afterInput.Control != "stop" {
		t.Fatalf("progress after input_required = %+v", afterInput)
	}
}

func TestExecutionProgressCoalescesQueuedMilestoneAfterRateWindow(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	blockProgressWorker(t, engine, sub)
	start, err := engine.BeginExternalExecute(itemID, "执行长任务")
	if err != nil {
		t.Fatal(err)
	}
	first, err := engine.RecordExternalExecuteProgress(ExternalExecuteProgressRequest{
		ItemID: itemID, ExecID: start.ExecID, SessionID: start.SessionID,
		Sequence: 1, Kind: ExecutionProgressMilestone, Summary: "已完成复现",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Store().MutateItem(itemID, func(i *InboxItem) {
		index := executionProgressStateIndex(i.ExecutionProgressStates, start.ExecID)
		i.ExecutionProgressStates[index].LastVisible = time.Now().Add(-2 * executionProgressMinInterval)
	}); err != nil {
		t.Fatal(err)
	}

	second, err := engine.RecordExternalExecuteProgress(ExternalExecuteProgressRequest{
		ItemID: itemID, ExecID: start.ExecID, SessionID: start.SessionID,
		Sequence: 2, Kind: ExecutionProgressMilestone, Summary: "已完成根因定位",
	})
	if err != nil {
		t.Fatal(err)
	}
	if second.Status != "coalesced" || second.RoundID == "" || second.RoundID == first.RoundID {
		t.Fatalf("second milestone = %+v, want queued latest-wins coalescing", second)
	}
	if oldRound := engine.Store().ItemSnapshot(first.RoundID); oldRound == nil || oldRound.Status != StatusSuperseded {
		t.Fatalf("old queued milestone = %+v, want superseded", oldRound)
	}
}

func TestExecutionProgressUsesBridgeReceiveTime(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	blockProgressWorker(t, engine, sub)
	start, err := engine.BeginExternalExecute(itemID, "执行长任务")
	if err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	result, err := engine.RecordExternalExecuteProgress(ExternalExecuteProgressRequest{
		ItemID: itemID, ExecID: start.ExecID, SessionID: start.SessionID,
		Kind: ExecutionProgressMilestone, Summary: "已完成复现",
		OccurredAt: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	round := engine.Store().ItemSnapshot(result.RoundID)
	if round == nil || len(round.ExecutionProgress) != 1 {
		t.Fatalf("progress round = %+v", round)
	}
	got := round.ExecutionProgress[0].OccurredAt
	if got.Before(before) || got.After(after) {
		t.Fatalf("occurred_at = %s, want bridge receive time in [%s, %s]", got, before, after)
	}
}

func TestEphemeralExecutionRejectsInputRequired(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	blockProgressWorker(t, engine, sub)
	start, err := engine.BeginExternalExecute(itemID, "一次性检查", ExecutionStartOptions{
		Mode: ExecutionStartEphemeral, Ephemeral: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := engine.RecordExternalExecuteProgress(ExternalExecuteProgressRequest{
		ItemID: itemID, ExecID: start.ExecID, SessionID: start.SessionID,
		Kind: ExecutionProgressInputRequired, Summary: "请确认目标环境",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "unsupported" || result.Control != "stop" || result.RoundID != "" {
		t.Fatalf("ephemeral input_required = %+v", result)
	}
	origin := engine.Store().ItemSnapshot(itemID)
	if executionProgressStateIndex(origin.ExecutionProgressStates, start.ExecID) >= 0 {
		t.Fatalf("ephemeral input_required persisted progress state: %+v", origin.ExecutionProgressStates)
	}
}

func TestExecutionProgressThrottlesWhenVisibleMilestoneAlreadyProcessing(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	blockProgressWorker(t, engine, sub)
	start, err := engine.BeginExternalExecute(itemID, "执行长任务")
	if err != nil {
		t.Fatal(err)
	}
	first, err := engine.RecordExternalExecuteProgress(ExternalExecuteProgressRequest{
		ItemID: itemID, ExecID: start.ExecID, SessionID: start.SessionID,
		Sequence: 1, Kind: ExecutionProgressMilestone, Summary: "已完成复现",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Store().MutateItem(first.RoundID, func(i *InboxItem) { i.Status = StatusProcessing }); err != nil {
		t.Fatal(err)
	}
	second, err := engine.RecordExternalExecuteProgress(ExternalExecuteProgressRequest{
		ItemID: itemID, ExecID: start.ExecID, SessionID: start.SessionID,
		Sequence: 2, Kind: ExecutionProgressMilestone, Summary: "已开始定位",
	})
	if err != nil {
		t.Fatal(err)
	}
	if second.Status != "throttled" || second.RoundID != "" {
		t.Fatalf("second milestone = %+v", second)
	}
}

func TestExecutionCompletionFencesQueuedMilestone(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	blockProgressWorker(t, engine, sub)
	start, err := engine.BeginExternalExecute(itemID, "执行长任务")
	if err != nil {
		t.Fatal(err)
	}
	progress, err := engine.RecordExternalExecuteProgress(ExternalExecuteProgressRequest{
		ItemID: itemID, ExecID: start.ExecID, SessionID: start.SessionID,
		Sequence: 1, Kind: ExecutionProgressMilestone, Summary: "已完成复现",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "最终完成", "", ExternalExecuteCompleteOptions{
		Workspace: start.Workspace, SessionID: start.SessionID, Name: start.Name, AgentWorkDir: start.AgentWorkDir,
	}); err != nil {
		t.Fatal(err)
	}
	round := engine.Store().ItemSnapshot(progress.RoundID)
	if round == nil || round.Status != StatusSuperseded {
		t.Fatalf("milestone round after terminal = %+v", round)
	}
	resultRound := engine.Store().ItemSnapshot(executionResultRoundID(sub.ID, start.ExecID))
	if resultRound == nil || len(resultRound.ExecResults) != 1 || resultRound.ExecResults[0].Result != "最终完成" {
		t.Fatalf("result round = %+v", resultRound)
	}
}

func TestInputRequiredPausesAndResumesSameExecutionSession(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	blockProgressWorker(t, engine, sub)
	start, err := engine.BeginExternalExecute(itemID, "部署变更")
	if err != nil {
		t.Fatal(err)
	}
	progress, err := engine.RecordExternalExecuteProgress(ExternalExecuteProgressRequest{
		ItemID: itemID, ExecID: start.ExecID, SessionID: start.SessionID,
		Sequence: 1, Kind: ExecutionProgressInputRequired, Summary: "请确认部署预发还是正式",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "已等待输入", "", ExternalExecuteCompleteOptions{
		Workspace: start.Workspace, SessionID: start.SessionID, Name: start.Name, AgentWorkDir: start.AgentWorkDir,
		AgentSessionID: "agent-session-1", PromptDeliveryContract: start.PromptDeliveryContract,
	}); err != nil {
		t.Fatal(err)
	}
	record, err := engine.ExecutionSessionStatus(start.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if record.Status != "waiting_input" || !strings.Contains(record.LastResultSummary, "预发还是正式") {
		t.Fatalf("paused session = %+v", record)
	}
	inputRound := engine.Store().ItemSnapshot(progress.RoundID)
	if inputRound == nil || inputRound.Status == StatusSuperseded {
		t.Fatalf("input round must remain actionable: %+v", inputRound)
	}
	origin := engine.Store().ItemSnapshot(itemID)
	if activeExecutionContains(origin.ActiveExecIDs, start.ExecID) {
		t.Fatalf("paused exec remains active: %+v", origin.ActiveExecIDs)
	}
	resumeItem := *origin
	resumeItem.ID = itemID + "-resume"
	resumeItem.Status = StatusQueued
	resumeItem.AsyncExec = false
	resumeItem.ActiveExecIDs = nil
	resumeItem.ExecutionProgressStates = nil
	resumeItem.CreatedAt = time.Now()
	resumeItem.UpdatedAt = resumeItem.CreatedAt
	if inserted, err := engine.Store().InsertItem(&resumeItem); err != nil || !inserted {
		t.Fatalf("insert resume item: inserted=%v err=%v", inserted, err)
	}
	resumed, err := engine.BeginExternalExecute(resumeItem.ID, "用户确认：部署预发；继续原任务", ExecutionStartOptions{
		Mode: ExecutionStartExisting, SessionID: start.SessionID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resumed.SessionID != start.SessionID || resumed.ResumeID != "agent-session-1" || resumed.ExecID == start.ExecID {
		t.Fatalf("resumed start = %+v", resumed)
	}
	inputRound = engine.Store().ItemSnapshot(progress.RoundID)
	if inputRound == nil || inputRound.Status != StatusSuperseded || engine.executionProgressRoundCurrent(inputRound) {
		t.Fatalf("resumed session left stale input round actionable: %+v", inputRound)
	}
	origin = engine.Store().ItemSnapshot(itemID)
	index := executionProgressStateIndex(origin.ExecutionProgressStates, start.ExecID)
	if index < 0 || origin.ExecutionProgressStates[index].WaitingInput {
		t.Fatalf("resumed session left waiting state: %+v", origin.ExecutionProgressStates)
	}
}

func TestRecoverStaleInputRequiredKeepsSessionWaitingAndProgressRound(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	blockProgressWorker(t, engine, sub)
	start, err := engine.BeginExternalExecute(itemID, "部署变更")
	if err != nil {
		t.Fatal(err)
	}
	progress, err := engine.RecordExternalExecuteProgress(ExternalExecuteProgressRequest{
		ItemID: itemID, ExecID: start.ExecID, SessionID: start.SessionID,
		Sequence: 1, Kind: ExecutionProgressInputRequired, Summary: "请确认部署环境",
	})
	if err != nil {
		t.Fatal(err)
	}

	restarted := NewEngine(engine.cfg, engine.store)
	if recovered := restarted.RecoverStaleRounds(t.Context()); recovered == 0 {
		t.Fatal("expected stale execution/progress recovery")
	}
	origin := restarted.Store().ItemSnapshot(itemID)
	if origin.AsyncExec || activeExecutionContains(origin.ActiveExecIDs, start.ExecID) {
		t.Fatalf("recovered origin still active: %+v", origin.ActiveExecIDs)
	}
	round := restarted.Store().ItemSnapshot(progress.RoundID)
	if round == nil || round.Status != StatusQueued || !restarted.executionProgressRoundCurrent(round) {
		t.Fatalf("recovered input round = %+v", round)
	}
	record, err := restarted.ExecutionSessionStatus(start.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if record.Status != "waiting_input" {
		t.Fatalf("recovered session status = %q", record.Status)
	}
	if got := countExecutionResults(restarted, start.ExecID); got != 0 {
		t.Fatalf("input-required recovery created %d failure result rounds", got)
	}
	restarted.mu.Lock()
	_, queued := restarted.recoveredExecutionProgress[progress.RoundID]
	restarted.mu.Unlock()
	if !queued {
		t.Fatalf("progress round %q not queued for activation", progress.RoundID)
	}
}

func TestExecutionProgressPromptExplainsProxyOnlyHandling(t *testing.T) {
	sub := dingconfig.SubscriptionConfig{ID: "sub", Name: "群"}
	item := &InboxItem{
		ID: "progress-round", Revision: 1,
		ExecutionProgress: []ExecutionProgressEvent{{
			ExecID: "exec-1", ItemID: "origin", SessionID: "session-1", Sequence: 2,
			Kind: ExecutionProgressInputRequired, Summary: "请确认目标环境",
		}},
	}
	prompt := buildIncomingUserMessage(sub, item)
	turnInput := mustParseProxyTurnInputForTest(t, prompt)
	if len(turnInput.ExecutionEvents.Events) != 1 || turnInput.ExecutionEvents.Events[0].Kind != "input_required" || turnInput.ExecutionEvents.Events[0].Content != "请确认目标环境" {
		t.Fatalf("execution progress projection = %#v", turnInput.ExecutionEvents.Events)
	}
	for _, want := range []string{
		"input_required",
		"准确询问缺少的信息",
		"不要猜测",
		"不要新建 session",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestStaleExecutionProgressPlanIsSupersededBeforeCommit(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAlways)
	blockProgressWorker(t, engine, sub)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	start, err := engine.BeginExternalExecute(itemID, "核验发布状态", ExecutionStartOptions{
		ExpectedRevision: engine.Store().ItemSnapshot(itemID).CurrentRevision(),
	})
	if err != nil {
		t.Fatal(err)
	}
	progress, err := engine.RecordExternalExecuteProgress(ExternalExecuteProgressRequest{
		ItemID: itemID, ExecID: start.ExecID, SessionID: start.SessionID,
		Kind: ExecutionProgressMilestone, Summary: "已完成本地核验",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Ignore(itemID); err != nil {
		t.Fatal(err)
	}

	round := engine.Store().ItemSnapshot(progress.RoundID)
	result, err := engine.SubmitActionPlan(context.Background(), round.ID, ActionPlanRequest{
		Revision: round.CurrentRevision(),
		Actions: []ActionRequest{{
			Ref: "reply", Type: ActionTypeReply,
			AnchorMessageID:         "m-a",
			MentionSenderMessageIDs: []string{"m-a"},
			Content:                 "本地核验已经完成。",
		}},
	}, ActionPlanAuthorization{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "already_superseded" {
		t.Fatalf("SubmitActionPlan() status = %q, want already_superseded", result.Status)
	}
	round = engine.Store().ItemSnapshot(progress.RoundID)
	if round.Status != StatusSuperseded || round.ActionPlan != nil || round.ReplyDraft != "" {
		t.Fatalf("stale progress round = %#v", round)
	}
	if data, readErr := os.ReadFile(callsPath); readErr == nil && strings.Contains(string(data), "chat message send") {
		t.Fatalf("stale progress plan reached DWS:\n%s", data)
	}
}
