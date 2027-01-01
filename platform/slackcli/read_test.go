package slackcli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	p "github.com/alibaba/cc-stand/platform"
)

func TestSlackHistoryQuery(t *testing.T) {
	t.Setenv("CC_STAND_SLACK_BIN", "")
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "xoxp-fixture")
	for _, tc := range []struct {
		name             string
		from             time.Time
		history, replies string
	}{
		{"cold", time.Unix(0, 0), "", ""},
		{"zero", time.Time{}, "", ""},
		{"incremental", time.Unix(1700000000, 123000), "1699913700.000456", "1700000000.000123"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var count atomic.Int32
			api := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
				want := url.Values{"channel": {"C1"}, "latest": {"1700000100.000456"}, "inclusive": {"true"}, "limit": {"200"}}
				method, oldest := "conversations.history", tc.history
				response := `{"ok":true,"messages":[]}`
				step := count.Add(1)
				if tc.from.Unix() <= 0 && step > 1 {
					step++
				}
				switch step {
				case 1:
					response = `{"ok":true,"messages":[{"ts":"1700000001.000123","reply_count":1}],"response_metadata":{"next_cursor":"a+b/=="}}`
				case 2:
					want.Set("cursor", "a+b/==")
				case 3:
					method, oldest = "conversations.replies", tc.replies
					want.Set("ts", "1700000001.000123")
					response = `{"ok":true,"messages":[{"ts":"1700000002.000123","thread_ts":"1700000001.000123"}]}`
				default:
					t.Error("unexpected request")
				}
				if oldest != "" {
					want.Set("oldest", oldest)
				}
				if r.Method != http.MethodGet || r.ContentLength != 0 || r.Header.Get("Content-Type") != "" ||
					r.Header.Get("Authorization") != "Bearer xoxp-fixture" || r.URL.Path != "/api/"+method || r.URL.RawQuery != want.Encode() {
					t.Error("invalid Slack query for", method)
					_, _ = io.WriteString(w, `{"ok":false,"error":"invalid_arguments"}`)
					return
				}
				_, _ = io.WriteString(w, response)
			})
			a := NewWithTransport(t.TempDir(), api)
			a.team, a.user = "T1/U1", "U1"
			req := p.ReadRequest{Source: p.Source{Profile: a.team, ConversationID: "C1"}, From: tc.from, Through: time.Unix(1700000100, 456000)}
			req.ThreadFrom = map[string]time.Time{"1700000001.000123": tc.from}
			n := 0
			var through time.Time
			res, err := a.Read(t.Context(), req, func(page p.ReadPage) error {
				n += len(page.Messages)
				through = page.CoveredThrough
				return nil
			})
			wantCalls := int32(3)
			if tc.from.Unix() <= 0 {
				wantCalls = 2
			}
			if err != nil || !res.Complete || count.Load() != wantCalls || n != 2 || !through.Equal(req.Through) {
				t.Fatal("history or thread incomplete")
			}
		})
	}
}

func TestSlackQueryMethods(t *testing.T) {
	t.Setenv("CC_STAND_SLACK_BIN", "")
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "xoxp-fixture")
	for _, tc := range []struct {
		method string
		args   object
		query  string
	}{
		{"conversations.info", object{"channel": "C1"}, "channel=C1"},
		{"conversations.members", object{"channel": "C1", "cursor": "", "limit": 200}, "channel=C1&limit=200"},
		{"users.info", object{"user": "U1"}, "user=U1"},
		{"files.info", object{"file": "F1"}, "file=F1"},
	} {
		t.Run(tc.method, func(t *testing.T) {
			api := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.ContentLength != 0 || r.Header.Get("Content-Type") != "" ||
					r.Header.Get("Authorization") != "Bearer xoxp-fixture" || r.URL.RawQuery != tc.query {
					t.Error("invalid read request")
				}
				_, _ = io.WriteString(w, `{"ok":true}`)
			})
			if NewWithTransport(t.TempDir(), api).api(t.Context(), tc.method, tc.args, nil) != nil {
				t.Fatal("read failed")
			}
		})
	}
}

func TestSlackErrorDiagnostics(t *testing.T) {
	t.Setenv("CC_STAND_SLACK_BIN", "")
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "xoxp-fixture")
	for _, tc := range []struct {
		code    string
		visible bool
	}{
		{"invalid_ts_oldest", true}, {"invalid_arguments", true}, {"not_in_channel", true}, {"missing_scope", true},
		{"private_canary", false}, {"private text", false}, {"xoxp-private", false},
	} {
		api := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(object{"ok": false, "error": tc.code, "response_metadata": object{"messages": []string{"canary"}}})
		})
		a := NewWithTransport(t.TempDir(), api)
		if a.api(t.Context(), "conversations.history", object{"channel": "C1"}, nil) == nil {
			t.Fatal("accepted rejection")
		}
		hint := a.Diagnostic().Text + " " + a.Diagnostic().Detail
		if strings.Contains(hint, "canary") || strings.Contains(hint, tc.code) != tc.visible {
			t.Error("missing or unsafe diagnostic")
		}
	}
}

