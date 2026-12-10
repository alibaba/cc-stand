package bridge

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

func storeTalkFixture(id, profile, peer string) *TalkRecord {
	on := true
	return &TalkRecord{
		ID: id, RequestID: "request-" + id, Fingerprint: "fingerprint-" + id,
		State: "active", Generation: 1,
		Origin: TalkOrigin{AgentType: "codex", SessionID: "synthetic-app-thread", WorkDir: "/synthetic/project"},
		Subscription: dingconfig.SubscriptionConfig{
			ID: id, Platform: "dingtalkdws", Enabled: &on,
			Source:          dingconfig.SourceConfig{Type: "user", TargetOpenID: peer, Profile: profile},
			SendPolicy:      dingconfig.SendPolicyApproval,
			TriggerKeywords: []string{"synthetic-keyword"},
		},
		HistorySubscriptionID: id,
		CreatedAt:             time.Unix(1700000000, 0).UTC(), ExpiresAt: time.Unix(1700086400, 0).UTC(),
		SendRequests:   map[string]TalkSendRecord{"initial": {RequestID: "initial", BodyHash: "synthetic-hash", ItemID: id + "-initial"}},
		SeenMessageIDs: map[string]bool{"synthetic-peer-message": true},
		Pending:        []TalkMessageRef{{ID: "synthetic-peer-message"}},
		Delivery:       &TalkDelivery{EventID: "synthetic-event", MessageIDs: []string{"synthetic-peer-message"}, Generation: 1},
		CloseRequests:  map[string]TalkCloseRecord{},
	}
}

func newTalkTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func talkTestItem(id, talkID string) *InboxItem {
	item := probeItem(id, talkID, "synthetic-message-"+id)
	item.TalkID, item.TalkGeneration = talkID, 1
	return item
}

func TestStoreTalkCreateAtomicAndDetached(t *testing.T) {
	s := newTalkTestStore(t)
	record := storeTalkFixture("talk-a", "corp-a", "peer-a")
	item := talkTestItem("talk-item", record.ID)
	fault := errors.New("injected talk persist failure")
	s.SetFaultPersist(func() error { return fault })
	if created, err := s.CreateTalk(record, item); created || !errors.Is(err, fault) {
		t.Fatalf("failed create = %v, %v", created, err)
	}
	if s.Talk(record.ID) != nil || s.ItemSnapshot(item.ID) != nil || s.MessageInInbox(record.ID, item.Message.ID) {
		t.Fatal("failed create published talk, inbox, or message index")
	}
	s.SetFaultPersist(nil)
	if created, err := s.CreateTalk(record, item); !created || err != nil {
		t.Fatalf("create = %v, %v", created, err)
	}
	if !s.MessageInInbox(record.ID, item.Message.ID) {
		t.Fatal("committed talk inbox missing durable message index")
	}
	record.Pending[0].ID = "changed"
	record.SendRequests["initial"] = TalkSendRecord{}
	record.SeenMessageIDs["changed"] = true
	record.Delivery.MessageIDs[0] = "changed"
	record.Subscription.TriggerKeywords[0] = "changed"
	*record.Subscription.Enabled = false
	snapshot := s.Talk(record.ID)
	if snapshot.Pending[0].ID != "synthetic-peer-message" || snapshot.SendRequests["initial"].BodyHash == "" || snapshot.SeenMessageIDs["changed"] || snapshot.Delivery.MessageIDs[0] == "changed" || snapshot.Subscription.TriggerKeywords[0] == "changed" || !*snapshot.Subscription.Enabled {
		t.Fatal("caller-owned create data escaped into the committed talk")
	}
	snapshot.Pending[0].ID = "snapshot changed"
	snapshot.Delivery.MessageIDs[0] = "snapshot changed"
	if got := s.Talk(record.ID); got.Pending[0].ID != "synthetic-peer-message" || got.Delivery.MessageIDs[0] != "synthetic-peer-message" {
		t.Fatal("snapshot read exposed mutable talk data")
	}
}

