package bridge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

func newCrossOrgAPITestServer(t *testing.T) (*Server, *Engine, *Store) {
	t.Helper()
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID: "external-sub", Platform: "dingtalkdws", TriggerScope: "none",
		Source: dingconfig.SourceConfig{Type: "user", Target: "peer-blocked", ConversationID: "cid-blocked"},
	}}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine := NewEngine(cfg, store)
	return mustNewServer(t, "", cfg, engine), engine, store
}

func postCrossOrgAuthorization(t *testing.T, server *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/dws/cross-org-authorization", strings.NewReader(body))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	return rec
}

// The endpoint is a write action on the whole DWS account, so it rejects
// unconfirmed, malformed and out-of-range requests before touching DWS.
func TestCrossOrgAuthorizationAPIValidatesRequest(t *testing.T) {
	server, _, _ := newCrossOrgAPITestServer(t)
	for name, body := range map[string]string{
		"unconfirmed":         `{"grant_type":"timed","ttl":"24h","confirmed":false}`,
		"unknown grant type":  `{"grant_type":"forever","confirmed":true}`,
		"missing ttl":         `{"grant_type":"timed","confirmed":true}`,
		"ttl below bound":     `{"grant_type":"timed","ttl":"5m","confirmed":true}`,
		"ttl above bound":     `{"grant_type":"timed","ttl":"2000h","confirmed":true}`,
		"unknown body field":  `{"grant_type":"permanent","confirmed":true,"scopes":["all"]}`,
		"malformed json body": `{"grant_type":`,
	} {
		if rec := postCrossOrgAuthorization(t, server, body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400 (body %s)", name, rec.Code, rec.Body.String())
		}
	}
}

