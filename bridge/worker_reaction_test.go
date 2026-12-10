package bridge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func reactionDWSBin(t *testing.T, callsPath string, fail bool) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "dws")
	exit := "exit 0"
	if fail {
		exit = "echo reaction-failed >&2\nexit 1"
	}
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\nif [ \"$1 $2\" = \"profile list\" ]; then echo '{\"success\":true,\"primaryProfile\":\"corp-test\",\"currentProfile\":\"corp-test\",\"profiles\":[{\"corpId\":\"corp-test\",\"status\":\"active\"}]}'; exit 0; fi\n%s\n", callsPath, exit)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestTriggeredMessageAddsReactionBeforeAgent(t *testing.T) {
	callsPath := filepath.Join(t.TempDir(), "calls.log")
	reactionSeenByAgent := make(chan bool, 1)
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string {
		data, err := os.ReadFile(callsPath)
		reactionSeenByAgent <- err == nil && strings.Contains(string(data), "chat message add-emoji")
		return "NO_REPLY"
	}}}}
	engine, sub := newRoundTestEngine(t, agent)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-reaction"}
	sub.TriggerScope = "all"
	sub.ReactionEmoji = "收到"
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": reactionDWSBin(t, callsPath, false),
	})

	engine.EnqueueMessage(sub, testMessage("msg-reaction", "请处理"))
	select {
	case seen := <-reactionSeenByAgent:
		if !seen {
			t.Fatal("agent started before the trigger reaction was added")
		}
	case <-time.After(roundTestTimeout):
		t.Fatal("agent did not inspect trigger reaction")
	}
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"chat message add-emoji", "--msg-id msg-reaction", "--emoji 收到"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("reaction command missing %q:\n%s", want, data)
		}
	}
	items := engine.store.ListInbox()
	if len(items) != 1 {
		t.Fatalf("inbox items = %d, want 1", len(items))
	}
	if got := items[0].TriggerReactions; len(got) != 1 || got[0].MessageID != "msg-reaction" || got[0].Emoji != "收到" {
		t.Fatalf("persisted trigger reactions = %#v", got)
	}
}

func TestNonTriggeredMessageDoesNotAddReaction(t *testing.T) {
	callsPath := filepath.Join(t.TempDir(), "calls.log")
	agent := &stubAgent{}
	engine, sub := newRoundTestEngine(t, agent)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-reaction"}
	sub.TriggerScope = "all"
	sub.TriggerKeywords = []string{"必须命中"}
	sub.ReactionEmoji = "收到"
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": reactionDWSBin(t, callsPath, false),
	})

	engine.EnqueueMessage(sub, testMessage("msg-no-reaction", "普通上下文消息"))
	time.Sleep(50 * time.Millisecond)
	if agent.promptCount() != 0 {
		t.Fatalf("agent prompt count = %d, want 0", agent.promptCount())
	}
	if data, err := os.ReadFile(callsPath); err == nil && strings.TrimSpace(string(data)) != "" {
		t.Fatalf("non-triggered message added a reaction:\n%s", data)
	}
}

func TestMentionScopedReactionSkipsUnmentionedTrigger(t *testing.T) {
	callsPath := filepath.Join(t.TempDir(), "calls.log")
	agent := &stubAgent{}
	engine, sub := newRoundTestEngine(t, agent)
	engine.SetSelfInfo(&platformapi.SelfInfo{Name: "当前账号"})
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-reaction"}
	sub.TriggerScope = "all"
	sub.ReactionEmoji = "收到"
	sub.ReactionScope = dingconfig.ReactionScopeMentions
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": reactionDWSBin(t, callsPath, false),
	})

	engine.EnqueueMessage(sub, testMessage("msg-unmentioned", "普通群消息"))
	waitFor(t, roundTestTimeout, func() bool { return agent.promptCount() == 1 }, "unmentioned trigger round")
	if data, err := os.ReadFile(callsPath); err == nil && strings.Contains(string(data), "chat message add-emoji") {
		t.Fatalf("unmentioned trigger added reaction:\n%s", data)
	}
}

