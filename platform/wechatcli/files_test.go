package wechatcli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	p "github.com/alibaba/cc-stand/platform"
)

func TestFilesNeedTheOwnersAddress(t *testing.T) {
	dir := t.TempDir()
	bin, calls, reply := filepath.Join(dir, "wechat-cli"), filepath.Join(dir, "calls"), filepath.Join(dir, "reply")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + calls + "\ncase \"$*\" in\n\"hook files --off\"*) echo '{\"ok\":true,\"data\":{\"files_host\":\"\"}}';;\n\"hook files\"*) echo '{\"ok\":true,\"data\":{\"files_host\":\"files.example.org\"}}';;\n*) cat " + reply + ";;\nesac\n"
	if e := os.WriteFile(bin, []byte(script), 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("CC_STAND_WECHAT_CLI_BIN", bin)
	a := New("")
	if can := a.Attachments(nil); can.Send || !strings.Contains(can.Reason, "wechat-cli") {
		t.Fatal(can)
	}
	if host, e := a.SetFiles(t.Context(), "", "https://files.example.org"); e != nil || host != "files.example.org" {
		t.Fatal(host, e)
	}
	if can := a.Attachments(nil); !can.Send || can.Video != "native" || !strings.Contains(can.Note, "files.example.org") {
		t.Fatal(can)
	}
	video := filepath.Join(dir, "clip.mp4")
	out := p.Outbound{MediaType: "video", FilePath: video, PosterPath: filepath.Join(dir, "cover.jpg"), DurationMS: 3000, OperationID: "op", Source: p.Source{Profile: "owner", ConversationID: "peer"}}
	say := func(s string) {
		t.Helper()
		if err := os.WriteFile(reply, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	say(`{"ok":true,"data":{"newMsgId":"77"}}`)
	ctx, transfer := p.WithTransfer(context.Background(), 1)
	if d, e := a.Deliver(ctx, out); e != nil || d.State != p.DeliveryConfirmed || d.MessageID != "77" || transfer.Cancel() {
		t.Fatal(d, e)
	}
	log, _ := os.ReadFile(calls)
	if !strings.Contains(string(log), "messages send-media --operation-id op --to peer --kind video --path "+video+" --name clip.mp4 --cover "+out.PosterPath+" --duration-ms 3000") {
		t.Fatal(string(log))
	}
	for kind, want := range map[string]string{"files_off": "Turn on", "unfetched": "Check the tunnel", "rejected": "Nothing was sent"} {
		say(`{"ok":false,"error":{"type":"` + kind + `"}}`)
		if d, e := a.Deliver(t.Context(), out); e == nil || p.IsUnknownMutation(e) || d.State != p.DeliveryRejected || !strings.Contains(d.Detail, want) {
			t.Fatal(kind, d, e)
		}
	}
	say(`{"ok":false,"error":{"type":"unknown"}}`)
	if d, e := a.Deliver(t.Context(), out); !p.IsUnknownMutation(e) || d.State == p.DeliveryRejected {
		t.Fatal("an unknown result must not invite a second send", d, e)
	}
	out.AITag = true
	if _, e := a.Prepare(t.Context(), out); e == nil {
		t.Fatal("Stand must not send files to WeChat")
	}
	if _, e := a.SetFiles(t.Context(), "", ""); e != nil || a.Attachments(nil).Send {
		t.Fatal("still on")
	}
}

func TestSetFilesBindsAccountBeforeDirectorySync(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "wechat-cli")
	script := `#!/bin/sh
case "$*" in
"hook files --use-callback"*) echo '{"ok":true,"data":{"files_host":"files.example.org"}}';;
"hook files --off"*) echo '{"ok":true,"data":{"files_host":""}}';;
*) exit 2;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_WECHAT_CLI_BIN", bin)
	a := New("")
	a.SetConfigDir(dir)
	image := func(account string) bool {
		return a.useRelay(p.Outbound{MediaType: "image", Source: p.Source{Profile: account}})
	}
	if _, err := a.UseCallbackForFiles(t.Context(), "owner"); err != nil || !image("owner") || image("other") || image("") {
		t.Fatal("relay was not bound to the enabling account")
	}
	if _, err := a.SetFiles(t.Context(), "other", ""); err != nil || !image("owner") {
		t.Fatal("a different account changed the active relay")
	}
	if _, err := a.SetFiles(t.Context(), "owner", ""); err != nil || image("owner") {
		t.Fatal("the owner could not disable the relay")
	}
}