func TestStoreTalkReplayAndRouteOwnership(t *testing.T) {
	s := newTalkTestStore(t)
	a := storeTalkFixture("talk-a", "corp-a", "peer-a")
	if _, err := s.CreateTalk(a); err != nil {
		t.Fatal(err)
	}
	s.SetFaultPersist(func() error { return errors.New("replay must not persist") })
	if created, err := s.CreateTalk(a, talkTestItem("never-inserted", a.ID)); created || err != nil {
		t.Fatalf("replay = %v, %v", created, err)
	}
	if s.ItemSnapshot("never-inserted") != nil {
		t.Fatal("request replay inserted an extra inbox item")
	}
	s.SetFaultPersist(nil)
	changed := cloneTalkRecord(a)
	changed.Fingerprint = "different"
	if _, err := s.CreateTalk(changed); err == nil {
		t.Fatal("same ID accepted a different request fingerprint")
	}
	b := storeTalkFixture("talk-b", "corp-a", "peer-a")
	if created, err := s.CreateTalk(b); created || err == nil {
		t.Fatalf("past wall-clock expiry released active route: %v, %v", created, err)
	}
	c := storeTalkFixture("talk-c", "corp-b", "peer-a")
	if created, err := s.CreateTalk(c); !created || err != nil {
		t.Fatalf("different profile did not retain isolation: %v, %v", created, err)
	}
	if _, err := s.MutateTalk(a.ID, func(r *TalkRecord) error { r.State = "closed"; return nil }); err != nil {
		t.Fatal(err)
	}
	if created, err := s.CreateTalk(b); !created || err != nil {
		t.Fatalf("persisted close did not release route: %v, %v", created, err)
	}
	if _, err := s.MutateTalk(a.ID, func(r *TalkRecord) error { r.State = "active"; return nil }); err == nil {
		t.Fatal("mutator bypassed active route ownership")
	}
}

func TestStoreTalkMutationRollbackAndCallbackIsolation(t *testing.T) {
	s := newTalkTestStore(t)
	a := storeTalkFixture("talk-a", "corp-a", "peer-a")
	if _, err := s.CreateTalk(a); err != nil {
		t.Fatal(err)
	}
	fault := errors.New("callback failed")
	if _, err := s.MutateTalk(a.ID, func(r *TalkRecord) error { r.Generation++; r.Pending[0].ID = "changed"; return fault }); !errors.Is(err, fault) {
		t.Fatal(err)
	}
	if got := s.Talk(a.ID); got.Generation != 1 || got.Pending[0].ID != "synthetic-peer-message" {
		t.Fatal("callback failure mutated the live record")
	}
	s.SetFaultPersist(func() error { return fault })
	if _, err := s.MutateTalk(a.ID, func(r *TalkRecord) error { r.Generation++; return nil }, talkTestItem("not-committed", a.ID)); !errors.Is(err, fault) {
		t.Fatal(err)
	}
	s.SetFaultPersist(nil)
	if s.Talk(a.ID).Generation != 1 || s.ItemSnapshot("not-committed") != nil {
		t.Fatal("persist failure published mutation or inbox item")
	}
	var callbackRef *TalkRecord
	updated, err := s.MutateTalk(a.ID, func(r *TalkRecord) error { callbackRef = r; r.Generation++; return nil })
	if err != nil {
		t.Fatal(err)
	}
	callbackRef.Generation = 100
	callbackRef.Pending[0].ID = "changed"
	updated.Generation = 200
	if got := s.Talk(a.ID); got.Generation != 2 || got.Pending[0].ID != "synthetic-peer-message" {
		t.Fatal("callback or return value can mutate committed state")
	}
	if _, err := s.MutateTalk("missing", nil); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing mutation error = %v", err)
	}
}

func TestStoreTalkSQLiteFailureRollsBackAllRows(t *testing.T) {
	s := newTalkTestStore(t)
	a := storeTalkFixture("talk-a", "corp-a", "peer-a")
	if _, err := s.CreateTalk(a); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.db.Exec(`CREATE TRIGGER reject_talk_item BEFORE INSERT ON inbox WHEN NEW.id = 'blocked-item' BEGIN SELECT RAISE(ABORT, 'injected inbox failure'); END`); err != nil {
		t.Fatal(err)
	}
	_, err := s.MutateTalk(a.ID, func(r *TalkRecord) error { r.Generation++; return nil }, talkTestItem("good-item", a.ID), talkTestItem("blocked-item", a.ID))
	if err == nil {
		t.Fatal("expected inbox insert failure")
	}
	if s.Talk(a.ID).Generation != 1 || s.ItemSnapshot("good-item") != nil || s.ItemSnapshot("blocked-item") != nil || s.MessageInInbox(a.ID, "synthetic-message-good-item") {
		t.Fatal("failed SQL transaction published memory or indexes")
	}
	var count int
	if err := s.db.db.QueryRow("SELECT count(*) FROM inbox WHERE id IN ('good-item', 'blocked-item')").Scan(&count); err != nil || count != 0 {
		t.Fatalf("partial inbox rows: count=%d err=%v", count, err)
	}
	var generation int
	if err := s.db.db.QueryRow("SELECT json_extract(value, '$.\"talk-a\".generation') FROM kv WHERE key='talks'").Scan(&generation); err != nil || generation != 1 {
		t.Fatalf("KV escaped rollback: generation=%d err=%v", generation, err)
	}
}

