package larkcli

import (
	p "github.com/alibaba/cc-stand/platform"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProfileHistoryAndMutations(t *testing.T) {
	dir := t.TempDir()
	bin, _ := filepath.Abs("testdata/lark.py")
	t.Setenv("CC_STAND_FIXTURE", dir)
	t.Setenv("CC_STAND_LARK_CLI_BIN", bin)
	flag := func(name string) {
		if e := os.WriteFile(filepath.Join(dir, name), nil, 0600); e != nil {
			t.Fatal(e)
		}
	}
	flag("no-oa")
	ctx := t.Context()
	a := New("test")
	chats, e := a.Conversations(ctx)
	if e != nil || len(chats) != 2 || !strings.Contains(a.Diagnostic().Detail, approvalScopes) {
		t.Fatal(chats, e, a.Diagnostic().Text)
	}
	if who, e := a.Identity(ctx, "test"); e != nil || who.Avatar != "https://example.org/self" {
		t.Fatal("missing owner avatar")
	}
	if tasks, e := (FeishuApprovalEngine{a}).Pending(ctx); e != nil || len(tasks) != 0 {
		t.Fatal(tasks, e)
	}
	s := chats[0].Source
	req := p.ReadRequest{Source: s, From: time.Unix(0, 0), Through: time.Now()}
	var msgs []p.Message
	var covered time.Time
	read := func() error {
		_, e := a.Read(ctx, req, func(page p.ReadPage) error {
			msgs = append(msgs, page.Messages...)
			covered = page.CoveredThrough
			return nil
		})
		return e
	}
	if e := read(); e != nil || len(msgs) != 2 || !msgs[0].MentionsMe || !msgs[1].MentionsMe || msgs[1].QuotedMessage.ID != "om_root" || msgs[0].Platform != "lark" || msgs[0].Profile != "test" || covered != req.Through {
		t.Fatal(e, msgs, covered)
	}
	flag("partial")
	covered = time.Time{}
	if read() == nil || !covered.IsZero() {
		t.Fatal("advanced incomplete history")
	}
	out := p.Outbound{Source: s, Original: msgs[0], Thread: true, Text: "yes", OperationID: strings.Repeat("a", 100)}
	sent, e := a.Deliver(ctx, out)
	if e != nil || sent.Receipt.OpenTaskID != "" || sent.Receipt.OpenMessageID != "om_sent" || sent.Receipt.OpenConversationID != "oc_dm" {
		t.Fatal(sent, e)
	}
	if e := a.Recall(ctx, s.Profile, s.ConversationID, sent.MessageID); e != nil {
		t.Fatal(e)
	}
	if e := New("").RemoveEmoji(ctx, s, msgs[0], "👍"); e != nil {
		t.Fatal(e)
	}
	if e := a.AddEmoji(ctx, s, msgs[0], "👍"); e != nil {
		t.Fatal(e)
	}
	log, _ := os.ReadFile(filepath.Join(dir, "lark.log"))
	for _, want := range []string{"--reply-in-thread", "reactions delete", "messages delete", "--yes"} {
		if !strings.Contains(string(log), want) {
			t.Fatal(want)
		}
	}
	flag("unknown")
	if _, e := a.Deliver(ctx, out); !p.IsUnknownMutation(e) {
		t.Fatal(e)
	}
	flag("reject")
	if d, e := a.Deliver(ctx, out); p.IsUnknownMutation(e) || d.State != p.DeliveryRejected || !strings.Contains(d.Detail, "authentication failed") {
		t.Fatal(d, e)
	}
	out.Original.OpenMessageID = ""
	if _, e := a.Prepare(ctx, out); e == nil {
		t.Fatal("silently dropped reply")
	}
}

func TestColdWindow(t *testing.T) {
	dir := t.TempDir()
	bin, _ := filepath.Abs("testdata/lark.py")
	t.Setenv("CC_STAND_FIXTURE", dir)
	t.Setenv("CC_STAND_LARK_CLI_BIN", bin)
	if err := os.WriteFile(filepath.Join(dir, "cold-pages"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	a := New("test")
	req := p.ReadRequest{Source: p.Source{Type: "user", Profile: "test", ConversationID: "oc_dm"}, From: time.Unix(0, 0), Through: time.Now()}
	var msgs []p.Message
	_, err := a.Read(t.Context(), req, func(page p.ReadPage) error { msgs = append(msgs, page.Messages...); return nil })
	if err != nil || len(msgs) != 300 || msgs[0].ID != "om_199" || msgs[199].ID != "om_0" || msgs[299].ID != "om_reply99" {
		t.Fatal("cold window", err, len(msgs))
	}
}