func TestMentionScopedReactionSkipsUnmentionedTriggerWithoutSelfInfo(t *testing.T) {
	callsPath := filepath.Join(t.TempDir(), "calls.log")
	agent := &stubAgent{}
	engine, sub := newRoundTestEngine(t, agent)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-reaction"}
	sub.TriggerScope = "all"
	sub.ReactionEmoji = "收到"
	sub.ReactionScope = dingconfig.ReactionScopeMentions
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": reactionDWSBin(t, callsPath, false),
	})

	engine.EnqueueMessage(sub, testMessage("msg-no-self-info", "普通群消息"))
	waitFor(t, roundTestTimeout, func() bool { return agent.promptCount() == 1 }, "unmentioned trigger without self info")
	if data, err := os.ReadFile(callsPath); err == nil && strings.Contains(string(data), "chat message add-emoji") {
		t.Fatalf("unmentioned trigger without self info added reaction:\n%s", data)
	}
}

func TestMentionScopedReactionAcceptsTextAndVerifiedMentions(t *testing.T) {
	for _, tc := range []struct {
		name            string
		content         string
		verifiedMention bool
	}{
		{name: "text mention", content: "@当前账号 请处理"},
		{name: "verified structured mention", content: "结构化卡片", verifiedMention: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callsPath := filepath.Join(t.TempDir(), "calls.log")
			engine, sub := newRoundTestEngine(t, &stubAgent{})
			engine.SetSelfInfo(&platformapi.SelfInfo{Name: "当前账号"})
			sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-reaction"}
			sub.TriggerScope = "all"
			sub.ReactionEmoji = "收到"
			sub.ReactionScope = dingconfig.ReactionScopeMentions
			engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
				"dws_bin": reactionDWSBin(t, callsPath, false),
			})

			engine.enqueueMessage(sub, testMessage("msg-mention", tc.content), tc.verifiedMention)
			w := engine.workerFor(sub)
			waitFor(t, roundTestTimeout, func() bool {
				w.mu.Lock()
				defer w.mu.Unlock()
				return w.pendingReactionAdds == 0
			}, "mention reaction completion")
			data, err := os.ReadFile(callsPath)
			if err != nil || !strings.Contains(string(data), "chat message add-emoji") {
				t.Fatalf("mention did not add reaction: data=%q err=%v", data, err)
			}
		})
	}
}

func TestVerifiedMentionUpgradeDoesNotDuplicatePendingReaction(t *testing.T) {
	callsPath := filepath.Join(t.TempDir(), "calls.log")
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	engine.SetSelfInfo(&platformapi.SelfInfo{Name: "当前账号"})
	engine.SetBatchWindow(time.Hour)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-reaction"}
	sub.TriggerScope = "all"
	sub.ReactionEmoji = "收到"
	sub.ReactionScope = dingconfig.ReactionScopeMentions
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": reactionDWSBin(t, callsPath, false),
	})
	msg := testMessage("msg-mention-upgrade", "@当前账号 请处理")

	engine.enqueueMessage(sub, msg, false)
	engine.enqueueMessage(sub, msg, true)

	w := engine.workerFor(sub)
	waitFor(t, roundTestTimeout, func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.pendingReactionAdds == 0
	}, "mention reaction completion")
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "chat message add-emoji"); got != 1 {
		t.Fatalf("add-emoji calls = %d, want 1 for mention upgrade; calls:\n%s", got, data)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer != nil {
		w.timer.Stop()
	}
	if len(w.pendingReactions) != 1 {
		t.Fatalf("pending reactions = %#v, want one", w.pendingReactions)
	}
	if len(w.pendingTriggerIDs) != 1 || w.pendingTriggerIDs[0] != msg.ID {
		t.Fatalf("pending trigger IDs = %#v, want [%q]", w.pendingTriggerIDs, msg.ID)
	}
}

