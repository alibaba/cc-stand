package slackcli

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	p "github.com/alibaba/cc-stand/platform"
)

func TestPrivateDownloadAndExternalUpload(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "")
	t.Setenv("CC_STAND_SLACK_BIN", "")
	var requests atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path == "/upload" {
			body, _ := io.ReadAll(r.Body)
			if r.Header.Get("Authorization") != "" || string(body) != "sample" || r.Method != "POST" {
				t.Error("unsafe upload")
			}
			w.WriteHeader(200)
			return
		}
		if r.Header.Get("Authorization") != "Bearer xoxp-local" {
			t.Error("wrong workspace token")
		}
		switch r.URL.Path {
		case "/download":
			_, _ = io.WriteString(w, "sample")
		case "/redirect":
			http.Redirect(w, r, "https://files.slack.com.example.org/leak", http.StatusFound)
		case "/api/files.getUploadURLExternal":
			if r.FormValue("filename") != "sample.txt" || r.FormValue("length") != "6" {
				t.Error("wrong upload metadata")
			}
			_, _ = io.WriteString(w, `{"ok":true,"file_id":"F1","upload_url":"https://files.slack.com/upload"}`)
		case "/api/files.completeUploadExternal":
			var data struct {
				Channel string `json:"channel_id"`
				Files   []fileInfo
			}
			if json.NewDecoder(r.Body).Decode(&data) != nil || data.Channel != "C1" || len(data.Files) != 1 || data.Files[0].ID != "F1" {
				t.Error("wrong file binding")
			}
			_, _ = io.WriteString(w, `{"ok":true,"files":[{"id":"F1","name":"sample.txt"}]}`)
		default:
			t.Error("unexpected file request")
		}
	})
	a := NewWithTransport(dir, localAPI(t, handler)).Workspace("T_A")
	a.team = "T_A/U1"
	a.user = "U1"
	a.token = "xoxp-local"
	for _, bad := range []string{"http://files.slack.com/x", "https://slack.com.bad/x", "https://badslack.com/x", "https://evil@files.slack.com/x", "https://files.slack.com:8443/x", "https://127.0.0.1/x", "https://foo.slack.com\\@evil.example/x"} {
		if slackURL(bad) {
			t.Error("accepted invalid file host")
		}
	}
	file := fileInfo{ID: "F1", Name: "art.png", Mimetype: "image/png", Size: 6, Download: "https://files.slack.com/redirect"}
	item := a.attachment(file)
	if item.Kind != "image" || item.Size != 6 || item.ResourceID != "F1" {
		t.Fatal("missing media metadata")
	}
	m := p.Message{Profile: "T_B/U1", Attachments: []p.Attachment{item}}
	path := filepath.Join(dir, "sample.txt")
	if a.DownloadMedia(t.Context(), m, "F1", path) == nil || requests.Load() != 0 {
		t.Fatal("cross account read")
	}
	m.Profile = a.team
	if a.DownloadMedia(t.Context(), m, "F1", path) == nil || requests.Load() != 1 {
		t.Fatal("unsafe redirect")
	}
	file.Download = "https://files.slack.com/download"
	a.attachment(file)
	if a.DownloadMedia(t.Context(), m, "F1", path) != nil {
		t.Fatal("download failed")
	}
	data, e := os.ReadFile(path)
	if e != nil || string(data) != "sample" {
		t.Fatal("wrong download bytes")
	}
	out := p.Outbound{FilePath: path, MediaType: "file", OperationID: "op", Source: p.Source{Profile: a.team, ConversationID: "C1"}}
	sent, e := a.Deliver(t.Context(), out)
	if e != nil || sent.State != p.DeliveryConfirmed || sent.Receipt.FileID != "F1" || sent.MessageID != "" || requests.Load() != 5 {
		t.Fatal("upload failed")
	}
	out.Source.Profile = "T_B/U1"
	if _, e = a.Deliver(t.Context(), out); e == nil || requests.Load() != 5 {
		t.Fatal("cross account upload")
	}
	out.Source.Profile = a.team
	out.AITag = true
	if _, e = a.Prepare(t.Context(), out); e == nil {
		t.Fatal("automated upload")
	}
}

