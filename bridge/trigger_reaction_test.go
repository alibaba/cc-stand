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

func TestCleanupTriggerReactionsHonorsContextCancellation(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	bin := filepath.Join(t.TempDir(), "dws")
	script := "#!/bin/sh\nsleep 5\necho '{\"result\":{}}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": bin, "discover_profiles": false})
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-trigger"}
		i.TriggerReactions = []TriggerReaction{{
			MessageID: "message", OpenMessageID: "open-message", ConversationID: "cid-trigger",
			Emoji: "收到", AddedAt: time.Now(),
		}}
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	started := time.Now()
	engine.cleanupTriggerReactions(ctx, sub, itemID)
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("canceled cleanup took %s", elapsed)
	}
	got := engine.store.ItemSnapshot(itemID).TriggerReactions[0]
	if got.RemovedAt != nil || got.RemoveAttempts != 0 || got.LastError != "" {
		t.Fatalf("canceled-before-attempt reaction state = %#v", got)
	}
}

func TestTriggerReactionLockRejectsCancellationWhileWaiting(t *testing.T) {
	engine, _, _ := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	message := platformapi.Message{ID: "same", ConversationID: "conversation"}
	release, ok := engine.acquireTriggerReaction(context.Background(), message)
	if !ok {
		t.Fatal("initial reaction lock was not acquired")
	}
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	acquired := make(chan bool, 1)
	go func() {
		_, ok := engine.acquireTriggerReaction(ctx, message)
		acquired <- ok
	}()

	cancel()
	select {
	case got := <-acquired:
		if got {
			t.Fatal("lock acquired after context cancellation")
		}
	case <-time.After(time.Second):
		t.Fatal("canceled lock wait did not finish")
	}
}

func TestTriggerReactionLocksAreScopedByMessage(t *testing.T) {
	engine, _, _ := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	first := platformapi.Message{ID: "first", ConversationID: "conversation"}
	second := platformapi.Message{ID: "second", ConversationID: "conversation"}
	releaseFirst, ok := engine.acquireTriggerReaction(context.Background(), first)
	if !ok {
		t.Fatal("first reaction lock was not acquired")
	}

	done := make(chan struct{})
	go func() {
		releaseSecond, ok := engine.acquireTriggerReaction(context.Background(), second)
		if !ok {
			return
		}
		releaseSecond()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		releaseFirst()
		t.Fatal("unrelated message reaction was blocked by another message lock")
	}
	releaseFirst()
	engine.triggerReactionLocksMu.Lock()
	defer engine.triggerReactionLocksMu.Unlock()
	if len(engine.triggerReactionLocks) != 0 {
		t.Fatalf("released reaction locks retained entries: %#v", engine.triggerReactionLocks)
	}
}

func TestCleanupTriggerReactionRecordsCanceledInFlightAttempt(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	bin := filepath.Join(t.TempDir(), "dws")
	callsPath := filepath.Join(t.TempDir(), "calls")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\nexec sleep 5\n", callsPath)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": bin, "discover_profiles": false})
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-trigger"}
		i.TriggerReactions = []TriggerReaction{{
			MessageID: "message", OpenMessageID: "open-message", ConversationID: "cid-trigger",
			Emoji: "收到", AddedAt: time.Now(),
		}}
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		engine.cleanupTriggerReactions(ctx, sub, itemID)
		close(done)
	}()
	for deadline := time.Now().Add(3 * time.Second); ; {
		data, _ := os.ReadFile(callsPath)
		if strings.Contains(string(data), "remove-emoji") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cleanup command did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("in-flight cleanup ignored cancellation")
	}
	got := engine.store.ItemSnapshot(itemID).TriggerReactions[0]
	if got.RemovedAt != nil || got.RemoveAttempts != 1 || got.LastError == "" {
		t.Fatalf("canceled in-flight reaction state = %#v", got)
	}
}
