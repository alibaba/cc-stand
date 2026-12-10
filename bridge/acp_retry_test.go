package bridge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/acpsession"
	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func prompt500() error {
	return &acpsession.RequestError{Method: "session/prompt", Code: 500, Kind: "internal"}
}

type retryRestoreAgent struct {
	*stubAgent
	offline      atomic.Bool
	restoreError error
	closeError   error
	wrongID      bool
}
type retryRestoreSession struct {
	*stubSession
	owner *retryRestoreAgent
	first bool
}

func (s *retryRestoreSession) Alive() bool {
	return s.stubSession.Alive() && !(s.first && s.owner.offline.Load())
}
func (s *retryRestoreSession) Close() error {
	err := s.stubSession.Close()
	if s.first && s.owner.closeError != nil {
		return s.owner.closeError
	}
	return err
}
func (s *retryRestoreSession) CurrentSessionID() string {
	if !s.first && s.owner.wrongID {
		return "wrong-session"
	}
	return s.stubSession.CurrentSessionID()
}
func (a *retryRestoreAgent) StartSession(ctx context.Context, sid string) (agentruntime.AgentSession, error) {
	s, err := a.stubAgent.StartSession(ctx, sid)
	if err != nil {
		return nil, err
	}
	first := len(a.startedSessionIDs()) == 1
	if !first && a.restoreError != nil {
		_ = s.Close()
		return nil, a.restoreError
	}
	return &retryRestoreSession{stubSession: s.(*stubSession), owner: a, first: first}, nil
}

func TestACPPrompt500RestoresOnlyOriginalSession(t *testing.T) {
	for _, kind := range []string{"restore", "restore missing", "wrong ID", "close failed"} {
		t.Run(kind, func(t *testing.T) {
			agent := &retryRestoreAgent{stubAgent: &stubAgent{}}
			agent.behaviors = []stubBehavior{{afterEvents: func() { agent.offline.Store(true) }, terminalError: prompt500()}, {respond: func(string) string { return "continued" }}}
			if kind == "restore missing" {
				agent.restoreError = errors.New("thread/resume failed: synthetic-private")
			}
			if kind == "wrong ID" {
				agent.wrongID = true
			}
			if kind == "close failed" {
				agent.closeError = errors.New("synthetic-private-close")
			}
			engine, sub := newRoundTestEngine(t, agent)
			item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "ORIGINAL_TASK")}, nil)
			if err := engine.store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
			err := engine.ProcessRound(t.Context(), sub, item.ID)
			if (err == nil) != (kind == "restore") {
				t.Fatalf("err=%v", err)
			}
			if err != nil && strings.Contains(err.Error(), "synthetic-private") {
				t.Fatal("raw restore diagnostics leaked")
			}
			ids := agent.startedSessionIDs()
			wantStarts, wantPrompts := 2, 1
			if kind == "close failed" {
				wantStarts = 1
			}
			if kind == "restore" {
				wantPrompts = 2
			}
			if len(ids) != wantStarts || agent.promptCount() != wantPrompts || len(ids) > 1 && ids[1] != "stub-session" {
				t.Fatalf("starts=%v prompts=%d", ids, agent.promptCount())
			}
			got := engine.store.ItemSnapshot(item.ID)
			if got.ACPPromptRecoveryCount != 1 || got.DeliveredMsgCount != 1 {
				t.Fatalf("quota=%d delivered=%d", got.ACPPromptRecoveryCount, got.DeliveredMsgCount)
			}
		})
	}
}

