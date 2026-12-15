package bridge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func TestReactionOnlyRoundFinishesSent(t *testing.T) {
	var engine *Engine
	lt := newLateT(t)
	agent := &stubAgent{behaviors: []stubBehavior{{
		respond: func(prompt string) string {
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				if _, err := engine.InternalReact(context.Background(), itemID, "赞", false); err != nil {
					lt.Errorf("InternalReact() error = %v", err)
				}
			}
			return ""
		},
	}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)
	setReactionTestSendPolicy(engine, &sub, dingconfig.SendPolicyAuto)
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, filepath.Join(t.TempDir(), "dws-calls.log")),
	})

	engine.EnqueueMessage(sub, testMessage("reaction-only", "只需要表情确认"))
	waitFor(t, roundTestTimeout, func() bool {
		item := soleOpenItem(engine)
		return item != nil && item.Status != StatusQueued && item.Status != StatusProcessing
	}, "reaction-only round to finish")

	item := soleOpenItem(engine)
	if item.Status != StatusSent {
		t.Fatalf("status = %q, want %q; error = %q", item.Status, StatusSent, item.Error)
	}
	if item.SentAt == nil {
		t.Fatal("SentAt is nil after successful reaction-only round")
	}
}

func TestReactionOnlyRoundSupportsTextEmotion(t *testing.T) {
	var engine *Engine
	lt := newLateT(t)
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(prompt string) string {
		if _, err := engine.InternalReactText(context.Background(), extractTestItemID(prompt, engine), "收到啦👌"); err != nil {
			lt.Errorf("InternalReactText() error = %v", err)
		}
		return ""
	}}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)
	setReactionTestSendPolicy(engine, &sub, dingconfig.SendPolicyAuto)
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeTextEmotionDWS(t, filepath.Join(t.TempDir(), "dws-calls.log")),
	})

	engine.EnqueueMessage(sub, testMessage("text-reaction-only", "只需文字表情"))
	waitForReactionRound(t, engine)
	item := soleOpenItem(engine)
	if item.Status != StatusSent || item.SentAt == nil || item.ReactionSentAt == nil {
		t.Fatalf("text reaction item = %#v, want sent with timestamps", item)
	}
}

func TestUnreactOnlyRoundFailsWithoutReactionMarker(t *testing.T) {
	var engine *Engine
	lt := newLateT(t)
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(prompt string) string {
		if _, err := engine.InternalReact(context.Background(), extractTestItemID(prompt, engine), "赞", true); err != nil {
			lt.Errorf("InternalReact(remove) error = %v", err)
		}
		return ""
	}}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)
	setReactionTestSendPolicy(engine, &sub, dingconfig.SendPolicyAuto)
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, filepath.Join(t.TempDir(), "dws-calls.log")),
	})

	engine.EnqueueMessage(sub, testMessage("unreact-only", "撤回表情"))
	waitForReactionRound(t, engine)
	item := soleOpenItem(engine)
	if item.Status != StatusFailed || item.Error != errAgentNoTerminalOutput.Error() || item.ReactionSentAt != nil || item.SentAt != nil {
		t.Fatalf("unreact-only item = %#v, want explicit no-output failure without reaction marker", item)
	}
}

func TestFailedReactionDoesNotFinishRoundSent(t *testing.T) {
	var engine *Engine
	reactErrCh := make(chan error, 1)
	success := false
	agent := &stubAgent{behaviors: []stubBehavior{{
		events: []agentruntime.Event{{
			Type:        agentruntime.EventToolResult,
			ToolName:    "Bash",
			ToolStatus:  "failed",
			ToolSuccess: &success,
		}},
		respond: func(prompt string) string {
			_, err := engine.InternalReact(context.Background(), extractTestItemID(prompt, engine), "赞", false)
			reactErrCh <- err
			return ""
		},
	}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)
	setReactionTestSendPolicy(engine, &sub, dingconfig.SendPolicyAuto)
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeFailingReactionDWS(t)})

	engine.EnqueueMessage(sub, testMessage("failed-reaction", "表情写入失败"))
	waitForReactionRound(t, engine)
	item := soleOpenItem(engine)
	var reactErr error
	select {
	case reactErr = <-reactErrCh:
	case <-time.After(roundTestTimeout):
		t.Fatal("timed out waiting for reaction result")
	}
	if reactErr == nil || item.Status != StatusFailed || item.ReactionSentAt != nil || item.SentAt != nil {
		t.Fatalf("reaction error = %v, item = %#v; want failed without marker", reactErr, item)
	}
}

