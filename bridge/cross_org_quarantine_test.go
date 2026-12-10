package bridge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// crossOrgFake is a fake dws whose single-chat reads fail for one peer and
// succeed for the other. The denial code is configurable so the same harness can
// prove that only cross-organization denials are downgraded, and the grant file
// lets a test flip the unauthorized peer to authorized mid-run, which is how the
// replay path is exercised.
type crossOrgFake struct {
	engine    *Engine
	store     *Store
	grantFile string
}

// grant makes the fake answer for the previously denied peer, standing in for a
// successful `dws chat data-auth cross-org`.
func (f *crossOrgFake) grant(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(f.grantFile, []byte("granted"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newCrossOrgFake builds an engine over the fake described above. deniedCode is
// the DWS server error code returned for peer-blocked while unauthorized.
func newCrossOrgFake(t *testing.T, at time.Time, deniedCode string) *crossOrgFake {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	grantFile := filepath.Join(dir, "granted")
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  *"chat message list-direct"*peer-blocked*)
    if [ -f %q ]; then
      echo '{"success":true,"result":{"messages":[{"openMessageId":"m-blocked","openConversationId":"cid-blocked","content":"external","timestamp":%d}]}}'
    else
      echo '{"error":{"server_error_code":"%s","message":"没有跨组织拉取权限"}}' >&2
      exit 1
    fi
    ;;
  *"chat message list-direct"*peer-healthy*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":"m-healthy","openConversationId":"cid-healthy","content":"hi","timestamp":%d}]}}'
    ;;
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[]}}'
    ;;
  *"chat message list-all"*)
    echo '{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-blocked","title":"external","singleChat":true,"messages":[{"openMessageId":"m-blocked","openConversationId":"cid-blocked","content":"external","timestamp":%d}]},{"openConversationId":"cid-healthy","title":"peer","singleChat":true,"messages":[{"openMessageId":"m-healthy","openConversationId":"cid-healthy","content":"hi","timestamp":%d}]}],"hasMore":false}}'
    ;;
  *) echo '{"success":true,"result":[]}' ;;
