package bridge

import (
	"testing"
	"time"
)

func TestPollStartTimeUsesCursorWithOverlap(t *testing.T) {
	now := time.Date(2026, 6, 24, 12, 0, 0, 0, time.UTC)
	cursorTime := now.Add(-30 * time.Second)
	got := pollStartTime(now, 10*time.Second, PollCursor{
		TimestampUnixMilli: cursorTime.UnixMilli(),
		MessageID:          "m1",
	})
	want := cursorTime.Add(-10 * time.Second)
	if !got.Equal(want) {
		t.Fatalf("pollStartTime = %s, want %s", got, want)
	}
}

func TestPollStartTimeWithoutCursorUsesColdStartLookback(t *testing.T) {
	now := time.Date(2026, 6, 24, 12, 0, 0, 0, time.UTC)
	got := pollStartTime(now, 10*time.Second, PollCursor{})
	want := now.Add(-time.Minute)
	if !got.Equal(want) {
		t.Fatalf("pollStartTime = %s, want %s", got, want)
	}
}

func TestConversationScanStartTimePrefersCoverageThenLegacyPollCursor(t *testing.T) {
	now := time.Date(2026, 8, 20, 17, 21, 5, 0, time.UTC)
	poll := PollCursor{TimestampUnixMilli: now.Add(-4 * time.Minute).UnixMilli(), MessageID: "processed"}
	coverage := now.Add(-2 * time.Minute)
	if got, want := conversationScanStartTime(now, time.Second, coverage.UnixMilli(), poll), coverage.Add(-2*time.Second); !got.Equal(want) {
		t.Fatalf("coverage start = %s, want %s", got, want)
	}
	if got, want := conversationScanStartTime(now, time.Second, 0, poll), time.UnixMilli(poll.TimestampUnixMilli).Add(-2*time.Second); !got.Equal(want) {
		t.Fatalf("legacy poll start = %s, want %s", got, want)
	}
	if got, want := conversationScanStartTime(now, time.Second, 0, PollCursor{}), now.Add(-time.Minute); !got.Equal(want) {
		t.Fatalf("cold start = %s, want current cold window %s", got, want)
	}
}

func TestStorePollCursorPersistsAndMigrates(t *testing.T) {
	store := newTestStore(t)
	cursor := PollCursor{TimestampUnixMilli: 12345, MessageID: "m1"}
	if err := store.SetPollCursor("old-sub", cursor); err != nil {
		t.Fatal(err)
	}
	if err := store.SetConversationScanCursor("old-sub", 12000); err != nil {
		t.Fatal(err)
	}
	if got := store.PollCursor("old-sub"); got != cursor {
		t.Fatalf("PollCursor = %+v, want %+v", got, cursor)
	}

	if stats, err := store.MigrateSubscriptionID("old-sub", "new-sub"); err != nil || stats.Migrated != 0 {
		t.Fatalf("MigrateSubscriptionID migrated inbox items = %+v, want 0", stats)
	}
	if got := store.PollCursor("new-sub"); got != cursor {
		t.Fatalf("new PollCursor = %+v, want %+v", got, cursor)
	}
	if got := store.PollCursor("old-sub"); got != (PollCursor{}) {
		t.Fatalf("old PollCursor = %+v, want zero", got)
	}
	if got := store.ConversationScanCursor("new-sub"); got != 12000 {
		t.Fatalf("new ConversationScanCursor = %d, want 12000", got)
	}
	if got := store.ConversationScanCursor("old-sub"); got != 0 {
		t.Fatalf("old ConversationScanCursor = %d, want zero", got)
	}
}

func TestStoreConversationScanCursorPersistsMonotonically(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetConversationScanCursor("sub", 12345); err != nil {
		t.Fatal(err)
	}
	if err := store.SetConversationScanCursor("sub", 12000); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if got := store.ConversationScanCursor("sub"); got != 12345 {
		t.Fatalf("ConversationScanCursor() = %d, want 12345", got)
	}
}

func TestStoreProfileIngestCursorPersists(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	key := profileIngestKey("dingtalkdws", "corp-external")
	if err := store.SetProfileIngestCursor(key, 12345); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if got := store.ProfileIngestCursor(key); got != 12345 {
		t.Fatalf("ProfileIngestCursor() = %d, want 12345", got)
	}
}
