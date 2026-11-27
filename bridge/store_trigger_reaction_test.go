package bridge

import (
	"testing"
	"time"
)

func TestStoreRestoresTriggerReactionCleanupState(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Round(0)
	item := &InboxItem{
		ID: "round-with-reaction", SubscriptionID: "sub", Status: StatusDraft,
		CreatedAt: now, UpdatedAt: now,
		TriggerReactions: []TriggerReaction{{
			MessageID: "message-1", OpenMessageID: "open-message-1", ConversationID: "conversation-1",
			Emoji: "收到", AddedAt: now, RemoveAttempts: 1, LastError: "temporary failure",
		}},
	}
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reloaded, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reloaded.Close() })
	got := reloaded.ItemSnapshot(item.ID)
	if got == nil || len(got.TriggerReactions) != 1 {
		t.Fatalf("reloaded item = %#v", got)
	}
	reaction := got.TriggerReactions[0]
	if reaction.MessageID != "message-1" || reaction.OpenMessageID != "open-message-1" || reaction.ConversationID != "conversation-1" || reaction.Emoji != "收到" || reaction.RemoveAttempts != 1 || reaction.LastError != "temporary failure" {
		t.Fatalf("reloaded trigger reaction = %#v", reaction)
	}

	got.TriggerReactions[0].Emoji = "赞"
	if persisted := reloaded.ItemSnapshot(item.ID).TriggerReactions[0].Emoji; persisted != "收到" {
		t.Fatalf("ItemSnapshot leaked trigger reaction mutation: %q", persisted)
	}
}