esac
`, grantFile, at.UnixMilli(), deniedCode, at.UnixMilli(), at.UnixMilli(), at.UnixMilli())
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.ListenInterval = time.Second
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: singleProfileTestOptions(bin)}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{
		{
			ID: "blocked-sub", Platform: "dingtalkdws", TriggerScope: "none",
			Source: dingconfig.SourceConfig{Type: "user", Target: "peer-blocked", ConversationID: "cid-blocked"},
		},
		{
			ID: "healthy-sub", Platform: "dingtalkdws", TriggerScope: "none",
			Source: dingconfig.SourceConfig{Type: "user", Target: "peer-healthy", ConversationID: "cid-healthy"},
		},
	}
	cfg.ApplyDefaults()
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine := NewEngine(cfg, store)
	engine.skipProactiveProcessingForTest = true
	return &crossOrgFake{engine: engine, store: store, grantFile: grantFile}
}

// newCrossOrgTestEngine keeps the common case terse: peer-blocked is refused for
// lacking a cross-organization grant.
func newCrossOrgTestEngine(t *testing.T, healthyAt time.Time) (*Engine, *Store) {
	t.Helper()
	fake := newCrossOrgFake(t, healthyAt, "CrossOrgPermissionDenied")
	return fake.engine, fake.store
}

// crossOrgCatchupBatch is one `list-all` sweep result: the unauthorized
// conversation comes first, so a regression that aborts the loop would never
// reach the healthy one.
func crossOrgCatchupBatch(at time.Time) []platformapi.ConversationMessages {
	return []platformapi.ConversationMessages{
		{
			ConversationID: "cid-blocked", SingleChat: true,
			Messages: []platformapi.Message{{ID: "m-blocked", ConversationID: "cid-blocked", Content: "external", CreateTimeUnixMilli: at.UnixMilli()}},
		},
		{
			ConversationID: "cid-healthy", SingleChat: true,
			Messages: []platformapi.Message{{ID: "m-healthy", ConversationID: "cid-healthy", Content: "hi", CreateTimeUnixMilli: at.UnixMilli()}},
		},
	}
}

// primaryCrossOrgTarget is the account every subscription in this harness belongs
// to: the primary profile, whose subscriptions carry a blank profile tag.
func primaryCrossOrgTarget() CrossOrgProfileTarget {
	return CrossOrgProfileTarget{Selector: "primary", CorpID: "corp-primary", Primary: true}
}

// A missing cross-organization authorization must stay scoped to its own
// subscription: the sweep still ingests its peers and returns nil so the caller
// advances the profile-shared catch-up cursor (issue: one unauthorized external
// contact froze profile_ingest_cursor for every subscription).
func TestCrossOrgDenialDoesNotBlockProfileCatchup(t *testing.T) {
	at := time.Date(2026, 8, 27, 15, 5, 0, 0, time.Local)
	now := at.Add(time.Minute)
	engine, store := newCrossOrgTestEngine(t, at)

	n, err := engine.ingestProfileCollectorConversations(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", engine.dwsAdapterFor("dingtalkdws"), crossOrgCatchupBatch(at), now, downloadOpts{})
	if err != nil {
		t.Fatalf("collector ingest returned %v; want nil so the shared cursor can advance", err)
	}
	if n != 1 {
		t.Fatalf("ingested %d messages, want 1 from the healthy conversation", n)
	}
	if got := store.ConversationScanCursor("healthy-sub"); got != at.UnixMilli() {
		t.Fatalf("healthy coverage cursor = %d, want %d", got, at.UnixMilli())
	}
	// The unproven window must stay unproven so a later grant replays it.
	if got := store.ConversationScanCursor("blocked-sub"); got != 0 {
		t.Fatalf("quarantined coverage cursor = %d, want 0", got)
	}
	issue, ok := store.SubscriptionIngestIssue("blocked-sub")
	if !ok || issue.Kind != SubscriptionIngestIssueCrossOrgUnauthorized {
		t.Fatalf("ingest issue = %+v, ok=%v; want cross_org_unauthorized", issue, ok)
	}
	if !issue.ExternalOrg || !issue.Active() || !issue.Quarantined(now) {
		t.Fatalf("issue = %+v; want an active, quarantined external-org issue", issue)
	}
	if _, ok := store.SubscriptionIngestIssue("healthy-sub"); ok {
		t.Fatal("healthy subscription must not record an ingest issue")
	}
}

// Blast-radius guard. Only a cross-organization denial may be downgraded to
// "skip this subscription and let the shared cursor advance". Every other
// retryable fetch failure must keep the old all-or-nothing behaviour, because
// advancing past an ordinary failure would drop messages for good. The
// classification rests on a string match against the DWS error code, so this
// boundary needs a test that turns red if the match is ever loosened.
func TestOrdinaryFetchFailureStillBlocksProfileCatchup(t *testing.T) {
	at := time.Date(2026, 8, 27, 15, 5, 0, 0, time.Local)
	now := at.Add(time.Minute)
	fake := newCrossOrgFake(t, at, "InternalServerError")

	_, err := fake.engine.ingestProfileCollectorConversations(context.Background(), fake.engine.beginPollCycle(), "dingtalkdws", "", fake.engine.dwsAdapterFor("dingtalkdws"), crossOrgCatchupBatch(at), now, downloadOpts{})
	if err == nil {
		t.Fatal("collector ingest returned nil; an ordinary fetch failure must abort the batch")
	}
	if !errors.Is(err, errConversationScanFetch) {
		t.Fatalf("error = %v; want it wrapped as errConversationScanFetch", err)
	}
	if !isConversationScanRetryable(err) {
		t.Fatalf("error = %v; want retryable so the caller keeps the cursor and retries", err)
	}
	if issue, ok := fake.store.SubscriptionIngestIssue("blocked-sub"); ok {
		t.Fatalf("ingest issue = %+v; a non-cross-org failure must not be quarantined", issue)
	}
}

// Same boundary, one level up: the profile-shared cursor advances through a
// cross-organization denial and stays put on any other failure. This asserts the
// cursor itself rather than the nil error that gates it.
func TestPollOnceCursorAdvancesOnlyForCrossOrgDenial(t *testing.T) {
	at := time.Date(2026, 8, 27, 15, 5, 0, 0, time.Local)
	now := at.Add(time.Minute)
	cursorKey := profileIngestKey("dingtalkdws", "")

	t.Run("cross-org denial advances", func(t *testing.T) {
		fake := newCrossOrgFake(t, at, "CrossOrgPermissionDenied")
		fake.engine.pollNow = func() time.Time { return now }
		if _, err := fake.engine.PollOnce(context.Background()); err != nil {
			t.Fatalf("PollOnce() = %v; want nil", err)
		}
		if got := fake.store.ProfileIngestCursor(cursorKey); got != now.UnixMilli() {
			t.Fatalf("profile ingest cursor = %d, want %d", got, now.UnixMilli())
		}
		if got := fake.store.ConversationScanCursor("blocked-sub"); got != 0 {
			t.Fatalf("quarantined coverage cursor = %d, want 0 so the window is replayed", got)
		}
	})

	t.Run("ordinary failure freezes the cursor", func(t *testing.T) {
		fake := newCrossOrgFake(t, at, "InternalServerError")
		fake.engine.pollNow = func() time.Time { return now }
		// PollOnce itself may still report nil: a cycle where another collector
		// succeeded is not a failed cycle. The cursor is the invariant.
		if _, err := fake.engine.PollOnce(context.Background()); err != nil {
			t.Logf("PollOnce reported %v", err)
		}
		if got := fake.store.ProfileIngestCursor(cursorKey); got != 0 {
			t.Fatalf("profile ingest cursor = %d, want 0: an unproven batch must not check point", got)
		}
		// The batch aborts at the failure, so the conversation behind it is left
		// for the retry rather than silently skipped.
		if got := fake.store.ConversationScanCursor("healthy-sub"); got != 0 {
			t.Fatalf("healthy coverage cursor = %d, want 0 while the batch is unproven", got)
		}
		catchupKey := profileCollectorKey("dingtalkdws", "", profileCollectorCatchup)
		if _, backedOff := fake.engine.profilePollBackoffs[catchupKey]; !backedOff {
			t.Fatal("the catch-up collector must back off and retry the same window")
		}
	})
}

// The core promise of the fix: quarantining skips a window without proving it, so
// the messages skipped meanwhile are still delivered once the grant lands. The
// replay runs through the authoritative conversation scan, whose start time is
// derived from the frozen coverage cursor.
func TestCrossOrgReplayAfterGrantDeliversSkippedMessages(t *testing.T) {
	at := time.Date(2026, 8, 27, 15, 5, 0, 0, time.Local)
	now := at.Add(time.Minute)
	fake := newCrossOrgFake(t, at, "CrossOrgPermissionDenied")
	fake.engine.pollNow = func() time.Time { return now }

	// The profile-shared sweep moves past the window while the subscription is
	// quarantined, so from here on only the conversation scan can recover it.
	if _, err := fake.engine.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := fake.store.LoadMessages("blocked-sub", 0, 0, 10); len(got) != 0 {
		t.Fatalf("messages before the grant = %#v, want none", got)
	}

	fake.grant(t)
	cleared := fake.engine.ClearCrossOrgIngestQuarantine(primaryCrossOrgTarget(), now)
	if len(cleared) != 1 || cleared[0] != "blocked-sub" {
		t.Fatalf("cleared = %v, want [blocked-sub]", cleared)
	}

	replayAt := now.Add(2 * time.Minute)
	cycle := fake.engine.beginPollCycle()
	n, caughtUp, err := fake.engine.scanOneConversationForProfile(context.Background(), cycle, "dingtalkdws", "", fake.engine.dwsAdapterFor("dingtalkdws"), replayAt, downloadOpts{})
	if err != nil || !caughtUp {
		t.Fatalf("replay scan = %d, %v, caughtUp=%v; want a completed scan", n, err, caughtUp)
	}
	messages := fake.store.LoadMessages("blocked-sub", 0, 0, 10)
	if len(messages) != 1 || messages[0].ID != "m-blocked" {
		t.Fatalf("replayed messages = %#v, want m-blocked", messages)
	}
	if got := fake.store.ConversationScanCursor("blocked-sub"); got != replayAt.UnixMilli() {
		t.Fatalf("coverage cursor = %d, want %d after the replay", got, replayAt.UnixMilli())
	}

	// The replay window starts one overlap before the coverage cursor, so the same
	// message is fetched again on the next scan and must not be ingested twice.
	secondAt := replayAt.Add(2 * time.Minute)
	if _, _, err := fake.engine.scanOneConversationForProfile(context.Background(), cycle, "dingtalkdws", "", fake.engine.dwsAdapterFor("dingtalkdws"), secondAt, downloadOpts{}); err != nil {
		t.Fatal(err)
	}
	if got := fake.store.LoadMessages("blocked-sub", 0, 0, 10); len(got) != 1 {
		t.Fatalf("messages after the overlapping rescan = %#v, want exactly one", got)
	}
}

// The periodic safety net is the path that actually replays a quarantined
// window, so its own failure handling must record the issue and then stop
// spending the profile's single scan slot on that conversation.
func TestCrossOrgDenialInPeriodicScanQuarantinesAndYieldsSlot(t *testing.T) {
	at := time.Date(2026, 8, 27, 15, 5, 0, 0, time.Local)
	now := at.Add(time.Minute)
	fake := newCrossOrgFake(t, at, "CrossOrgPermissionDenied")
	cycle := fake.engine.beginPollCycle()

	// blocked-sub sorts first among never-scanned candidates.
	if _, _, err := fake.engine.scanOneConversationForProfile(context.Background(), cycle, "dingtalkdws", "", fake.engine.dwsAdapterFor("dingtalkdws"), now, downloadOpts{}); err == nil {
		t.Fatal("periodic scan returned nil; the caller must still see the failure")
	}
	issue, ok := fake.store.SubscriptionIngestIssue("blocked-sub")
	if !ok || !issue.Quarantined(now) {
		t.Fatalf("issue = %+v, ok=%v; want an active quarantine", issue, ok)
	}
	if got := fake.store.ConversationScanCursor("blocked-sub"); got != 0 {
		t.Fatalf("coverage cursor = %d, want 0", got)
	}

	// Next round the quarantined conversation is no longer a candidate, so the
	// slot goes to its healthy peer instead of being burned again.
	later := now.Add(conversationScanMinInterval + time.Second)
	n, caughtUp, err := fake.engine.scanOneConversationForProfile(context.Background(), cycle, "dingtalkdws", "", fake.engine.dwsAdapterFor("dingtalkdws"), later, downloadOpts{})
	if err != nil || !caughtUp {
		t.Fatalf("next scan = %d, %v, caughtUp=%v; want the healthy peer scanned", n, err, caughtUp)
	}
	if got := fake.store.LoadMessages("healthy-sub", 0, 0, 10); len(got) != 1 {
		t.Fatalf("healthy messages = %#v, want 1", got)
	}
	if requarantined, _ := fake.store.SubscriptionIngestIssue("blocked-sub"); requarantined.Failures != 1 {
		t.Fatalf("failures = %d; want the quarantined subscription skipped without a new DWS call", requarantined.Failures)
	}
}

// The unread-driven path quarantines with `continue` rather than by returning the
// error, so one unauthorized conversation must not stop the peers that share the
// same unread batch.
func TestCrossOrgDenialInUnreadScanQuarantinesWithoutBlockingPeers(t *testing.T) {
	at := time.Date(2026, 8, 27, 15, 5, 0, 0, time.Local)
	now := at.Add(time.Minute)
	fake := newCrossOrgFake(t, at, "CrossOrgPermissionDenied")
	cycle := fake.engine.beginPollCycle()
	unread := []platformapi.ActiveConversation{
		{
			ID: "cid-blocked", UnreadCount: 1, LastMessageCreateUnixMilli: at.UnixMilli(),
			Source:      dingconfig.SourceConfig{Type: "user", Target: "peer-blocked", ConversationID: "cid-blocked"},
			LastMessage: platformapi.Message{ID: "m-blocked", ConversationID: "cid-blocked", CreateTimeUnixMilli: at.UnixMilli()},
		},
		{
			ID: "cid-healthy", UnreadCount: 1, LastMessageCreateUnixMilli: at.UnixMilli(),
			Source:      dingconfig.SourceConfig{Type: "user", Target: "peer-healthy", ConversationID: "cid-healthy"},
			LastMessage: platformapi.Message{ID: "m-healthy", ConversationID: "cid-healthy", CreateTimeUnixMilli: at.UnixMilli()},
		},
	}

	n, err := fake.engine.ingestUnreadConversations(context.Background(), cycle, "dingtalkdws", fake.engine.dwsAdapterFor("dingtalkdws"), unread, now, downloadOpts{})
	if err != nil {
		t.Fatalf("unread ingest returned %v; want nil so the remaining conversations are handled", err)
	}
	if n != 1 {
		t.Fatalf("ingested %d messages, want 1 from the healthy conversation", n)
	}
	issue, ok := fake.store.SubscriptionIngestIssue("blocked-sub")
	if !ok || !issue.Quarantined(now) || !issue.ExternalOrg {
		t.Fatalf("issue = %+v, ok=%v; want an active external-org quarantine", issue, ok)
	}
	// Quarantining replaces the collector backoff; both would otherwise track the
	// same failure and the shorter one would win.
	collectorKey := subscriptionConversationCollectorKey("dingtalkdws", "", "blocked-sub")
	if _, backedOff := fake.engine.profilePollBackoffs[collectorKey]; backedOff {
		t.Fatal("a quarantined subscription must not also carry a collector backoff")
	}
}

// While quarantined the subscription is skipped entirely; once the retry window
// elapses it is probed again so a repaired authorization recovers on its own.
func TestCrossOrgQuarantineSkipsUntilRetryWindow(t *testing.T) {
	at := time.Date(2026, 8, 27, 15, 5, 0, 0, time.Local)
	now := at.Add(time.Minute)
	engine, store := newCrossOrgTestEngine(t, at)
	cycle := engine.beginPollCycle()
	batch := crossOrgCatchupBatch(at)

	if _, err := engine.ingestProfileCollectorConversations(context.Background(), cycle, "dingtalkdws", "", engine.dwsAdapterFor("dingtalkdws"), batch, now, downloadOpts{}); err != nil {
		t.Fatal(err)
	}
	first, _ := store.SubscriptionIngestIssue("blocked-sub")
	if first.Failures != 1 {
		t.Fatalf("failures = %d, want 1", first.Failures)
	}

	if _, err := engine.ingestProfileCollectorConversations(context.Background(), cycle, "dingtalkdws", "", engine.dwsAdapterFor("dingtalkdws"), batch, now.Add(time.Minute), downloadOpts{}); err != nil {
		t.Fatal(err)
	}
	parked, _ := store.SubscriptionIngestIssue("blocked-sub")
	if parked.Failures != 1 {
		t.Fatalf("failures = %d during quarantine; want the subscription skipped without a new DWS call", parked.Failures)
	}

	after := first.NextAttemptAt.Add(time.Second)
	if _, err := engine.ingestProfileCollectorConversations(context.Background(), cycle, "dingtalkdws", "", engine.dwsAdapterFor("dingtalkdws"), batch, after, downloadOpts{}); err != nil {
		t.Fatal(err)
	}
	retried, _ := store.SubscriptionIngestIssue("blocked-sub")
	if retried.Failures != 2 {
		t.Fatalf("failures = %d after the retry window; want 2", retried.Failures)
	}
	if !retried.FirstSeenAt.Equal(first.FirstSeenAt) {
		t.Fatalf("first_seen_at moved from %s to %s", first.FirstSeenAt, retried.FirstSeenAt)
	}
}

// Granting the authorization from the console lifts the quarantine and keeps the
// external-organization marker. A later outage is a new blocked stretch, so its
// counters restart instead of reporting one continuous week-long block.
func TestClearCrossOrgIngestQuarantineKeepsExternalOrgMarker(t *testing.T) {
	at := time.Date(2026, 8, 27, 15, 5, 0, 0, time.Local)
	now := at.Add(time.Minute)
	engine, store := newCrossOrgTestEngine(t, at)
	cycle := engine.beginPollCycle()
	batch := crossOrgCatchupBatch(at)
	if _, err := engine.ingestProfileCollectorConversations(context.Background(), cycle, "dingtalkdws", "", engine.dwsAdapterFor("dingtalkdws"), batch, now, downloadOpts{}); err != nil {
		t.Fatal(err)
	}

	cleared := engine.ClearCrossOrgIngestQuarantine(primaryCrossOrgTarget(), now.Add(time.Second))
	if len(cleared) != 1 || cleared[0] != "blocked-sub" {
		t.Fatalf("cleared = %v, want [blocked-sub]", cleared)
	}
	issue, ok := store.SubscriptionIngestIssue("blocked-sub")
	if !ok || issue.Active() {
		t.Fatalf("issue = %+v, ok=%v; want a resolved row", issue, ok)
	}
	if !issue.ExternalOrg {
		t.Fatal("external_org marker must survive resolution")
	}
	if engine.crossOrgIngestQuarantined("blocked-sub", now.Add(time.Second)) {
		t.Fatal("resolved subscription must be eligible for ingestion again")
	}

	// Still unauthorized in this fake, so the next sweep records the failure
	// again instead of advancing the coverage cursor.
	requarantinedAt := now.Add(2 * time.Second)
	if _, err := engine.ingestProfileCollectorConversations(context.Background(), cycle, "dingtalkdws", "", engine.dwsAdapterFor("dingtalkdws"), batch, requarantinedAt, downloadOpts{}); err != nil {
		t.Fatal(err)
	}
	requarantined, _ := store.SubscriptionIngestIssue("blocked-sub")
	if !requarantined.Active() {
		t.Fatalf("issue = %+v; want an active issue", requarantined)
	}
	if requarantined.Failures != 1 {
		t.Fatalf("failures = %d; want 1 because ingestion recovered in between", requarantined.Failures)
	}
	if !requarantined.FirstSeenAt.Equal(requarantinedAt) {
		t.Fatalf("first_seen_at = %s, want the start of the new blocked stretch %s", requarantined.FirstSeenAt, requarantinedAt)
	}
	if got := store.ConversationScanCursor("blocked-sub"); got != 0 {
		t.Fatalf("coverage cursor = %d, want 0", got)
	}
}

// The DWS grant covers one account, so the quarantine may only be lifted for
// that account's subscriptions. A blank profile tag means "the primary account",
// not "every account": clearing everything would report subscriptions as fixed
// that the grant never touched, and would burn a DWS call proving it.
func TestClearCrossOrgIngestQuarantineIsScopedToOneAccount(t *testing.T) {
	engine, store := newCrossOrgTestEngine(t, time.Now())
	now := time.Now()
	rows := map[string]string{
		"primary-sub":  "",
		"selector-sub": "external",
		"corp-sub":     "corp-external",
		"other-sub":    "corp-third",
	}
	for id, profile := range rows {
		if err := store.NoteSubscriptionIngestIssue(id, SubscriptionIngestIssue{
			Kind:          SubscriptionIngestIssueCrossOrgUnauthorized,
			Profile:       profile,
			ExternalOrg:   true,
			LastSeenAt:    now,
			NextAttemptAt: now.Add(crossOrgIngestQuarantineDelay),
		}); err != nil {
			t.Fatal(err)
		}
	}

	if cleared := engine.ClearCrossOrgIngestQuarantine(primaryCrossOrgTarget(), now); len(cleared) != 1 || cleared[0] != "primary-sub" {
		t.Fatalf("primary grant cleared %v, want [primary-sub]", cleared)
	}
	// A secondary account is not the primary, so the blank tag must not match it,
	// while both of its own spellings must.
	secondary := CrossOrgProfileTarget{Selector: "external", CorpID: "corp-external"}
	cleared := engine.ClearCrossOrgIngestQuarantine(secondary, now)
	if len(cleared) != 2 || cleared[0] != "corp-sub" || cleared[1] != "selector-sub" {
		t.Fatalf("secondary grant cleared %v, want [corp-sub selector-sub]", cleared)
	}
	if issue, _ := store.SubscriptionIngestIssue("other-sub"); !issue.Active() {
		t.Fatal("an unrelated account's quarantine must stay in place")
	}
	if engine.crossOrgIngestQuarantined("other-sub", now) != true {
		t.Fatal("unrelated subscription must remain quarantined")
	}
}

// A legacy group (dingtalkdws + group + empty profile) cross-org denial is
// acknowledged so the shared batch is not aborted, but it is NOT written as a
// quarantine row: rebind, not a grant, is the fix, and a 10-minute window plus an
// external-org badge would both be wrong.
func TestLegacyGroupPendingRebindIsNotQuarantined(t *testing.T) {
	now := time.Now()
	engine, store := newCrossOrgTestEngine(t, now)
	legacy := dingconfig.SubscriptionConfig{
		ID: "legacy-group", Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{Type: "group", Target: "cid-group"},
	}
	denial := fmt.Errorf("%w: CrossOrgPermissionDenied", errConversationScanFetch)

	// Returns true (caller skips this subscription and keeps the batch going)…
	if !engine.noteCrossOrgIngestQuarantine("dingtalkdws", "", legacy, denial, now) {
		t.Fatal("a legacy group cross-org denial must be acknowledged so the batch continues")
	}
	// …but no quarantine row is written: no 10-minute window, no external-org badge.
	if _, ok := store.SubscriptionIngestIssue("legacy-group"); ok {
		t.Fatal("no ingest issue may be recorded for a pending rebind")
	}

	// The same group with a resolved profile tag is a genuine authorization
	// problem: rebinding already happened and cannot be the explanation.
	bound := legacy
	bound.Source.Profile = "external"
	if !engine.noteCrossOrgIngestQuarantine("dingtalkdws", "external", bound, denial, now) {
		t.Fatal("a profile-bound group denial must be quarantined")
	}
	if issue, ok := store.SubscriptionIngestIssue("legacy-group"); !ok || issue.Profile != "external" {
		t.Fatalf("issue = %+v, ok=%v; want it recorded against the external profile", issue, ok)
	}
}

// A subscription quarantined while it still had a profile tag, then later
// observed as a legacy group (tag cleared), must have its stale
// cross_org_unauthorized row resolved: this branch decides it is a routing
// problem, so leaving an active "authorization problem" row would keep the
// console offering a grant button that cannot help.
func TestLegacyGroupResolvesStaleQuarantineRow(t *testing.T) {
	now := time.Now()
	engine, store := newCrossOrgTestEngine(t, now)
	// Seed the state the reviewer described: an active, profile-tagged row.
	if err := store.NoteSubscriptionIngestIssue("legacy-group", SubscriptionIngestIssue{
		Kind:          SubscriptionIngestIssueCrossOrgUnauthorized,
		Profile:       "external",
		ExternalOrg:   true,
		LastSeenAt:    now,
		NextAttemptAt: now.Add(crossOrgIngestQuarantineDelay),
	}); err != nil {
		t.Fatal(err)
	}

	legacy := dingconfig.SubscriptionConfig{
		ID: "legacy-group", Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{Type: "group", Target: "cid-group"},
	}
	denial := fmt.Errorf("%w: CrossOrgPermissionDenied", errConversationScanFetch)
	if !engine.noteCrossOrgIngestQuarantine("dingtalkdws", "", legacy, denial, now) {
		t.Fatal("a legacy group denial must still be acknowledged")
	}
	issue, ok := store.SubscriptionIngestIssue("legacy-group")
	if !ok || issue.Active() {
		t.Fatalf("issue = %+v, ok=%v; want the stale row resolved", issue, ok)
	}
	if engine.crossOrgIngestQuarantined("legacy-group", now) {
		t.Fatal("the subscription must no longer be quarantined")
	}
}

// The original 27-hour bug via the group path: a legacy group whose cross-org
// denial cannot be rebound (no discoverable profiles) must not freeze the whole
// account's profile_ingest_cursor. It is skipped for this batch and the cursor
// advances; the window is replayed later since its coverage cursor stays put.
func TestLegacyGroupCrossOrgDenialDoesNotFreezeProfileCursor(t *testing.T) {
	at := time.Date(2026, 8, 27, 15, 5, 0, 0, time.Local)
	now := at.Add(time.Minute)
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls.log")
	// list-all surfaces a group owned by another org; the group history read is
	// refused, and profile discovery is off so rebind cannot repair the routing.
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[]}}'
    ;;
  *"chat message list --group cid-group"*)
    echo '{"error":{"server_error_code":"CrossOrgPermissionDenied","message":"没有跨组织拉取权限"}}' >&2
    exit 1
    ;;
  *"chat message list-all"*)
    echo '{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-group","title":"external group","singleChat":false,"messages":[{"openMessageId":"g-1","openConversationId":"cid-group","content":"hi","timestamp":%d}]}],"hasMore":false}}'
    ;;
  *) echo '{"success":true,"result":{}}' ;;
esac
`, calls, at.UnixMilli())
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: singleProfileTestOptions(bin)}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID: "legacy-group", Platform: "dingtalkdws", TriggerScope: "none",
		Source: dingconfig.SourceConfig{Type: "group", Target: "cid-group"},
	}}
	cfg.ApplyDefaults()
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cursorKey := profileIngestKey("dingtalkdws", "")
	oldCursor := at.Add(-time.Hour)
	if err := store.SetProfileIngestCursor(cursorKey, oldCursor.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(cfg, store)
	engine.skipProactiveProcessingForTest = true
	engine.pollNow = func() time.Time { return now }

	if _, err := engine.PollOnce(context.Background()); err != nil {
		t.Fatalf("PollOnce() = %v; a legacy group denial must not abort the cycle", err)
	}
	if got := store.ProfileIngestCursor(cursorKey); got <= oldCursor.UnixMilli() {
		t.Fatalf("profile ingest cursor = %d, want it advanced past %d (no freeze)", got, oldCursor.UnixMilli())
	}
	// No quarantine row, no external-org badge, and the window stays unproven so a
	// later rebind + scan can replay it.
	if _, ok := store.SubscriptionIngestIssue("legacy-group"); ok {
		t.Fatal("a legacy group awaiting rebind must not be quarantined")
	}
	if got := store.ConversationScanCursor("legacy-group"); got != 0 {
		t.Fatalf("coverage cursor = %d, want 0 so the window is replayed", got)
	}

	// The rebind probe must be rate-limited, not repeated every cycle: a backoff
	// is recorded on the shared collector key, and a second PollOnce at the same
	// now issues no further group-history read.
	backoffKey := subscriptionConversationCollectorKey("dingtalkdws", "", "legacy-group")
	if engine.profileCollectorReady(backoffKey, now) {
		t.Fatal("a backoff must be recorded so the rebind probe is rate-limited")
	}
	countGroupReads := func() int {
		data, err := os.ReadFile(calls)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, "chat message list --group cid-group") {
				n++
			}
		}
		return n
	}
	first := countGroupReads()
	if first == 0 {
		t.Fatal("the first poll must have attempted the group-history read")
	}
	if _, err := engine.PollOnce(context.Background()); err != nil {
		t.Fatalf("second PollOnce() = %v", err)
	}
	if got := countGroupReads(); got != first {
		t.Fatalf("group-history reads grew from %d to %d on the second poll; the rebind probe must be rate-limited", first, got)
	}
}