func TestACPPromptRecoveryRespectsBusinessDecisionsAndUnknown(t *testing.T) {
	for _, status := range []InboxStatus{StatusDraft, StatusSent, StatusIgnored, StatusProcessing} {
		t.Run(string(status), func(t *testing.T) {
			agent := &stubAgent{}
			engine, sub := newRoundTestEngine(t, agent)
			item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "task")}, nil)
			if err := engine.store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
			agent.behaviors = []stubBehavior{{respond: func(string) string {
				_, err := engine.store.MutateItem(item.ID, func(i *InboxItem) {
					i.Status = status
					i.ReplyDraft = "existing approval draft"
					i.ActionPlan = &ActionPlan{PlanID: "plan-existing"}
					i.ActionAttempts = []ActionAttempt{{PlanID: "plan-existing", ActionID: "action-existing", Status: ActionDeliverySent}}
					if status == StatusProcessing {
						i.ActionAttempts[0].Status = ActionDeliveryUnknown
						i.ActionAttempts[0].DeliveryUncertain = true
					}
				})
				if err != nil {
					t.Error(err)
				}
				return ""
			}, terminalError: prompt500()}}
			err := engine.ProcessRound(t.Context(), sub, item.ID)
			got := engine.store.ItemSnapshot(item.ID)
			if agent.promptCount() != 1 || got.ACPPromptRecoveryCount != 0 || got.ActionPlan.PlanID != "plan-existing" || len(got.ActionAttempts) != 1 {
				t.Fatal("business decision was replayed/replaced")
			}
			if status == StatusProcessing {
				if err == nil || !strings.Contains(err.Error(), implicitTurnDeliveryUnknownFailure) || got.ActionAttempts[0].Status != ActionDeliveryUnknown {
					t.Fatalf("unknown fence = %v", err)
				}
			} else if err != nil || got.Status != status {
				t.Fatalf("decision lost: status=%s err=%v", got.Status, err)
			}
		})
	}
}

func TestACPPromptRecoveryQuotaSurvivesReentryAndPersistence(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{terminalError: promptInternalError()}, {terminalError: prompt500()}, {respond: func(string) string { return "continued" }}}}
	engine, sub := newRoundTestEngine(t, agent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "task")}, nil)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	if err := engine.ProcessRound(t.Context(), sub, item.ID); err != nil {
		t.Fatal(err)
	}
	agent.mu.Lock()
	agent.behaviors = []stubBehavior{{terminalError: prompt500()}}
	agent.mu.Unlock()
	if _, err := engine.runAgentTurn(t.Context(), sub, item.ID, "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test", "new input"), nil); err == nil {
		t.Fatal("Round quota was reset")
	}
	if agent.promptCount() != 4 {
		t.Fatalf("prompt count=%d", agent.promptCount())
	}
	if err := engine.store.Close(); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewStore(engine.store.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	engine.store = reloaded
	if reloaded.ItemSnapshot(item.ID).ACPPromptRecoveryCount != 2 {
		t.Fatal("quota was not durable")
	}
}

type progressTestAgent struct {
	*stubAgent
	started         chan struct{}
	release         chan struct{}
	startupProgress []agentruntime.SessionStartupProgress
}
type progressTestSession struct {
	*stubSession
	owner *progressTestAgent
}

func (a *progressTestAgent) StartSession(ctx context.Context, id string) (agentruntime.AgentSession, error) {
	s, err := a.stubAgent.StartSession(ctx, id)
	if err != nil {
		return nil, err
	}
	return &progressTestSession{stubSession: s.(*stubSession), owner: a}, nil
}
func (s *progressTestSession) SendWithProgress(ctx context.Context, prompt string, images []agentruntime.ImageAttachment, files []agentruntime.FileAttachment, progress func(agentruntime.SessionStartupProgress)) error {
	// A live session reports startup only for the first send.
	select {
	case <-s.owner.started:
		return s.stubSession.Send(prompt, images, files)
	default:
	}
	events := s.owner.startupProgress
	if len(events) == 0 {
		events = []agentruntime.SessionStartupProgress{{Phase: "initialize", Reason: "internal", Attempt: 2, MaxAttempts: 2}}
	}
	for _, event := range events {
		progress(event)
	}
	close(s.owner.started)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.owner.release:
	}
	return s.stubSession.Send(prompt, images, files)
}

func TestACPStartupProgressVisibleBeforeSendReturnsAndDoesNotBecomeOutput(t *testing.T) {
	agent := &progressTestAgent{stubAgent: &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "model result" }}}}, started: make(chan struct{}), release: make(chan struct{})}
	engine, sub := newRoundTestEngine(t, agent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "task")}, nil)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- engine.ProcessRound(t.Context(), sub, item.ID) }()
	select {
	case <-agent.started:
	case <-time.After(5 * time.Second):
		t.Fatal("startup did not begin")
	}
	got := engine.store.ItemSnapshot(item.ID)
	if len(got.Events) != 1 || got.Events[0].Control != controlACPInitialize || got.Events[0].Error != "" || got.ReplyDraft != "" {
		t.Fatalf("live progress=%#v", got.Events)
	}
	select {
	case err := <-done:
		t.Fatalf("Send already returned: %v", err)
	default:
	}
	close(agent.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got = engine.store.ItemSnapshot(item.ID)
	if got.ReplyDraft != "model result" || currentProxyRoundToolFailure(got) != "" {
		t.Fatal("harness progress polluted model result/failure stats")
	}
}