func TestExternalUploadWithInitialCommentAIDisclosureAndThreadTS(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "")
	t.Setenv("CC_STAND_SLACK_BIN", "")

	reportPath := filepath.Join(dir, "哈萨克斯坦研判_品牌版.html")
	const htmlBody = "<!DOCTYPE html><html><body>Brand Report</body></html>"
	if err := os.WriteFile(reportPath, []byte(htmlBody), 0600); err != nil {
		t.Fatal(err)
	}

	type completePayload struct {
		Channel        string     `json:"channel_id"`
		InitialComment string     `json:"initial_comment"`
		ThreadTS       string     `json:"thread_ts"`
		Files          []fileInfo `json:"files"`
	}
	var captured []completePayload

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/upload" {
			body, _ := io.ReadAll(r.Body)
			if r.Header.Get("Authorization") != "" || string(body) != htmlBody || r.Method != http.MethodPost {
				t.Errorf("unexpected upload request: auth=%q len=%d", r.Header.Get("Authorization"), len(body))
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Header.Get("Authorization") != "Bearer xoxp-local" {
			t.Errorf("missing workspace token on %s", r.URL.Path)
		}
		switch r.URL.Path {
		case "/api/files.getUploadURLExternal":
			_, _ = io.WriteString(w, `{"ok":true,"file_id":"F_BRAND","upload_url":"https://files.slack.com/upload"}`)
		case "/api/files.completeUploadExternal":
			var req completePayload
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode completeUploadExternal: %v", err)
			}
			captured = append(captured, req)
			_, _ = io.WriteString(w, `{"ok":true,"files":[{"id":"F_BRAND","name":"哈萨克斯坦研判_品牌版.html","mimetype":"text/html"}]}`)
		default:
			t.Errorf("unexpected request path: %s", r.URL.Path)
		}
	})

	a := NewWithTransport(dir, localAPI(t, handler)).Workspace("T_A")
	a.team = "T_A/U1"
	a.user = "U1"
	a.token = "xoxp-local"
	src := p.Source{Profile: a.team, ConversationID: "C_REPORT"}

	// 1. Single-hop file + caption + suffix AI disclosure + mention + thread reply (resolving ThreadID over OpenMessageID).
	out1 := p.Outbound{
		Source:         src,
		FilePath:       reportPath,
		MediaType:      "file",
		Text:           "林总，品牌重构版报告已附上，请审阅。",
		Mentions:       []string{"ULINHUI"},
		AITag:          true,
		DisclosureText: "— AI 助手代拟",
		Thread:         true,
		Original: p.Message{
			Profile:        a.team,
			ConversationID: "C_REPORT",
			OpenMessageID:  "1700000005.000200",
			ThreadID:       "1700000001.000100",
		},
		OperationID: "op-thread-ai-1",
	}
	if _, err := a.Prepare(t.Context(), out1); err != nil {
		t.Fatalf("Prepare rejected valid file+caption+thread+AI combination: %v", err)
	}
	res1, err := a.Deliver(t.Context(), out1)
	if err != nil || res1.State != p.DeliveryConfirmed || res1.Receipt.FileID != "F_BRAND" {
		t.Fatalf("Deliver failed: res=%+v err=%v", res1, err)
	}
	if len(captured) != 1 {
		t.Fatalf("expected 1 completeUploadExternal call, got %d", len(captured))
	}
	wantComment1 := "<@ULINHUI> 林总，品牌重构版报告已附上，请审阅。\n— AI 助手代拟"
	if captured[0].Channel != "C_REPORT" || captured[0].InitialComment != wantComment1 || captured[0].ThreadTS != "1700000001.000100" || len(captured[0].Files) != 1 || captured[0].Files[0].ID != "F_BRAND" {
		t.Fatalf("unexpected completeUploadExternal payload: %+v", captured[0])
	}

	// 2. Prefix AI disclosure & pre-rendered disclosure are idempotent (never doubled) and root OpenMessageID used when ThreadID empty.
	out2 := p.Outbound{
		Source:         src,
		FilePath:       reportPath,
		MediaType:      "file",
		Text:           "[AI] 已更新第二版",
		AITag:          true,
		DisclosureText: "[AI] ",
		Thread:         true,
		Original: p.Message{
			ConversationID: "C_REPORT",
			OpenMessageID:  "1700000010.000300",
		},
		OperationID: "op-thread-ai-2",
	}
	if _, err := a.Deliver(t.Context(), out2); err != nil {
		t.Fatalf("Deliver prefix disclosure failed: %v", err)
	}
	if len(captured) != 2 || captured[1].InitialComment != "[AI] 已更新第二版" || captured[1].ThreadTS != "1700000010.000300" {
		t.Fatalf("unexpected second completeUploadExternal payload: %+v", captured[1])
	}

	// 3. Invalid combinations & >20 MiB limit must be rejected in Prepare with zero extra network calls.
	oversizePath := filepath.Join(dir, "oversize.bin")
	f, err := os.OpenFile(oversizePath, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxSlackUploadBytes + 1); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()

	for name, bad := range map[string]p.Outbound{
		"oversize_20mib": {
			Source: src, FilePath: oversizePath, MediaType: "file", OperationID: "bad-1",
		},
		"disclosure_without_aitag": {
			Source: src, FilePath: reportPath, MediaType: "file", Text: "hi", DisclosureText: "— AI", AITag: false, OperationID: "bad-2",
		},
		"wrong_thread_channel": {
			Source: src, FilePath: reportPath, MediaType: "file", Text: "hi", Thread: true,
			Original: p.Message{ConversationID: "C_OTHER", OpenMessageID: "1700000001.000100"}, OperationID: "bad-3",
		},
		"invalid_thread_ts": {
			Source: src, FilePath: reportPath, MediaType: "file", Text: "hi", Thread: true,
			Original: p.Message{ConversationID: "C_REPORT", OpenMessageID: "not-a-ts"}, OperationID: "bad-4",
		},
		"quote_unsupported": {
			Source: src, FilePath: reportPath, MediaType: "file", Text: "hi", Quote: true, OperationID: "bad-5",
		},
	} {
		if _, err := a.Prepare(t.Context(), bad); err == nil {
			t.Fatalf("expected Prepare rejection for %s", name)
		}
	}
	if len(captured) != 2 {
		t.Fatalf("rejected requests should not hit completeUploadExternal: count=%d", len(captured))
	}
}