func TestCrossOrgAuthorizationAPIRejectsUnknownSubscription(t *testing.T) {
	server, _, _ := newCrossOrgAPITestServer(t)
	rec := postCrossOrgAuthorization(t, server, `{"subscription_id":"ghost","grant_type":"permanent","confirmed":true}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body %s)", rec.Code, rec.Body.String())
	}
}

func TestCrossOrgAuthorizationAPIRejectsGET(t *testing.T) {
	server, _, _ := newCrossOrgAPITestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/dws/cross-org-authorization", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

// newCrossOrgAPITestServerWithDWS wires a fake dws that can answer the two
// commands this endpoint needs: the account list and the cross-organization
// grant. The replay is stubbed so the test observes scheduling rather than a real
// poll cycle.
func newCrossOrgAPITestServerWithDWS(t *testing.T) (*Server, *Engine, *Store, *atomic.Int32) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"profile list"*)
    echo '{"success":true,"primaryProfile":"corp-primary:user-1","profiles":[{"profile":"corp-primary:user-1","corpId":"corp-primary","corpName":"主组织","userName":"me","status":"active","isPrimary":true}]}'
    ;;
  *"chat data-auth cross-org"*)
    echo '{"success":true,"data":{"expireTime":"2026-08-28T21:00:00+08:00"}}'
    ;;
  *) echo '{"success":true}' ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: singleProfileTestOptions(bin)}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID: "external-sub", Platform: "dingtalkdws", TriggerScope: "none",
		Source: dingconfig.SourceConfig{Type: "user", Target: "peer-blocked", ConversationID: "cid-blocked"},
	}}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine := NewEngine(cfg, store)
	replays := &atomic.Int32{}
	engine.postGrantReplayPoll = func(context.Context) (int, error) {
		replays.Add(1)
		return 0, nil
	}
	return mustNewServer(t, "", cfg, engine), engine, store, replays
}

func noteCrossOrgIssue(t *testing.T, store *Store, subscriptionID, profile string) {
	t.Helper()
	now := time.Now()
	if err := store.NoteSubscriptionIngestIssue(subscriptionID, SubscriptionIngestIssue{
		Kind:          SubscriptionIngestIssueCrossOrgUnauthorized,
		Profile:       profile,
		ExternalOrg:   true,
		LastSeenAt:    now,
		NextAttemptAt: now.Add(crossOrgIngestQuarantineDelay),
	}); err != nil {
		t.Fatal(err)
	}
}

// A successful grant reports what DWS returned, lifts the quarantine of that
// account only, and hands the replay to the background: PollOnce waits on a
// context-unaware mutex, so running it inline could hold the request open for the
// length of a whole poll cycle.
func TestCrossOrgAuthorizationAPIGrantsAndSchedulesReplay(t *testing.T) {
	server, engine, store, replays := newCrossOrgAPITestServerWithDWS(t)
	noteCrossOrgIssue(t, store, "external-sub", "")
	noteCrossOrgIssue(t, store, "other-account-sub", "corp-third")

	rec := postCrossOrgAuthorization(t, server, `{"subscription_id":"external-sub","grant_type":"timed","ttl":"24h","confirmed":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (body %s)", rec.Code, rec.Body.String())
	}
	var response DWSCrossOrgAuthorizationResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Status != "completed" || response.GrantType != "timed" || response.TTL != "24h" {
		t.Fatalf("response = %+v", response)
	}
	if response.Profile != "corp-primary:user-1" || response.Organization != "主组织" {
		t.Fatalf("response account = %q / %q", response.Profile, response.Organization)
	}
	if response.ExpiresAt == "" {
		t.Fatal("expires_at must be reported so the console can show when the grant lapses")
	}
	if len(response.ResolvedSubscriptions) != 1 || response.ResolvedSubscriptions[0] != "external-sub" {
		t.Fatalf("resolved_subscriptions = %v, want only the granted account's subscription", response.ResolvedSubscriptions)
	}
	if !response.ReplayScheduled {
		t.Fatal("replay_scheduled must report the queued background poll")
	}
	if issue, _ := store.SubscriptionIngestIssue("external-sub"); issue.Active() {
		t.Fatalf("issue = %+v; want it resolved", issue)
	}
	if issue, _ := store.SubscriptionIngestIssue("other-account-sub"); !issue.Active() {
		t.Fatal("another account's quarantine must survive: this grant does not cover it")
	}
	waitFor(t, time.Second, func() bool { return replays.Load() == 1 }, "background replay ran once")
	waitFor(t, time.Second, func() bool { return !engine.postGrantReplayPending.Load() }, "the replay slot is released")
}

// A replay already in flight is not an error: the windows are replayed by that
// cycle or the next scheduled one, so the endpoint reports the fact instead of
// failing or blocking.
func TestCrossOrgAuthorizationAPIReportsReplayAlreadyRunning(t *testing.T) {
	server, engine, store, _ := newCrossOrgAPITestServerWithDWS(t)
	noteCrossOrgIssue(t, store, "external-sub", "")
	release := make(chan struct{})
	engine.postGrantReplayPoll = func(context.Context) (int, error) {
		<-release
		return 0, nil
	}
	if !engine.SchedulePostGrantReplay() {
		t.Fatal("failed to occupy the replay slot")
	}
	t.Cleanup(func() { close(release) })

	rec := postCrossOrgAuthorization(t, server, `{"grant_type":"permanent","confirmed":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (body %s)", rec.Code, rec.Body.String())
	}
	var response DWSCrossOrgAuthorizationResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.ReplayScheduled {
		t.Fatal("replay_scheduled must be false while one is already in flight")
	}
	if response.GrantType != "permanent" || response.TTL != "" {
		t.Fatalf("response = %+v; a permanent grant carries no ttl", response)
	}
	if len(response.ResolvedSubscriptions) != 1 {
		t.Fatalf("resolved_subscriptions = %v", response.ResolvedSubscriptions)
	}
}

// newCrossOrgAPIServerWithScript builds the server over an arbitrary fake dws so
// each account-resolution branch can be exercised with the exact DWS answer that
// triggers it.
func newCrossOrgAPIServerWithScript(t *testing.T, script string) (*Server, *Store) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: singleProfileTestOptions(bin)}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID: "external-sub", Platform: "dingtalkdws", TriggerScope: "none",
		Source: dingconfig.SourceConfig{Type: "user", Target: "peer-blocked", ConversationID: "cid-blocked"},
	}}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine := NewEngine(cfg, store)
	engine.postGrantReplayPoll = func(context.Context) (int, error) { return 0, nil }
	return mustNewServer(t, "", cfg, engine), store
}

// Anything that leaves the target account unresolved, or that DWS refuses, must
// be a conflict: silently picking another account would grant on the wrong login.
func TestCrossOrgAuthorizationAPIRejectsUnresolvableAccount(t *testing.T) {
	cases := map[string]struct{ script, body string }{
		"account list unreadable": {
			script: "#!/bin/sh\necho 'boom' >&2\nexit 1\n",
			body:   `{"grant_type":"permanent","confirmed":true}`,
		},
		"no active exact account": {
			script: `#!/bin/sh
case "$*" in
  *"profile list"*)
    echo '{"success":true,"profiles":[{"profile":"corp-primary:user-1","corpId":"corp-primary","corpName":"主组织","userName":"me","status":"expired","isPrimary":true}]}'
    ;;
  *) echo '{"success":true}' ;;
esac
`,
			body: `{"grant_type":"permanent","confirmed":true}`,
		},
		"unknown profile": {
			script: `#!/bin/sh
case "$*" in
  *"profile list"*)
    echo '{"success":true,"profiles":[{"profile":"corp-primary:user-1","corpId":"corp-primary","corpName":"主组织","userName":"me","status":"active","isPrimary":true}]}'
    ;;
  *) echo '{"success":true}' ;;
