package larkcli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	p "github.com/alibaba/cc-stand/platform"
)

func TestPostImageAttachments(t *testing.T) {
	for _, tt := range []struct {
		name, body, text string
		keys             []string
	}{
		{"single", `{"content":[[{"tag":"img","image_key":"img_one"}],[{"tag":"text","text":"after"}]]}`, "[图片]\nafter", []string{"img_one"}},
		{"inline", `{"content":[[{"tag":"text","text":"before"},{"tag":"img","image_key":"img_i"},{"tag":"text","text":"after"}]]}`, "before\n[图片]\nafter", []string{"img_i"}},
		{"multiple", `{"zh_cn":{"title":"title","content":[[{"tag":"text","text":"before"}],[{"tag":"img","image_key":"img_a"},{"tag":"img","image_key":"img_b"}],[{"tag":"text","text":"after"}]]},"en_us":{"content":[[{"tag":"img","image_key":"img_a"}]]}}`, "title\nbefore\n[图片]\n[图片]\nafter", []string{"img_a", "img_b"}},
		{"pure", `{"post":{"en_us":{"content":[[{"tag":"img","image_key":"img_pure"}]]}}}`, "[图片]", []string{"img_pure"}},
		{"video and sticker", `{"content":[[{"tag":"media","image_key":"img_cover","file_key":"file_clip"}],[{"tag":"sticker","image_key":"img_sticker"}]]}`, "[视频]\n[表情]", []string{"file_clip"}},
		{"markdown", `{"content_v2":[[{"tag":"md","text":"    **details**"},{"tag":"img","image_key":"img_md"}]]}`, "    **details**\n[图片]", []string{"img_md"}},
		{"mentions", `{"content":[[{"tag":"at","user_name":"@Sam"},{"tag":"at","user_name":"Jess"}]]}`, "@Sam@Jess", nil},
		{"missing key", `{"content":[[{"tag":"img"}]]}`, "[图片]", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := New("work")
			for _, shortcut := range []bool{false, true} {
				x := feishuMessage{MsgType: "post"}
				if shortcut {
					x.Content = tt.body
				} else {
					x.Body.Content = tt.body
				}
				m := a.convert(x, p.Source{}, "", "")
				var keys []string
				for _, f := range m.Attachments {
					if f.ResourceID == "file_clip" && (f.Kind != "video" || f.Type != "media") {
						t.Fatal("video counted as an image")
					}
					if strings.HasPrefix(f.ResourceID, "img_") && (f.Kind != "image" || f.Type != "image") {
						t.Fatal("not an image")
					}
					keys = append(keys, f.ResourceID)
				}
				if m.Content != tt.text || !reflect.DeepEqual(keys, tt.keys) {
					t.Fatal(m.Content, keys)
				}
			}
		})
	}
}

func TestStickerSkipsShortcutHydration(t *testing.T) {
	a := NewInstance("work", "", filepath.Join(t.TempDir(), "missing-cli"))
	s := p.Source{Profile: "work", ConversationID: "oc_chat"}
	items := []feishuMessage{
		{MessageID: "om_short", MessageType: "sticker", Content: "![sticker](img_key)"},
		{MessageID: "om_raw", MsgType: "sticker"},
	}
	items[1].Body.Content = `{"image_key":"img_key","file_key":"file_sticker"}`
	if err := a.hydrateShortcut(t.Context(), s, items); err != nil {
		t.Fatal(err)
	}
	for _, x := range items {
		if m := a.convert(x, s, "", ""); m.Content != "[表情]" || len(m.Attachments) != 0 {
			t.Fatal(m)
		}
	}
}