func TestACPStartupInterruptedDoesNotOverwriteDurableMarkerOrCursor(t *testing.T) {
	agent := &progressTestAgent{stubAgent: &stubAgent{}, started: make(chan struct{}), release: make(chan struct{})}
	engine, sub := newRoundTestEngine(t, agent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "task")}, nil)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- engine.ProcessRound(t.Context(), sub, item.ID) }()
	select {
	case <-agent.started:
	case <-time.After(5 * time.Second):
		t.Fatal("startup not entered")
	}
	if err := engine.InterruptItem(item.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("startup cancellation blocked")
	}
	got := engine.store.ItemSnapshot(item.ID)
	if !got.UserInterrupted || got.Status != StatusDraft || got.DeliveredMsgCount != 0 || agent.promptCount() != 0 {
		t.Fatal("startup cancellation lost marker or delivered original input")
	}
}

func TestACPGuardianStartupProgressUsesActualAttempts(t *testing.T) {
	for _, failures := range []int{0, 2} {
		t.Run(fmt.Sprintf("prompt_failures_%d", failures), func(t *testing.T) {
			var behaviors []stubBehavior
			for range failures {
				behaviors = append(behaviors, stubBehavior{terminalError: promptInternalError()})
			}
			behaviors = append(behaviors, stubBehavior{respond: func(string) string { return "model result" }})
			agent := &progressTestAgent{
				stubAgent: &stubAgent{behaviors: behaviors},
				started:   make(chan struct{}), release: make(chan struct{}),
				startupProgress: []agentruntime.SessionStartupProgress{
					{Phase: "process_start", Reason: "timeout", Attempt: 2, MaxAttempts: 3},
					{Phase: "process_start", Reason: "closed", Attempt: 3, MaxAttempts: 3},
				},
			}
			close(agent.release)
			engine, sub := newRoundTestEngine(t, agent)
			item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "task")}, nil)
			if err := engine.store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
			if err := engine.ProcessRound(t.Context(), sub, item.ID); err != nil {
				t.Fatal(err)
			}
			got := engine.store.ItemSnapshot(item.ID)
			var progress, promptProgress []EventRecord
			for _, event := range got.Events {
				if event.Control == controlACPInitialize || event.Control == controlACPFinished {
					progress = append(progress, event)
				}
				if event.Control == controlACPPrompt {
					promptProgress = append(promptProgress, event)
				}
			}
			wantControls := 3
			if failures > 0 {
				wantControls++
			}
			if len(progress) != wantControls || !strings.Contains(progress[0].Content, "（2/3）") || !strings.Contains(progress[1].Content, "（3/3）") || !strings.Contains(progress[2].Content, "启动重试成功（3/3）") {
				t.Fatalf("progress=%#v", progress)
			}
			if len(promptProgress) != failures {
				t.Fatalf("prompt progress=%#v", promptProgress)
			}
			for index, event := range promptProgress {
				if !strings.Contains(event.Content, fmt.Sprintf("（%d/3）", index+2)) {
					t.Fatalf("prompt attempt lost: %#v", event)
				}
			}
			if got.ReplyDraft != "model result" || currentProxyRoundToolFailure(got) != "" || agent.promptCount() != failures+1 || got.ACPPromptRecoveryCount != failures || got.DeliveredMsgCount != 1 || len(agent.startedSessionIDs()) != 1 {
				t.Fatal("startup and prompt recovery budgets/cursor/session interfered")
			}
		})
	}
}