func TestSlowTriggerReactionDoesNotBlockOtherSubscriptionWorkers(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	entered := filepath.Join(dir, "entered")
	release := filepath.Join(dir, "release")
	t.Cleanup(func() { _ = os.WriteFile(release, []byte("release"), 0o600) })
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-test","currentProfile":"corp-test","profiles":[{"corpId":"corp-test","status":"active"}]}'
    ;;
  *"chat message add-emoji"*)
    : > %q
    while [ ! -f %q ]; do sleep 0.01; done
    echo '{"success":true}'
    ;;
esac
`, entered, release)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	engine.SetBatchWindow(time.Hour)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-slow"}
	sub.TriggerScope = "all"
	sub.ReactionEmoji = "收到"
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": bin})

	firstDone := make(chan struct{})
	go func() {
		engine.EnqueueMessage(sub, testMessage("msg-slow", "first"))
		close(firstDone)
	}()
	waitFor(t, roundTestTimeout, func() bool {
		_, err := os.Stat(entered)
		return err == nil
	}, "slow AddEmoji entry")
	secondDone := make(chan struct{})
	go func() {
		engine.EnqueueMessage(sub, testMessage("msg-slow", "verified upgrade"))
		close(secondDone)
	}()
	time.Sleep(50 * time.Millisecond)
	other := sub
	other.ID = "other-subscription"
	other.Source.Target = "cid-other"
	other.ReactionEmoji = ""
	otherDone := make(chan struct{})
	go func() {
		engine.EnqueueMessage(other, testMessage("msg-other", "other"))
		close(otherDone)
	}()
	select {
	case <-otherDone:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("slow reaction blocked another subscription worker")
	}
	if err := os.WriteFile(release, []byte("release"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, done := range map[string]<-chan struct{}{"first": firstDone, "second": secondDone} {
		select {
		case <-done:
		case <-time.After(roundTestTimeout):
			t.Fatalf("%s enqueue did not finish", name)
		}
	}
	if err := engine.workerFor(sub).waitForTriggerReactionAdds(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAgentRoundWaitsForSlowTriggerReaction(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	entered := filepath.Join(dir, "entered")
	release := filepath.Join(dir, "release")
	t.Cleanup(func() { _ = os.WriteFile(release, []byte("release"), 0o600) })
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-test","currentProfile":"corp-test","profiles":[{"corpId":"corp-test","status":"active"}]}'
    ;;
  *"chat message add-emoji"*)
    : > %q
    while [ ! -f %q ]; do sleep 0.01; done
    echo '{"success":true}'
    ;;
esac
`, entered, release)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	agent := &stubAgent{}
	engine, sub := newRoundTestEngine(t, agent)
	engine.SetBatchWindow(10 * time.Millisecond)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-slow-round"}
	sub.TriggerScope = "all"
	sub.ReactionEmoji = "收到"
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": bin})

	engine.EnqueueMessage(sub, testMessage("msg-slow-round", "wait for reaction"))
	waitFor(t, roundTestTimeout, func() bool {
		_, err := os.Stat(entered)
		return err == nil
	}, "slow round reaction entry")
	time.Sleep(50 * time.Millisecond)
	if got := agent.promptCount(); got != 0 {
		t.Fatalf("agent started before AddEmoji completed: prompt count %d", got)
	}
	if err := os.WriteFile(release, []byte("release"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, roundTestTimeout, func() bool { return agent.promptCount() == 1 }, "agent round after reaction completion")
	items := engine.store.ListInbox()
	if len(items) != 1 || len(items[0].TriggerReactions) != 1 {
		t.Fatalf("durable trigger reaction after async add = %#v", items)
	}
}

func TestStoppingReactionLifecycleCancelsAddWithoutRearmingRound(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	entered := filepath.Join(dir, "entered")
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-test","currentProfile":"corp-test","profiles":[{"corpId":"corp-test","status":"active"}]}'
    ;;
  *"chat message add-emoji"*)
    : > %q
    sleep 30
    echo '{"success":true}'
    ;;