func TestMediaRotationAndLoginRedirects(t *testing.T) {
	t.Setenv("CC_STAND_SLACK_BIN", "")
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "")
	for _, mode := range []string{"near expiry", "html", "login", "persistent html", "real html", "cdn"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			var refresh, info atomic.Int32
			api := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/oauth.v2.access":
					if refresh.Add(1) > 1 || r.FormValue("grant_type") != "refresh_token" {
						t.Error("unexpected renewal")
					}
					_, _ = io.WriteString(w, `{"ok":true,"access_token":"xoxp-renewed","refresh_token":"next","expires_in":3600}`)
				case "/api/files.info":
					info.Add(1)
					_, _ = io.WriteString(w, `{"ok":true,"file":{"id":"F1","url_private_download":"https://files.slack.com/fresh"}}`)
				case "/file", "/fresh":
					if (r.URL.Path == "/fresh" || mode == "near expiry") && r.Header.Get("Authorization") != "Bearer xoxp-renewed" {
						t.Error("used stale token")
					}
					switch {
					case mode == "persistent html" || mode == "real html" || mode == "html" && r.URL.Path == "/file":
						w.Header().Set("Content-Type", "text/html; charset=UTF-8")
						_, _ = io.WriteString(w, "<html>page</html>")
					case mode == "login" && r.URL.Path == "/file":
						http.Redirect(w, r, "https://workspace.slack.com/?redir=private", http.StatusFound)
					case mode == "cdn":
						http.Redirect(w, r, "https://images.slack-files.com/cdn", http.StatusFound)
					default:
						_, _ = io.WriteString(w, "document")
					}
				case "/cdn", "/edge":
					if r.Header.Get("Authorization") != "" || r.Header.Get("Referer") != "" {
						t.Error("forwarded credentials")
					}
					if r.URL.Path == "/cdn" {
						http.Redirect(w, r, "https://cache.slack-edge.com/edge", http.StatusFound)
						return
					}
					_, _ = io.WriteString(w, "document")
				default:
					t.Error("followed unsafe redirect")
				}
			})
			a := NewWithTransport(dir, api).Workspace("T_A")
			a.team = "T_A/U1"
			a.token = "xoxp-local"
			a.auth = personal{grant: grant{Token: a.token, User: "U1", Refresh: "fixture"}}
			if mode == "near expiry" {
				a.auth.Expires = time.Now().Unix() + 2
			}
			item := a.attachment(fileInfo{ID: "F1", Mimetype: "application/pdf", Download: "https://files.slack.com/file"})
			if mode == "real html" {
				item.MimeType = "text/html"
			}
			path := filepath.Join(dir, "download")
			err := a.DownloadMedia(t.Context(), p.Message{Profile: a.team, Attachments: []p.Attachment{item}}, "F1", path)
			data, e := os.ReadFile(path)
			if mode == "persistent html" {
				if err == nil || !os.IsNotExist(e) || a.files["F1"] != "" || refresh.Load() != 1 || info.Load() != 1 {
					t.Fatal("login page written or unbounded retry")
				}
				return
			}
			want := "document"
			if mode == "real html" {
				want = "<html>page</html>"
			}
			if err != nil || string(data) != want || (refresh.Load() == 1) != (mode != "cdn" && mode != "real html") || (info.Load() == 1) != (mode == "login" || mode == "html") {
				t.Fatal("incorrect recovery or CDN download")
			}
		})
	}
}
func TestDownloadDoesNotBlockIdentity(t *testing.T) {
	t.Setenv("CC_STAND_SLACK_BIN", "")
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "")
	blocked, release := make(chan struct{}), make(chan struct{})
	api := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/users.info" {
			_, _ = io.WriteString(w, `{"ok":true,"user":{"id":"U1"}}`)
			return
		}
		if r.URL.Path == "/api/auth.test" {
			_, _ = io.WriteString(w, `{"ok":true,"team_id":"T_A","user_id":"U1"}`)
			return
		}
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		close(blocked)
		<-release
		_, _ = io.WriteString(w, "done")
	})
	dir := t.TempDir()
	a := NewWithTransport(dir, api).Workspace("T_A")
	a.team = "T_A/U1"
	a.token = "xoxp-local"
	item := a.attachment(fileInfo{ID: "F1", Download: "https://files.slack.com/download"})
	done, checked := make(chan error, 1), make(chan error, 1)
	go func() {
		done <- a.DownloadMedia(t.Context(), p.Message{Profile: "T_A/U1", Attachments: []p.Attachment{item}}, "F1", filepath.Join(dir, "out"))
	}()
	select {
	case <-blocked:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("no file request")
	}
	go func() { _, err := a.Identity(t.Context(), "T_A/U1"); checked <- err }()
	select {
	case err := <-checked:
		if err != nil {
			t.Error("identity failed")
		}
	case <-time.After(3 * time.Second):
		t.Error("stream blocked identity")
	}
	close(release)
	if <-done != nil {
		t.Fatal("stream interrupted")
	}
}
