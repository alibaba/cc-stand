package slackcli

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	p "github.com/alibaba/cc-stand/platform"
)

func TestHeadersActorsAndNames(t *testing.T) {
	for _, sep := range []string{"\n", "\r\n"} {
		raw := "HTTP/2 200" + sep + "NEL: {\"report_to\":\"x\"}" + sep + sep + `{"ok":true}`
		_, body := splitResponse([]byte(raw))
		if string(body) != `{"ok":true}` {
			t.Fatal(string(body))
		}
	}
	dir := t.TempDir()
	bin, _ := filepath.Abs("testdata/slack.py")
	t.Setenv("CC_STAND_FIXTURE", dir)
	t.Setenv("CC_STAND_SLACK_BIN", bin)
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "xoxp-fixture")
	for _, flag := range []string{"events", "headers"} {
		if err := os.WriteFile(filepath.Join(dir, flag), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	a := New(dir)
	ctx := t.Context()
	for range 2 {
		a.InvalidateProfileCache()
		list, e := a.Conversations(ctx)
		if e != nil {
			t.Fatal(e)
		}
		var msgs []p.Message
		for _, ch := range list[:2] {
			_, e = a.Read(ctx, p.ReadRequest{Source: ch.Source, From: time.Unix(0, 0), Through: time.Now()}, func(page p.ReadPage) error { msgs = append(msgs, page.Messages...); return nil })
			if e != nil {
				t.Fatal(e)
			}
		}
		if len(msgs) != 7 || msgs[6].Sender != "Morgan" || msgs[2].SenderUserID != "bot:B12" || msgs[3].SenderUserID != "bot:B12" {
			t.Fatal(msgs)
		}
		for i, m := range msgs[1:5] {
			if m.System != (i == 3) || m.IsBot != (i < 3) || m.SenderOpenID != "" || m.IsSelf {
				t.Fatal(m)
			}
		}
	}
	log, _ := os.ReadFile(filepath.Join(dir, "slack.log"))
	if strings.Count(string(log), "users.info") != 3 || strings.Contains(string(log), "users.list") {
		t.Fatal(string(log))
	}
}

func TestLargeDirectoryActiveDM(t *testing.T) {
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "")
	t.Setenv("CC_STAND_SLACK_BIN", "")
	api := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer xoxp-local" {
			t.Error("missing workspace authorization")
		}
		if r.URL.Path == "/api/auth.test" {
			body, err := io.ReadAll(r.Body)
			if err != nil || string(body) != "{}" || r.Method != "POST" || r.URL.RawQuery != "" || r.Header.Get("Content-Type") != "application/json; charset=utf-8" {
				t.Error("unexpected identity request")
			}
		} else if r.Method != "GET" || r.Header.Get("Content-Type") != "" || r.ContentLength != 0 {
			t.Error("expected a bodyless GET")
		}
		switch r.URL.Path {
		case "/api/auth.test":
			_, _ = io.WriteString(w, `{"ok":true,"team_id":"T_A","user_id":"UOWNER"}`)
		case "/api/users.list":
			t.Error("workspace user list blocked the first directory")
		case "/api/users.conversations":
			q := r.URL.Query()
			if q.Get("types") != "public_channel,private_channel,im,mpim" || q.Get("limit") != "200" || q.Get("exclude_archived") != "true" {
				t.Error("directory request")
			}
			_, _ = io.WriteString(w, `{"ok":true,"channels":[{"id":"D1","is_im":true,"user":"U201"}]}`)
		case "/api/users.info":
			if r.URL.Query().Get("user") != "U201" {
				t.Error("wrong peer")
			}
			_, _ = io.WriteString(w, `{"ok":true,"user":{"id":"U201","name":"Outside first page"}}`)
		default:
			t.Error("unexpected request")
		}
	})
	a := NewWithTransport(t.TempDir(), api).Workspace("T_A")
	a.token = "xoxp-local"
	rows, e := a.Conversations(t.Context())
	if e != nil || len(rows) != 1 || rows[0].Title != "Outside first page" || time.Until(a.expires) > time.Minute {
		t.Fatal("unresolved active DM cached")
	}
}

func TestSlowDMNameDoesNotHideDirectory(t *testing.T) {
	t.Setenv("CC_STAND_SLACK_BIN", "")
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "xoxp-fixture")
	api := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth.test":
			_, _ = io.WriteString(w, `{"ok":true,"team_id":"T_A","user_id":"U1"}`)
		case "/api/users.conversations":
			_, _ = io.WriteString(w, `{"ok":true,"channels":[{"id":"D1","is_im":true,"user":"U2"},{"id":"C1","name":"general"}]}`)
		case "/api/users.info":
			<-r.Context().Done()
		default:
			t.Error("unexpected directory request")
		}
	})
	a := NewWithTransport(t.TempDir(), api)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	rows, err := a.Conversations(ctx)
	if err != nil || ctx.Err() != nil || len(rows) != 2 || rows[1].Title != "general" || !a.LoggedIn() || time.Until(a.expires) > time.Minute {
		t.Fatal("directory blocked by optional user lookup")
	}
}