esac
`,
			body: `{"profile":"corp-ghost:user-9","grant_type":"permanent","confirmed":true}`,
		},
		"grant rejected": {
			script: `#!/bin/sh
case "$*" in
  *"profile list"*)
    echo '{"success":true,"profiles":[{"profile":"corp-primary:user-1","corpId":"corp-primary","corpName":"主组织","userName":"me","status":"active","isPrimary":true}]}'
    ;;
  *"chat data-auth cross-org"*) echo '{"success":false,"message":"denied"}' ;;
  *) echo '{"success":true}' ;;
esac
`,
			body: `{"grant_type":"permanent","confirmed":true}`,
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			server, store := newCrossOrgAPIServerWithScript(t, testCase.script)
			noteCrossOrgIssue(t, store, "external-sub", "")
			rec := postCrossOrgAuthorization(t, server, testCase.body)
			if rec.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409 (body %s)", rec.Code, rec.Body.String())
			}
			if issue, _ := store.SubscriptionIngestIssue("external-sub"); !issue.Active() {
				t.Fatal("a failed grant must leave the quarantine in place")
			}
		})
	}
}

// A secondary account is addressed by its own selector and only its own
// quarantines may be lifted; the primary account's rows (blank profile tag) are
// not covered by that grant.
func TestCrossOrgAuthorizationAPIGrantsNamedSecondaryAccount(t *testing.T) {
	script := `#!/bin/sh
case "$*" in
  *"profile list"*)
    echo '{"success":true,"primaryProfile":"corp-primary:user-1","profiles":[{"profile":"corp-second:user-2","corpId":"corp-second","corpName":"第二组织","userName":"me2","status":"active"},{"profile":"corp-primary:user-1","corpId":"corp-primary","corpName":"主组织","userName":"me","status":"active","isPrimary":true}]}'
    ;;
  *"chat data-auth cross-org"*) echo '{"success":true}' ;;
  *) echo '{"success":true}' ;;
esac
`
	server, store := newCrossOrgAPIServerWithScript(t, script)
	noteCrossOrgIssue(t, store, "primary-sub", "")
	noteCrossOrgIssue(t, store, "second-sub", "corp-second:user-2")

	rec := postCrossOrgAuthorization(t, server, `{"profile":"corp-second:user-2","grant_type":"timed","ttl":"24h","confirmed":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (body %s)", rec.Code, rec.Body.String())
	}
	var response DWSCrossOrgAuthorizationResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Profile != "corp-second:user-2" || response.Organization != "第二组织" {
		t.Fatalf("response = %+v", response)
	}
	if len(response.ResolvedSubscriptions) != 1 || response.ResolvedSubscriptions[0] != "second-sub" {
		t.Fatalf("resolved_subscriptions = %v, want only the named account", response.ResolvedSubscriptions)
	}
	if issue, _ := store.SubscriptionIngestIssue("primary-sub"); !issue.Active() {
		t.Fatal("the primary account's quarantine is not covered by this grant")
	}

	// A request without a profile means "the primary account", even when DWS does
	// not list it first.
	rec = postCrossOrgAuthorization(t, server, `{"grant_type":"permanent","confirmed":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (body %s)", rec.Code, rec.Body.String())
	}
	var primary DWSCrossOrgAuthorizationResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &primary); err != nil {
		t.Fatal(err)
	}
	if primary.Profile != "corp-primary:user-1" {
		t.Fatalf("response = %+v, want the primary account", primary)
	}
	if len(primary.ResolvedSubscriptions) != 1 || primary.ResolvedSubscriptions[0] != "primary-sub" {
		t.Fatalf("resolved_subscriptions = %v, want only the primary account", primary.ResolvedSubscriptions)
	}
}

// When the named subscription's stored profile tag has drifted away from the
// account being granted, the request still succeeds with a non-nil (empty)
// resolved_subscriptions and leaves that subscription quarantined — the handler
// logs a warn so the mismatch is not silent.
func TestCrossOrgAuthorizationAPIReportsDriftedSubscription(t *testing.T) {
	script := `#!/bin/sh
case "$*" in
  *"profile list"*)
    echo '{"success":true,"primaryProfile":"corp-primary:user-1","profiles":[{"profile":"corp-primary:user-1","corpId":"corp-primary","corpName":"主组织","userName":"me","status":"active","isPrimary":true}]}'
    ;;
  *"chat data-auth cross-org"*) echo '{"success":true}' ;;
  *) echo '{"success":true}' ;;
