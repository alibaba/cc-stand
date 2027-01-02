package bridge

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

func TestArchiveListDoesNotHoldMutationLockWhileWaitingForReader(t *testing.T) {
	testConcurrentArchiveMutation(t, func(store *Store) []*InboxItem {
		return store.ListInboxForSubscriptionIncludingArchived("sub")
	})
}

func TestInboxTimelineConcurrentArchiveMutation(t *testing.T) {
	testConcurrentArchiveMutation(t, func(store *Store) []*InboxItem {
		page, err := store.inboxTimelinePage(t.Context(), "sub", "", "", 1, func(_, _, _ string, _ uint64) bool { return true })
		if err != nil {
			t.Error(err)
		}
		return page.Items
	})
}

func testConcurrentArchiveMutation(t *testing.T, list func(*Store) []*InboxItem) {
	t.Helper()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	insertEvictionFixture(t, store, evictionFixtureItem("archived", "sub", StatusIgnored, time.Now().Add(-10*24*time.Hour)))
	if _, err := store.EvictTerminalInbox(time.Now().Add(-7 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	reader := store.db.readDB
	var held []*sql.Conn
	for i := 0; i < 2; i++ {
		conn, err := reader.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
		defer conn.Close()
	}
	waiting := reader.Stats().WaitCount
	done := make(chan []*InboxItem, 1)
	go func() { done <- list(store) }()
	deadline := time.Now().Add(3 * time.Second)
	for reader.Stats().WaitCount == waiting {
		if time.Now().After(deadline) {
			t.Fatal("archive read did not reach reader pool")
		}
		time.Sleep(time.Millisecond)
	}
	written := make(chan error, 1)
	go func() {
		_, err := store.MutateItem("archived", func(i *InboxItem) { i.Error = "new committed value" })
		written <- err
	}()
	select {
	case err := <-written:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("archive reader blocked an independent mutation")
	}
	for _, conn := range held {
		_ = conn.Close()
	}
	select {
	case items := <-done:
		if len(items) != 1 || items[0].Error != "new committed value" {
			t.Fatalf("latest resident snapshot missing: %+v", items)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("archive list did not finish")
	}
}

func TestArchiveSubscriptionFilterDoesNotDecodeOtherSubscriptions(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	insertEvictionFixture(t, store, evictionFixtureItem("archived", "selected", StatusIgnored, time.Now().Add(-10*24*time.Hour)))
	if _, err := store.EvictTerminalInbox(time.Now().Add(-7 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Valid JSON with a field that cannot be decoded as an InboxItem. A scoped
	// list must not even attempt to decode another subscription's full payload.
	_, err = store.db.db.Exec(`INSERT INTO inbox(id,data) VALUES(?,?)`, "unrelated", `{"id":"unrelated","subscription_id":"other","revision":"invalid"}`)
	if err != nil {
		t.Fatal(err)
	}
	items := store.ListInboxForSubscriptionIncludingArchived("selected")
	if len(items) != 1 || items[0].ID != "archived" {
		t.Fatalf("scoped archive lost: %+v", items)
	}
}

func TestArchiveReaderIsReadOnlyAndClosedWithStore(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reader := store.db.readDB
	if _, err := reader.Exec(`DELETE FROM inbox`); err == nil {
		t.Fatal("archive reader accepted a write")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := reader.Ping(); err == nil {
		t.Fatal("archive reader leaked after close")
	}
	if got := store.ListInboxIncludingArchived(); len(got) != 0 {
		t.Fatalf("post-close list: %+v", got)
	}
}

func TestArchiveReaderHandlesRelativeAndEscapedPaths(t *testing.T) {
	t.Chdir(t.TempDir())
	store, err := NewStore("synthetic 状态 # %")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	insertEvictionFixture(t, store, evictionFixtureItem("archived", "sub", StatusIgnored, time.Now().Add(-10*24*time.Hour)))
	if _, err := store.EvictTerminalInbox(time.Now().Add(-7 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	items := store.ListInboxForSubscriptionIncludingArchived("sub")
	if len(items) != 1 || items[0].ID != "archived" {
		t.Fatalf("reader opened a different database: %+v", items)
	}
}
