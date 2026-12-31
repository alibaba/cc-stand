package wechatcli

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	p "github.com/alibaba/cc-stand/platform"
)

func TestRecordDownloadRejectsInvalidPathBeforeCLI(t *testing.T) {
	a := New("default")
	for _, path := range []string{"", ".", "1/", "1..2", "0.1.2.3.4", "a"} {
		if err := a.DownloadRecordMedia(t.Context(), t.Context(), "account", "chat", "parent", path, "original", ""); err != os.ErrInvalid {
			t.Errorf("path %q: %v", path, err)
		}
	}
}

func TestPushQueueAndOutcome(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wechat-cli")
	script := `#!/bin/sh
[ -z "$CC_STAND_WECHAT_TOKEN$CC_STAND_WECHAT_WEBHOOK_SECRET$CC_STAND_UNIPILE_SERVICE_KEY" ] || exit 1
case "$1 $2" in
"auth status") echo '{"ok":true,"data":{"account":"instance","selfWxid":"owner","buffer_ready":true,"hook_active":true,"reply_disclaimer":"[AI] legacy"}}';;
"messages list") echo '{"ok":true,"data":{"items":[{"seq":42,"message":{"profile":"owner","id":"remote","open_message_id":"remote","conversation_id":"peer","sender_open_id":"peer","content":"hello"}}],"next_cursor":42,"buffer_complete":true}}';;
"contacts list") echo '{"ok":true,"data":[]}';;
"contacts resolve") [ "$4" = peer ] || exit 2; echo '{"ok":true,"data":{"peer":"Remark"}}';;
"groups list") echo '{"ok":true,"data":[]}';;
"ack --up-to-seq") [ "$3" = 42 ] || exit 1; echo '{"ok":true,"data":{}}';;
"messages send") echo '{"ok":false,"error":{"type":"unknown"}}';exit 1;;
*) exit 2;;
esac`
	if e := os.WriteFile(path, []byte(script), 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("CC_STAND_WECHAT_CLI_BIN", path)
	for _, k := range []string{"CC_STAND_WECHAT_TOKEN", "CC_STAND_WECHAT_WEBHOOK_SECRET", "CC_STAND_UNIPILE_SERVICE_KEY"} {
		t.Setenv(k, "fixture")
	}
	a := New("")
	ctx := t.Context()
	list, e := a.Conversations(ctx)
	if e != nil || len(list) != 1 || list[0].Title != "Remark" {
		t.Fatal(e, list)
	}
	if _, ok := list[0].Raw["disclaimer"]; ok {
		t.Fatal("imported legacy reply_disclaimer into conversation")
	}
	s := list[0].Source
	if id, e := a.OpenDirect(ctx, s.Profile, "newfriend"); e != nil || id != "newfriend" {
		t.Fatal(id, e)
	}
	if _, e := a.OpenDirect(ctx, s.Profile, "room@chatroom"); e == nil {
		t.Fatal("room routed as user")
	}
	if _, e := a.Identity(ctx, "wrong-instance"); e == nil {
		t.Fatal("account swap")
	}
	var count int
	r, e := a.Read(ctx, p.ReadRequest{Source: s, Through: time.Now(), Buffered: true}, func(page p.ReadPage) error {
		count += len(page.Messages)
		if !page.CoveredThrough.IsZero() || page.Messages[0].Sender != "Remark" {
			t.Fatal(page)
		}
		return nil
	})
	if e != nil || r.Complete || !r.LocalBuffer || count != 1 || a.Ack(ctx) != nil {
		t.Fatal(r, e, count)
	}
	o := p.Outbound{Source: s, Text: "hi", OperationID: "uuid"}
	if d, e := a.Deliver(ctx, o); !p.IsUnknownMutation(e) || d.State != p.DeliveryUnknown {
		t.Fatal(d, e)
	}
	o.Quote = true
	if _, e := a.Prepare(ctx, o); e == nil {
		t.Fatal("silently dropped quote")
	}

	// AI-tagged outbound messages must carry a valid AI disclosure matching DisclosureText
	// even when the custom tag has no AI keyword.
	aiMissing := p.Outbound{Source: s, Text: "plain text", AITag: true, OperationID: "uuid-ai-1"}
	if _, e := a.Prepare(ctx, aiMissing); e == nil {
		t.Fatal("Prepare accepted AI-tagged outbound without AI disclosure")
	}
	custom := p.Outbound{Source: s, Text: "plain text\n来自手机", AITag: true, DisclosureText: "来自手机", OperationID: "uuid-ai-2"}
	if prep, e := a.Prepare(ctx, custom); e != nil || prep.Text != custom.Text {
		t.Fatalf("rejected custom tag: %v", e)
	}
	custom.DisclosureText = "other"
	if _, e := a.Prepare(ctx, custom); e == nil {
		t.Fatal("accepted mismatched disclosure")
	}
	aiCustom := p.Outbound{Source: s, Text: "收到\n[AI 助手代发]", AITag: true, DisclosureText: "[AI 助手代发]", OperationID: "uuid-ai-3"}
	if prep, e := a.Prepare(ctx, aiCustom); e != nil || prep.Text != aiCustom.Text {
		t.Fatalf("Prepare rejected valid custom AI disclosure: %+v err=%v", prep, e)
	}
	aiPrefix := p.Outbound{Source: s, Text: "[AI] 收到", AITag: true, DisclosureText: "[AI] ", OperationID: "uuid-ai-4"}
	if prep, e := a.Prepare(ctx, aiPrefix); e != nil || prep.Text != aiPrefix.Text {
		t.Fatalf("Prepare rejected valid prefix AI disclosure: %+v err=%v", prep, e)
	}
}

// Messages can lie before the acknowledged position, if another account was in
// use when they arrived.
func TestReadsWhatWaitedForThisAccount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wechat-cli")
	script := `#!/bin/sh
case "$1 $2" in
"auth status") echo '{"ok":true,"data":{"account":"instance","selfWxid":"owner","buffer_ready":true,"ack":42,"since":40,"pending":1}}';;
"messages list") [ "$4" = 40 ] || exit 2; echo '{"ok":true,"data":{"items":[{"seq":41,"message":{"profile":"owner","id":"m","conversation_id":"peer"}}],"next_cursor":41,"buffer_complete":true}}';;
"ack --up-to-seq") [ "$3" = 41 ] || exit 1; touch "$0.acked"; echo '{"ok":true,"data":{}}';;
*) exit 2;;
esac`
	if e := os.WriteFile(path, []byte(script), 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("CC_STAND_WECHAT_CLI_BIN", path)
	t.Setenv("HOME", t.TempDir())
	n := 0
	err := New("").ReadLocal(t.Context(), func(_ Status, rows []p.Message, _ bool) error { n += len(rows); return nil })
	if _, e := os.Stat(path + ".acked"); err != nil || n != 1 || e != nil {
		t.Fatal(n, err, e)
	}
}

func TestCustomDisclosureRoundTrip(t *testing.T) {
	const body = "收到 OK"
	for _, tag := range []string{"OK", "— [cc-stand](alibaba/cc-stand)", "[AI] ", "  prefix  ", "  任意落款", "第一行\n第二行"} {
		rendered := ApplyAIDisclosure(body, tag)
		if !HasAIDisclosure(rendered, tag) || ApplyAIDisclosure(rendered, tag) != rendered || StripAIDisclosure(rendered, tag) != body {
			t.Errorf("tag %q did not round trip: %q", tag, rendered)
		}
	}
}

func TestImagePlaceholderNeedsResource(t *testing.T) {
	for _, tc := range []struct{ text, resource, want string }{
		{"[图片]", "wximg:1", ""},
		{"[未读取：图片]", "wximg:1", ""},
		{"caption", "wximg:1", "caption"},
		{"[未读取：图片]", "", LegacyImage},
	} {
		m := p.Message{Content: tc.text, Raw: map[string]any{"wechat_unread_media": "图片"}}
		if tc.resource != "" {
			m.Attachments = []p.Attachment{{Kind: "image", ResourceID: tc.resource}}
		}
		normalizeImage(&m)
		if m.Content != tc.want {
			t.Fatal("wrong image caption")
		}
	}
	literal := p.Message{Content: "[未读取：图片]"}
	normalizeImage(&literal)
	if literal.Content != "[未读取：图片]" {
		t.Fatal("rewrote ordinary text")
	}
}

func TestImagePreflightBridgeBeforeRoute(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "photo.png")
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 10, 10))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "wechat-cli")
	t.Setenv("CC_STAND_WECHAT_CLI_BIN", bin)
	a := New("")
	o := p.Outbound{Source: p.Source{Profile: "instance", ConversationID: "peer"}, OperationID: "id", FilePath: file, MediaType: "image"}
	for _, tc := range []struct {
		port int
		want string
	}{{18421, ImageBridgeError{18421}.Error()}, {0, ErrImageRoute.Error()}} {
		script := fmt.Sprintf(`#!/bin/sh
echo '{"ok":true,"data":{"account":"instance","selfWxid":"owner","buffer_ready":true,"bridge_port":%d,"image_route_blocked":true}}'
`, tc.port)
		if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Prepare(t.Context(), o); err == nil || err.Error() != tc.want {
			t.Fatalf("unexpected preflight: %v", err)
		}
	}
}

