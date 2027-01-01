package slackcli

import (
	"encoding/json"
	"net/url"
	"strings"
	"sync/atomic"

	"io"
	"net/http"
	"testing"
	"time"

	p "github.com/alibaba/cc-stand/platform"
)

func senderAdapter(t *testing.T, h func(r *http.Request, body string) string) *Adapter {
	t.Setenv("CC_STAND_SLACK_BIN", "")
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "xoxp-fixture")
	a := NewWithTransport(t.TempDir(), localAPI(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_, _ = io.WriteString(w, h(r, string(b)))
	}))
	a.team, a.user = "T1/U1", "U1"
	return a
}
func senderRead(t *testing.T, a *Adapter, req p.ReadRequest) ([]p.Message, p.ReadResult, error) {
	req.Source = p.Source{Profile: a.team, ConversationID: "C1"}
	if req.Through.IsZero() {
		req.Through = time.Unix(1700000100, 0)
	}
	var out []p.Message
	res, err := a.Read(t.Context(), req, func(page p.ReadPage) error { out = append(out, page.Messages...); return nil })
	return out, res, err
}

func TestColleaguePostingThroughAnAppIsAPerson(t *testing.T) {
	a := senderAdapter(t, func(r *http.Request, _ string) string {
		if r.URL.Path == "/api/users.info" {
			return `{"ok":true,"user":{"id":"U2","name":"maya","is_bot":false}}`
		}
		return `{"ok":true,"messages":[
		 {"ts":"1700000003.000000","user":"U2","text":"three"},
		 {"ts":"1700000002.000000","user":"U2","text":"two","bot_id":"B9","app_id":"A1","bot_profile":{"name":"CC-Stand","icons":{"image_72":"https://example.com/i.png"}}},
		 {"ts":"1700000001.000000","user":"U2","text":"one","bot_id":"B9","app_id":"A1","bot_profile":{"name":"CC-Stand","icons":{"image_72":"https://example.com/i.png"}}}]}`
	})
	msgs, _, err := senderRead(t, a, p.ReadRequest{From: time.Unix(0, 0)})
	if err != nil || len(msgs) != 3 {
		t.Fatal(err, msgs)
	}
	for _, m := range msgs {
		if m.IsBot || m.SenderOpenID != "U2" || m.Sender != "maya" {
			t.Errorf("%s: bot=%v sender=%q open=%q user=%q avatar=%q", m.Content, m.IsBot, m.Sender, m.SenderOpenID, m.SenderUserID, m.Avatar)
		}
	}
}

func TestAppUserIsAPerson(t *testing.T) {
	a := senderAdapter(t, func(r *http.Request, _ string) string {
		if r.URL.Path == "/api/users.info" {
			return `{"ok":true,"user":{"id":"U2","name":"maya","is_bot":false,"is_app_user":true}}`
		}
		return `{"ok":true,"messages":[{"ts":"1700000003.000000","user":"U2","text":"three"}]}`
	})
	msgs, _, err := senderRead(t, a, p.ReadRequest{From: time.Unix(0, 0)})
	if err != nil || len(msgs) != 1 || msgs[0].IsBot {
		t.Fatal("a colleague who authorized the same app is a bot", err, msgs)
	}
}

