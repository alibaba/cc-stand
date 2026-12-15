package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	dws "github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func publicIdentityFixture(t *testing.T, secondary bool) (*dingconfig.Config, *Store, string) {
	t.Helper()
	dir := t.TempDir()
	bin, calls := filepath.Join(dir, "dws"), filepath.Join(dir, "calls")
	profiles := `{"corpId":"corp-public","corpName":"测试主组织","status":"active"}`
	if secondary {
		profiles += `,{"corpId":"corp-second","corpName":"测试次组织","status":"active"}`
	}
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
 "auth status --format json") echo '{"authenticated":true}' ;;
 "version --format json") echo '{"version":"1.0.58"}' ;;
 "cache refresh") echo '{"success":true}' ;;
 "profile list --format json") echo '{"success":true,"primaryProfile":"corp-public","profiles":[%s]}' ;;
 *"contact user get-self"*) echo 'synthetic identity failure' >&2; exit 1 ;;
 *"list-unread-conversations"*) echo '{"success":true,"result":{"conversations":[]}}' ;;
 *) exit 1 ;;
esac
`, calls, profiles)
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return cfg, store, calls
}

const publicIdentityReplayMessage = "@Same Name 请回复“公共账号链路正常”，不要执行其他操作。"

func TestPublicAccountVerifiedMentionRouting(t *testing.T) {
	for _, tc := range []struct {
		name, scope                         string
		verified, known, self, custom, want bool
	}{
		{"verified_missing", "others", true, false, false, false, true},
		{"raw_missing", "others", false, false, false, false, false},
		{"verified_known_peer", "others", true, true, false, false, true},
		{"verified_known_self", "others", true, true, true, false, false},
		{"verified_known_missing_sender", "others", true, true, false, false, false},
		{"verified_me_missing", "me", true, false, false, false, false},
		{"verified_read_only", "none", true, false, false, false, false},
		{"verified_custom_keyword", "others", true, false, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, store, _ := publicIdentityFixture(t, true)
			sub := dingconfig.SubscriptionConfig{ID: "routing", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "test-group", Profile: "corp-second"}, TriggerScope: tc.scope, TriggerKeywords: []string{"{me}"}, SendPolicy: dingconfig.SendPolicyApproval}
			if tc.custom {
				sub.TriggerKeywords = []string{"only-this-keyword"}
			}
			cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
			e := NewEngine(cfg, store)
			e.SetBatchWindow(time.Hour)
			if tc.known {
				e.setProfileSelfInfo("corp-second", &dws.SelfInfo{UserID: "PUBLIC-ACCOUNT", OpenID: "self-open"})
			}
			msg := dws.Message{ID: "verified-message", Profile: "corp-second", ConversationID: "test-group", SenderUserID: "PUBLIC-ACCOUNT", SenderOpenID: "peer-open", Content: publicIdentityReplayMessage}
			if tc.self {
				msg.SenderOpenID = "self-open"
			}
			if tc.name == "verified_known_missing_sender" {
				msg.SenderOpenID = ""
				msg.SenderUserID = ""
			}
			e.enqueueMessage(sub, msg, tc.verified)
			e.enqueueMessage(sub, msg, tc.verified)
			w := e.workerFor(sub)
			w.mu.Lock()
			defer w.mu.Unlock()
			if w.timer != nil {
				w.timer.Stop()
			}
			if w.hasTrigger != tc.want {
				t.Fatalf("triggered=%v want %v", w.hasTrigger, tc.want)
			}
			if tc.scope != "none" && len(w.pendingMsgs) != 1 {
				t.Fatalf("duplicate pending messages: %d", len(w.pendingMsgs))
			}
			if len(store.ListInbox()) != 0 {
				t.Fatal("enqueue must respect batch/approval flow")
			}
		})
	}
}

func TestPublicIdentityStatusAndPartialRepair(t *testing.T) {
	cfg, store, calls := publicIdentityFixture(t, false)
	e := NewEngine(cfg, store)
	s := mustNewServer(t, filepath.Join(cfg.Runtime.DataDir, "config.yaml"), cfg, e)
	status := s.resolvedDWSStatus(context.Background())
	if !status.Authenticated || !status.SelfDegraded || status.Authorization.ProfileCount != 1 || status.IdentityCount != 0 || len(status.IdentityProfiles) != 1 || status.IdentityProfiles[0].Ready {
		t.Fatalf("unexpected missing identity status: %+v", status)
	}
	rec := postDWSFix(t, s)
	var result struct {
		Status        string               `json:"status"`
		Identities    []DWSIdentityProfile `json:"identity_repair"`
		ProfileRepair json.RawMessage      `json:"profile_repair"`
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("fix=%d %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Status != "needs_identity" || len(result.Identities) != 1 || len(result.ProfileRepair) == 0 || !strings.Contains(result.Identities[0].Message, "openDingTalkId") {
		t.Fatalf("repair did not expose manual fallback and continue: %+v", result)
	}
	e.SetSelfInfo(&dws.SelfInfo{UserID: "PUBLIC-ACCOUNT", OpenID: "self-open", Source: "manual"})
	before, _ := os.ReadFile(calls)
	status = s.resolvedDWSStatus(context.Background())
	after, _ := os.ReadFile(calls)
	if !status.SelfOK || status.SelfDegraded || status.IdentityCount != 1 || status.Authorization.ProfileCount != 1 || status.SelfSource != "manual" || !status.IdentityProfiles[0].Cached {
		t.Fatalf("cached status=%+v", status)
	}
	if strings.Count(string(before), "get-self") != strings.Count(string(after), "get-self") {
		t.Fatal("status ignored usable cached identity")
	}
}

func TestPublicIdentityMissingVerifiedIngestIsNotBlocked(t *testing.T) {
	cfg, store, _ := publicIdentityFixture(t, true)
	sub := dingconfig.SubscriptionConfig{ID: "inbound", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "test-group", Profile: "corp-second"}, TriggerScope: "others", TriggerKeywords: []string{"{me}"}}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
	cfg.ApplyDefaults()
	e := NewEngine(cfg, store)
	e.SetBatchWindow(time.Hour)
	adapter := e.dwsAdapterFor("dingtalkdws")
	e.ensureProfileIdentity(context.Background(), "dingtalkdws", "corp-second", adapter, time.Now())
	if e.selfInfoForProfile("corp-second").HasIdentity() {
		t.Fatal("fixture unexpectedly has identity")
	}
	conversations := []dws.ConversationMessages{{ConversationID: "test-group", Messages: []dws.Message{{ID: "real-mention", SenderOpenID: "peer", Content: publicIdentityReplayMessage, CreateTimeUnixMilli: time.Now().UnixMilli()}}}}
	for i, want := range []int{1, 0} {
		got, err := e.ingestVerifiedMentionConversations(context.Background(), e.beginPollCycle(), "dingtalkdws", "corp-second", adapter, conversations, downloadOpts{})
		if err != nil || got != want {
			t.Fatalf("ingest %d = %d %v", i, got, err)
		}
	}
	w := e.workerFor(sub)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer != nil {
		w.timer.Stop()
	}
	if !w.hasTrigger || len(w.pendingMsgs) != 1 || !store.VerifiedMentionSeen(sub.ID, "real-mention") {
		t.Fatal("verified mention did not reach a single pending turn")
	}
}

func TestPublicIdentityManualProfilePersistsAndRefreshes(t *testing.T) {
	cfg, store, _ := publicIdentityFixture(t, true)
	e := NewEngine(cfg, store)
	s := mustNewServer(t, filepath.Join(cfg.Runtime.DataDir, "config.yaml"), cfg, e)
	post := func(body string) int {
		r := httptest.NewRecorder()
		s.Handler().ServeHTTP(r, httptest.NewRequest(http.MethodPost, "/api/self/override", strings.NewReader(body)))
		return r.Code
	}
	if code := post(`{"profile":"missing","open_id":"bad"}`); code != http.StatusBadRequest {
		t.Fatalf("unknown profile=%d", code)
	}
	if code := post(`{"user_id":"PUBLIC-ACCOUNT"}`); code != http.StatusBadRequest {
		t.Fatalf("placeholder only=%d", code)
	}
	if code := post(`{"profile":"corp-second","open_id":"secondary-open","name":"次账号"}`); code != http.StatusOK {
		t.Fatalf("secondary save=%d", code)
	}
	if e.SelfInfo().HasIdentity() {
		t.Fatal("secondary override contaminated primary")
	}
	if code := post(`{"open_id":"primary-open"}`); code != http.StatusOK {
		t.Fatalf("independent primary save=%d", code)
	}
	if code := post(`{"profile":"corp-second","open_id":"other-open"}`); code != http.StatusTooManyRequests {
		t.Fatalf("second save=%d", code)
	}
	e.RefreshDWSProfiles()
	if got := e.selfInfoForProfile("corp-second"); got == nil || got.OpenID != "secondary-open" {
		t.Fatalf("refresh erased manual identity: %+v", got)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	restarted := NewEngine(cfg, reopened)
	if got := restarted.selfInfoForProfile("corp-second"); got == nil || got.OpenID != "secondary-open" || got.Source != "manual" {
		t.Fatalf("restart identity=%+v", got)
	}
	if got := restarted.SelfInfo(); got == nil || got.OpenID != "primary-open" {
		t.Fatalf("primary changed=%+v", got)
	}
}

func TestPublicIdentityPersistenceFailureDoesNotPublish(t *testing.T) {
	cfg, store, _ := publicIdentityFixture(t, false)
	e := NewEngine(cfg, store)
	s := mustNewServer(t, filepath.Join(cfg.Runtime.DataDir, "config.yaml"), cfg, e)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/self/override", strings.NewReader(`{"open_id":"unpersisted"}`)))
	if rec.Code == http.StatusOK || e.SelfInfo().HasIdentity() || s.overrideUsed {
		t.Fatalf("failed persistence published identity or consumed override: code=%d info=%+v used=%v", rec.Code, e.SelfInfo(), s.overrideUsed)
	}
}

func TestPublicIdentityReadsStayAvailableDuringPersistence(t *testing.T) {
	cfg, store, _ := publicIdentityFixture(t, false)
	e := NewEngine(cfg, store)
	e.SetSelfInfo(&dws.SelfInfo{OpenID: "old-open"})
	store.mu.Lock()
	done := make(chan error, 1)
	go func() { done <- e.saveSelfInfo(&dws.SelfInfo{OpenID: "new-open"}) }()
	deadline := time.Now().Add(time.Second)
	for e.identityWriteMu.TryLock() {
		e.identityWriteMu.Unlock()
		if time.Now().After(deadline) {
			store.mu.Unlock()
			t.Fatal("writer did not start")
		}
		runtime.Gosched()
	}
	read := make(chan *dws.SelfInfo, 1)
	go func() { read <- e.SelfInfo() }()
	select {
	case info := <-read:
		store.mu.Unlock()
		if info.OpenID != "old-open" {
			t.Fatalf("uncommitted identity visible: %+v", info)
		}
	case <-time.After(time.Second):
		store.mu.Unlock()
		t.Fatal("identity reader blocked on Store persistence")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if e.SelfInfo().OpenID != "new-open" {
		t.Fatal("persisted identity not published")
	}
}

func TestPublicIdentityAutoRepairPersistsUniqueOwner(t *testing.T) {
	cfg, store, _ := publicIdentityFixture(t, false)
	bin := cfg.Platforms["dingtalkdws"].Options["dws_bin"].(string)
	script, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(script), `"conversations":[]`, `"conversations":[{"openConversationId":"dm-a","singleChat":true},{"openConversationId":"dm-b","singleChat":true}]`, 1)
	updated = strings.Replace(updated, ` *) exit 1 ;;`, ` *"--conversation-id dm-a"*) echo '{"messages":[{"senderId":"owner-open","senderName":"Test owner"},{"senderId":"peer-a"}]}' ;;
 *"--conversation-id dm-b"*) echo '{"messages":[{"senderId":"owner-open","senderName":"Test owner"},{"senderId":"peer-b"}]}' ;;
 *) exit 1 ;;`, 1)
	if err := os.WriteFile(bin, []byte(updated), 0700); err != nil {
		t.Fatal(err)
	}
	e := NewEngine(cfg, store)
	s := mustNewServer(t, filepath.Join(cfg.Runtime.DataDir, "config.yaml"), cfg, e)
	rec := postDWSFix(t, s)
	var result struct {
		Status     string               `json:"status"`
		Identities []DWSIdentityProfile `json:"identity_repair"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || result.Status != "online" || len(result.Identities) != 1 || result.Identities[0].Source != "conversations" {
		t.Fatalf("auto repair=%d %+v", rec.Code, result)
	}
	if info := store.SelfInfo(); info == nil || info.OpenID != "owner-open" || info.Source != "conversations" {
		t.Fatalf("not persisted: %+v", info)
	}
}

func TestPublicIdentityRefreshMergesCacheAtCommit(t *testing.T) {
	cfg, store, _ := publicIdentityFixture(t, true)
	e := NewEngine(cfg, store)
	// Discovery observed active profiles but no identity; a manual save arrives
	// before its results are committed. Keep it while dropping removed profiles.
	discovered := map[string]*dws.SelfInfo{"corp-second": nil}
	e.setProfileSelfInfo("corp-second", &dws.SelfInfo{OpenID: "manual-open", Source: "manual"})
	e.setProfileSelfInfo("removed", &dws.SelfInfo{OpenID: "old-open"})
	e.replaceProfileSelfInfo(discovered)
	if got := e.selfInfoForProfile("corp-second"); got == nil || got.OpenID != "manual-open" {
		t.Fatalf("lost concurrent save: %+v", got)
	}
	if e.selfInfoForProfile("removed") != nil {
		t.Fatal("removed organization retained")
	}
	e.replaceProfileSelfInfo(map[string]*dws.SelfInfo{"corp-second": {OpenID: "inferred-open", Source: "conversations"}})
	if e.selfInfoForProfile("corp-second").OpenID != "manual-open" {
		t.Fatal("inference overrode established identity")
	}
}
