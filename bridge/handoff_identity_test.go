package bridge

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
)

func TestHandoffIdentityStableAcrossRepeatedLookup(t *testing.T) {
	dir := t.TempDir()
	sub, item, task := "sub-handoff", "item-origin-1", "把导出改成异步并支持进度查询"
	first, err := EnsureHandoffIdentity(dir, sub, item, task)
	if err != nil {
		t.Fatal(err)
	}
	second, err := EnsureHandoffIdentity(dir, sub, item, task)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("identity changed across repeated lookup: %q vs %q", first, second)
	}
	if !strings.HasPrefix(first, handoffIdentityPrefix) {
		t.Fatalf("identity %q missing prefix %q", first, handoffIdentityPrefix)
	}
	if strings.Contains(first, item) || strings.Contains(first, "exec-") {
		t.Fatalf("identity %q looks derived from item/exec id", first)
	}
}

func TestHandoffIdentityTwoTasksOnOneMessageGetTwoIDs(t *testing.T) {
	dir := t.TempDir()
	sub, item := "sub-handoff", "item-origin-2"
	first, err := EnsureHandoffIdentity(dir, sub, item, "任务甲：导出改异步")
	if err != nil {
		t.Fatal(err)
	}
	second, err := EnsureHandoffIdentity(dir, sub, item, "任务乙：对账脚本迁调度")
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatalf("two independent tasks shared identity %q", first)
	}
	again, err := EnsureHandoffIdentity(dir, sub, item, "任务甲：导出改异步")
	if err != nil {
		t.Fatal(err)
	}
	if again != first {
		t.Fatalf("first task identity changed: %q vs %q", first, again)
	}
}

// Pins the legacy store key before any stable-key work: subscription, source
// item, and the task fingerprint all participate, and a different source item
// mints a different request id even when the task text matches.
func TestHandoffIdentityLegacyKeyIncludesItemAndTaskFingerprint(t *testing.T) {
	dir := t.TempDir()
	sub, item, task := "sub-handoff", "item-origin-3", "  标题与正文  "
	id, err := EnsureHandoffIdentity(dir, "  "+sub+"  ", "  "+item+"  ", task)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(handoffIdentityPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	var store handoffIdentityFile
	if err := json.Unmarshal(raw, &store); err != nil {
		t.Fatal(err)
	}
	wantKey := handoffIdentityKey(sub, item, task)
	rec, ok := store.Records[wantKey]
	if !ok {
		t.Fatalf("legacy key %q missing; records=%v", wantKey, store.Records)
	}
	if rec.Identity != id || rec.SubscriptionID != sub || rec.ItemID != item {
		t.Fatalf("record = %#v, want identity %q sub %q item %q", rec, id, sub, item)
	}
	if rec.TaskFingerprint != handoffTaskFingerprint(task) || len(rec.TaskFingerprint) != 32 {
		t.Fatalf("fingerprint = %q", rec.TaskFingerprint)
	}
	parts := strings.Split(wantKey, "|")
	if len(parts) != 3 || parts[0] != sub || parts[1] != item || parts[2] != rec.TaskFingerprint {
		t.Fatalf("key shape = %q", wantKey)
	}
	otherItem, err := EnsureHandoffIdentity(dir, sub, "item-origin-4", task)
	if err != nil {
		t.Fatal(err)
	}
	if otherItem == id {
		t.Fatal("different source item reused the legacy request id")
	}
}

func TestHandoffStableKeyReusesIDAcrossTasksAndRestart(t *testing.T) {
	dir := t.TempDir()
	sub, key := "sub-handoff", "  mr-30272985  "
	firstTask := `["新建CR","请评审"]`
	first, err := EnsureStableHandoffIdentity(dir, sub, key, firstTask)
	if err != nil {
		t.Fatal(err)
	}
	again, err := EnsureStableHandoffIdentity(dir, " "+sub+" ", "mr-30272985", firstTask)
	if err != nil || again != first {
		t.Fatalf("restart lookup = %q %v, want %q", again, err, first)
	}
	legacy, err := EnsureHandoffIdentity(dir, sub, "item-origin-9", firstTask)
	if err != nil {
		t.Fatal(err)
	}
	if legacy == first {
		t.Fatal("stable key collided with the legacy item key")
	}
	otherSub, err := EnsureStableHandoffIdentity(dir, "sub-other", "mr-30272985", firstTask)
	if err != nil || otherSub == first {
		t.Fatalf("other subscription reused id %q err %v", otherSub, err)
	}
	cased, err := EnsureStableHandoffIdentity(dir, sub, "MR-30272985", firstTask)
	if err != nil || cased == first {
		t.Fatalf("case folded the stable key: %q %v", cased, err)
	}
	if _, err := EnsureStableHandoffIdentity(dir, sub, "mr-30272985", `["邀请评审","另一份正文"]`); !errors.Is(err, ErrHandoffStableKeyConflict) {
		t.Fatalf("different text err = %v", err)
	}
	raw, err := os.ReadFile(handoffIdentityPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	var store handoffIdentityFile
	if err := json.Unmarshal(raw, &store); err != nil {
		t.Fatal(err)
	}
	rec, ok := store.StableRecords[sub+"|mr-30272985"]
	if !ok || rec.Identity != first || rec.ItemID != "" {
		t.Fatalf("stable record = %#v ok %v", rec, ok)
	}
	if _, ok := store.Records[handoffIdentityKey(sub, "item-origin-9", firstTask)]; !ok {
		t.Fatal("legacy record was rewritten")
	}
	kept, err := EnsureStableHandoffIdentity(dir, sub, "mr-30272985", firstTask)
	if err != nil || kept != first {
		t.Fatalf("conflict rewrote the id: %q %v", kept, err)
	}
}

func TestHandoffStableKeyRejectsBlankAndInvalid(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"", "   ", " mr id", "a|b", "-mr", strings.Repeat("a", 129)} {
		if _, err := EnsureStableHandoffIdentity(dir, "sub", key, "task"); err == nil {
			t.Fatalf("accepted %q", key)
		}
	}
	if _, err := NormalizeHandoffStableKey("mr-30272985"); err != nil {
		t.Fatal(err)
	}
}

func TestHandoffStableKeyConcurrentLookupOneID(t *testing.T) {
	dir := t.TempDir()
	const n = 16
	ids := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ids[i], errs[i] = EnsureStableHandoffIdentity(dir, "sub-race", "mr-1", "同一正文")
		}(i)
	}
	wg.Wait()
	for i := 0; i < n; i++ {
		if errs[i] != nil || ids[i] == "" || ids[i] != ids[0] {
			t.Fatalf("concurrent result[%d] = %q %v, want %q", i, ids[i], errs[i], ids[0])
		}
	}
}