func TestThreadBudgetAndSystemEvents(t *testing.T) {
	t.Setenv("CC_STAND_SLACK_BIN", "")
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "xoxp-fixture")
	var count atomic.Int32
	api := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/conversations.history" {
			var rows []object
			for i := 0; i < 1253; i++ {
				rows = append(rows, object{"ts": ts(time.Unix(1700000000+int64(i), 0)), "reply_count": 1, "user": "USLACKBOT", "bot_id": "B1", "subtype": "huddle_thread", "blocks": []object{{"type": "section"}}})
			}
			_ = json.NewEncoder(w).Encode(object{"ok": true, "messages": rows})
		} else {
			n := count.Add(1)
			want := ts(time.Unix(1700001254-int64(n), 0))
			if n == 1 {
				want = "1699999999.000000" // One queued thread, then the most recent discoveries.
			}
			if r.URL.Path != "/api/conversations.replies" || r.URL.Query().Get("ts") != want {
				t.Error("wrong priority")
			}
			_, _ = io.WriteString(w, `{"ok":true,"messages":[]}`)
		}
	})
	a := NewWithTransport(t.TempDir(), api)
	a.team, a.user = "T1/U1", "U1"
	req := p.ReadRequest{Buffered: true, From: time.Unix(1699999999, 0), Source: p.Source{Profile: a.team, ConversationID: "C1"}, Through: time.Unix(1700010000, 0), Threads: []string{"1699999999.000000"}}
	seen := 0
	_, err := a.Read(t.Context(), req, func(page p.ReadPage) error {
		for _, m := range page.Messages {
			seen++
			if !m.System || m.IsBot || m.Card != nil || m.Content != "A huddle started" {
				t.Fatal("system card")
			}
		}
		return nil
	})
	if err != nil || count.Load() != 15 || seen != 1253 {
		t.Fatal(err, count.Load(), seen)
	}
}

func TestColdWindowDrainsThreadBeforeCheckpoint(t *testing.T) {
	t.Setenv("CC_STAND_SLACK_BIN", "")
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "xoxp-fixture")
	stamp := func(i int) string { return ts(time.Unix(1700000000+int64(i), 0)) }
	root := stamp(199)
	for _, partial := range []bool{true, false} {
		api := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
			var rows []object
			switch r.URL.Path {
			case "/api/conversations.history":
				for i := 199; i >= 0; i-- {
					rows = append(rows, object{"ts": stamp(i)})
				}
				rows[0]["reply_count"] = 201
			case "/api/conversations.replies":
				if r.URL.Query().Get("ts") != root || r.URL.Query().Has("oldest") {
					t.Error("wrong cold reply query")
				}
				if r.URL.Query().Get("cursor") == "" {
					for i := 199; i < 399; i++ {
						rows = append(rows, object{"ts": stamp(i), "thread_ts": root})
					}
					_ = json.NewEncoder(w).Encode(object{"ok": true, "messages": rows, "response_metadata": object{"next_cursor": "tail"}})
					return
				}
				if partial {
					_, _ = io.WriteString(w, `{"ok":false,"error":"incomplete"}`)
					return
				}
				rows = []object{{"ts": stamp(399), "thread_ts": root}, {"ts": stamp(400), "thread_ts": root}}
			default:
				t.Error(r.URL.Path)
			}
			_ = json.NewEncoder(w).Encode(object{"ok": true, "messages": rows})
		})
		a := NewWithTransport(t.TempDir(), api)
		a.team, a.user = "T1/U1", "U1"
		req := p.ReadRequest{From: time.Unix(0, 0), Through: time.Unix(1700000500, 0), Source: p.Source{Profile: a.team, ConversationID: "C1"}}
		var messages []p.Message
		var covered, chat bool
		result, err := a.Read(t.Context(), req, func(page p.ReadPage) error {
			messages = append(messages, page.Messages...)
			if !page.ThreadCoveredThrough.IsZero() {
				if len(messages) != 401 || page.ThreadID != root || page.ThreadCoveredThrough != req.Through {
					t.Fatal("premature thread checkpoint")
				}
				covered = true
			}
			chat = chat || !page.CoveredThrough.IsZero()
			return nil
		})
		if partial {
			if err == nil || result.Complete || covered || chat {
				t.Fatal("incomplete pagination advanced coverage")
			}
		} else if err != nil || !result.Complete || !covered || !chat || messages[400].ID != stamp(400) {
			t.Fatal("missing tail", err, len(messages))
		}
	}
}