func TestACPRecoveryAndProgressAreFencedByEpochAndInterrupt(t *testing.T) {
	for _, fence := range []string{"context", "interrupted", "superseded", "epoch", "stale"} {
		t.Run(fence, func(t *testing.T) {
			engine, sub := newRoundTestEngine(t, &stubAgent{})
			item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "task")}, nil)
			item.Status = StatusProcessing
			if err := engine.store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
			rt, _, err := engine.runtimeFor(sub, "proxy")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := rt.beginTurn(t.Context(), item.ID)
			defer rt.endTurn(cancel)
			epoch := rt.turnEpoch
			switch fence {
			case "context":
				cancel()
			case "interrupted":
				_, err = engine.store.MutateItem(item.ID, func(i *InboxItem) { i.UserInterrupted = true })
			case "superseded":
				_, err = engine.store.MutateItem(item.ID, func(i *InboxItem) { i.Status = StatusSuperseded })
			case "epoch":
				rt.turnMu.Lock()
				rt.turnEpoch++
				rt.turnItemID = "replacement"
				rt.turnMu.Unlock()
			case "stale":
				rt.turnMu.Lock()
				rt.staleInterruptItemID = item.ID
				rt.staleInterruptEpoch = epoch
				rt.turnMu.Unlock()
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := engine.claimACPPromptRecovery(ctx, rt, item.ID, "proxy", epoch, 500, 0); !errors.Is(err, errTurnInterrupted) {
				t.Fatalf("claim=%v", err)
			}
			if err := engine.appendACPProgress(ctx, rt, item.ID, "proxy", epoch, controlACPInitialize, "late", false); !errors.Is(err, errTurnInterrupted) {
				t.Fatalf("late progress=%v", err)
			}
			if got := engine.store.ItemSnapshot(item.ID); got.ACPPromptRecoveryCount != 0 || len(got.Events) != 0 {
				t.Fatal("late callback reached another turn")
			}
		})
	}
}

func TestACPPrompt500ContinuesSameRoundAndSession(t *testing.T) {
	for _, status := range []string{"completed", "failed"} {
		t.Run(status, func(t *testing.T) {
			agent := &stubAgent{behaviors: []stubBehavior{
				{events: []agentruntime.Event{{Type: agentruntime.EventToolResult, ToolCallID: "existing", ToolName: "todo list", ToolStatus: status, ToolResult: "existing result"}}, terminalError: prompt500()},
				{respond: func(prompt string) string {
					if !strings.Contains(prompt, "不重复") || strings.Contains(prompt, "ORIGINAL_TASK") {
						t.Error("recovery replayed original input or lost continuation instruction")
					}
					return "剩余工作已完成"
				}},
			}}
			engine, sub := newRoundTestEngine(t, agent)
			item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "ORIGINAL_TASK")}, nil)
			if err := engine.store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
			if err := engine.ProcessRound(t.Context(), sub, item.ID); err != nil {
				t.Fatal(err)
			}
			got := engine.store.ItemSnapshot(item.ID)
			if agent.promptCount() != 2 || len(agent.startedSessionIDs()) != 1 {
				t.Fatalf("prompts=%d starts=%v", agent.promptCount(), agent.startedSessionIDs())
			}
			if got.DeliveredMsgCount != 1 || got.ReplyDraft != "剩余工作已完成" || engine.store.Session(sessionKey(sub.ID, "proxy")) != "stub-session" {
				t.Fatalf("round continuity: delivered=%d draft=%q", got.DeliveredMsgCount, got.ReplyDraft)
			}
		})
	}
}

func TestACPPrompt500StopsAfterThirdFailure(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{terminalError: prompt500()}}}
	engine, sub := newRoundTestEngine(t, agent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "task")}, nil)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	err := engine.ProcessRound(t.Context(), sub, item.ID)
	if err == nil || agent.promptCount() != 3 || !strings.Contains(err.Error(), "3/3") {
		t.Fatalf("prompts=%d error=%v", agent.promptCount(), err)
	}
	if !strings.Contains(err.Error(), "ACP code 500") {
		t.Fatalf("last reason lost: %v", err)
	}
}

func TestACPPromptRecoveryPreservesDraftSubmittedBeforeSecond500(t *testing.T) {
	agent := &stubAgent{}
	engine, sub := newRoundTestEngine(t, agent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "task")}, nil)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	agent.behaviors = []stubBehavior{{terminalError: prompt500()}, {respond: func(string) string {
		_, err := engine.store.MutateItem(item.ID, func(i *InboxItem) { i.Status = StatusDraft; i.ReplyDraft = "approved flow draft" })
		if err != nil {
			t.Error(err)
		}
		return ""
	}, terminalError: prompt500()}}
	if err := engine.ProcessRound(t.Context(), sub, item.ID); err != nil {
		t.Fatal(err)
	}
	got := engine.store.ItemSnapshot(item.ID)
	if got.Status != StatusDraft || got.ReplyDraft != "approved flow draft" || agent.promptCount() != 2 || got.ACPPromptRecoveryCount != 1 {
		t.Fatal("second 500 overwrote durable draft")
	}
}