func TestStoreTalkReopenFullSaveAndTargetedPersistence(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a := storeTalkFixture("talk-a", "corp-a", "peer-a")
	a.ScanCursor, a.SendStartedAt = 100, 90
	item := talkTestItem("initial-item", a.ID)
	if _, err := s.CreateTalk(a, item); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.db.Exec(`CREATE TRIGGER reject_unrelated_kv BEFORE UPDATE ON kv WHEN NEW.key = 'sessions' BEGIN SELECT RAISE(ABORT, 'unrelated category rewritten'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MutateTalk(a.ID, func(r *TalkRecord) error { r.Generation = 2; r.Delivery.TurnID = "synthetic-turn"; return nil }); err != nil {
		t.Fatalf("talk mutation rewrote an unrelated KV category: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got := s.Talk(a.ID)
	if got == nil || got.Generation != 2 || got.ScanCursor != 100 || got.SendStartedAt != 90 || got.Delivery.TurnID != "synthetic-turn" || !got.SeenMessageIDs["synthetic-peer-message"] {
		t.Fatalf("reopened record = %#v", got)
	}
	if got := s.ItemSnapshot(item.ID); got == nil || got.TalkID != a.ID || got.TalkGeneration != 1 {
		t.Fatalf("reopened talk item = %#v", got)
	}
	if !s.MessageInInbox(a.ID, item.Message.ID) {
		t.Fatal("reopened inbox message index missing")
	}
}

func TestStoreTalkConcurrentDedupAndMutation(t *testing.T) {
	s := newTalkTestStore(t)
	a := storeTalkFixture("talk-a", "corp-a", "peer-a")
	var creates atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			created, err := s.CreateTalk(a, talkTestItem("same-initial", a.ID))
			if err != nil {
				t.Error(err)
			}
			if created {
				creates.Add(1)
			}
		}()
	}
	wg.Wait()
	if creates.Load() != 1 {
		t.Fatalf("created %d records for one request", creates.Load())
	}
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := s.MutateTalk(a.ID, func(r *TalkRecord) error {
				r.Generation++
				r.SendRequests[fmt.Sprint(i)] = TalkSendRecord{RequestID: fmt.Sprint(i)}
				return nil
			}); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if got := s.Talk(a.ID); got.Generation != 17 || len(got.SendRequests) != 17 {
		t.Fatalf("lost concurrent update: generation=%d requests=%d", got.Generation, len(got.SendRequests))
	}
}

func TestStoreTalkConcurrentSourceClaims(t *testing.T) {
	s := newTalkTestStore(t)
	var creates atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			created, _ := s.CreateTalk(storeTalkFixture(fmt.Sprintf("talk-%02d", i), "corp-a", "same-peer"))
			if created {
				creates.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if creates.Load() != 1 || len(s.Talks()) != 1 {
		t.Fatalf("concurrent source claims created %d records", creates.Load())
	}
}

func TestStoreTalkRejectsUnserializableMutation(t *testing.T) {
	s := newTalkTestStore(t)
	a := storeTalkFixture("talk-a", "corp-a", "peer-a")
	if _, err := s.CreateTalk(a); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MutateTalk(a.ID, func(r *TalkRecord) error {
		r.Generation++
		r.Subscription.Proxy.Options = map[string]any{"invalid": make(chan int)}
		return nil
	}); err == nil {
		t.Fatal("unserializable mutation reported success")
	}
	if got := s.Talk(a.ID); got.Generation != 1 || got.Subscription.Proxy.Options != nil {
		t.Fatal("failed serialization published candidate state")
	}
}

func TestStoreTalkSortedSnapshotsAndClosedStore(t *testing.T) {
	s := newTalkTestStore(t)
	for _, id := range []string{"talk-c", "talk-b", "talk-a"} {
		r := storeTalkFixture(id, "corp", id)
		if id == "talk-c" {
			r.CreatedAt = r.CreatedAt.Add(time.Second)
		}
		if _, err := s.CreateTalk(r); err != nil {
			t.Fatal(err)
		}
	}
	all := s.Talks()
	if len(all) != 3 || all[0].ID != "talk-a" || all[1].ID != "talk-b" || all[2].ID != "talk-c" {
		t.Fatalf("talk ordering = %#v", all)
	}
	all[0].Pending[0].ID = "changed"
	if s.Talk("talk-a").Pending[0].ID == "changed" {
		t.Fatal("Talks exposed live state")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTalk(storeTalkFixture("talk-d", "corp", "peer")); !errors.Is(err, ErrStoreClosed) {
		t.Fatalf("closed create error = %v", err)
	}
	if _, err := s.MutateTalk("talk-a", nil); !errors.Is(err, ErrStoreClosed) {
		t.Fatalf("closed mutation error = %v", err)
	}
}