func TestReadMediaConfirmedEmptyAndRetryableResults(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "lark-cli")
	empty := []string{"interactive", "system", "merge_forward", "file", "audio", "sticker", "share_chat", "share_user"}
	var rows []object
	var ids []string
	add := func(id, kind string, body object) {
		ids = append(ids, "om_"+id)
		rows = append(rows, object{"message_id": "om_" + id, "chat_id": "oc_chat", "msg_type": kind, "body": object{"content": body}, "deleted": id == "deleted"})
	}
	for _, kind := range empty {
		add(kind, kind, object{"image_key": "img_unused"})
	}
	add("deleted", "", nil)
	add("title", "post", object{"zh_cn": object{"title": "仅标题说明", "content": []any{}}})
	add("literal", "text", object{"text": "[图片]"})
	add("unknown", "", object{})
	add("bad_text", "text", object{})
	add("bad_post", "post", object{})
	add("bad_image", "image", object{})
	add("bad_media", "media", object{"image_key": "img_cover"})
	data, err := json.Marshal(object{"code": 0, "data": object{"items": rows}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho '"+string(data)+"'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	a := NewInstance("work", "", bin)
	got, err := a.ReadMedia(t.Context(), p.Source{Profile: "work", ConversationID: "oc_chat"}, append(ids, "om_missing"))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range append(empty, "deleted", "title", "literal") {
		if files, ok := got["om_"+id]; !ok || files != nil {
			t.Fatalf("expected confirmed empty result for %s, got %v", id, got)
		}
		delete(got, "om_"+id)
	}
	if len(got) != 0 {
		t.Fatal("incomplete results must remain retryable", got)
	}
}

func TestRawMediaStopsMgetDuringCooldown(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "lark-cli")
	script := `#!/bin/sh
echo "$3" >> "$0.calls"
echo '{"code":429}'
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	a := NewInstance("work", "", bin)
	s := p.Source{Profile: "work", ConversationID: "oc_chat"}
	if _, err := a.ReadMedia(t.Context(), s, []string{"om_id"}); err == nil || !a.HistoryLimited() {
		t.Fatal("expected 429 backoff", err)
	}
	if err := a.hydrateShortcut(t.Context(), s, []feishuMessage{{MessageID: "om_id", MsgType: "post"}}); err == nil {
		t.Fatal("expected shortcut backoff")
	}
	if calls, err := os.ReadFile(bin + ".calls"); err != nil || string(calls) != "/open-apis/im/v1/messages/mget\n" {
		t.Fatal("unexpected mget calls", string(calls), err)
	}
}

func TestRawMediaBoundToConversation(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "lark-cli")
	script := `#!/bin/sh
test "$1 $2 $3 $4 $5" = "api GET /open-apis/im/v1/messages/mget --as user" || exit 1
echo '{"code":0,"data":{"items":[{"message_id":"om_id","chat_id":"oc_chat","msg_type":"post","mentions":[{"key":"@_user_1","id":"ou_peer"}],"body":{"content":{"content":[[{"tag":"at","user_id":"@_user_1"},{"tag":"img","image_key":"img_id"}]]}}}]}}'
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	a := NewInstance("work", "", bin)
	s := p.Source{Profile: "work", ConversationID: "oc_chat"}
	items := []feishuMessage{{MessageID: "om_id", MessageType: "post", Content: "![image](img_shortcut)"}}
	if err := a.hydrateShortcut(t.Context(), s, items); err != nil {
		t.Fatal(err)
	}
	m := a.convert(items[0], s, "", "")
	if m.Content != "<@ou_peer>\n[图片]" || len(m.Attachments) != 1 || m.Attachments[0].ResourceID != "img_id" {
		t.Fatal(m)
	}
	ids := []string{"om_id"}
	got, e := a.ReadMedia(t.Context(), s, ids)
	if e != nil || len(got["om_id"]) != 1 {
		t.Fatal(e, got)
	}
	if _, e := a.ReadMedia(t.Context(), s, []string{"om_other"}); e == nil {
		t.Fatal("accepted unrelated message")
	}
	s.ConversationID = "oc_other"
	if _, e := a.ReadMedia(t.Context(), s, ids); e == nil {
		t.Fatal("accepted unrelated chat")
	}
}

// lark-cli im +messages-resources-download maps these arguments to
// GET /open-apis/im/v1/messages/om_id/resources/img_id?type=image.
func TestDownloadImageUsesMessageResource(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "lark-cli")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"$@\" > args\necho '{\"ok\":true}'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	a := NewInstance("work", "", bin)
	var x feishuMessage
	if err := json.Unmarshal([]byte(`{"message_id":"om_id","msg_type":"image","body":{"content":{"image_key":"img_id"}}}`), &x); err != nil {
		t.Fatal(err)
	}
	m := a.convert(x, p.Source{Profile: "work"}, "", "")
	if len(m.Attachments) != 1 {
		t.Fatal("missing image")
	}
	if err := a.DownloadMedia(t.Context(), m, m.Attachments[0].ResourceID, filepath.Join(dir, "download.bin")); err != nil {
		t.Fatal(err)
	}
	args, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil || strings.TrimSpace(string(args)) != "im +messages-resources-download --as user --message-id om_id --file-key img_id --type image --output ./download.bin --profile work" {
		t.Fatal(string(args), err)
	}
}

func TestPostLiteralMarkerAndIncompleteNode(t *testing.T) {
	if text, files, complete := flattenPost(object{"zh_cn": object{"title": "仅标题说明", "content": []any{}}}); text != "仅标题说明" || !complete || len(files) != 0 {
		t.Fatal(text, files, complete)
	}
	for _, tt := range []struct {
		raw      string
		complete bool
	}{
		{`{"content":[[{"tag":"img"}]]}`, false},
		{`{"content_v2":[[{"tag":"text","text":"[图片]"}]]}`, true},
	} {
		var body object
		if err := json.Unmarshal([]byte(tt.raw), &body); err != nil {
			t.Fatal(err)
		}
		text, files, complete := flattenPost(body)
		if complete != tt.complete || text != "[图片]" || len(files) != 0 {
			t.Fatal(text, files, complete)
		}
	}
}
