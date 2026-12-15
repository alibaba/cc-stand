package bridge

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func TestSessionRuntimeMetadataUnchangedSkipsPersistence(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const key = "subscription:stream:proxy"
	if err := store.SetSessionWithRuntimeMetadata(key, "sid", "prompt", "opencode", "config"); err != nil {
		t.Fatal(err)
	}
	writes := 0
	store.SetFaultPersist(func() error { writes++; return errors.New("synthetic write failure") })
	for i := 0; i < 100; i++ {
		if err := store.SetSessionWithRuntimeMetadata(key, "sid", "prompt", "opencode", "config"); err != nil {
			t.Fatal(err)
		}
	}
	if writes != 0 {
		t.Fatalf("unchanged metadata wrote %d times", writes)
	}
	if err := store.SetSessionWithRuntimeMetadata(key, "sid", "prompt", "opencode", "changed"); err == nil {
		t.Fatal("changed config skipped persistence")
	}
	if store.state.SessionConfigHashes[key] != "config" || writes != 1 {
		t.Fatal("failed update did not roll back")
	}
	store.SetFaultPersist(nil)
	if err := store.SetSessionWithRuntimeMetadata(key, "sid", "prompt", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.state.SessionConfigHashes[key]; ok || store.state.SessionAgents[key] != "opencode" {
		t.Fatal("empty config/agent semantics changed")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSessionWithRuntimeMetadata(key, "sid", "prompt", "", ""); !errors.Is(err, ErrStoreClosed) {
		t.Fatalf("closed store accepted no-op: %v", err)
	}
}

func TestSessionPersistenceFailureRollsBackInMemoryState(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	const key = "subscription:sub_test:proxy"
	if err := store.SetSessionWithRuntimeMetadata(key, "old-session", "old-hash", "codex", "old-config"); err != nil {
		t.Fatal(err)
	}
	store.SetFaultPersist(func() error { return fmt.Errorf("injected persist failure") })

	if err := store.SetSessionWithRuntimeMetadata(key, "new-session", "new-hash", "claudecode", "new-config"); err == nil {
		t.Fatal("SetSessionWithRuntimeMetadata unexpectedly succeeded with a persist failure")
	}
	assertStoredSessionState(t, store, key, "old-session", "old-hash", "codex")
	if got := store.state.SessionConfigHashes[key]; got != "old-config" {
		t.Fatalf("config hash after failed set = %q, want old-config", got)
	}

	if err := store.ClearSession(key); err == nil {
		t.Fatal("ClearSession unexpectedly succeeded with a persist failure")
	}
	assertStoredSessionState(t, store, key, "old-session", "old-hash", "codex")
	if got := store.state.SessionConfigHashes[key]; got != "old-config" {
		t.Fatalf("config hash after failed clear = %q, want old-config", got)
	}
}

func TestCloneStatePreservesNilAndNestedValues(t *testing.T) {
	src := &State{Sessions: map[string]string{"k": "v"}, Inbox: map[string]*InboxItem{}, VerifiedMentions: nil, Cursors: nil}
	got := cloneState(src)
	if !reflect.DeepEqual(src, got) {
		t.Fatalf("clone changed state: src=%#v got=%#v", src, got)
	}
	src.VerifiedMentions = map[string][]string{"sub": {"m1"}}
	src.Cursors = map[string][]string{"sub": {"c1", "c2"}}
	got = cloneState(src)
	if !reflect.DeepEqual(src, got) {
		t.Fatalf("clone changed non-nil nested state: src=%#v got=%#v", src, got)
	}
	got.VerifiedMentions["sub"][0] = "changed"
	if src.VerifiedMentions["sub"][0] != "m1" {
		t.Fatal("clone shares nested mention slice")
	}
}

func TestSessionRuntimeMetadataPersistsAndFencesLegacyOrChangedConfig(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	const key = "subscription:sub_test:proxy"
	if err := store.SetSessionWithRuntimeMetadata(key, "session-1", "prompt-1", "codex", "config-1"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if got := store.SessionWithRuntimeMetadata(key, "prompt-1", "codex", "config-1"); got != "session-1" {
		t.Fatalf("matching persisted session = %q, want session-1", got)
	}
	if got := store.SessionWithRuntimeMetadata(key, "prompt-1", "codex", "config-2"); got != "" {
		t.Fatalf("changed runtime config resumed %q", got)
	}
	snapshot := store.Snapshot()
	if snapshot.Sessions[key] != "" || snapshot.PromptHashes[key] != "" || snapshot.SessionAgents[key] != "" || snapshot.SessionConfigHashes[key] != "" {
		t.Fatalf("config mismatch left session metadata: %#v", snapshot)
	}

	if err := store.SetSessionWithHashAndAgent(key, "legacy-session", "prompt-1", "codex"); err != nil {
		t.Fatal(err)
	}
	if got := store.SessionWithRuntimeMetadata(key, "prompt-1", "codex", "config-1"); got != "" {
		t.Fatalf("legacy record without runtime fingerprint resumed %q", got)
	}
}

func TestSessionMetadataMismatchSaveFailureRollsBack(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const key = "subscription:s:proxy"
	if err := store.SetSessionWithRuntimeMetadata(key, "sid", "p1", "codex", "c1"); err != nil {
		t.Fatal(err)
	}
	store.SetFaultPersist(func() error { return fmt.Errorf("injected persist failure") })
	if _, err := store.SessionWithRuntimeMetadataChecked(key, "p1", "codex", "c2"); err == nil {
		t.Fatal("expected durable mismatch failure")
	}
	assertStoredSessionState(t, store, key, "sid", "p1", "codex")
}

func TestMigrateSubscriptionMetadataUsesRealKeysAndRejectsConflicts(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SetSessionWithRuntimeMetadata("subscription:old:proxy", "sid-old", "p-old", "codex", "c-old"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSessionWithRuntimeMetadata("subscription:new:proxy", "sid-new", "p-new", "codex", "c-new"); err != nil {
		t.Fatal(err)
	}
	before := store.Snapshot()
	stats, err := store.MigrateSubscriptionID("old", "new")
	if err == nil || stats.Errors != 1 {
		t.Fatalf("conflicting session metadata migration = stats:%+v err:%v", stats, err)
	}
	if after := store.Snapshot(); !reflect.DeepEqual(after, before) {
		t.Fatalf("conflicting migration changed session metadata:\nbefore=%#v\nafter=%#v", before, after)
	}
}

func TestMigrateSubscriptionIDSaveFailureRollsBack(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SetSessionWithRuntimeMetadata("subscription:old:proxy", "sid", "p", "codex", "c"); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	store.state.VerifiedMentions = map[string][]string{"old": {"m1", "m2"}}
	store.state.Inbox["nested"] = &InboxItem{Message: platformapi.Message{ID: "nested"}}
	before := cloneState(store.state)
	store.mu.Unlock()
	store.migrationSave = func(*State) error { return fmt.Errorf("injected persist failure") }
	if _, err := store.MigrateSubscriptionID("old", "new"); err == nil {
		t.Fatal("expected migration save error")
	}
	if got := store.SessionWithRuntimeMetadata("subscription:old:proxy", "p", "codex", "c"); got != "sid" {
		t.Fatalf("old metadata after rollback = %q", got)
	}
	if got := store.SessionWithRuntimeMetadata("subscription:new:proxy", "p", "codex", "c"); got != "" {
		t.Fatalf("new metadata after rollback = %q", got)
	}
	store.mu.Lock()
	if !reflect.DeepEqual(store.state, before) {
		t.Fatalf("state changed after failed migration: before=%#v after=%#v", before, store.state)
	}
	store.mu.Unlock()
}

func TestMigrateSubscriptionIDRenameFailureRollsBackStateAndFiles(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SetSessionWithRuntimeMetadata("subscription:old:proxy", "sid", "p", "codex", "c"); err != nil {
		t.Fatal(err)
	}
	msg := filepath.Join(dir, "messages")
	if err := os.MkdirAll(msg, 0o755); err != nil {
		t.Fatal(err)
	}
	oldFile, newFile := filepath.Join(msg, "old.json"), filepath.Join(msg, "new.json")
	if err := os.WriteFile(oldFile, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	subs := filepath.Join(dir, "subscriptions")
	if err := os.MkdirAll(filepath.Join(subs, "old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(subs, "new"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subs, "new", "block"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = store.MigrateSubscriptionID("old", "new")
	if err == nil || !strings.Contains(err.Error(), "rename subscription directory") {
		t.Fatalf("error=%v", err)
	}
	if _, e := os.Stat(oldFile); e != nil {
		t.Fatal(e)
	}
	if _, e := os.Stat(newFile); !os.IsNotExist(e) {
		t.Fatalf("new message file exists: %v", e)
	}
	if got := store.SessionWithRuntimeMetadata("subscription:old:proxy", "p", "codex", "c"); got != "sid" {
		t.Fatalf("session=%q", got)
	}
	_ = store.Close()
	reloaded, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reloaded.Close()
	if got := reloaded.SessionWithRuntimeMetadata("subscription:old:proxy", "p", "codex", "c"); got != "sid" {
		t.Fatalf("reloaded session=%q", got)
	}
	if got := reloaded.SessionWithRuntimeMetadata("subscription:new:proxy", "p", "codex", "c"); got != "" {
		t.Fatalf("new session residue=%q", got)
	}
}

func TestMigrateExecutionSessionKeysSaveFailureRollsBack(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SetSessionWithRuntimeMetadata("subscription:old:execution", "sid", "p", "codex", "c"); err != nil {
		t.Fatal(err)
	}
	store.SetFaultPersist(func() error { return fmt.Errorf("injected persist failure") })
	if _, err := store.MigrateExecutionSessionKeys(func(string) string { return "/tmp/work" }); err == nil {
		t.Fatal("expected migration save error")
	}
	if got := store.SessionWithRuntimeMetadata("subscription:old:execution", "p", "codex", "c"); got != "sid" {
		t.Fatalf("old execution metadata after rollback = %q", got)
	}
}

func TestAdoptOrphanItemsSaveFailureRollsBack(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	item := &InboxItem{ID: "i", SubscriptionID: "old", Source: dingconfig.SourceConfig{Type: "user", Target: "u"}}
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	before := store.Snapshot()
	store.migrationSave = func(*State) error { return fmt.Errorf("injected persist failure") }
	if _, err := store.AdoptOrphanItems(map[string]bool{"new": true}, func(dingconfig.SourceConfig) string { return "new" }); err == nil || !strings.Contains(err.Error(), "save adopted orphan") {
		t.Fatalf("error=%v", err)
	}
	if !reflect.DeepEqual(before, store.Snapshot()) {
		t.Fatal("memory state changed")
	}
	_ = store.Close()
	reloaded, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reloaded.Close()
	if got := reloaded.Snapshot().Inbox["i"].SubscriptionID; got != "old" {
		t.Fatalf("reloaded item=%q", got)
	}
}

func assertStoredSessionState(t *testing.T, store *Store, key, sessionID, promptHash, agentType string) {
	t.Helper()
	store.mu.Lock()
	defer store.mu.Unlock()
	if got := store.state.Sessions[key]; got != sessionID {
		t.Fatalf("session = %q, want %q", got, sessionID)
	}
	if got := store.state.PromptHashes[key]; got != promptHash {
		t.Fatalf("prompt hash = %q, want %q", got, promptHash)
	}
	if got := store.state.SessionAgents[key]; got != agentType {
		t.Fatalf("agent type = %q, want %q", got, agentType)
	}
}
