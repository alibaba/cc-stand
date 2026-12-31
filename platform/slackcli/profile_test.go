package slackcli

import (
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	p "github.com/alibaba/cc-stand/platform"
)

func TestOwnerSystemEvents(t *testing.T) {
	t.Setenv("CC_STAND_SLACK_BIN", "")
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "xoxp-fixture")
	api := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth.test":
			_, _ = io.WriteString(w, `{"ok":true,"user_id":"U1","team_id":"TA"}`)
		case "/api/conversations.history":
			_, _ = io.WriteString(w, `{"ok":true,"messages":[
				{"user":"U1","ts":"1700000000.000001","subtype":"channel_join","text":"<@U1> joined"},
				{"user":"U1","ts":"1700000000.000002","subtype":"tombstone"},
				{"user":"U1","ts":"1700000000.000003","subtype":"pinned_item","bot_id":"B1"},
				{"ts":"1700000000.000004","bot_id":"B2"}
			]}`)
		default:
			t.Errorf("unexpected API %s", r.URL.Path)
		}
	})
	a := NewWithTransport(t.TempDir(), api)
	if _, err := a.ActiveProfileSelectors(t.Context()); err != nil {
		t.Fatal(err)
	}
	var messages []p.Message
	src := p.Source{Profile: "TA/U1", ConversationID: "C1"}
	_, err := a.Read(t.Context(), p.ReadRequest{Source: src, Through: time.Now()}, func(page p.ReadPage) error {
		messages = append(messages, page.Messages...)
		return nil
	})
	if err != nil || len(messages) != 4 {
		t.Fatal(err, len(messages))
	}
	for _, m := range messages[:3] {
		if !m.System || m.IsSelf || m.IsBot || m.MentionsMe || m.SenderOpenID != "" {
			t.Errorf("misclassified event %+v", m)
		}
	}
	if m := messages[3]; !m.IsBot || m.System || m.IsSelf {
		t.Errorf("bot without user misclassified %+v", m)
	}
}

func TestAccountChangeDuringLookup(t *testing.T) {
	t.Setenv("CC_STAND_SLACK_BIN", "")
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "")
	for _, stage := range []string{"identity", "dm", "members", "groupName", "mention"} {
		t.Run(stage, func(t *testing.T) {
			started, resume := make(chan struct{}), make(chan struct{})
			var switched atomic.Bool
			api := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
				if switched.Load() {
					if stage == "identity" && r.URL.Path == "/api/auth.test" {
						_, _ = io.WriteString(w, `{"ok":true,"team_id":"TB","user_id":"U9"}`)
						return
					}
					t.Errorf("stale request after switch: %s", r.URL.Path)
					return
				}
				switch r.URL.Path {
				case "/api/auth.test":
					_, _ = io.WriteString(w, `{"ok":true,"team_id":"TA","user_id":"U1"}`)
				case "/api/users.conversations":
					if stage == "dm" {
						_, _ = io.WriteString(w, `{"ok":true,"channels":[{"id":"D1","is_im":true,"user":"U2"},{"id":"G1","is_mpim":true}]}`)
					} else {
						_, _ = io.WriteString(w, `{"ok":true,"channels":[{"id":"G1","is_mpim":true}]}`)
					}
				case "/api/conversations.members":
					if stage == "members" {
						close(started)
						<-resume
					}
					_, _ = io.WriteString(w, `{"ok":true,"members":["U2","U3"]}`)
				case "/api/conversations.history":
					_, _ = io.WriteString(w, `{"ok":true,"messages":[{"ts":"1700000000.000001","user":"U1","text":"<@U2> <@U3>"}]}`)
				case "/api/users.info":
					close(started)
					<-resume
					_, _ = io.WriteString(w, `{"ok":true,"user":{"id":"U2","name":"old account"}}`)
				default:
					t.Error(r.URL.Path)
				}
			})
			a := NewWithTransport(t.TempDir(), api)
			a.token = "xoxp-old"
			ctx := t.Context()
			if _, err := a.ActiveProfileSelectors(ctx); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				if stage == "mention" || stage == "identity" {
					src := p.Source{Profile: "TA/U1", ConversationID: "C1"}
					_, err := a.Read(ctx, p.ReadRequest{Source: src, Through: time.Now()}, func(p.ReadPage) error {
						t.Error("published stale page")
						return nil
					})
					done <- err
				} else {
					_, err := a.Conversations(ctx)
					done <- err
				}
			}()
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				close(resume)
				t.Fatal("lookup did not start")
			}
			switched.Store(true)
			if stage == "identity" {
				a.mu.Lock()
				a.verifiedUntil = time.Time{}
				a.mu.Unlock()
				if _, err := a.ActiveProfileSelectors(ctx); err != nil {
					t.Error(err)
				}
			} else {
				next := Authorization{Team: "TA", auth: personal{Team: "TA", grant: grant{Token: "xoxp-new", User: "U9"}}}
				if a.Forget() != nil || a.Install(next) != nil {
					t.Error("could not replace grant")
				}
			}
			close(resume)
			if err := <-done; err == nil || a.user != "U9" || a.peerCursor != 0 || len(a.cache)+len(a.names)+len(a.members) != 0 {
				t.Fatal("stale lookup accepted or wrote new account state")
			}
		})
	}
}