func TestWeChatDirectoryFacts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wechat-cli")
	script := `#!/bin/sh
case "$1 $2" in
"auth status") echo '{"ok":true,"data":{"account":"work","selfWxid":"owner","buffer_ready":true,"hook_active":true}}';;
"messages list") echo '{"ok":true,"data":{"items":[],"next_cursor":0,"buffer_complete":true}}';;
"contacts list") echo '{"ok":true,"data":[{"id":"paper","name":"Same","wechatOfficial":true},{"id":"alice","name":"Same","wechatOfficial":false}]}' ;;
"groups list") echo '{"ok":true,"data":[{"id":"a@chatroom","name":"Same","wechatMuted":true,"silence":1},{"id":"b@chatroom","name":"Same","wechatFolded":false},{"id":"c@chatroom","name":"Same","wechatFolded":true}]}' ;;
*) exit 2;;
esac`
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_WECHAT_CLI_BIN", path)
	list, err := New("").Conversations(t.Context())
	if err != nil || len(list) != 5 {
		t.Fatal(err, list)
	}
	got := map[string]map[string]any{}
	for _, c := range list {
		got[c.ID] = c.Raw
	}
	if got["paper"]["wechatOfficial"] != true || got["alice"]["wechatOfficial"] != false || got["a@chatroom"]["wechatMuted"] != true || got["a@chatroom"]["wechatFolded"] != nil || got["b@chatroom"]["wechatFolded"] != false || got["c@chatroom"]["wechatFolded"] != true {
		t.Fatal(got)
	}
}
