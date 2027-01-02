package slackcli

import (
	p "github.com/alibaba/cc-stand/platform"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPersonalCLI(t *testing.T) {
	dir := t.TempDir()
	bin, _ := filepath.Abs("testdata/slack.py")
	t.Setenv("CC_STAND_FIXTURE", dir)
	t.Setenv("CC_STAND_SLACK_BIN", bin)
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "")
	t.Setenv("SLACK_BOT_TOKEN", "ignored")
	a := New(dir)
	ctx := t.Context()
	if profiles, e := a.ActiveProfileSelectors(ctx); e != nil || len(profiles) > 0 || !strings.Contains(a.Diagnostic().Text, "T12345678") {
		t.Fatal(e, profiles, a.Diagnostic())
	}
	if _, e := a.VerifyToken(ctx, "xoxe.xoxp-fixture", ""); e == nil {
		t.Fatal("unverified rotating credential")
	}
	if g, e := a.VerifyToken(ctx, "xoxp-fixture", ""); e != nil || a.Install(g) != nil {
		t.Fatal("wrong token type")
	}
	if info, e := os.Stat(a.path); e != nil || info.Mode().Perm() != 0600 {
		t.Fatal("insecure credential")
	}
	a = New(dir)
	chats, e := a.Conversations(ctx)
	if e != nil || len(chats) != 3 || chats[0].Title != "Alex" || chats[1].Source.Type != "channel" || chats[2].Source.Type != "group" {
		t.Fatal(e, chats)
	}
	s := chats[0].Source
	var msgs []p.Message
	var last time.Time
	through := time.Now()
	r, e := a.Read(ctx, p.ReadRequest{Source: s, From: time.Unix(0, 0), Through: through}, func(page p.ReadPage) error {
		msgs = append(msgs, page.Messages...)
		last = page.CoveredThrough
		return nil
	})
	if e != nil || !r.Complete || last != through || len(msgs) != 2 || !msgs[1].IsSelf || msgs[1].QuotedMessage.ID != msgs[0].ID || msgs[1].CreateTimeUnixMilli != 1700000001123 {
		t.Fatal(e, r, msgs)
	}
	out := p.Outbound{Source: s, Original: msgs[1], Thread: true, Text: "reply", Mentions: []string{"UPEER"}, OperationID: "once"}
	sent, e := a.Deliver(ctx, out)
	if e != nil || sent.State != p.DeliveryConfirmed || sent.MessageID == "" {
		t.Fatal(sent, e)
	}
	if a.AddEmoji(ctx, s, msgs[0], "👍") != nil || a.RemoveEmoji(ctx, s, msgs[0], "👍") != nil || a.Recall(ctx, s.Profile, s.ConversationID, sent.MessageID) != nil {
		t.Fatal("write failed")
	}
	log, _ := os.ReadFile(filepath.Join(dir, "slack.log"))
	if !strings.Contains(string(log), `"thread_ts":"1700000000.000001"`) || !strings.Contains(string(log), `\u003c@UPEER\u003e`) || strings.Contains(string(log), "xoxp") {
		t.Fatal("argv mismatch")
	}
	flag := filepath.Join(dir, "unknown")
	if err := os.WriteFile(flag, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if d, e := a.Deliver(ctx, out); !p.IsUnknownMutation(e) || d.State != p.DeliveryUnknown {
		t.Fatal(d, e)
	}
	if err := os.Rename(flag, filepath.Join(dir, "limited")); err != nil {
		t.Fatal(err)
	}
	if d, e := a.Deliver(ctx, out); p.IsUnknownMutation(e) || d.State != p.DeliveryRejected || time.Until(a.retry["chat.postMessage"]) < 40*time.Second {
		t.Fatal(d, e)
	}
	t.Setenv("CC_STAND_SLACK_BIN", filepath.Join(dir, "missing"))
	if _, e := a.Identity(ctx, s.Profile); e == nil {
		t.Fatal("invalid override accepted")
	}
}