esac
`
	server, store := newCrossOrgAPIServerWithScript(t, script)
	// The subscription config carries no profile tag (resolves to primary), but its
	// recorded issue is tagged to a different account, as if a rebind moved it.
	noteCrossOrgIssue(t, store, "external-sub", "corp-elsewhere:user-9")

	rec := postCrossOrgAuthorization(t, server, `{"subscription_id":"external-sub","grant_type":"permanent","confirmed":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (body %s)", rec.Code, rec.Body.String())
	}
	var response DWSCrossOrgAuthorizationResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.ResolvedSubscriptions == nil {
		t.Fatal("resolved_subscriptions must be non-nil per the contract")
	}
	if len(response.ResolvedSubscriptions) != 0 {
		t.Fatalf("resolved_subscriptions = %v, want empty: the drifted row is not covered", response.ResolvedSubscriptions)
	}
	if issue, _ := store.SubscriptionIngestIssue("external-sub"); !issue.Active() {
		t.Fatal("the drifted subscription's quarantine must stay in place")
	}
}

// The subscription list must expose the recorded issue so the console can render
// the external-organization marker and the authorization notice.
func TestSubscriptionViewExposesCrossOrgIngestIssue(t *testing.T) {
	server, _, store := newCrossOrgAPITestServer(t)
	now := time.Now()
	if err := store.NoteSubscriptionIngestIssue("external-sub", SubscriptionIngestIssue{
		Kind:          SubscriptionIngestIssueCrossOrgUnauthorized,
		Message:       crossOrgIngestIssueMessage,
		ExternalOrg:   true,
		LastSeenAt:    now,
		NextAttemptAt: now.Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/subscriptions", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var views []struct {
		ID          string                   `json:"id"`
		ExternalOrg bool                     `json:"external_org"`
		IngestIssue *SubscriptionIngestIssue `json:"ingest_issue"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &views); err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 {
		t.Fatalf("views = %d, want 1", len(views))
	}
	if !views[0].ExternalOrg {
		t.Fatal("external_org must be reported")
	}
	if views[0].IngestIssue == nil || views[0].IngestIssue.Kind != SubscriptionIngestIssueCrossOrgUnauthorized {
		t.Fatalf("ingest_issue = %+v", views[0].IngestIssue)
	}

	// After resolution the marker stays but the actionable notice disappears.
	if err := store.ResolveSubscriptionIngestIssue("external-sub", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/subscriptions", nil))
	// Decode into a fresh slice: unmarshalling over the previous one would merge
	// into the old struct and keep the stale ingest_issue pointer.
	var resolved []struct {
		ID          string                   `json:"id"`
		ExternalOrg bool                     `json:"external_org"`
		IngestIssue *SubscriptionIngestIssue `json:"ingest_issue"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resolved); err != nil {
		t.Fatal(err)
	}
	if !resolved[0].ExternalOrg || resolved[0].IngestIssue != nil {
		t.Fatalf("after resolve: external_org=%v ingest_issue=%+v", resolved[0].ExternalOrg, resolved[0].IngestIssue)
	}
}