// noteCrossOrgIngestQuarantine must ignore everything it cannot attribute or
// classify, otherwise an unrelated failure would silently gain the "skip and
// advance" treatment.
func TestNoteCrossOrgIngestQuarantineIgnoresUnrelatedInput(t *testing.T) {
	now := time.Now()
	engine, _ := newCrossOrgTestEngine(t, now)
	sub := dingconfig.SubscriptionConfig{ID: "blocked-sub", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "user", Target: "peer-blocked"}}
	if engine.noteCrossOrgIngestQuarantine("dingtalkdws", "", sub, errors.New("boom"), now) {
		t.Fatal("an unclassified error must not quarantine")
	}
	anonymous := sub
	anonymous.ID = "  "
	if engine.noteCrossOrgIngestQuarantine("dingtalkdws", "", anonymous, fmt.Errorf("CrossOrgPermissionDenied"), now) {
		t.Fatal("a failure with no subscription id must not quarantine")
	}
	if engine.noteCrossOrgIngestQuarantine("dingtalkdws", "", sub, nil, now) {
		t.Fatal("a nil error must not quarantine")
	}
}

// resolveCrossOrgIngestQuarantine is called on every successful ingest, so it
// must be a no-op when there is nothing to resolve.
func TestResolveCrossOrgIngestQuarantineIsIdempotent(t *testing.T) {
	now := time.Now()
	engine, store := newCrossOrgTestEngine(t, now)
	engine.resolveCrossOrgIngestQuarantine("healthy-sub", now)
	if _, ok := store.SubscriptionIngestIssue("healthy-sub"); ok {
		t.Fatal("resolving an unknown subscription must not create a row")
	}
	if err := store.NoteSubscriptionIngestIssue("blocked-sub", SubscriptionIngestIssue{
		Kind: SubscriptionIngestIssueCrossOrgUnauthorized, LastSeenAt: now, NextAttemptAt: now.Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	engine.resolveCrossOrgIngestQuarantine("blocked-sub", now)
	resolved, _ := store.SubscriptionIngestIssue("blocked-sub")
	if resolved.Active() || resolved.ResolvedAt == nil {
		t.Fatalf("issue = %+v; want it resolved", resolved)
	}
	engine.resolveCrossOrgIngestQuarantine("blocked-sub", now.Add(time.Minute))
	again, _ := store.SubscriptionIngestIssue("blocked-sub")
	if !again.ResolvedAt.Equal(*resolved.ResolvedAt) {
		t.Fatalf("resolved_at moved from %s to %s", resolved.ResolvedAt, again.ResolvedAt)
	}
}

// The console grant must not run a poll cycle inline: PollOnce waits on a
// context-unaware mutex, so the replay is detached and single-flighted.
func TestSchedulePostGrantReplayRunsOnceAtATime(t *testing.T) {
	engine, _ := newCrossOrgTestEngine(t, time.Now())
	release := make(chan struct{})
	started := make(chan struct{})
	var startOnce sync.Once
	var calls atomic.Int32
	engine.postGrantReplayPoll = func(ctx context.Context) (int, error) {
		calls.Add(1)
		startOnce.Do(func() { close(started) })
		<-release
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			t.Error("replay context must be bounded")
		}
		return 0, nil
	}

	if !engine.SchedulePostGrantReplay() {
		t.Fatal("first grant must schedule a replay")
	}
	<-started
	if engine.SchedulePostGrantReplay() {
		t.Fatal("a second grant must not queue another replay while one is in flight")
	}
	close(release)
	waitFor(t, time.Second, func() bool { return !engine.postGrantReplayPending.Load() }, "replay slot released")
	if got := calls.Load(); got != 1 {
		t.Fatalf("replay ran %d times, want 1", got)
	}
	if !engine.SchedulePostGrantReplay() {
		t.Fatal("a later grant must be able to schedule again")
	}
	waitFor(t, time.Second, func() bool { return !engine.postGrantReplayPending.Load() }, "second replay finished")
	if got := calls.Load(); got != 2 {
		t.Fatalf("replay ran %d times overall, want 2", got)
	}
}

// A failing store must not turn into a wrong decision: the classification still
// holds (so the sweep continues and the shared cursor advances), but nothing may
// be reported as resolved, because the poll loop reads the same rows.
func TestCrossOrgQuarantineDegradesWhenStoreWritesFail(t *testing.T) {
	now := time.Now()
	engine, store := newCrossOrgTestEngine(t, now)
	sub := dingconfig.SubscriptionConfig{
		ID: "blocked-sub", Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{Type: "user", Target: "peer-blocked"},
	}
	denial := fmt.Errorf("%w: CrossOrgPermissionDenied", errConversationScanFetch)

	store.SetFaultPersist(func() error { return errors.New("disk full") })
	if !engine.noteCrossOrgIngestQuarantine("dingtalkdws", "", sub, denial, now) {
		t.Fatal("the failure is still a cross-org denial even when it cannot be recorded")
	}
	if _, ok := store.SubscriptionIngestIssue("blocked-sub"); ok {
		t.Fatal("no row may be reported when the write failed")
	}

	store.SetFaultPersist(nil)
	if !engine.noteCrossOrgIngestQuarantine("dingtalkdws", "", sub, denial, now) {
		t.Fatal("want the quarantine recorded")
	}
	store.SetFaultPersist(func() error { return errors.New("disk full") })
	if cleared := engine.ClearCrossOrgIngestQuarantine(primaryCrossOrgTarget(), now); len(cleared) != 0 {
		t.Fatalf("cleared = %v; a failed write must not be reported as resolved", cleared)
	}
	engine.resolveCrossOrgIngestQuarantine("blocked-sub", now)
	if issue, _ := store.SubscriptionIngestIssue("blocked-sub"); !issue.Active() {
		t.Fatalf("issue = %+v; want it still active after a failed resolve", issue)
	}
}

// The unread-driven path is a separate entry point and must honour the same
// quarantine, otherwise every unread fingerprint change would spend a DWS call on
// a conversation that cannot be read.
func TestCrossOrgQuarantineSkipsUnreadPath(t *testing.T) {
	at := time.Date(2026, 8, 27, 15, 5, 0, 0, time.Local)
	now := at.Add(time.Minute)
	fake := newCrossOrgFake(t, at, "CrossOrgPermissionDenied")
	if err := fake.store.NoteSubscriptionIngestIssue("blocked-sub", SubscriptionIngestIssue{
		Kind:          SubscriptionIngestIssueCrossOrgUnauthorized,
		ExternalOrg:   true,
		LastSeenAt:    now,
		NextAttemptAt: now.Add(crossOrgIngestQuarantineDelay),
	}); err != nil {
		t.Fatal(err)
	}
	unread := []platformapi.ActiveConversation{{
		ID: "cid-blocked", UnreadCount: 1, LastMessageCreateUnixMilli: at.UnixMilli(),
		Source:      dingconfig.SourceConfig{Type: "user", Target: "peer-blocked", ConversationID: "cid-blocked"},
		LastMessage: platformapi.Message{ID: "m-blocked", ConversationID: "cid-blocked", CreateTimeUnixMilli: at.UnixMilli()},
	}}

	n, err := fake.engine.ingestUnreadConversations(context.Background(), fake.engine.beginPollCycle(), "dingtalkdws", fake.engine.dwsAdapterFor("dingtalkdws"), unread, now, downloadOpts{})
	if err != nil || n != 0 {
		t.Fatalf("unread ingest = %d, %v; want the quarantined conversation skipped", n, err)
	}
	issue, _ := fake.store.SubscriptionIngestIssue("blocked-sub")
	if issue.Failures != 1 {
		t.Fatalf("failures = %d; want no new DWS attempt while quarantined", issue.Failures)
	}
}

// Without a test seam the replay must be a real poll cycle: that is what actually
// advances the cursors after a grant.
func TestSchedulePostGrantReplayPollsByDefault(t *testing.T) {
	at := time.Date(2026, 8, 27, 15, 5, 0, 0, time.Local)
	now := at.Add(time.Minute)
	fake := newCrossOrgFake(t, at, "CrossOrgPermissionDenied")
	fake.engine.pollNow = func() time.Time { return now }

	if !fake.engine.SchedulePostGrantReplay() {
		t.Fatal("want a scheduled replay")
	}
	waitFor(t, 30*time.Second, func() bool { return !fake.engine.postGrantReplayPending.Load() }, "replay finished")
	if got := fake.store.ProfileIngestCursor(profileIngestKey("dingtalkdws", "")); got != now.UnixMilli() {
		t.Fatalf("profile ingest cursor = %d, want %d: the replay must run a real poll", got, now.UnixMilli())
	}
}

// A failing replay must not leave the single-flight slot occupied, otherwise no
// later grant could ever trigger one.
func TestPostGrantReplayReleasesSlotAfterFailure(t *testing.T) {
	engine, _ := newCrossOrgTestEngine(t, time.Now())
	engine.postGrantReplayPoll = func(context.Context) (int, error) { return 0, errors.New("dws unavailable") }
	if !engine.SchedulePostGrantReplay() {
		t.Fatal("want a scheduled replay")
	}
	waitFor(t, time.Second, func() bool { return !engine.postGrantReplayPending.Load() }, "failed replay released the slot")
}

// The replay runs in a bare goroutine with no net/http recover above it, so a
// panic must be contained instead of taking down the daemon; the single-flight
// slot must still be released afterwards.
func TestPostGrantReplayRecoversFromPanic(t *testing.T) {
	engine, _ := newCrossOrgTestEngine(t, time.Now())
	engine.postGrantReplayPoll = func(context.Context) (int, error) { panic("boom") }
	if !engine.SchedulePostGrantReplay() {
		t.Fatal("want a scheduled replay")
	}
	waitFor(t, time.Second, func() bool { return !engine.postGrantReplayPending.Load() }, "panicking replay released the slot")
	// The slot is free again, so a later grant can still schedule a replay.
	if !engine.SchedulePostGrantReplay() {
		t.Fatal("a later grant must be able to schedule after a recovered panic")
	}
	waitFor(t, time.Second, func() bool { return !engine.postGrantReplayPending.Load() }, "second replay finished")
}