func TestReactionThenLaterTerminalActionWins(t *testing.T) {
	tests := []struct {
		name string
		act  func(*Engine, string) error
		want InboxStatus
	}{
		{name: "reply", want: StatusSent, act: func(engine *Engine, itemID string) error {
			status, err := engine.InternalReply(context.Background(), itemID, "后续文字回复", false, nil)
			if err == nil && status != "sent" {
				return fmt.Errorf("reply status = %q", status)
			}
			return err
		}},
		{name: "ignore", want: StatusIgnored, act: func(engine *Engine, itemID string) error {
			return engine.InternalIgnore(itemID, "后续决定忽略")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var engine *Engine
			lt := newLateT(t)
			agent := &stubAgent{behaviors: []stubBehavior{{respond: func(prompt string) string {
				itemID := extractTestItemID(prompt, engine)
				if _, err := engine.InternalReact(context.Background(), itemID, "赞", false); err != nil {
					lt.Errorf("InternalReact() error = %v", err)
				}
				if err := tt.act(engine, itemID); err != nil {
					lt.Errorf("later action error = %v", err)
				}
				return ""
			}}}}
			var sub dingconfig.SubscriptionConfig
			engine, sub = newRoundTestEngine(t, agent)
			setReactionTestSendPolicy(engine, &sub, dingconfig.SendPolicyAuto)
			engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
				"dws_bin": fakeDWSBinRecordingCalls(t, filepath.Join(t.TempDir(), "dws-calls.log")),
			})

			engine.EnqueueMessage(sub, testMessage("reaction-then-"+tt.name, "继续执行终态动作"))
			waitForReactionRound(t, engine)
			if item := soleOpenItem(engine); item.Status != tt.want {
				t.Fatalf("status = %q, want %q; item = %#v", item.Status, tt.want, item)
			}
		})
	}
}

func TestReactionThenExecuteKeepsExecutionState(t *testing.T) {
	var engine *Engine
	lt := newLateT(t)
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(prompt string) string {
		itemID := extractTestItemID(prompt, engine)
		if _, err := engine.InternalReact(context.Background(), itemID, "赞", false); err != nil {
			lt.Errorf("InternalReact() error = %v", err)
		}
		if _, err := engine.BeginExternalExecute(itemID, "继续执行任务"); err != nil {
			lt.Errorf("BeginExternalExecute() error = %v", err)
		}
		return ""
	}}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)
	setReactionTestSendPolicy(engine, &sub, dingconfig.SendPolicyAuto)
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, filepath.Join(t.TempDir(), "dws-calls.log")),
	})
	item := newRoundItem(sub, []platformapi.Message{testMessage("reaction-then-execute", "先表情再执行")}, nil)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	if err := engine.ProcessRound(context.Background(), sub, item.ID); err != nil {
		t.Fatal(err)
	}
	got := engine.store.ItemSnapshot(item.ID)
	if got.Status != StatusProcessing || !got.AsyncExec || got.SentAt != nil {
		t.Fatalf("item = %#v, want external execution to keep processing and win over reaction", got)
	}
}