func TestHistoryDoesNotBlockDelivery(t *testing.T) {
	t.Setenv("CC_STAND_SLACK_BIN", "")
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "xoxp-fixture")
	started := make(chan struct{})
	var auth, profiles atomic.Int32
	api := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth.test":
			auth.Add(1)
			_, _ = io.WriteString(w, `{"ok":true,"user_id":"U1","team_id":"TA","user":"owner"}`)
		case "/api/users.info":
			profiles.Add(1)
			_, _ = io.WriteString(w, `{"ok":true,"user":{"id":"U1","profile":{"display_name":"Casey","image_192":"https://example.org/192","image_72":"https://example.org/72"}}}`)
		case "/api/conversations.history":
			close(started)
			time.Sleep(5 * time.Second)
			_, _ = io.WriteString(w, `{"ok":true,"messages":[{"user":"U1","ts":"1700000000.000001","bot_id":"B1","subtype":"bot_message","bot_profile":{"name":"CC-Stand"}}]}`)
		case "/api/chat.postMessage":
			_, _ = io.WriteString(w, `{"ok":true,"channel":"C1","ts":"1700000000.000001"}`)
		case "/api/chat.delete":
			_, _ = io.WriteString(w, `{"ok":false,"error":"invalid_auth"}`)
		default:
			t.Error("unexpected API")
		}
	})
	a := NewWithTransport(t.TempDir(), api)
	ctx := t.Context()
	src := p.Source{Profile: "TA/U1", ConversationID: "C1"}
	who, err := a.Identity(ctx, src.Profile)
	if err != nil || who.Name != "Casey" || who.Avatar != "https://example.org/192" {
		t.Fatal("self enrichment")
	}
	done := make(chan error, 1)
	go func() {
		_, err := a.Read(ctx, p.ReadRequest{Source: src, Through: time.Now()}, func(page p.ReadPage) error {
			for _, m := range page.Messages {
				if !m.IsSelf || m.IsBot || m.SenderOpenID != "U1" || m.SenderUserID != "U1" || m.Sender == "CC-Stand" {
					t.Error("wrong OAuth echo author")
				}
			}
			return nil
		})
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("history did not start")
	}
	begin := time.Now()
	_, err = a.Identity(ctx, src.Profile)
	out, e := a.Deliver(ctx, p.Outbound{Source: src, Text: "test", OperationID: "one"})
	elapsed := time.Since(begin)
	if err != nil || e != nil || out.State != p.DeliveryConfirmed || elapsed >= 200*time.Millisecond || auth.Load() != 1 || profiles.Load() != 1 {
		t.Errorf("slow or unsuccessful delivery (%v)", elapsed)
	}
	t.Logf("identity and delivery took %v with 5s history request pending", elapsed)
	if <-done != nil {
		t.Fatal("history failed")
	}
	if a.Recall(ctx, src.Profile, "C1", out.MessageID) == nil || a.LoggedIn() {
		t.Fatal("invalid_auth retained login")
	}
	if _, err = a.Identity(ctx, src.Profile); err != nil || auth.Load() != 2 {
		t.Fatal("missing revalidation")
	}
}

func TestMPIMAndUserProfiles(t *testing.T) {
	t.Setenv("CC_STAND_SLACK_BIN", "")
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "xoxp-fixture")
	api := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth.test":
			_, _ = io.WriteString(w, `{"ok":true,"user_id":"U1","team_id":"TA"}`)
		case "/api/users.conversations":
			_, _ = io.WriteString(w, `{"ok":true,"channels":[{"id":"G1","is_mpim":true,"name":"mpdm-owner--foo--bar-1"},{"id":"D1","user":"U3","is_im":true}]}`)
		case "/api/conversations.members":
			_, _ = io.WriteString(w, `{"ok":true,"members":["U2","U1","U3"]}`)
		case "/api/users.info":
			if r.URL.Query().Get("user") == "U2" {
				_, _ = io.WriteString(w, `{"ok":true,"user":{"id":"U2","tz":"Asia/Shanghai","profile":{"real_name":"Stella","image_72":"https://example.org/72","image_48":"https://example.org/48"}}}`)
			} else {
				_, _ = io.WriteString(w, `{"ok":true,"user":{"id":"U3","deleted":true,"is_bot":true,"name":"Tester"}}`)
			}
		case "/api/conversations.history":
			_, _ = io.WriteString(w, `{"ok":true,"messages":[{"user":"U2","ts":"1700000000.000001"},{"user":"U3","ts":"1700000000.000002"}]}`)
		default:
			t.Error("unexpected API")
		}
	})
	a := NewWithTransport(t.TempDir(), api)
	rows, e := a.Conversations(t.Context())
	if e != nil || len(rows) != 2 || rows[0].Title != "Stella, Tester" || rows[1].Raw["bot"] != true || rows[1].Raw["inactive"] != true {
		t.Fatal("MPIM or DM metadata missing")
	}
	var msgs []p.Message
	_, e = a.Read(t.Context(), p.ReadRequest{Source: rows[0].Source, Through: time.Now()}, func(page p.ReadPage) error { msgs = append(msgs, page.Messages...); return nil })
	if e != nil || len(msgs) != 2 || msgs[0].Avatar != "https://example.org/72" || msgs[0].Timezone != "Asia/Shanghai" || msgs[0].IsBot || !msgs[1].IsBot || !msgs[1].Inactive {
		t.Fatal("sender metadata")
	}
}
