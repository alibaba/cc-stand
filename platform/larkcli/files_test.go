package larkcli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	p "github.com/alibaba/cc-stand/platform"
)

func fileFixture(t *testing.T) (*Adapter, string, p.Outbound) {
	t.Helper()
	dir := t.TempDir()
	bin, _ := filepath.Abs("testdata/lark.py")
	t.Setenv("CC_STAND_FIXTURE", dir)
	t.Setenv("CC_STAND_LARK_CLI_BIN", bin)
	out := p.Outbound{OperationID: "op", Source: p.Source{Profile: "test", Type: "user", ConversationID: "oc_dm"}}
	for name, body := range map[string]string{"clip.mp4": "video bytes", "clip.webm": "webm bytes", "cover.jpg": "cover"} {
		if e := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
	}
	return New("test"), dir, out
}

func uploads(t *testing.T, dir string) []map[string]any {
	raw, _ := os.ReadFile(filepath.Join(dir, "uploads.jsonl"))
	var out []map[string]any
	for line := range strings.Lines(string(raw)) {
		var row map[string]any
		if e := json.Unmarshal([]byte(line), &row); e != nil {
			t.Fatal(e)
		}
		out = append(out, row)
	}
	return out
}

func TestVideoIsUploadedWithCoverThenSentAsMedia(t *testing.T) {
	a, dir, out := fileFixture(t)
	out.MediaType, out.FilePath, out.PosterPath, out.DurationMS = "video", filepath.Join(dir, "clip.mp4"), filepath.Join(dir, "cover.jpg"), 4200
	sent, e := a.Deliver(t.Context(), out)
	if e != nil || sent.State != p.DeliveryConfirmed || sent.MessageID != "om_file" {
		t.Fatal(sent, e)
	}
	got := uploads(t, dir)
	if len(got) != 2 || got[0]["image_type"] != "message" || got[1]["file_type"] != "mp4" || got[1]["duration"] != "4200" || got[1]["file_name"] != "clip.mp4" {
		t.Fatal(got)
	}
	log, _ := os.ReadFile(filepath.Join(dir, "lark.log"))
	if !strings.Contains(string(log), "--msg-type media") || !strings.Contains(string(log), `"image_key":"img_up"`) {
		t.Fatal(string(log))
	}
	out.PosterPath = ""
	if _, e := a.Prepare(t.Context(), out); e == nil {
		t.Fatal("Lark needs a cover")
	}
}

// Uploading an .mp4 as "mp4" and sending it as a file is refused with 230055.
func TestVideoAsFileUsesStreamType(t *testing.T) {
	for _, name := range []string{"clip.mp4", "clip.webm"} {
		a, dir, out := fileFixture(t)
		out.MediaType, out.FilePath = "file", filepath.Join(dir, name)
		if sent, e := a.Deliver(t.Context(), out); e != nil || sent.State != p.DeliveryConfirmed {
			t.Fatal(name, sent, e)
		}
		if got := uploads(t, dir); len(got) != 1 || got[0]["file_type"] != "stream" {
			t.Fatal(got)
		}
	}
}

func TestUploadFailureIsKnownUnsent(t *testing.T) {
	a, dir, out := fileFixture(t)
	out.MediaType, out.FilePath = "file", filepath.Join(dir, "clip.mp4")
	for code, want := range map[string]string{"234006": "files of this size", "99991672": "im:resource", "1": "Nothing was sent"} {
		if err := os.WriteFile(filepath.Join(dir, "upload-code"), []byte(code), 0600); err != nil {
			t.Fatal(err)
		}
		sent, e := a.Deliver(t.Context(), out)
		if e == nil || p.IsUnknownMutation(e) || sent.State != p.DeliveryRejected || !strings.Contains(sent.Detail, want) || code == "1" && sent.Said.Detail != "code 1" {
			t.Fatal(code, sent, e)
		}
	}
	if err := os.Remove(filepath.Join(dir, "upload-code")); err != nil {
		t.Fatal(err)
	}

	// Cancelled between the upload and the message.
	ctx, transfer := p.WithTransfer(context.Background(), 1)
	transfer.Cancel()
	if sent, e := a.Deliver(ctx, out); e == nil || sent.State != p.DeliveryRejected {
		t.Fatal(sent, e)
	}
	if log, _ := os.ReadFile(filepath.Join(dir, "lark.log")); strings.Contains(string(log), "+messages-send") {
		t.Fatal("message sent after a failure or cancellation")
	}
}