func TestHandoffLegacyFileStillLoads(t *testing.T) {
	dir := t.TempDir()
	legacyKey := handoffIdentityKey("sub", "item-old", "旧任务")
	payload := []byte(`{"records":{"` + legacyKey + `":{"identity":"hid_old","subscription_id":"sub","item_id":"item-old","task_fingerprint":"` + handoffTaskFingerprint("旧任务") + `","created_at":"2026-01-01T00:00:00Z"}}}`)
	if err := os.WriteFile(handoffIdentityPath(dir), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	id, err := EnsureHandoffIdentity(dir, "sub", "item-old", "旧任务")
	if err != nil || id != "hid_old" {
		t.Fatalf("legacy id = %q %v", id, err)
	}
	stable, err := EnsureStableHandoffIdentity(dir, "sub", "mr-1", "新任务")
	if err != nil || stable == "hid_old" {
		t.Fatalf("stable = %q %v", stable, err)
	}
	id, err = EnsureHandoffIdentity(dir, "sub", "item-old", "旧任务")
	if err != nil || id != "hid_old" {
		t.Fatalf("legacy id changed: %q %v", id, err)
	}
}

func TestHandoffIdentityRejectsEmptyInputs(t *testing.T) {
	dir := t.TempDir()
	if _, err := EnsureHandoffIdentity("", "sub", "item", "task"); err == nil {
		t.Fatal("empty data dir must fail closed")
	}
	if _, err := EnsureHandoffIdentity(dir, "", "item", "task"); err == nil {
		t.Fatal("empty subscription must fail closed")
	}
	if _, err := EnsureHandoffIdentity(dir, "sub", "", "task"); err == nil {
		t.Fatal("empty item must fail closed")
	}
	if _, err := EnsureHandoffIdentity(dir, "sub", "item", "  "); err == nil {
		t.Fatal("empty task must fail closed")
	}
}

// The two shape rules must be distinguishable in the error. `-mr-1` violates the
// first-character rule while every one of its characters is in the allowed set,
// so a charset-only message sends the operator checking the wrong thing
// (review 248312473).
func TestHandoffStableKeyErrorNamesTheViolatedRule(t *testing.T) {
	for _, tc := range []struct {
		key  string
		want string
	}{
		{"-mr-1", "must start with a letter or digit"},
		{".mr-1", "must start with a letter or digit"},
		{"_mr-1", "must start with a letter or digit"},
		{"mr 1", "only letters, digits and"},
		{"mr|1", "only letters, digits and"},
		{"mr-键", "only letters, digits and"},
	} {
		_, err := NormalizeHandoffStableKey(tc.key)
		if err == nil {
			t.Fatalf("%q accepted", tc.key)
		}
		if !errors.Is(err, ErrHandoffStableKeyInvalid) {
			t.Errorf("%q: not the invalid-key sentinel: %v", tc.key, err)
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: error = %q, want it to contain %q", tc.key, err, tc.want)
		}
	}
	for _, key := range []string{"mr-1", "MR_2", "9mr", "a.b:c@d/e-f"} {
		if _, err := NormalizeHandoffStableKey(key); err != nil {
			t.Errorf("%q rejected: %v", key, err)
		}
	}
}