func TestACPPromptOtherErrorsDoNotTriggerRecovery(t *testing.T) {
	for _, err := range []error{errors.New("[Error] 500"), &acpsession.RequestError{Method: "session/new", Code: 500}, &acpsession.RequestError{Method: "session/prompt", Code: -32603, Kind: "disconnected"}} {
		agent := &stubAgent{behaviors: []stubBehavior{{terminalError: err}}}
		engine, sub := newRoundTestEngine(t, agent)
		item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "task")}, nil)
		if err := engine.store.UpsertItem(item); err != nil {
			t.Fatal(err)
		}
		if err := engine.ProcessRound(context.Background(), sub, item.ID); err == nil || agent.promptCount() != 1 {
			t.Fatalf("prompts=%d err=%v", agent.promptCount(), err)
		}
	}
}

func TestACPPrompt500CannotCycleIntoToolFailureRecovery(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{
		{terminalError: prompt500()},
		{events: []agentruntime.Event{{Type: agentruntime.EventToolResult, ToolStatus: "failed", ToolName: "read", ToolResult: "synthetic failure"}}},
	}}
	engine, sub := newRoundTestEngine(t, agent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "task")}, nil)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	if err := engine.ProcessRound(t.Context(), sub, item.ID); err == nil || agent.promptCount() != 2 {
		t.Fatalf("prompts=%d error=%v", agent.promptCount(), err)
	}
}

func TestACPPrompt500AfterCanceledOrReplacedTurnDoesNotRecover(t *testing.T) {
	for _, fence := range []string{"cancel", "interrupt", "superseded"} {
		t.Run(fence, func(t *testing.T) {
			agent := &stubAgent{}
			engine, sub := newRoundTestEngine(t, agent)
			item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "task")}, nil)
			if err := engine.store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			agent.behaviors = []stubBehavior{{afterEvents: func() {
				if fence == "cancel" {
					cancel()
					return
				}
				_, err := engine.store.MutateItem(item.ID, func(i *InboxItem) {
					if fence == "interrupt" {
						i.UserInterrupted = true
					} else {
						i.Status = StatusSuperseded
					}
				})
				if err != nil {
					t.Error(err)
				}
			}, terminalError: prompt500()}}
			_ = engine.ProcessRound(ctx, sub, item.ID)
			if agent.promptCount() != 1 || engine.store.ItemSnapshot(item.ID).ACPPromptRecoveryCount != 0 {
				t.Fatal("late 500 started a continuation")
			}
		})
	}
}

func TestACPPrompt500RecoveryPersistenceFailureStops(t *testing.T) {
	agent := &stubAgent{}
	engine, sub := newRoundTestEngine(t, agent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "task")}, nil)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	agent.behaviors = []stubBehavior{{afterEvents: func() { engine.store.SetFaultPersist(func() error { return errors.New("synthetic persist failure") }) }, terminalError: prompt500()}}
	defer engine.store.SetFaultPersist(nil)
	if err := engine.ProcessRound(t.Context(), sub, item.ID); err == nil {
		t.Fatal("persist failure hidden")
	}
	if agent.promptCount() != 1 {
		t.Fatal("retry occurred without durable quota")
	}
}