func TestSlackAvatarDelivery(t *testing.T) {
	t.Setenv("CC_STAND_SLACK_BIN", "")
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "")
	for _, scenario := range []string{"personal", "bot", "missing_scope", "ambiguous"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			bot := scenario != "personal"
			var posts, lookups atomic.Int32
			token := "xoxp-test"
			if bot {
				token = "xoxb-test"
			}
			api := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/oauth.v2.access" && r.Header.Get("Authorization") != "Bearer "+token {
					t.Error("wrong grant")
				}
				switch r.URL.Path {
				case "/api/oauth.v2.access":
					_, _ = io.WriteString(w, `{"ok":true,"team":{"id":"T1"},"access_token":"xoxb-test","token_type":"bot","authed_user":{"id":"U1"}}`)
				case "/api/auth.test":
					if bot {
						_, _ = io.WriteString(w, `{"ok":true,"user_id":"UAPP","bot_id":"B1","team_id":"T1"}`)
					} else {
						_, _ = io.WriteString(w, `{"ok":true,"user_id":"U1","team_id":"T1"}`)
					}
				case "/api/users.info":
					if r.URL.Query().Get("user") != "U1" {
						t.Error("queried app instead of owner")
					}
					lookups.Add(1)
					_, _ = io.WriteString(w, `{"ok":true,"user":{"id":"U1","profile":{"display_name":"Owner","image_512":"https://avatars.slack-edge.com/owner"}}}`)
				case "/api/chat.postMessage":
					n := posts.Add(1)
					var body object
					if json.NewDecoder(r.Body).Decode(&body) != nil || body["channel"] != "C1" || body["text"] != "test" || body["client_msg_id"] != "op" || body["thread_ts"] != "1700000000.123456" {
						t.Error("changed payload")
					}
					if !bot || scenario == "missing_scope" && n == 2 {
						if body["username"] != nil || body["icon_url"] != nil {
							t.Error("unexpected customization")
						}
					} else if body["username"] != "Owner" || body["icon_url"] != "https://avatars.slack-edge.com/owner" {
						t.Error("owner photo missing")
					}
					if scenario == "ambiguous" {
						w.WriteHeader(503)
						return
					}
					if scenario == "missing_scope" && n == 1 {
						_, _ = io.WriteString(w, `{"ok":false,"error":"missing_scope"}`)
						return
					}
					_, _ = io.WriteString(w, `{"ok":true,"channel":"C1","ts":"1700000001.000001"}`)
				default:
					t.Error("unexpected method")
				}
			})
			base := NewWithTransport(t.TempDir(), api)
			var g Authorization
			var err error
			if bot {
				setup := NewOAuth(base)
				opt := Options{Bot: true, Team: "T1", Client: "1.2"}
				raw, _, e := setup.Start(ctx, opt, "callback")
				u, _ := url.Parse(raw)
				manifest, _ := json.Marshal(opt.Manifest("callback"))
				if e != nil || !strings.Contains(u.Query().Get("scope"), "chat:write.customize") || u.Query().Has("user_scope") || !strings.Contains(string(manifest), "chat:write.customize") {
					t.Fatal("bad bot scopes")
				}
				g, err = setup.Finish(ctx, u.Query().Get("state"), "code", "callback")
			} else {
				g, err = base.VerifyToken(ctx, token, "T1")
			}
			a := base.Workspace("T1")
			if err != nil || g.Self.OpenID != "U1" || a.Install(g) != nil {
				t.Fatal("grant not bound")
			}
			a = base.Workspace("T1")
			if _, err = a.ActiveProfileSelectors(ctx); err != nil {
				t.Fatal(err)
			}
			out := p.Outbound{OperationID: "op", Source: p.Source{Profile: "T1/U1", ConversationID: "C1"}, Text: "test", Thread: true, Original: p.Message{ConversationID: "C1", ThreadID: "1700000000.123456"}}
			delivery, e := a.Deliver(ctx, out)
			if scenario == "ambiguous" {
				if !p.IsUnknownMutation(e) || posts.Load() != 1 {
					t.Fatal("ambiguous post replayed")
				}
				return
			}
			if e != nil || delivery.State != p.DeliveryConfirmed {
				t.Fatal("not confirmed", e)
			}
			want := int32(1)
			if scenario == "missing_scope" {
				want = 2
			}
			if posts.Load() != want {
				t.Fatal("wrong number of attempts")
			}
			if bot {
				if _, e := a.Identity(ctx, out.Source.Profile); e != nil || lookups.Load() != 1 {
					t.Fatal("owner not cached")
				}
			}
		})
	}
}

func TestSlackSenderHints(t *testing.T) {
	a := &Adapter{user: "U1", members: map[string]member{}}
	var u member
	u.Profile.Image192 = "https://avatars.slack-edge.com/member"
	a.members["U2"] = u
	for _, tc := range []struct {
		raw            string
		via, self, bot bool
		avatar         string
	}{
		{`{"user":"U1"}`, false, true, false, ""},
		{`{"user":"U1","bot_id":"B1"}`, true, true, false, ""},
		{`{"user":"U2","text":"hello\n— [cc-stand](alibaba/cc-stand)"}`, true, false, false, ""},
		{`{"bot_id":"B1","username":"Sam","icons":{"image_72":"https://avatars.slack-edge.com/sam"},"bot_profile":{"name":"App","icons":{"image_72":"https://a.slack-edge.com/app"}}}`, true, false, true, "https://avatars.slack-edge.com/sam"},
		{`{"bot_id":"B1","text":"asked by <@U2> via stand"}`, true, false, true, u.avatar()},
		{`{"bot_id":"B1","metadata":{"event_payload":{"user_id":"U2"}}}`, true, false, true, u.avatar()},
		{`{"bot_id":"B1","bot_profile":{"name":"Sentry","icons":{"image_48":"https://a.slack-edge.com/app"}}}`, true, false, true, ""},
	} {
		var x message
		if err := json.Unmarshal([]byte(tc.raw), &x); err != nil {
			t.Fatal(err)
		}
		var m p.Message
		x.sender(a, &m, func(id string) string { return id })
		if m.IsBot != tc.bot || m.IsSelf != tc.self || m.ViaBot != tc.via || m.BotAvatar != tc.avatar || x.BotProfile.Name == "Sentry" && m.Avatar != "https://a.slack-edge.com/app" {
			t.Fatal(tc.raw, m)
		}
	}
}