func TestLarkUploadPermissionAndInvalidReceipts(t *testing.T) {
	a, dir, out := fileFixture(t)
	out.MediaType, out.FilePath = "image", filepath.Join(dir, "cover.jpg")
	for _, tc := range []struct {
		response string
		scope    bool
	}{
		{`{"ok":false,"error":{"type":"authorization","subtype":"missing_scope","missing_scopes":["im:resource"],"hint":"PRIVATE"}}`, true},
		{`{"ok":false,"error":{"subtype":"token_scope_insufficient"}}`, true},
		{`{"ok":false,"error":{"type":"api","message":"Missing im:resource PRIVATE"}}`, true},
		{`{"ok":false,"error":{"type":"permission_denied"}}`, true},
		{`{"code":99991672,"msg":"PRIVATE"}`, true},
		{`{"ok":false,"error":{"type":"network","message":"PRIVATE"}}`, false},
		{`{"ok":true,"data":{"file_key":"file_wrong"}}`, false},
		{`{"ok":true,"data":{"image_key":"file_wrong"}}`, false},
		{`{"ok":true,"data":{}}`, false},
	} {
		if err := os.WriteFile(filepath.Join(dir, "upload-output"), []byte(tc.response), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := a.Deliver(t.Context(), out)
		if err == nil || p.IsUnknownMutation(err) || got.State != p.DeliveryRejected || strings.Contains(got.Detail, "PRIVATE") ||
			strings.Contains(got.Detail, "im:resource") != tc.scope || !strings.Contains(got.Detail, "Nothing was sent.") {
			t.Fatal(tc.response, got, err)
		}
	}
	if log, err := os.ReadFile(filepath.Join(dir, "lark.log")); err != nil || strings.Contains(string(log), "+messages-") || strings.Contains(string(log), "--as bot") {
		t.Fatal("unexpected send or identity", string(log), err)
	}
}

func TestInboundVideoForms(t *testing.T) {
	a := New("test")
	item := func(kind, content string) feishuMessage {
		var m feishuMessage
		raw, _ := json.Marshal(map[string]any{"message_id": "om_1", "msg_type": kind, "body": map[string]any{"content": content}})
		if e := json.Unmarshal(raw, &m); e != nil {
			t.Fatal(e)
		}
		return m
	}
	m := a.convert(item("media", `{"file_key":"file_v","image_key":"img_c","file_name":"trip.mp4","duration":5000}`), p.Source{}, "", "")
	if f := m.Attachments[0]; m.Content != "[视频]" || f.Kind != "video" || f.ResourceID != "file_v" || f.PosterID != "img_c" || f.FileName != "trip.mp4" || f.DurationMS != 5000 {
		t.Fatal(m.Content, f)
	}
	// The thread shortcut returns a tag instead of the body.
	tag := feishuMessage{MessageID: "om_2", Content: `<video key="file_v" name="a &amp; b.mp4" duration="3s" cover_image_key="img_c"/>`}
	m = a.convert(tag, p.Source{}, "", "")
	if len(m.Attachments) != 1 || m.Content != "[视频]" || m.Attachments[0].FileName != "a & b.mp4" || m.Attachments[0].DurationMS != 3000 || m.Attachments[0].PosterID != "img_c" {
		t.Fatal(m)
	}
	m = a.convert(item("post", `{"content":[[{"tag":"text","text":"look"}],[{"tag":"media","file_key":"file_p","image_key":"img_p"}]]}`), p.Source{}, "", "")
	if len(m.Attachments) != 1 || m.Attachments[0].Kind != "video" || m.Attachments[0].ResourceID != "file_p" || !strings.Contains(m.Content, "look") {
		t.Fatal(m)
	}
	if text := a.convert(feishuMessage{Content: `use <video key="x"/> in html`}, p.Source{}, "", ""); len(text.Attachments) != 0 || !strings.Contains(text.Content, "in html") {
		t.Fatal("typed markup became an attachment", text)
	}
}

func TestInboundPostImages(t *testing.T) {
	a := New("test")
	post := func(body string) p.Message {
		var x feishuMessage
		raw, _ := json.Marshal(map[string]any{"message_id": "om_1", "msg_type": "post", "body": map[string]any{"content": body}})
		if e := json.Unmarshal(raw, &x); e != nil {
			t.Fatal(e)
		}
		return a.convert(x, p.Source{}, "", "")
	}
	m := post(`{"content":[[{"tag":"text","text":"before"},{"tag":"img","image_key":"img_a"}],[{"tag":"img","image_key":"img_b"}],[{"tag":"media","file_key":"file_p","image_key":"img_c"}],[{"tag":"img","image_key":"img_a"}]]}`)
	if len(m.Attachments) != 3 || m.Attachments[0].Kind != "image" || m.Attachments[0].ResourceID != "img_a" || m.Attachments[1].ResourceID != "img_b" || m.Attachments[2].Kind != "video" || !strings.HasPrefix(m.Content, "before") {
		t.Fatal(m.Content, m.Attachments)
	}
	if m = post(`{"content":[[{"tag":"img","image_key":"img_a"}]]}`); m.Content != "[图片]" || len(m.Attachments) != 1 {
		t.Fatal(m)
	}
	if m = post(`{"content":[[{"tag":"img"}]]}`); m.Content != "[图片]" || len(m.Attachments) != 0 {
		t.Fatal("an image without a key cannot be shown", m)
	}
	// The thread shortcut has no body, only Markdown.
	m = a.convert(feishuMessage{MsgType: "post", Content: "before\n![Image](img_a)\n[Media: file_p]\nafter"}, p.Source{}, "", "")
	if len(m.Attachments) != 2 || m.Attachments[0].ResourceID != "img_a" || m.Attachments[1].Kind != "video" || strings.Contains(m.Content, "img_a") || !strings.Contains(m.Content, "after") {
		t.Fatal(m.Content, m.Attachments)
	}
	if m = a.convert(feishuMessage{MsgType: "text", Content: "![Image](img_a)"}, p.Source{}, "", ""); len(m.Attachments) != 0 {
		t.Fatal("typed markup became an image", m)
	}
}
