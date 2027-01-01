//go:build unix

package wechatcli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	p "github.com/alibaba/cc-stand/platform"
)

func TestRegistryReadVoiceAndPreflight(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wechat-cli")
	script := `#!/bin/sh
[ -z "$CC_STAND_WECHAT_TOKEN$CC_STAND_UNIPILE_SERVICE_KEY$UNIPILE_SERVICE_KEY" ] || exit 1
case "$1 $2" in
"auth status") echo '{"ok":true,"data":{"account":"instance","selfWxid":"owner","buffer_ready":true,"hook_active":true}}';;
"messages list") echo '{"ok":true,"data":{"items":[{"seq":1,"message":{"profile":"owner","id":"1","conversation_id":"peer","create_time_unix_milli":1000}},{"seq":2,"message":{"profile":"owner","id":"2","conversation_id":"peer","open_message_id":"2","create_time_unix_milli":2000,"attachments":[{"kind":"voice","resource_id":"wxvoice:2","transcript":"test"}]}}],"next_cursor":2,"buffer_complete":true}}';;
"media download") [ "$4" = wxvoice:2 ] && [ "$6" = peer ] && [ "$8" != "" ] || exit 1
printf audio > "$8"
echo '{"ok":true,"data":{}}';;
"messages send") [ "$4" = op ] || exit 1
echo '{"ok":true,"data":{"newMsgId":"3"}}';;
*) exit 2;;
esac`
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_WECHAT_CLI_BIN", path)
	for _, name := range []string{"CC_STAND_WECHAT_TOKEN", "CC_STAND_UNIPILE_SERVICE_KEY", "UNIPILE_SERVICE_KEY"} {
		t.Setenv(name, "fixture")
	}
	tr, err := p.DefaultRegistry.Create("wechat", nil)
	if err != nil {
		t.Fatal(err)
	}
	source := p.Source{Profile: "instance", ConversationID: "peer", Type: "user"}
	var messages []p.Message
	res, err := tr.Read(t.Context(), p.ReadRequest{Source: source, From: time.UnixMilli(1500), Through: time.UnixMilli(2500)}, func(page p.ReadPage) error {
		if !page.CoveredThrough.IsZero() {
			t.Fatal("local queue claimed history coverage")
		}
		messages = append(messages, page.Messages...)
		return nil
	})
	if err != nil || res.Complete || !res.LocalBuffer || len(messages) != 1 || messages[0].Profile != "instance" || len(messages[0].Attachments) != 1 || messages[0].Attachments[0].Transcript != "test" {
		t.Fatal("wrong queue window or voice metadata", err)
	}
	media := tr.(p.MediaReader)
	out := filepath.Join(t.TempDir(), "audio")
	if err := media.DownloadMedia(t.Context(), messages[0], "wxvoice:1", out); err == nil {
		t.Fatal("cross-message voice download")
	}
	if err := media.DownloadMedia(t.Context(), messages[0], "wxvoice:2", out); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(out); err != nil || string(b) != "audio" {
		t.Fatal("voice data missing", err)
	}
	o, err := tr.Prepare(t.Context(), p.Outbound{Source: source, Text: "test", AITag: true})
	if err != nil || !strings.HasSuffix(o.Text, DefaultAIDisclosure) {
		t.Fatal("disclosure missing", err)
	}
	if d, err := tr.Deliver(t.Context(), o); err == nil || d.State != p.DeliveryRejected {
		t.Fatal("sent before operation ID")
	}
	o.OperationID = "op"
	if d, err := tr.Deliver(t.Context(), o); err != nil || d.State != p.DeliveryConfirmed || d.MessageID != "3" {
		t.Fatal(d.State, err)
	}
}

func TestRegistryHoldsQueueWithGap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wechat-cli")
	script := `#!/bin/sh
case "$1 $2" in
"auth status") echo '{"ok":true,"data":{"account":"instance","selfWxid":"owner","buffer_ready":true,"hook_active":true,"floor":3,"ack":1}}';;
"messages list") echo '{"ok":true,"data":{"items":[{"seq":4,"message":{"profile":"owner","id":"m","conversation_id":"peer"}}],"next_cursor":4,"buffer_complete":true}}';;
*) exit 2;;
esac`
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_WECHAT_CLI_BIN", path)
	req := p.ReadRequest{Source: p.Source{Profile: "instance", ConversationID: "peer"}}
	result, err := New("").Read(t.Context(), req, func(p.ReadPage) error { t.Fatal("dispatched while incomplete"); return nil })
	if err == nil || !result.HoldAutomation || result.Complete {
		t.Fatal(result, err)
	}
}