func TestNewProcessRoundClearsStaleReactionMarker(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "" }}}}
	engine, sub := newRoundTestEngine(t, agent)
	now := time.Now()
	item := newRoundItem(sub, []platformapi.Message{testMessage("stale-reaction", "新轮次不能复用旧表情")}, nil)
	item.ReactionSentAt = &now
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	if err := engine.ProcessRound(context.Background(), sub, item.ID); !errors.Is(err, errAgentNoTerminalOutput) {
		t.Fatalf("ProcessRound() error = %v, want no-terminal-output failure", err)
	}
	got := engine.store.ItemSnapshot(item.ID)
	if got.Status != StatusFailed || got.ReactionSentAt != nil || got.SentAt != nil {
		t.Fatalf("item = %#v, want failed with stale reaction marker cleared", got)
	}
}

func TestWaitingRoundClearsStaleReactionMarker(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "" }}}}
	engine, sub := newRoundTestEngine(t, agent)
	now := time.Now()
	item := newRoundItem(sub, []platformapi.Message{testMessage("waiting-stale-reaction", "排队的新轮次不能复用旧表情")}, nil)
	item.ReactionSentAt = &now
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	worker := engine.workerFor(sub)
	if !worker.beginRound("busy-round") {
		t.Fatal("failed to claim synthetic busy round")
	}
	if worker.beginRound(item.ID) {
		t.Fatal("waiting round unexpectedly started while worker was busy")
	}
	worker.endRound("busy-round")

	waitFor(t, roundTestTimeout, func() bool {
		got := engine.store.ItemSnapshot(item.ID)
		return got != nil && got.Status != StatusQueued && got.Status != StatusProcessing
	}, "waiting round to finish")
	got := engine.store.ItemSnapshot(item.ID)
	if got.Status != StatusFailed || got.ReactionSentAt != nil || got.SentAt != nil {
		t.Fatalf("item = %#v, want failed with stale reaction marker cleared", got)
	}
}

func TestSteeredRoundPreservesReactionMarker(t *testing.T) {
	agent := &stubAgent{
		steerable: true,
		behaviors: []stubBehavior{
			{hang: true},
			{respond: func(string) string { return "" }},
		},
	}
	engine, sub := newRoundTestEngine(t, agent)
	setReactionTestSendPolicy(engine, &sub, dingconfig.SendPolicyAuto)
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, filepath.Join(t.TempDir(), "dws-calls.log")),
	})

	engine.EnqueueMessage(sub, testMessage("reaction-before-steer", "先确认收到"))
	waitFor(t, roundTestTimeout, func() bool { return agent.promptCount() == 1 }, "first proxy turn to start")
	item := soleOpenItem(engine)
	if item == nil {
		t.Fatal("active item is missing")
	}
	if _, err := engine.InternalReact(context.Background(), item.ID, "赞", false); err != nil {
		t.Fatal(err)
	}
	engine.EnqueueMessage(sub, testMessage("reaction-steer-delta", "补充一句"))

	waitFor(t, roundTestTimeout, func() bool {
		got := engine.store.ItemSnapshot(item.ID)
		return got != nil && got.Status == StatusSent
	}, "steered reaction-only round to finish")
	got := engine.store.ItemSnapshot(item.ID)
	if got.ReactionSentAt == nil || got.SentAt == nil || !got.SentAt.Equal(*got.ReactionSentAt) {
		t.Fatalf("item = %#v, want reaction marker preserved across steer", got)
	}
	if agent.promptCount() != 1 || agent.steerCount() != 1 {
		t.Fatalf("sends=%d steers=%d, want one active turn and one steer", agent.promptCount(), agent.steerCount())
	}
}