func TestACPPromptRecoveryKeepsActionPlanIdempotencyAndApproval(t *testing.T) {
	for _, policy := range []string{dingconfig.SendPolicyAuto, dingconfig.SendPolicyApproval} {
		t.Run(policy, func(t *testing.T) {
			agent := &stubAgent{}
			engine, sub := newRoundTestEngine(t, agent)
			sub.SendPolicy = policy
			engine.cfg.Subscriptions[0].SendPolicy = policy
			calls := filepath.Join(t.TempDir(), "dws-calls.log")
			engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, calls), "discover_profiles": false})
			item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "task")}, nil)
			if err := engine.store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
			errs := make(chan error, 2)
			var request ActionPlanRequest
			respond := func(string) string {
				if request.Actions == nil {
					turn, err := engine.ResolveProxyTurnContext(sub.ID)
					if err != nil {
						errs <- err
						return ""
					}
					request = ActionPlanRequest{Revision: turn.Revision, ContinueTurn: policy == dingconfig.SendPolicyAuto, Actions: []ActionRequest{{Ref: "progress", Type: ActionTypeReply, Content: "合成进度：第一步已完成"}}}
				}
				_, err := engine.SubmitActionPlan(t.Context(), item.ID, request, ActionPlanAuthorization{})
				errs <- err
				return ""
			}
			agent.behaviors = []stubBehavior{{respond: respond, terminalError: prompt500()}, {respond: respond}}
			if err := engine.ProcessRound(t.Context(), sub, item.ID); err != nil {
				t.Fatal(err)
			}
			close(errs)
			for err := range errs {
				if err != nil {
					t.Fatal(err)
				}
			}
			got := engine.store.ItemSnapshot(item.ID)
			if len(got.ActionAttempts) != 1 || got.ActionPlan == nil {
				t.Fatal("recovery duplicated persisted actions")
			}
			data, _ := os.ReadFile(calls)
			if policy == dingconfig.SendPolicyAuto {
				if agent.promptCount() != 2 || got.ACPPromptRecoveryCount != 1 || strings.Count(string(data), "chat message send") != 1 || got.ActionAttempts[0].Status != ActionDeliverySent {
					t.Fatal("same plan was not replayed idempotently")
				}
			} else if agent.promptCount() != 1 || got.Status != StatusDraft || got.ACPPromptRecoveryCount != 0 || strings.Contains(string(data), "chat message send") {
				t.Fatal("approval decision was repeated or bypassed")
			}
		})
	}
}

type failedInitializeSession struct {
	agentruntime.AgentSession
	firstKind string
	failure   error
}

func (s failedInitializeSession) SendWithProgress(_ context.Context, _ string, _ []agentruntime.ImageAttachment, _ []agentruntime.FileAttachment, progress func(agentruntime.SessionStartupProgress)) error {
	progress(agentruntime.SessionStartupProgress{Phase: "initialize", Reason: s.firstKind, Attempt: 2, MaxAttempts: 2})
	return s.failure
}

func TestACPStartupUsesActualProviderAndLastSafeReason(t *testing.T) {
	for _, tc := range []struct{ provider, name, first, last, label string }{
		{"qoder", "Qoder", "timeout", "internal", "遇到内部错误"},
		{"deepseek", "DeepSeek Harness", "timeout", "internal", "遇到内部错误"},
		{"hermes", "Hermes", "internal", "rejected", "请求被拒绝"},
		{"opencode", "OpenCode", "internal", "disconnected", "连接中断"},
		{"openclaw", "OpenClaw", "disconnected", "timeout", "超时"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			engine, sub := newRoundTestEngine(t, &stubAgent{})
			item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "task")}, nil)
			item.Status = StatusProcessing
			if err := engine.store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
			rt := &agentRuntime{agentType: tc.provider}
			ctx, cancel := rt.beginTurn(t.Context(), item.ID)
			defer rt.endTurn(cancel)
			last := &acpsession.RequestError{Method: "initialize", Code: -32603, Kind: tc.last, Attempts: 2}
			session := failedInitializeSession{firstKind: tc.first, failure: fmt.Errorf("初始化失败（已尝试 2/2 次）：%w", last)}
			err := engine.sendWithACPProgress(ctx, rt, session, item.ID, "proxy", "test", nil, rt.turnEpoch)
			if err == nil || !strings.Contains(err.Error(), tc.name+" 初始化"+tc.label) || !strings.Contains(err.Error(), "2/2") {
				t.Fatalf("final error=%v", err)
			}
			got := engine.store.ItemSnapshot(item.ID)
			if len(got.Events) != 1 || !strings.Contains(got.Events[0].Content, tc.name+" 初始化"+acpReason(tc.first)) || got.Events[0].Control != controlACPInitialize {
				t.Fatal("startup progress lost provider/classification")
			}
		})
	}
}

func TestACPModelTextAndOrdinaryTool500DoNotTriggerRecovery(t *testing.T) {
	exit := 500
	text := "诊断中包含 500 和 [Error]，这些是业务日志，不是协议失败。"
	agent := &stubAgent{behaviors: []stubBehavior{{events: []agentruntime.Event{{Type: agentruntime.EventToolResult, ToolName: "synthetic", ToolStatus: "failed", ToolExitCode: &exit}}, respond: func(string) string { return text }}}}
	engine, sub := newRoundTestEngine(t, agent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "task")}, nil)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	if err := engine.ProcessRound(t.Context(), sub, item.ID); err != nil {
		t.Fatal(err)
	}
	if got := engine.store.ItemSnapshot(item.ID); got.ReplyDraft != text || got.ACPPromptRecoveryCount != 0 || agent.promptCount() != 1 {
		t.Fatal("ordinary output/tool exit code was treated as a prompt response")
	}
}