esac
`, entered)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	agent := &stubAgent{}
	engine, sub := newRoundTestEngine(t, agent)
	engine.SetBatchWindow(10 * time.Millisecond)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-lifecycle"}
	sub.TriggerScope = "all"
	sub.ReactionEmoji = "收到"
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": bin})

	daemonCtx, cancelDaemon := context.WithCancel(context.Background())
	lifecycle := engine.startTriggerReactionLifecycle(daemonCtx)
	engine.EnqueueMessage(sub, testMessage("msg-lifecycle", "cancel add"))
	waitFor(t, roundTestTimeout, func() bool {
		_, err := os.Stat(entered)
		return err == nil
	}, "lifecycle reaction entry")
	cancelDaemon()
	stopped := make(chan struct{})
	go func() {
		engine.stopTriggerReactionLifecycle(lifecycle)
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("reaction lifecycle did not join canceled AddEmoji")
	}
	w := engine.workerFor(sub)
	w.mu.Lock()
	if w.pendingReactionAdds != 0 || w.timer != nil {
		gotAdds, gotTimer := w.pendingReactionAdds, w.timer != nil
		w.mu.Unlock()
		t.Fatalf("stopped lifecycle rearmed worker: adds=%d timer=%v", gotAdds, gotTimer)
	}
	w.mu.Unlock()
	if got := agent.promptCount(); got != 0 {
		t.Fatalf("stopped lifecycle started agent: prompt count %d", got)
	}

	restarted := engine.startTriggerReactionLifecycle(context.Background())
	defer engine.stopTriggerReactionLifecycle(restarted)
	waitFor(t, roundTestTimeout, func() bool { return agent.promptCount() == 1 }, "pending round after lifecycle restart")
}

func TestReactionLifecycleOwnsAddBeforeGoroutineRuns(t *testing.T) {
	agent := &stubAgent{}
	engine, sub := newRoundTestEngine(t, agent)
	engine.SetBatchWindow(10 * time.Millisecond)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-lifecycle-registration"}
	sub.TriggerScope = "all"
	sub.ReactionEmoji = "收到"
	msg := testMessage("msg-lifecycle-registration", "cancel before add starts")

	releaseReaction, ok := engine.acquireTriggerReaction(context.Background(), msg)
	if !ok {
		t.Fatal("failed to hold reaction lock")
	}
	defer releaseReaction()
	daemonCtx, cancelDaemon := context.WithCancel(context.Background())
	lifecycle := engine.startTriggerReactionLifecycle(daemonCtx)
	engine.EnqueueMessage(sub, msg)
	cancelDaemon()

	stopped := make(chan struct{})
	go func() {
		engine.stopTriggerReactionLifecycle(lifecycle)
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("lifecycle did not own and cancel reaction add waiting to start")
	}

	w := engine.workerFor(sub)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pendingReactionAdds != 0 || w.timer != nil {
		t.Fatalf("stopped lifecycle left pending reaction state: adds=%d timer=%v", w.pendingReactionAdds, w.timer != nil)
	}
	if got := agent.promptCount(); got != 0 {
		t.Fatalf("stopped lifecycle started agent: prompt count %d", got)
	}
}

func TestRestartAdoptsReactionDeferredDuringLifecycleStop(t *testing.T) {
	callsPath := filepath.Join(t.TempDir(), "calls.log")
	agent := &stubAgent{}
	engine, sub := newRoundTestEngine(t, agent)
	engine.SetBatchWindow(10 * time.Millisecond)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-lifecycle-deferred"}
	sub.TriggerScope = "all"
	sub.ReactionEmoji = "收到"
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": reactionDWSBin(t, callsPath, false),
	})

	stopping := engine.startTriggerReactionLifecycle(context.Background())
	stopping.stop()
	engine.EnqueueMessage(sub, testMessage("msg-lifecycle-deferred", "retry after restart"))
	w := engine.workerFor(sub)
	w.mu.Lock()
	if w.pendingReactionAdds != 1 || len(w.deferredReactionAdds) != 1 {
		gotAdds, gotDeferred := w.pendingReactionAdds, len(w.deferredReactionAdds)
		w.mu.Unlock()
		t.Fatalf("stopping lifecycle did not defer reaction: adds=%d deferred=%d", gotAdds, gotDeferred)
	}
	w.mu.Unlock()

	restarted := engine.startTriggerReactionLifecycle(context.Background())
	defer engine.stopTriggerReactionLifecycle(restarted)
	waitFor(t, roundTestTimeout, func() bool { return agent.promptCount() == 1 }, "deferred reaction round after restart")
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "chat message add-emoji") {
		t.Fatalf("deferred reaction was not retried after restart:\n%s", data)
	}
}

func TestTriggerReactionTransferUsesInflightOwnership(t *testing.T) {
	callsPath := filepath.Join(t.TempDir(), "calls.log")
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	engine.SetBatchWindow(time.Hour)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-transfer"}
	sub.TriggerScope = "all"
	sub.ReactionEmoji = "收到"
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": reactionDWSBin(t, callsPath, false),
	})
	msg := testMessage("msg-transfer", "first")
	reaction := TriggerReaction{MessageID: msg.ID, OpenMessageID: msg.OpenMessageID, ConversationID: msg.ConversationID, Emoji: "收到"}
	w := engine.workerFor(sub)
	w.mu.Lock()
	w.pendingReactions = []TriggerReaction{reaction}
	reactions := append([]TriggerReaction(nil), w.pendingReactions...)
	w.markInflightTriggerReactionsLocked(reactions)
	w.pendingReactions = nil
	if len(w.pendingReactions) != 0 || len(w.inflightReactions) != 1 {
		w.mu.Unlock()
		t.Fatalf("transfer state = pending:%#v inflight:%#v", w.pendingReactions, w.inflightReactions)
	}
	w.mu.Unlock()

	// A duplicate arriving while Store owns the transfer must not call DWS or
	// create a second cleanup record for the same message.
	engine.EnqueueMessage(sub, msg)
	if data, err := os.ReadFile(callsPath); err == nil && strings.Contains(string(data), "chat message add-emoji") {
		t.Fatalf("in-flight reaction was added again:\n%s", data)
	} else if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	w.mu.Lock()
	if len(w.pendingReactions) != 0 {
		got := append([]TriggerReaction(nil), w.pendingReactions...)
		w.mu.Unlock()
		t.Fatalf("duplicate in-flight reaction returned to pending: %#v", got)
	}
	w.mu.Unlock()

	w.clearInflightTriggerReactions(reactions)
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.inflightReactions) != 0 {
		t.Fatalf("inflight reactions after durable handoff = %#v", w.inflightReactions)
	}
}

func TestDurableReactionHandoffRejectsStaleEnqueue(t *testing.T) {
	callsPath := filepath.Join(t.TempDir(), "calls.log")
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	engine.SetBatchWindow(time.Hour)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-durable"}
	sub.TriggerScope = "all"
	sub.ReactionEmoji = "收到"
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": reactionDWSBin(t, callsPath, false),
	})
	msg := testMessage("msg-durable", "late verified mention")
	item := newRoundItem(sub, []platformapi.Message{msg}, nil)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	// This models a mention collector that passed its optimistic
	// MessageInInbox check before another goroutine completed the handoff.
	engine.enqueueMessage(sub, msg, true)
	if data, err := os.ReadFile(callsPath); err == nil && strings.Contains(string(data), "chat message add-emoji") {
		t.Fatalf("durable message received a duplicate reaction:\n%s", data)
	} else if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	w := engine.workerFor(sub)
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.pendingMsgs) != 0 || len(w.pendingReactions) != 0 || w.pendingReactionAdds != 0 {
		t.Fatalf("stale enqueue recreated worker ownership: msgs=%#v reactions=%#v adds=%d", w.pendingMsgs, w.pendingReactions, w.pendingReactionAdds)
	}
}

func TestMessageHandoffWithoutReactionRejectsStaleVerifiedMention(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	engine.SetBatchWindow(time.Hour)
	sub.TriggerScope = "all"
	msg := testMessage("msg-no-reaction-handoff", "ordinary message")
	w := engine.workerFor(sub)
	w.mu.Lock()
	w.pendingMsgs = []platformapi.Message{msg}
	w.markInflightMessagesLocked(w.pendingMsgs)
	w.pendingMsgs = nil
	w.mu.Unlock()

	engine.enqueueMessage(sub, msg, true)
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.pendingMsgs) != 0 || len(w.pendingReactions) != 0 || w.pendingReactionAdds != 0 {
		t.Fatalf("stale verified mention re-entered reaction-free handoff: msgs=%#v reactions=%#v adds=%d", w.pendingMsgs, w.pendingReactions, w.pendingReactionAdds)
	}
}

func TestLockAfterTriggerReactionAddsKeepsMailboxClosed(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	w := engine.workerFor(sub)
	w.mu.Lock()
	w.pendingReactionAdds = 1
	w.reactionAddsDone = make(chan struct{})
	w.mu.Unlock()

	locked := make(chan struct{})
	release := make(chan struct{})
	go func() {
		if err := w.lockAfterTriggerReactionAdds(context.Background()); err != nil {
			return
		}
		close(locked)
		<-release
		w.mu.Unlock()
	}()
	w.mu.Lock()
	w.pendingReactionAdds = 0
	close(w.reactionAddsDone)
	w.reactionAddsDone = nil
	w.mu.Unlock()
	select {
	case <-locked:
	case <-time.After(time.Second):
		t.Fatal("atomic reaction gate did not acquire mailbox")
	}

	enqueued := make(chan struct{})
	go func() {
		engine.EnqueueMessage(sub, testMessage("msg-after-gate", "new"))
		close(enqueued)
	}()
	select {
	case <-enqueued:
		close(release)
		t.Fatal("enqueue entered while reaction gate held mailbox")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case <-enqueued:
	case <-time.After(time.Second):
		t.Fatal("enqueue did not resume after reaction gate released mailbox")
	}
}

func TestReactionFailureDoesNotBlockAgent(t *testing.T) {
	callsPath := filepath.Join(t.TempDir(), "calls.log")
	agent := &stubAgent{}
	engine, sub := newRoundTestEngine(t, agent)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-reaction"}
	sub.TriggerScope = "all"
	sub.ReactionEmoji = "收到"
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": reactionDWSBin(t, callsPath, true),
	})

	engine.EnqueueMessage(sub, testMessage("msg-reaction-error", "仍需处理"))
	waitFor(t, roundTestTimeout, func() bool { return agent.promptCount() == 1 }, "agent round after reaction failure")
	if data, err := os.ReadFile(callsPath); err != nil || !strings.Contains(string(data), "chat message add-emoji") {
		t.Fatalf("reaction failure was not exercised: data=%q err=%v", data, err)
	}
	items := engine.store.ListInbox()
	if len(items) != 1 || len(items[0].TriggerReactions) != 0 {
		t.Fatalf("failed AddEmoji created cleanup state: %#v", items)
	}
}

func TestRandomTriggerReactionUsesSupportedEmoji(t *testing.T) {
	callsPath := filepath.Join(t.TempDir(), "calls.log")
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "等待处理" }}}}
	engine, sub := newRoundTestEngine(t, agent)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-reaction"}
	sub.ReactionEmoji = dingconfig.ReactionEmojiRandom
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": reactionDWSBin(t, callsPath, false),
	})

	engine.EnqueueMessage(sub, testMessage("msg-random-reaction", "请处理"))
	waitFor(t, roundTestTimeout, func() bool { return agent.promptCount() == 1 }, "random reaction round")

	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(data))
	if strings.Contains(line, "--emoji "+dingconfig.ReactionEmojiRandom) {
		t.Fatalf("random sentinel leaked to DWS command:\n%s", line)
	}
	var selected string
	fields := strings.Fields(line)
	for i, field := range fields {
		if field == "--emoji" && i+1 < len(fields) {
			selected = fields[i+1]
			break
		}
	}
	if !dingconfig.IsDefaultDingTalkEmojiName(selected) {
		t.Fatalf("random reaction did not resolve to a supported emoji:\n%s", line)
	}
	items := engine.store.ListInbox()
	if len(items) != 1 || len(items[0].TriggerReactions) != 1 || items[0].TriggerReactions[0].Emoji != selected {
		t.Fatalf("persisted random reaction = %#v, selected = %q", items, selected)
	}
}

func TestMergedRoundRemovesEveryAutomaticTriggerReactionAfterReply(t *testing.T) {
	callsPath := filepath.Join(t.TempDir(), "calls.log")
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "等待处理" }}}}
	engine, sub := newRoundTestEngine(t, agent)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-reaction"}
	sub.TriggerScope = "all"
	sub.ReactionEmoji = "收到"
	engine.cfg.Subscriptions[0] = sub
	engine.SetBatchWindow(250 * time.Millisecond)
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": reactionDWSBin(t, callsPath, false),
	})

	engine.EnqueueMessage(sub, testMessage("msg-trigger-a", "第一条"))
	engine.EnqueueMessage(sub, testMessage("msg-trigger-b", "第二条"))
	waitFor(t, roundTestTimeout, func() bool { return agent.promptCount() == 1 }, "merged trigger round")
	items := engine.store.ListInbox()
	if len(items) != 1 || len(items[0].TriggerReactions) != 2 {
		var reactions []TriggerReaction
		if len(items) == 1 {
			reactions = items[0].TriggerReactions
		}
		t.Fatalf("inbox items = %d, merged trigger reactions = %#v", len(items), reactions)
	}
	if err := engine.Reply(context.Background(), items[0].ID, "统一回复"); err != nil {
		t.Fatalf("Reply failed: %v", err)
	}
	item := engine.store.ItemSnapshot(items[0].ID)
	if len(item.TriggerReactions) != 2 {
		t.Fatalf("trigger reactions = %#v", item.TriggerReactions)
	}
	for _, reaction := range item.TriggerReactions {
		if reaction.RemovedAt == nil || reaction.RemoveAttempts != 1 {
			t.Fatalf("reaction not removed: %#v", reaction)
		}
	}
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, messageID := range []string{"msg-trigger-a", "msg-trigger-b"} {
		if !strings.Contains(string(data), "remove-emoji --group cid-reaction --msg-id "+messageID+" --emoji 收到") {
			t.Fatalf("missing cleanup for %s:\n%s", messageID, data)
		}
	}
}

func TestAdoptPendingMovesTriggerReactionsIntoActiveRound(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	item := newRoundItem(sub, []platformapi.Message{testMessage("active", "处理中")}, nil)
	item.Status = StatusProcessing
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	w := engine.workerFor(sub)
	reaction := TriggerReaction{MessageID: "steered", Emoji: "收到", AddedAt: time.Now()}
	w.mu.Lock()
	w.pendingMsgs = []platformapi.Message{testMessage("steered", "补充消息")}
	w.pendingReactions = []TriggerReaction{reaction}
	w.hasTrigger = true
	w.mu.Unlock()

	w.adoptPending(item.ID)

	got := engine.store.ItemSnapshot(item.ID)
	if len(got.TriggerReactions) != 1 || got.TriggerReactions[0].MessageID != reaction.MessageID {
		t.Fatalf("adopted reactions = %#v", got.TriggerReactions)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.pendingReactions) != 0 {
		t.Fatalf("pending reactions after adoption = %#v", w.pendingReactions)
	}
}

func TestAdoptPendingRestoresTriggerReactionsAfterPersistFailureWithoutDuplicates(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	item := newRoundItem(sub, []platformapi.Message{testMessage("active", "处理中")}, nil)
	item.Status = StatusProcessing
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	engine.store.SetFaultPersist(func() error { return fmt.Errorf("injected persist failure") })

	w := engine.workerFor(sub)
	reaction := TriggerReaction{MessageID: "retry", Emoji: "收到", AddedAt: time.Now()}
	w.mu.Lock()
	w.pendingMsgs = []platformapi.Message{testMessage("retry", "需要重试")}
	w.pendingReactions = []TriggerReaction{reaction}
	w.pendingInstr = []UserInstruction{{At: time.Now(), Content: "补充指令"}}
	w.pendingExecResults = []ExecResultEvent{{ExecID: "exec-retry", ItemID: item.ID, Result: "执行结果"}}
	w.hasTrigger = true
	w.running[item.ID] = true
	w.mu.Unlock()

	w.adoptPending(item.ID)
	w.mu.Lock()
	if len(w.pendingReactions) != 1 || w.pendingReactions[0].MessageID != reaction.MessageID || !w.hasTrigger {
		got := append([]TriggerReaction(nil), w.pendingReactions...)
		hasTrigger := w.hasTrigger
		w.mu.Unlock()
		t.Fatalf("restored pending reactions = %#v, hasTrigger = %v", got, hasTrigger)
	}
	w.mu.Unlock()
	failedItem := engine.store.ItemSnapshot(item.ID)
	if len(failedItem.Messages) != 1 || len(failedItem.TriggerReactions) != 0 || len(failedItem.Instructions) != 0 || len(failedItem.ExecResults) != 0 {
		t.Fatalf("failed mutation polluted active item: messages=%d reactions=%d instructions=%d exec_results=%d",
			len(failedItem.Messages), len(failedItem.TriggerReactions), len(failedItem.Instructions), len(failedItem.ExecResults))
	}
	w.endRound(item.ID)
	w.mu.Lock()
	if w.timer == nil {
		w.mu.Unlock()
		t.Fatal("endRound did not reschedule restored trigger batch")
	}
	w.timer.Stop()
	w.timer = nil
	w.mu.Unlock()

	engine.store.SetFaultPersist(nil)
	w.adoptPending(item.ID)
	w.mu.Lock()
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
	pendingExecResults := append([]ExecResultEvent(nil), w.pendingExecResults...)
	w.mu.Unlock()
	got := engine.store.ItemSnapshot(item.ID)
	if len(got.Messages) != 2 || len(got.TriggerReactions) != 1 || got.TriggerReactions[0].MessageID != reaction.MessageID || len(got.Instructions) != 1 || len(got.ExecResults) != 0 {
		t.Fatalf("item after retry: messages=%d reactions=%#v instructions=%d exec_results=%d",
			len(got.Messages), got.TriggerReactions, len(got.Instructions), len(got.ExecResults))
	}
	if len(pendingExecResults) != 1 || pendingExecResults[0].ExecID != "exec-retry" {
		t.Fatalf("independent execution result was consumed during adoption: %#v", pendingExecResults)
	}
}

func TestDispatchRoundRestoresTriggerReactionWhenInitialPersistFails(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	engine.SetBatchWindow(time.Hour)
	persistErr := fmt.Errorf("injected persist failure")
	engine.store.SetFaultPersist(func() error { return persistErr })
	w := engine.workerFor(sub)
	message := testMessage("initial-persist-failure", "需要处理")
	reaction := TriggerReaction{MessageID: message.ID, Emoji: "收到", AddedAt: time.Now()}

	w.dispatchRound(sub, []platformapi.Message{message}, []TriggerReaction{reaction}, []string{message.ID}, nil, nil, true)
	if got := engine.store.ListInbox(); len(got) != 0 {
		t.Fatalf("failed UpsertItem leaked in-memory round: %#v", got)
	}
	w.mu.Lock()
	if len(w.pendingMsgs) != 1 || len(w.pendingReactions) != 1 || len(w.pendingTriggerIDs) != 1 || w.pendingTriggerIDs[0] != message.ID || !w.hasTrigger || w.timer == nil {
		state := struct {
			Messages   int
			Reactions  int
			HasTrigger bool
			HasTimer   bool
		}{len(w.pendingMsgs), len(w.pendingReactions), w.hasTrigger, w.timer != nil}
		w.mu.Unlock()
		t.Fatalf("restored dispatch state = %#v", state)
	}
	w.timer.Stop()
	w.timer = nil
	w.mu.Unlock()

	engine.store.SetFaultPersist(nil)
	w.flush()
	waitFor(t, roundTestTimeout, func() bool { return len(engine.store.ListInbox()) == 1 }, "retried trigger round")
	got := engine.store.ListInbox()[0]
	if len(got.TriggerReactions) != 1 || got.TriggerReactions[0].MessageID != reaction.MessageID {
		t.Fatalf("retried trigger reactions = %#v", got.TriggerReactions)
	}
}