func TestReactionOnlyRoundAgentFailureTakesPrecedence(t *testing.T) {
	var engine *Engine
	lt := newLateT(t)
	agent := &stubAgent{behaviors: []stubBehavior{{
		events: []agentruntime.Event{{Type: agentruntime.EventError, Error: errors.New("Error: 429 rate limit exceeded")}},
		respond: func(prompt string) string {
			if _, err := engine.InternalReact(context.Background(), extractTestItemID(prompt, engine), "赞", false); err != nil {
				lt.Errorf("InternalReact() error = %v", err)
			}
			return ""
		},
	}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)
	setReactionTestSendPolicy(engine, &sub, dingconfig.SendPolicyAuto)
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, filepath.Join(t.TempDir(), "dws-calls.log")),
	})

	engine.EnqueueMessage(sub, testMessage("reaction-agent-failure", "模型失败"))
	waitForReactionRound(t, engine)
	if item := soleOpenItem(engine); item.Status != StatusFailed || !strings.Contains(item.Error, "rate limit exceeded") {
		t.Fatalf("item = %#v, want agent failure to win", item)
	}
}

func TestReactionOnlyRoundWorksWithTurnProtocol(t *testing.T) {
	var engine *Engine
	lt := newLateT(t)
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(prompt string) string {
		item := soleOpenItem(engine)
		if item == nil {
			lt.Error("turn inbox item is missing")
			return ""
		}
		if _, err := engine.InternalReact(context.Background(), item.ID, "赞", false); err != nil {
			lt.Errorf("InternalReact() error = %v", err)
		}
		return ""
	}}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)
	setReactionTestSendPolicy(engine, &sub, dingconfig.SendPolicyAuto)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-reaction-plan"}
	engine.cfg.Subscriptions[0] = sub
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, filepath.Join(t.TempDir(), "dws-calls.log")),
	})

	msg := testMessage("turn-reaction-only", "群聊只需表情")
	msg.ConversationID = sub.Source.Target
	engine.EnqueueMessage(sub, msg)
	waitForReactionRound(t, engine)
	item := soleOpenItem(engine)
	if item.Status != StatusSent {
		t.Fatalf("reaction-only item = %#v, want sent", item)
	}
}

func TestReplyAfterReactionWinsOverReactionOnly(t *testing.T) {
	var engine *Engine
	lt := newLateT(t)
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string {
		item := soleOpenItem(engine)
		if item == nil {
			lt.Error("turn inbox item is missing")
			return ""
		}
		if _, err := engine.InternalReact(context.Background(), item.ID, "赞", false); err != nil {
			lt.Errorf("InternalReact() error = %v", err)
			return ""
		}
		_, err := engine.InternalReply(context.Background(), item.ID, "后续文字回复", false, nil)
		if err != nil {
			lt.Errorf("InternalReply() error = %v", err)
		}
		return ""
	}}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)
	setReactionTestSendPolicy(engine, &sub, dingconfig.SendPolicyAuto)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-reaction-then-plan"}
	engine.cfg.Subscriptions[0] = sub
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, filepath.Join(t.TempDir(), "dws-calls.log")),
	})

	msg := testMessage("reaction-then-plan", "先表情再正式回复")
	msg.ConversationID = sub.Source.Target
	engine.EnqueueMessage(sub, msg)
	waitFor(t, roundTestTimeout, func() bool {
		item := soleOpenItem(engine)
		return item != nil && item.Status == StatusSent
	}, "reply to win over reaction-only")
	item := soleOpenItem(engine)
	if item.ActionPlan == nil || item.SentAt == nil || item.ReplyDraft == "" || len(item.ActionPlanHistory) != 1 {
		t.Fatalf("item = %#v, want Action Plan to own final sent state", item)
	}
}