func TestACPStartupProgressValidatesMixedPhases(t *testing.T) {
	for _, tc := range []struct {
		name     string
		progress []agentruntime.SessionStartupProgress
		want     []string
	}{
		{"guardian exhausted then direct", []agentruntime.SessionStartupProgress{
			{Phase: "process_start", Reason: "timeout", Attempt: 2, MaxAttempts: 3},
			{Phase: "process_start", Reason: "timeout", Attempt: 3, MaxAttempts: 3},
			{Phase: "process_fallback", Reason: "timeout", Attempt: 4, MaxAttempts: 4},
		}, []string{"启动超时，正在重试（2/3）", "启动超时，正在重试（3/3）", "启动监管不可用，正在直接启动 Agent（4/4）", "已直接启动，当前没有独立进程监管（4/4）"}},
		{"registry unavailable then direct", []agentruntime.SessionStartupProgress{
			{Phase: "process_fallback", Reason: "system", Attempt: 2, MaxAttempts: 2},
		}, []string{"启动监管不可用，正在直接启动 Agent（2/2）", "已直接启动，当前没有独立进程监管（2/2）"}},
		{"guardian then initialize", []agentruntime.SessionStartupProgress{
			{Phase: "process_start", Reason: "timeout", Attempt: 2, MaxAttempts: 3},
			{Phase: "initialize", Reason: "internal", Attempt: 3, MaxAttempts: 3},
		}, []string{"启动超时，正在重试（2/3）", "初始化遇到内部错误，正在重试（3/3）", "初始化重试成功（3/3）"}},
		{"initialize then guardian", []agentruntime.SessionStartupProgress{
			{Phase: "initialize", Reason: "internal", Attempt: 2, MaxAttempts: 2},
			{Phase: "process_start", Reason: "timeout", Attempt: 3, MaxAttempts: 3},
		}, []string{"初始化遇到内部错误，正在重试（2/2）", "启动超时，正在重试（3/3）", "启动重试成功（3/3）"}},
		{"invalid progress", []agentruntime.SessionStartupProgress{
			{Phase: "session/prompt", Reason: "internal", Attempt: 2, MaxAttempts: 3},
			{Phase: "initialize", Reason: "internal", Attempt: 0, MaxAttempts: 3},
			{Phase: "initialize", Reason: "internal", Attempt: 1, MaxAttempts: 3},
			{Phase: "process_start", Reason: "timeout", Attempt: 2, MaxAttempts: 0},
			{Phase: "process_start", Reason: "timeout", Attempt: 2, MaxAttempts: 1},
			{Phase: "initialize", Reason: "internal", Attempt: 4, MaxAttempts: 3},
			{Phase: "process_start", Reason: "timeout", Attempt: 4, MaxAttempts: 3},
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := &progressTestAgent{
				stubAgent: &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "model result" }}}},
				started:   make(chan struct{}), release: make(chan struct{}), startupProgress: tc.progress,
			}
			close(agent.release)
			engine, sub := newRoundTestEngine(t, agent)
			item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "task")}, nil)
			if err := engine.store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
			if err := engine.ProcessRound(t.Context(), sub, item.ID); err != nil {
				t.Fatal(err)
			}
			got := engine.store.ItemSnapshot(item.ID)
			var controls []EventRecord
			for _, event := range got.Events {
				if event.Control != "" {
					controls = append(controls, event)
				}
			}
			if len(controls) != len(tc.want) {
				t.Fatalf("controls=%+v", controls)
			}
			for i, want := range tc.want {
				if !strings.Contains(controls[i].Content, want) {
					t.Fatalf("control=%+v want %s", controls[i], want)
				}
			}
			if got.ReplyDraft != "model result" || got.DeliveredMsgCount != 1 || got.ACPPromptRecoveryCount != 0 || agent.promptCount() != 1 || currentProxyRoundToolFailure(got) != "" {
				t.Fatal("startup progress changed turn result/cursor/prompt recovery")
			}
		})
	}
}
