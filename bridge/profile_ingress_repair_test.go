package bridge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dws "github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// A ready repair response must agree with the identity used by a later real
// polling cycle, both in this process and after loading the same SQLite store.
func TestProfileIdentityRepairReachesIngressAfterRestart(t *testing.T) {
	for _, method := range []string{"manual", "conversations"} {
		t.Run(method, func(t *testing.T) {
			tc := profileIngressScenario{kind: "group", profile: "corp-primary", collector: "unread", account: "missing"}
			e, store, cfg, calls, _ := newProfileIngressFixture(t, tc)
			sub := cfg.Subscriptions[0]
			if method == "conversations" {
				// Two distinct bidirectional DMs identify their one common sender.
				unreadPath := filepath.Join(cfg.Runtime.DataDir, "unread.json")
				data, err := os.ReadFile(unreadPath)
				if err != nil {
					t.Fatal(err)
				}
				var unread map[string]any
				if err := json.Unmarshal(data, &unread); err != nil {
					t.Fatal(err)
				}
				result := unread["result"].(map[string]any)
				result["conversations"] = append(result["conversations"].([]any), map[string]any{"openConversationId": "dm-a", "singleChat": true}, map[string]any{"openConversationId": "dm-b", "singleChat": true})
				data, err = json.Marshal(unread)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(unreadPath, data, 0600); err != nil {
					t.Fatal(err)
				}
				bin := cfg.Platforms["dingtalkdws"].Options["dws_bin"].(string)
				script, err := os.ReadFile(bin)
				if err != nil {
					t.Fatal(err)
				}
				updated := strings.Replace(string(script), ` *) echo`, ` *"--conversation-id dm-a"*) echo '{"messages":[{"senderId":"owner-open","senderName":"Same Name"},{"senderId":"peer-a"}]}' ;;
 *"--conversation-id dm-b"*) echo '{"messages":[{"senderId":"owner-open","senderName":"Same Name"},{"senderId":"peer-b"}]}' ;;
 *) echo`, 1)
				if err := os.WriteFile(bin, []byte(updated), 0700); err != nil {
					t.Fatal(err)
				}
			}
			s := mustNewServer(t, filepath.Join(cfg.Runtime.DataDir, "config.yaml"), cfg, e)
			if method == "manual" {
				rec := httptest.NewRecorder()
				s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/self/override", strings.NewReader(`{"profile":"corp-primary","open_id":"owner-open","name":"Same Name"}`)))
				if rec.Code != http.StatusOK {
					t.Fatalf("manual override: %d %s", rec.Code, rec.Body.String())
				}
			} else {
				rec := postDWSFix(t, s)
				if rec.Code != http.StatusOK {
					t.Fatalf("automatic repair: %d %s", rec.Code, rec.Body.String())
				}
			}
			status := s.resolvedDWSStatus(context.Background())
			if !status.SelfOK || status.IdentityCount != 1 || len(status.IdentityProfiles) != 1 || !status.IdentityProfiles[0].Ready {
				t.Fatalf("repair did not report one ready primary: %+v", status.IdentityProfiles)
			}
			if info := store.SelfInfo(); info == nil || info.OpenID != "owner-open" || info.Source != method {
				t.Fatalf("repair persistence: %+v", info)
			}
			if len(store.ProfileSelfInfo()) != 0 {
				t.Fatal("repair duplicated primary identity into the secondary map")
			}
			if _, err := e.PollOnce(context.Background()); err != nil {
				t.Fatal(err)
			}
			flushProfileIngress(t, e, sub)
			if !store.MessageInInbox(sub.ID, "incoming-one") {
				t.Fatal("repair reported ready but the next incoming message did not create a turn")
			}
			drainEngine(e)
			e.ResetRuntimes()
			cfg = e.Config()
			cursorBefore := store.PollCursor(sub.ID)
			// Reproduce the production workaround: a duplicate primary corpId
			// entry is written directly to SQLite before restarting the server.
			// Startup must be allowed to remove it, together with retired orgs,
			// without making the still-valid primary identity unreachable.
			if err := store.SetProfileSelfInfo(map[string]*dws.SelfInfo{
				"corp-primary": {OpenID: "owner-open", Name: "Stale copy", Source: "manual"},
				"corp-retired": {OpenID: "retired-owner", Source: "manual"},
			}); err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := NewStore(cfg.Runtime.DataDir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = reopened.Close() })
			restarted := NewEngine(cfg, reopened)
			restarted.SetBatchWindow(time.Hour)
			restarted.skipProactiveProcessingForTest = true
			t.Cleanup(func() { drainEngine(restarted); restarted.ResetRuntimes() })
			if len(reopened.ProfileSelfInfo()) != 2 {
				t.Fatal("restart did not load the injected identity entries")
			}
			beforeDetect, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			restarted.DetectSelf()
			afterDetect, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			detectCalls := string(afterDetect[len(beforeDetect):])
			if !strings.Contains(detectCalls, "contact user get-self") {
				t.Fatal("restart did not exercise the failing identity endpoint")
			}
			if method == "conversations" && (!strings.Contains(detectCalls, "--conversation-id dm-a") || !strings.Contains(detectCalls, "--conversation-id dm-b")) {
				t.Fatal("startup did not recover the primary identity from both direct conversations")
			}
			if len(reopened.ProfileSelfInfo()) != 0 || len(restarted.profileSelfInfo) != 0 {
				t.Fatal("startup retained duplicate primary or retired organization identity entries")
			}
			for _, profile := range []string{"", "corp-primary", "Synthetic primary"} {
				info := restarted.selfInfoForProfile(profile)
				if info == nil || info.OpenID != "owner-open" || info.Name != "Same Name" || info.Source != method {
					t.Fatalf("primary identity became unreachable after startup cleanup for %q: %+v", profile, info)
				}
			}
			if info := restarted.selfInfoForProfile("corp-retired"); info != nil {
				t.Fatal("retired organization inherited the primary identity")
			}
			if reopened.PollCursor(sub.ID) != cursorBefore {
				t.Fatal("restart changed the poll cursor")
			}
			if _, err := restarted.PollOnce(context.Background()); err != nil {
				t.Fatal(err)
			}
			flushProfileIngress(t, restarted, sub)
			if len(reopened.ListInbox()) != 1 {
				t.Fatal("restart replayed an already handled message")
			}
			// Supply a new incoming message after restart. Existing Seen and all
			// cursors stay untouched; recovery must not rely on historical replay.
			now := time.Now().UnixMilli()
			for _, file := range []string{"history.json", "unread.json"} {
				path := filepath.Join(cfg.Runtime.DataDir, file)
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var payload any
				if err := json.Unmarshal(data, &payload); err != nil {
					t.Fatal(err)
				}
				var advance func(any)
				advance = func(value any) {
					switch value := value.(type) {
					case map[string]any:
						for key, child := range value {
							switch key {
							case "timestamp", "lastMsgCreateAt":
								value[key] = now
							case "openMessageId":
								value[key] = "incoming-two"
							default:
								advance(child)
							}
						}
					case []any:
						for _, child := range value {
							advance(child)
						}
					}
				}
				advance(payload)
				data, err = json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			// Simulate the next scheduled collector time, without changing any
			// durable message state or waiting for the real polling interval.
			restarted.profileCollectorLastRun = map[string]time.Time{}
			if _, err := restarted.PollOnce(context.Background()); err != nil {
				t.Fatal(err)
			}
			flushProfileIngress(t, restarted, sub)
			if !reopened.MessageInInbox(sub.ID, "incoming-two") || len(reopened.ListInbox()) != 2 {
				t.Fatal("persisted repair did not trigger the new message after restart")
			}
		})
	}
}