func TestReactionOnlyFinalizationHonorsCanceledCleanupContext(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	now := time.Now()
	item := newRoundItem(sub, []platformapi.Message{testMessage("reaction-canceled-cleanup", "只贴表情")}, nil)
	item.Status = StatusProcessing
	item.ReactionSentAt = &now
	item.TriggerReactions = []TriggerReaction{{
		MessageID: item.Message.ID, OpenMessageID: item.Message.OpenMessageID,
		Emoji: "收到", AddedAt: now,
	}}
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	finalized, err := engine.finalizeReactionOnly(ctx, sub, item.ID)
	if err != nil || !finalized {
		t.Fatalf("finalizeReactionOnly() = %t, %v", finalized, err)
	}
	got := engine.store.ItemSnapshot(item.ID)
	if got.Status != StatusSent || got.SentAt == nil {
		t.Fatalf("item = %#v, want durable sent state", got)
	}
	if reaction := got.TriggerReactions[0]; reaction.RemovedAt != nil || reaction.RemoveAttempts != 0 {
		t.Fatalf("canceled cleanup changed trigger reaction = %#v", reaction)
	}
	data, readErr := os.ReadFile(callsPath)
	if readErr != nil && !os.IsNotExist(readErr) {
		t.Fatal(readErr)
	}
	if strings.Contains(string(data), "remove-emoji") {
		t.Fatalf("canceled cleanup reached DWS: %q", data)
	}
}

func TestReactionOnlyCompletionCleansAutomaticTriggerReaction(t *testing.T) {
	var engine *Engine
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	lt := newLateT(t)
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(prompt string) string {
		itemID := extractTestItemID(prompt, engine)
		engine.updateItem(itemID, func(i *InboxItem) {
			i.TriggerReactions = []TriggerReaction{{
				MessageID: i.Message.ID, OpenMessageID: i.Message.OpenMessageID,
				ConversationID: i.Message.ConversationID, Emoji: "收到", AddedAt: time.Now(),
			}}
		})
		if _, err := engine.InternalReact(context.Background(), itemID, "赞", false); err != nil {
			lt.Errorf("InternalReact() error = %v", err)
		}
		return ""
	}}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)
	setReactionTestSendPolicy(engine, &sub, dingconfig.SendPolicyAuto)
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})
	msg := testMessage("reaction-cleanup", "清理触发表情")
	msg.ConversationID = "cid-cleanup"
	engine.EnqueueMessage(sub, msg)
	waitForReactionRound(t, engine)
	waitFor(t, roundTestTimeout, func() bool {
		item := soleOpenItem(engine)
		return item != nil && len(item.TriggerReactions) == 1 && item.TriggerReactions[0].RemovedAt != nil
	}, "automatic trigger reaction cleanup")

	item := soleOpenItem(engine)
	if item.Status != StatusSent || len(item.TriggerReactions) != 1 || item.TriggerReactions[0].RemovedAt == nil {
		t.Fatalf("item = %#v, want sent and trigger reaction removed", item)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil || !strings.Contains(string(data), "chat message remove-emoji") {
		t.Fatalf("remove-emoji call missing: data=%q err=%v", data, err)
	}
}

func waitForReactionRound(t *testing.T, engine *Engine) {
	t.Helper()
	waitFor(t, roundTestTimeout, func() bool {
		item := soleOpenItem(engine)
		return item != nil && item.Status != StatusQueued && item.Status != StatusProcessing
	}, "reaction round to finish")
}

func setReactionTestSendPolicy(engine *Engine, sub *dingconfig.SubscriptionConfig, policy string) {
	sub.SendPolicy = policy
	engine.cfg.Subscriptions[0] = *sub
}

func fakeTextEmotionDWS(t *testing.T, callsPath string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
if [ "$1 $2" = "profile list" ]; then
  echo '{"success":true,"primaryProfile":"corp-test","currentProfile":"corp-test","profiles":[{"corpId":"corp-test","status":"active"}]}'
  exit 0
fi
if [ "$1 $2 $3" = "chat message create-text-emotion" ]; then
  echo '{"success":true,"result":{"emotionId":"emotion-1","backgroundId":"im_bg_1"}}'
  exit 0
fi
echo '{"success":true,"result":{}}'
`, callsPath)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func fakeFailingReactionDWS(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dws")
	script := `#!/bin/sh
if [ "$1 $2" = "profile list" ]; then
  echo '{"success":true,"primaryProfile":"corp-test","currentProfile":"corp-test","profiles":[{"corpId":"corp-test","status":"active"}]}'
  exit 0
fi
echo 'forced reaction failure' >&2
exit 1
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}
