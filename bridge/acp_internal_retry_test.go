package bridge

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/acpsession"
	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func promptInternalError() error {
	return &acpsession.RequestError{Method: "session/prompt", Code: -32603, Kind: "internal"}
}

func TestACPPromptInternalErrorContinuesSameRoundAfterBackoff(t *testing.T) {
	var waitingAt, continuedAt time.Time
	var promisedDelay int
	agent := &stubAgent{behaviors: []stubBehavior{
		{events: []agentruntime.Event{{Type: agentruntime.EventToolResult, ToolCallID: "completed", ToolName: "write", ToolStatus: "completed", ToolResult: "step one done"}}, terminalError: promptInternalError()},
		{respond: func(prompt string) string {
			continuedAt = time.Now()
			if !strings.Contains(prompt, "不重复已完成的操作") || strings.Contains(prompt, "ORIGINAL_TASK") {
				t.Error("continuation lost recovery instructions or replayed original task")
			}
			return "剩余工作已完成"
		}},
	}}
	engine, sub := newRoundTestEngine(t, agent)
	engine.SetBroadcast(func(event string, payload any) {
		if rec, ok := payload.(EventRecord); event == "agent_event" && ok && rec.Control == controlACPPrompt {
			waitingAt = time.Now()
			_, suffix, _ := strings.Cut(rec.Content, "将在 ")
			if _, err := fmt.Sscanf(suffix, "%d 秒后", &promisedDelay); err != nil || promisedDelay < 1 || promisedDelay > 3 {
				t.Errorf("invalid recovery delay: %s", rec.Content)
			}
			if !strings.Contains(rec.Content, "ACP -32603") || !strings.Contains(rec.Content, "秒后") || strings.Contains(rec.Content, "限流") {
				t.Errorf("incorrect retry progress: %s", rec.Content)
			}
		}
	})
	item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "ORIGINAL_TASK")}, nil)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	if err := engine.ProcessRound(t.Context(), sub, item.ID); err != nil {
		t.Fatal(err)
	}
	got := engine.store.ItemSnapshot(item.ID)
	if agent.promptCount() != 2 || len(agent.startedSessionIDs()) != 1 || got.ACPPromptRecoveryCount != 1 || got.DeliveredMsgCount != 1 || got.ReplyDraft != "剩余工作已完成" {
		t.Fatalf("round/session continuity lost: prompts=%d starts=%v quota=%d delivered=%d draft=%q", agent.promptCount(), agent.startedSessionIDs(), got.ACPPromptRecoveryCount, got.DeliveredMsgCount, got.ReplyDraft)
	}
	if waitingAt.IsZero() || continuedAt.Sub(waitingAt) < time.Duration(promisedDelay)*time.Second {
		t.Fatal("internal error retried without the promised backoff")
	}
	if engine.store.Session(sessionKey(sub.ID, "proxy")) != "stub-session" {
		t.Fatal("recovery replaced the original session")
	}
}

func TestACPPromptInternalErrorSharesRecoveryQuota(t *testing.T) {
	for _, codes := range [][3]int{{-32603, -32603, -32603}, {-32603, 500, -32603}, {500, -32603, 500}} {
		t.Run(fmt.Sprintf("%d_%d_%d", codes[0], codes[1], codes[2]), func(t *testing.T) {
			agent := &stubAgent{behaviors: []stubBehavior{
				{terminalError: &acpsession.RequestError{Method: "session/prompt", Code: codes[0], Kind: "internal"}},
				{terminalError: &acpsession.RequestError{Method: "session/prompt", Code: codes[1], Kind: "internal"}},
				{terminalError: &acpsession.RequestError{Method: "session/prompt", Code: codes[2], Kind: "internal"}},
			}}
			engine, sub := newRoundTestEngine(t, agent)
			item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "task")}, nil)
			if err := engine.store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
			err := engine.ProcessRound(t.Context(), sub, item.ID)
			if err == nil || !strings.Contains(err.Error(), "3/3") || !strings.Contains(err.Error(), fmt.Sprintf("ACP code %d", codes[2])) {
				t.Fatalf("final attempt/reason lost: %v", err)
			}
			if agent.promptCount() != 3 || engine.store.ItemSnapshot(item.ID).ACPPromptRecoveryCount != 2 {
				t.Fatal("error code change granted another recovery")
			}
		})
	}
}

func TestACPPromptInternalErrorBackoffRechecksTurn(t *testing.T) {
	for _, change := range []string{"cancel", "superseded", "unknown", "draft"} {
		t.Run(change, func(t *testing.T) {
			agent := &stubAgent{behaviors: []stubBehavior{{terminalError: promptInternalError()}}}
			engine, sub := newRoundTestEngine(t, agent)
			item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "task")}, nil)
			if err := engine.store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var waitingAt time.Time
			engine.SetBroadcast(func(event string, payload any) {
				rec, ok := payload.(EventRecord)
				if event != "agent_event" || !ok || rec.Control != controlACPPrompt {
					return
				}
				waitingAt = time.Now()
				if change == "cancel" {
					cancel()
					return
				}
				_, err := engine.store.MutateItem(item.ID, func(i *InboxItem) {
					switch change {
					case "superseded":
						i.Status = StatusSuperseded
					case "unknown":
						i.ActionPlan = &ActionPlan{PlanID: "existing"}
						i.ActionAttempts = []ActionAttempt{{PlanID: "existing", ActionID: "write", Status: ActionDeliveryUnknown, DeliveryUncertain: true}}
					case "draft":
						i.Status, i.ReplyDraft = StatusDraft, "existing draft"
					}
				})
				if err != nil {
					t.Error(err)
				}
			})
			err := engine.ProcessRound(ctx, sub, item.ID)
			if waitingAt.IsZero() || agent.promptCount() != 1 || engine.store.ItemSnapshot(item.ID).ACPPromptRecoveryCount != 1 {
				t.Fatal("backoff fence failed or retry quota was lost")
			}
			if change == "draft" {
				if err != nil || engine.store.ItemSnapshot(item.ID).ReplyDraft != "existing draft" {
					t.Fatalf("committed draft lost: %v", err)
				}
			} else if change == "superseded" {
				if engine.store.ItemSnapshot(item.ID).Status != StatusSuperseded {
					t.Fatal("superseded turn was overwritten")
				}
			} else if err == nil {
				t.Fatal("blocked recovery succeeded")
			}
			if change == "cancel" && time.Since(waitingAt) >= time.Second {
				t.Fatal("cancellation waited for backoff to expire")
			}
		})
	}
}
