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

func slackFiles(t *testing.T, h http.HandlerFunc) (*Adapter, p.Outbound) {
	t.Helper()
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "")
	t.Setenv("CC_STAND_SLACK_BIN", "")
	dir := t.TempDir()
	a := NewWithTransport(dir, localAPI(t, h)).Workspace("T_A")
	a.team, a.user, a.token = "T_A/U1", "U1", "xoxp-local"
	path := filepath.Join(dir, "clip.mp4")
	if e := os.WriteFile(path, []byte(strings.Repeat("v", 3<<20)), 0600); e != nil {
		t.Fatal(e)
	}
	return a, p.Outbound{FilePath: path, MediaType: "video", OperationID: "op", Source: p.Source{Profile: a.team, ConversationID: "C1"}}
}

func TestVideoUploadReportsProgressAndCancels(t *testing.T) {
	arrived, release, completed := make(chan struct{}), make(chan struct{}), false
	a, out := slackFiles(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/files.getUploadURLExternal":
			_, _ = io.WriteString(w, `{"ok":true,"file_id":"F1","upload_url":"https://files.slack.com/upload"}`)
		case "/upload":
			_, _ = io.ReadFull(r.Body, make([]byte, 1<<20))
			close(arrived)
			// The rest waits on the socket until the owner cancels.
			<-release
		case "/api/files.completeUploadExternal":
			completed = true
		}
	})
	ctx, transfer := p.WithTransfer(context.Background(), 3<<20)
	type result struct {
		d p.Delivery
		e error
	}
	done := make(chan result, 1)
	go func() { d, e := a.Deliver(ctx, out); done <- result{d, e} }()
	<-arrived
	if sent, total, committed := transfer.Progress(); sent < 1<<20 || total != 3<<20 || committed {
		t.Fatal(sent, total, committed)
	}
	if !transfer.Cancel() {
		t.Fatal("cancel refused")
	}
	defer close(release)
	select {
	case r := <-done:
		if r.e == nil || p.IsUnknownMutation(r.e) || r.d.State != p.DeliveryRejected || completed {
			t.Fatal(r, completed)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not stop the upload")
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestUploadHasTheWholeTransferTime(t *testing.T) {
	a, out := slackFiles(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true,"file_id":"F1","upload_url":"https://files.slack.com/upload"}`)
	})
	ctx, stop := context.WithTimeout(t.Context(), 30*time.Minute)
	defer stop()
	limit, _ := ctx.Deadline()
	api, asked := a.transport, false
	a.transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/upload" {
			asked = true
			if at, _ := r.Context().Deadline(); at.Before(limit) {
				t.Error("cut before the transfer's own limit by", limit.Sub(at))
			}
		}
		return api.RoundTrip(r)
	})
	_, _ = a.Deliver(ctx, out)
	if !asked {
		t.Fatal("no upload")
	}
}

func TestUploadRefusalsSayWhy(t *testing.T) {
	for code, want := range map[string]string{"missing_scope": "“Uploading files”", "file_uploads_disabled": "does not allow", "over_storage_limit": "storage", "whatever": "failed"} {
		a, out := slackFiles(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"ok":false,"error":"`+code+`"}`)
		})
		if d, e := a.Deliver(t.Context(), out); e == nil || d.State != p.DeliveryRejected || !strings.Contains(d.Detail, want) {
			t.Fatal(code, d, e)
		}
	}
	a := &Adapter{}
	if can := a.Attachments([]string{"files:read"}); can.Send || can.Reason == "" {
		t.Fatal(can)
	}
	if can := a.Attachments([]string{"files:read", "files:write"}); !can.Send || can.Video != "native" {
		t.Fatal(can)
	}
}

func TestVideoCoverIsASecondResource(t *testing.T) {
	a, _ := slackFiles(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/files.info" {
			if r.FormValue("file") != "F9" {
				t.Error("wrong lookup", r.FormValue("file"))
			}
			_, _ = io.WriteString(w, `{"ok":true,"file":{"id":"F9","mimetype":"video/mp4","url_private":"https://files.slack.com/movie","thumb_video":"https://files.slack.com/cover"}}`)
			return
		}
		_, _ = io.WriteString(w, r.URL.Path)
	})
	item := a.attachment(fileInfo{ID: "F9", Name: "a.mp4", Mimetype: "video/mp4", Private: "https://files.slack.com/movie", Poster: "https://files.slack.com/cover", Duration: 1500})
	if item.Kind != "video" || item.PosterID != "F9/poster" || item.DurationMS != 1500 {
		t.Fatal(item)
	}
	for _, cold := range []bool{false, true} {
		for id, want := range map[string]string{"F9": "/movie", "F9/poster": "/cover"} {
			if cold {
				a.files = nil
			}
			out := filepath.Join(t.TempDir(), "out")
			m := p.Message{Profile: a.team, Attachments: []p.Attachment{{Kind: "image", ResourceID: id}}}
			if e := a.DownloadMedia(t.Context(), m, id, out); e != nil {
				t.Fatal(id, cold, e)
			}
			if b, _ := os.ReadFile(out); string(b) != want {
				t.Fatal(id, string(b))
			}
		}
	}
}
