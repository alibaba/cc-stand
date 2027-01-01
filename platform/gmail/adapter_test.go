package gmail_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	p "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/gmail"
	"github.com/alibaba/cc-stand/platform/gmail/gmailtest"
	"github.com/google/uuid"
)

const me = "alex@team.example"

type world struct {
	*testing.T
	s   *gmailtest.Server
	box *gmailtest.Box
	a   *gmail.Adapter
	dir string
}

func signIn(t *testing.T, s *gmailtest.Server, a *gmail.Adapter, email string) (gmail.Authorization, error) {
	t.Helper()
	if err := a.SaveClient(gmail.Client{ID: gmailtest.ClientID, Secret: gmailtest.ClientSecret}); err != nil {
		t.Fatal(err)
	}
	flow, err := a.StartSignIn("http://127.0.0.1:8741/api/im/v1/gmail/oauth/callback", "")
	if err != nil {
		t.Fatal(err)
	}
	back, err := s.Consent(flow.URL, email)
	if err != nil {
		t.Fatal(err)
	}
	_, query, _ := strings.Cut(back, "?code=")
	code, _, _ := strings.Cut(query, "&")
	return a.FinishSignIn(context.Background(), flow, code)
}

// both runs a test over Gmail's API and over IMAP and SMTP. Apart from how it
// signs in, an account has to behave the same.
func both(t *testing.T, test func(world)) {
	for _, method := range []string{"oauth", "app_password"} {
		t.Run(method, func(t *testing.T) {
			s := gmailtest.Start()
			defer s.Close()
			w := world{T: t, s: s, box: s.Add(me, "Alex Gray"), dir: t.TempDir()}
			w.a = gmail.NewWithEndpoints(w.dir, s.Endpoints())
			w.connect(method)
			test(w)
			if bad := s.Faults(); len(bad) > 0 {
				t.Errorf("the real service would not take: %v", bad)
			}
		})
	}
}

func (w world) connect(method string) {
	w.Helper()
	var g gmail.Authorization
	var err error
	if method == "oauth" {
		g, err = signIn(w.T, w.s, w.a, me)
	} else {
		pass := w.box.Password
		g, err = w.a.VerifyPassword(context.Background(), " Alex@Team.example ", pass[:4]+" "+pass[4:8]+" "+pass[8:12]+" "+pass[12:])
	}
	if err != nil || g.Email != me {
		w.Fatal(g.Email, err)
	}
	if err = w.a.Install(g, true); err != nil || w.a.Method() != method {
		w.Fatal(err)
	}
}

func (w world) poll() []p.ActiveConversation {
	w.Helper()
	rows, err := w.a.Conversations(context.Background())
	if err != nil {
		w.Fatal(err)
	}
	return rows
}
func (w world) ack() {
	w.Helper()
	if err := w.a.Ack(context.Background()); err != nil {
		w.Fatal(err)
	}
}
func (w world) read(row p.ActiveConversation, live bool) []p.Message {
	w.Helper()
	var out []p.Message
	res, err := w.a.Read(context.Background(), p.ReadRequest{Buffered: !live, Source: row.Source, Through: time.Now()}, func(page p.ReadPage) error {
		out = append(out, page.Messages...)
		return nil
	})
	if err != nil || !res.Complete {
		w.Fatal(res, err)
	}
	return out
}

type envelope struct {
	Subject, Quoted string
	From            gmail.Person
	To, Cc          []gmail.Person
	Bulk            bool
}

func mailOf(m p.Message) (e envelope) {
	b, _ := json.Marshal(m.Raw["mail"])
	_ = json.Unmarshal(b, &e)
	return
}

func ago(d time.Duration) time.Time { return time.Now().Add(-d).Truncate(time.Second) }

func TestReadsThreadsAndWhatIsNew(t *testing.T) {
	both(t, func(w world) {
		first := w.box.Put(gmailtest.Draft{From: "Maya Fenwick <maya@north.example>", To: me + ", owen@north.example", Subject: "直播 commentary", Text: "Can you do Spanish?\n\nMaya", HTML: "<div>Can you do Spanish?</div><div><br></div><div>Maya</div>", At: ago(3 * time.Hour), Labels: []string{"INBOX"},
			Files: map[string][]byte{"brief.pdf": []byte("%PDF-made-up"), "报价 表.xlsx": bytes.Repeat([]byte("cells\n"), 9000)}})
		w.box.Put(gmailtest.Draft{From: "Alex Gray <" + me + ">", To: "maya@north.example", Subject: "Re: 直播 commentary", Text: "Yes.\n\nOn Mon, Nov 4, 2026 at 10:00 AM Maya Fenwick <maya@north.example> wrote:\n> Can you do Spanish?", Thread: first.Thread, At: ago(2 * time.Hour), Labels: []string{"SENT"}})
		w.box.Put(gmailtest.Draft{From: "deals@shop.example", To: me, Subject: "50% off", HTML: "<p>Buy now</p>", Headers: []string{"List-Unsubscribe: <mailto:x@shop.example>"}, At: ago(time.Hour)})
		w.box.Put(gmailtest.Draft{From: "old@north.example", To: me, Subject: "Last winter", Text: "Hi", At: ago(60 * 24 * time.Hour)})
		w.box.Put(gmailtest.Draft{From: "spam@x.example", To: me, Subject: "You won", Text: "Hi", At: ago(time.Hour), Labels: []string{"SPAM", "UNREAD"}})
		w.box.Put(gmailtest.Draft{From: me, To: "maya@north.example", Subject: "Not finished", Text: "Hi", At: ago(time.Hour), Labels: []string{"DRAFT"}})

		rows := w.poll()
		if len(rows) != 2 || rows[0].Title != "50% off" || rows[1].Title != "直播 commentary" {
			w.Fatalf("%+v", rows)
		}
		if rows[0].Raw["bulk"] != true || rows[1].Raw["bulk"] != false || rows[0].UnreadCount != 1 || rows[1].UnreadCount != 0 || rows[1].ID != first.Hex() || rows[1].Source.Profile != me {
			w.Errorf("%+v", rows)
		}
		msgs := w.read(rows[1], false)
		if len(msgs) != 2 {
			w.Fatal(msgs)
		}
		m, mine := msgs[0], msgs[1]
		if m.Content != "Can you do Spanish?\n\nMaya" || m.Sender != "Maya Fenwick" || m.SenderOpenID != "maya@north.example" || m.IsSelf || m.IsBot || m.CreateTimeUnixMilli != first.At.UnixMilli() || m.OpenMessageID != first.Hex() || m.Raw["toMe"] != true {
			w.Errorf("%+v", m)
		}
		if e := mailOf(m); e.Subject != "直播 commentary" || e.From.Name != "Maya Fenwick" || len(e.To) != 2 || e.To[1].Email != "owen@north.example" {
			w.Errorf("%+v", e)
		}
		if e := mailOf(mine); !mine.IsSelf || mine.Content != "Yes." || !strings.Contains(e.Quoted, "Can you do Spanish?") {
			w.Errorf("%+v %+v", mine, e)
		}
		if len(m.Attachments) != 2 {
			w.Fatal(m.Attachments)
		}
		for i, want := range []struct {
			name string
			data []byte
		}{{"brief.pdf", []byte("%PDF-made-up")}, {"报价 表.xlsx", bytes.Repeat([]byte("cells\n"), 9000)}} {
			f := m.Attachments[i]
			path := filepath.Join(w.dir, want.name)
			if err := w.a.DownloadMedia(context.Background(), m, f.ResourceID, path); err != nil {
				w.Fatal(err)
			}
			got, _ := os.ReadFile(path)
			if f.FileName != want.name || f.Kind != "file" || !bytes.Equal(got, want.data) || f.Size < int64(len(want.data)) || f.Size > int64(len(want.data))*11/10 {
				w.Errorf("%+v, %d bytes", f, len(got))
			}
		}

		// What was not stored is offered again.
		if again := w.poll(); len(again) != 2 {
			w.Error(again)
		}
		w.ack()
		if quiet := w.poll(); len(quiet) != 0 {
			w.Errorf("nothing changed: %+v", quiet)
		}
		w.ack()

		w.box.Put(gmailtest.Draft{From: "maya@north.example", To: me, Subject: "Re: 直播 commentary", Text: "Great, Thursday?", Thread: first.Thread, Headers: []string{"In-Reply-To: <x@y>"}})
		rows = w.poll()
		if len(rows) != 1 || rows[0].ID != first.Hex() || rows[0].UnreadCount != 1 {
			w.Fatalf("%+v", rows)
		}
		if msgs = w.read(rows[0], false); len(msgs) != 3 || msgs[2].Content != "Great, Thursday?" {
			w.Error(msgs)
		}
		w.ack()

		// A restart goes on from where the last poll was stored.
		again := gmail.NewWithEndpoints(w.dir, w.s.Endpoints())
		if again.Email() != me || !again.LoggedIn() {
			w.Fatal("the account is lost after a restart")
		}
		w.box.Put(gmailtest.Draft{From: "cy@west.example", To: me, Subject: "Hello", Text: "Hi"})
		w.a = again
		if rows = w.poll(); !slices.ContainsFunc(rows, func(c p.ActiveConversation) bool { return c.Title == "Hello" }) {
			w.Errorf("%+v", rows)
		}
		// Opening a thread reads it live and whole.
		if msgs = w.read(p.ActiveConversation{Source: p.Source{Type: "mail", Profile: me, ConversationID: first.Hex()}}, true); len(msgs) != 3 {
			w.Error(msgs)
		}
		counts, ok := again.Unread()
		if !ok || counts[first.Hex()] != 1 {
			w.Error(counts, ok)
		}
	})
}

func (w world) out(source p.Source, text string) p.Outbound {
	return p.Outbound{Source: source, Text: text, OperationID: uuid.NewString()}
}
func (w world) send(o p.Outbound) (p.Delivery, error) {
	w.Helper()
	o, err := w.a.Prepare(context.Background(), o)
	if err != nil {
		w.Fatal(err)
	}
	return w.a.Deliver(context.Background(), o)
}

func TestSendsInTheThread(t *testing.T) {
	both(t, func(w world) {
		w.box.Put(gmailtest.Draft{From: "Alex Gray <" + me + ">", To: "maya@north.example", Subject: "Before", Text: "Hi", Labels: []string{"SENT"}, At: ago(time.Hour)})
		in := w.box.Put(gmailtest.Draft{From: "Maya <maya@north.example>", To: me + ", owen@north.example", Cc: "cy@north.example", Subject: "Live", Text: "Thursday?"})
		row := w.poll()[0]
		w.read(row, false)
		w.ack()
		long := "Yes, Thursday works for the whole team here, and we can bring the numbers you asked for last week.\n\n谢谢 & see https://x.example/a?b=1&c=2."
		d, err := w.send(w.out(row.Source, long))
		if err != nil || d.State != p.DeliveryConfirmed || d.Receipt.UUID == "" {
			w.Fatal(d, err)
		}
		held := w.box.Mail()
		sent := held[len(held)-1]
		h := sent.Header()
		if sent.Thread != in.Thread || h.Get("In-Reply-To") != in.Header().Get("Message-Id") || !strings.Contains(h.Get("References"), in.Header().Get("Message-Id")) || h.Get("Subject") != "Re: Live" {
			w.Errorf("%v", h)
		}
		if to, cc := h.Get("To"), h.Get("Cc"); !strings.Contains(to, "maya@north.example") || !strings.Contains(to, "owen@north.example") || strings.Contains(to+cc, me) || !strings.Contains(cc, "cy@north.example") {
			w.Error(to, cc)
		}
		if !strings.HasPrefix(h.Get("From"), "\"Alex Gray\" <") {
			w.Error(h.Get("From"))
		}
		if html := sent.Text("text/html"); !strings.Contains(html, `谢谢 &amp; see <a href="https://x.example/a?b=1&amp;c=2">`) {
			w.Error(html)
		}
		if d.Receipt.UUID != h.Get("Message-Id") {
			w.Error("the id a later mail names", d.Receipt.UUID, h.Get("Message-Id"))
		}
		// The copy comes back as it was written, and is known as the owner's.
		rows := w.poll()
		msgs := w.read(rows[0], false)
		echo := msgs[len(msgs)-1]
		if !echo.IsSelf || echo.Content != long || w.a.Method() == "oauth" && echo.OpenMessageID != d.MessageID {
			w.Errorf("%+v", echo)
		}
		w.ack()

		// To the writer alone, with a file.
		path := filepath.Join(w.dir, "Q3 plan 计划-"+strings.Repeat("长", 30)+".pdf")
		data := bytes.Repeat([]byte{0, 1, 2, 250}, 500_000)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		o := w.out(row.Source, "")
		o.FilePath, o.MediaType, o.Note = path, "file", "Here it is"
		o.Original = p.Message{OpenMessageID: msgs[0].OpenMessageID, Raw: msgs[0].Raw}
		ctx, transfer := p.WithTransfer(context.Background(), int64(len(data)))
		if d, err = w.a.Deliver(ctx, o); err != nil || d.State != p.DeliveryConfirmed {
			w.Fatal(d, err)
		}
		if n, _, committed := transfer.Progress(); n < int64(len(data)) || !committed {
			w.Error("progress", n, committed)
		}
		held = w.box.Mail()
		sent = held[len(held)-1]
		if sent.Thread != in.Thread || strings.Contains(sent.Header().Get("To"), "owen") || sent.Header().Get("Cc") != "" || !bytes.Equal(sent.File(filepath.Base(path)), data) || sent.Text("text/plain") != "Here it is" {
			w.Error(sent.Header(), len(sent.File(filepath.Base(path))))
		}
		if w.box.Sends != 2 {
			w.Error("sends", w.box.Sends)
		}
	})
}

func TestSendsANewMail(t *testing.T) {
	both(t, func(w world) {
		if _, err := w.a.NewMail("1", []gmail.Person{{Email: "maya@north"}}, nil, "Hi"); err == nil {
			w.Error("a bad address")
		}
		if _, err := w.a.NewMail("1", nil, nil, "Hi"); err == nil {
			w.Error("nobody")
		}
		if _, err := w.a.NewMail("1", []gmail.Person{{Email: "maya@north.example"}}, nil, " \r\n "); err == nil {
			w.Error("no subject")
		}
		route, err := w.a.NewMail("1", []gmail.Person{{Name: "玛雅\r\nBcc: x@evil.example", Email: "maya@north.example"}}, []gmail.Person{{Email: "owen@north.example"}}, "Hello\r\nBcc: x@evil.example")
		if err != nil {
			w.Fatal(err)
		}
		d, err := w.send(w.out(route, "First words"))
		if err != nil || d.State != p.DeliveryConfirmed || d.Receipt.OpenConversationID == "" || d.MessageID == "" {
			w.Fatal(d, err)
		}
		sent := w.box.Mail()[0]
		if sent.Header().Get("Bcc") != "" || sent.Header().Get("In-Reply-To") != "" || sent.Hex() != d.MessageID || !strings.HasPrefix(sent.Header().Get("Subject"), "Hello Bcc") {
			w.Error(sent.Header())
		}
		// The next mail answers the first one.
		next := p.Source{Type: "mail", Profile: me, ConversationID: d.Receipt.OpenConversationID, Target: gmail.FollowUp(route.Target, d.Receipt.UUID)}
		if d, err = w.send(w.out(next, "Second words")); err != nil || d.State != p.DeliveryConfirmed {
			w.Fatal(d, err)
		}
		if second := w.box.Mail()[1]; second.Thread != sent.Thread || second.Header().Get("In-Reply-To") != sent.Header().Get("Message-Id") || second.Header().Get("Subject") != "Re: "+sent.Header().Get("Subject") {
			w.Error(second.Header())
		}
	})
}

// One attempt per send. An answer that was lost is looked up, never repeated.
func TestUnclearSendIsLookedUp(t *testing.T) {
	both(t, func(w world) {
		in := w.box.Put(gmailtest.Draft{From: "maya@north.example", To: me, Subject: "Live", Text: "Thursday?"})
		_ = in
		row := w.poll()[0]
		w.ack()
		ctx := context.Background()
		bound := map[string]bool{}
		none := func(id string) bool { return bound[id] }
		for _, fault := range []struct {
			name  string
			state p.DeliveryState
			sent  bool
		}{{"refuse", p.DeliveryRejected, false}, {"limit", p.DeliveryRejected, false}, {"lose", p.DeliveryUnknown, true}, {"drop", p.DeliveryUnknown, false}} {
			w.box.With(func(b *gmailtest.Box) { b.SendFault, b.Sends = fault.name, 0 })
			o := w.out(row.Source, "Words for "+fault.name)
			pending := w.a.PendingReceipt(o)
			d, err := w.a.Deliver(ctx, o)
			if err == nil || d.State != fault.state || w.box.Sends != 1 || fault.state == p.DeliveryUnknown != p.IsUnknownMutation(err) {
				w.Fatalf("%s: %+v %v, %d sends", fault.name, d, err, w.box.Sends)
			}
			if fault.state == p.DeliveryRejected {
				if d.Detail == "" {
					w.Errorf("%s: no reason for the owner", fault.name)
				}
				if fault.name == "limit" {
					if w.a.Method() == "oauth" && !w.a.HistoryLimited() {
						w.Error("goes on asking")
					}
					w.a = gmail.NewWithEndpoints(w.dir, w.s.Endpoints())
				}
				continue
			}
			w.box.With(func(b *gmailtest.Box) { b.SendFault = "" })
			// The receipt stored before the send is enough, after a crash too.
			found, absent, err := w.a.FindSent(ctx, pending, none)
			if err != nil || absent || (found != nil) != fault.sent {
				w.Fatalf("%s: %v %v %v", fault.name, found, absent, err)
			}
			if fault.sent {
				held := w.box.Mail()
				if last := held[len(held)-1]; found.ID != last.Hex() || found.MessageID != last.Header().Get("Message-Id") || found.Thread != row.ID {
					w.Error(found)
				}
				bound[found.ID] = true
				if found, _, _ = w.a.FindSent(ctx, pending, func(string) bool { return true }); found != nil {
					w.Error("a copy that belongs to another send")
				}
				continue
			}
			// Some time later Gmail's Sent folder is proof. SMTP has no such proof.
			var q map[string]any
			if err := json.Unmarshal([]byte(pending.OpenTaskID), &q); err != nil {
				t.Fatal(err)
			}
			q["since"] = q["since"].(float64) - 11*60*1000
			old, _ := json.Marshal(q)
			pending.OpenTaskID = string(old)
			_, absent, err = w.a.FindSent(ctx, pending, none)
			if err != nil || absent != (w.a.Method() == "oauth") {
				w.Error("absent", absent, err)
			}
		}
	})
}

func TestPartlyRefusedMailSaysSo(t *testing.T) {
	both(t, func(w world) {
		if w.a.Method() == "oauth" {
			return // The API tells by a bounce.
		}
		w.box.With(func(b *gmailtest.Box) { b.RefuseRcpt = []string{"owen@north.example"} })
		route, _ := w.a.NewMail("1", []gmail.Person{{Email: "maya@north.example"}, {Email: "owen@north.example"}}, nil, "Hi")
		if d, err := w.send(w.out(route, "Hi")); err != nil || d.State != p.DeliveryConfirmed || d.Detail != "Not delivered to owen@north.example" {
			w.Error(d, err)
		}
		route, _ = w.a.NewMail("1", []gmail.Person{{Email: "owen@north.example"}}, nil, "Hi")
		if d, err := w.send(w.out(route, "Hi")); err == nil || d.State != p.DeliveryRejected {
			w.Error(d, err)
		}
	})
}

func TestLostSignInAndLimits(t *testing.T) {
	both(t, func(w world) {
		w.poll()
		w.ack()
		w.box.With(func(b *gmailtest.Box) { b.ReadFault = "server" })
		if _, err := w.a.Conversations(context.Background()); err == nil || !w.a.LoggedIn() {
			w.Error("trouble of the server is no lost sign-in", err)
		}
		w.box.With(func(b *gmailtest.Box) { b.ReadFault = "" })
		if w.a.Method() == "oauth" {
			w.box.With(func(b *gmailtest.Box) { b.ReadFault = "disabled" })
			if _, err := w.a.Conversations(context.Background()); err == nil || !strings.Contains(w.a.Diagnostic().Text, "Turn on the Gmail API") {
				w.Error(err, w.a.Diagnostic())
			}
			w.box.With(func(b *gmailtest.Box) { b.ReadFault = "limit" })
			if _, err := w.a.Conversations(context.Background()); err != nil || !w.a.HistoryLimited() || !strings.Contains(w.a.Diagnostic().Text, "limit") {
				w.Error(err, w.a.Diagnostic())
			}
			w.s.Seen()
			w.poll()
			if asked := w.s.Seen(); len(asked) != 0 {
				w.Error("asked again before the time Google named", asked)
			}
			w.box.With(func(b *gmailtest.Box) { b.ReadFault = "" })
			w.a = gmail.NewWithEndpoints(w.dir, w.s.Endpoints())
		}
		w.box.With(func(b *gmailtest.Box) { b.Revoked = true })
		if _, err := w.a.Conversations(context.Background()); err == nil || w.a.LoggedIn() || w.a.Diagnostic().Text == "" {
			w.Error("revoked", err, w.a.Diagnostic())
		}
		if _, err := w.a.Identity(context.Background(), me); err == nil {
			w.Error("an identity without a sign-in")
		}
		w.box.With(func(b *gmailtest.Box) { b.Revoked = false })
		w.box.Put(gmailtest.Draft{From: "maya@north.example", To: me, Subject: "While away", Text: "Hi"})
		// Signing in again, the other way too, goes on where it stopped.
		other := map[string]string{"oauth": "app_password", "app_password": "oauth"}[w.a.Method()]
		var g gmail.Authorization
		var err error
		if other == "oauth" {
			g, err = signIn(w.T, w.s, w.a, me)
		} else {
			g, err = w.a.VerifyPassword(context.Background(), me, w.box.Password)
		}
		if err != nil || w.a.Install(g, false) != nil || w.a.Method() != other {
			w.Fatal(err)
		}
		if rows := w.poll(); len(rows) != 1 || rows[0].Title != "While away" {
			w.Errorf("%+v", rows)
		}
	})
}

func TestRefusedSignIns(t *testing.T) {
	s := gmailtest.Start()
	defer s.Close()
	box := s.Add(me, "Alex")
	a := gmail.NewWithEndpoints(t.TempDir(), s.Endpoints())
	if _, err := a.StartSignIn("http://127.0.0.1:1/x", ""); err == nil {
		t.Error("no client")
	}
	for _, c := range []gmail.Client{{}, {ID: "x", Secret: "y"}, {ID: gmailtest.ClientID}} {
		if a.SaveClient(c) == nil {
			t.Error("saved", c.ID)
		}
	}
	box.With(func(b *gmailtest.Box) { b.Scope = "openid https://www.googleapis.com/auth/gmail.readonly" })
	if _, err := signIn(t, s, a, me); err == nil || !strings.Contains(err.Error(), "both boxes") {
		t.Error(err)
	}
	for _, test := range [][2]string{{me, "wrong"}, {me, "abcd efgh ijkl mnop"}, {"nobody", box.Password}, {"other@team.example", box.Password}} {
		if _, err := a.VerifyPassword(context.Background(), test[0], test[1]); err == nil || strings.Contains(err.Error(), test[1]) {
			t.Error(test[0], err)
		}
	}
	if a.HasToken() {
		t.Error("stored without a proof")
	}
}

func TestSecretsStayInPrivateFiles(t *testing.T) {
	both(t, func(w world) {
		files, _ := os.ReadDir(w.dir)
		if len(files) == 0 {
			w.Fatal("nothing stored")
		}
		for _, f := range files {
			if info, _ := f.Info(); info.Mode().Perm() != 0600 {
				w.Error(f.Name(), info.Mode())
			}
		}
		for _, asked := range w.s.Seen() {
			if strings.Contains(asked, "access_token") || strings.Contains(asked, gmailtest.ClientSecret) {
				w.Error(asked)
			}
		}
		if err := w.a.Forget(); err != nil || w.a.HasToken() {
			w.Error(err)
		}
		if _, err := os.Stat(filepath.Join(w.dir, "gmail.secret")); !os.IsNotExist(err) {
			w.Error("the sign-in is still there", err)
		}
	})
}

// An account that hides All Mail from mail programs is read folder by folder.
func TestWithoutAllMail(t *testing.T) {
	both(t, func(w world) {
		if w.a.Method() == "oauth" {
			return
		}
		w.box.With(func(b *gmailtest.Box) { b.HideAll = true })
		in := w.box.Put(gmailtest.Draft{From: "maya@north.example", To: me, Subject: "Live", Text: "Hi"})
		w.box.Put(gmailtest.Draft{From: me, To: "maya@north.example", Subject: "Re: Live", Text: "Hello", Thread: in.Thread, Labels: []string{"SENT"}, Headers: []string{"In-Reply-To: <x@y>"}})
		if rows := w.poll(); len(rows) != 1 || len(w.read(rows[0], false)) != 2 {
			w.Errorf("%+v", rows)
		}
		w.ack()
		// The folders were built again: their numbers mean something else.
		w.box.With(func(b *gmailtest.Box) { b.Validity = 99 })
		w.box.Put(gmailtest.Draft{From: "maya@north.example", To: me, Subject: "Fresh", Text: "Hi"})
		if rows := w.poll(); len(rows) != 1 || rows[0].Title != "Fresh" {
			w.Errorf("%+v", rows)
		}
	})
}

func TestTwoAccounts(t *testing.T) {
	s := gmailtest.Start()
	defer s.Close()
	s.Add(me, "Alex")
	s.Add("second@team.example", "Second")
	dir := t.TempDir()
	a := gmail.NewWithEndpoints(dir, s.Endpoints())
	b := a.Account(gmail.AccountKey("second@team.example"))
	if a.Account("../x") != nil {
		t.Error("a path is no key")
	}
	for adapter, email := range map[*gmail.Adapter]string{a: me, b: "second@team.example"} {
		g, err := signIn(t, s, adapter, email)
		if err != nil || adapter.Install(g, true) != nil {
			t.Fatal(err)
		}
	}
	g, _ := signIn(t, s, a, "second@team.example")
	if a.Install(g, true) == nil {
		t.Error("an account was replaced by another person's")
	}
	if a.Email() != me || b.Email() != "second@team.example" {
		t.Error(a.Email(), b.Email())
	}
}

// A single mail, hostile or broken, never keeps the rest of the mailbox away.
func TestOneBadMailBlocksNothing(t *testing.T) {
	both(t, func(w world) {
		w.poll()
		w.ack()
		var raw strings.Builder
		raw.WriteString("From: maya@north.example\r\nTo: " + me + "\r\nSubject: Deep\r\nMessage-ID: <deep@x>\r\n")
		for i := range 400 {
			b := "b" + strings.Repeat("x", i%7) + uuid.NewString()
			raw.WriteString("Content-Type: multipart/mixed; boundary=" + b + "\r\n\r\n--" + b + "\r\n")
		}
		raw.WriteString("Content-Type: text/plain\r\n\r\nbottom\r\n")
		w.box.Put(gmailtest.Draft{Raw: raw.String()})
		w.box.Put(gmailtest.Draft{Raw: "Subject: =?utf-8?B?broken\r\nContent-Type: text/html; charset=\"nonsense\"\r\n\r\n<div \xff\xfe<b"})
		bad := w.box.Put(gmailtest.Draft{From: "x@north.example", To: me, Subject: "Gmail fails here", Text: "x"})
		w.box.With(func(b *gmailtest.Box) { b.BadThread = bad.Hex() })
		w.box.Put(gmailtest.Draft{From: "maya@north.example", To: me, Subject: "Good", Text: "Hi"})
		seen := map[string]bool{}
		for range 5 {
			for _, row := range w.poll() {
				seen[row.Title] = true
				w.read(row, false)
			}
			w.ack()
		}
		if !seen["Deep"] || !seen["Good"] {
			w.Error(seen)
		}
		// The place to go on from has moved past them.
		w.a = gmail.NewWithEndpoints(w.dir, w.s.Endpoints())
		b, _ := os.ReadFile(filepath.Join(w.dir, "gmail.state"))
		var kept struct{ Watermark int64 }
		if err := json.Unmarshal(b, &kept); err != nil {
			t.Fatal(err)
		}
		if time.Since(time.UnixMilli(kept.Watermark)) > 5*time.Second {
			w.Error("stuck at", time.UnixMilli(kept.Watermark))
		}
	})
}

// From is a line anyone can write. Only the Sent label proves that the owner wrote a mail.
func TestOwnAddressIsNoProofOfTheOwner(t *testing.T) {
	both(t, func(w world) {
		for _, hidden := range []bool{false, true} {
			w.box.With(func(b *gmailtest.Box) { b.HideAll = hidden })
			mark := map[bool]string{false: "a", true: "b"}[hidden]
			const shared = "support@team.example"
			put := func(name, from, to string, labels ...string) {
				w.box.Put(gmailtest.Draft{From: from, To: to, Subject: name + mark, Text: name, Labels: labels, Headers: []string{"Authentication-Results: mx.google.com; spf=fail"}})
			}
			put("sent as the alias", "Support <"+shared+">", "customer@x.example", "SENT")
			w.poll() // Learns the alias.
			w.ack()
			put("spoofed", "Alex Gray <"+me+">", me, "INBOX", "UNREAD")
			put("colleague", "Ana <"+shared+">", "customer@x.example, "+me, "INBOX")
			put("to myself", "Alex Gray <"+me+">", me, "SENT", "INBOX")
			put("other program", "Alex <"+me+">", "maya@north.example", "SENT")
			put("unknown alias", "Alex <jw@private.example>", "maya@north.example", "SENT")
			got := map[string]p.Message{}
			for _, row := range w.poll() {
				for _, m := range w.read(row, false) {
					got[strings.TrimSuffix(mailOf(m).Subject, mark)] = m
				}
			}
			w.ack()
			for _, name := range []string{"to myself", "other program", "unknown alias"} {
				if m := got[name]; !m.IsSelf || m.SenderKind != "" {
					t.Errorf("%s, All Mail hidden %v: not the owner's: %+v", name, hidden, m)
				}
			}
			for name, address := range map[string]string{"spoofed": me, "colleague": shared} {
				m := got[name]
				envelope, _ := m.Raw["mail"].(map[string]any)
				if m.IsSelf || m.SenderKind != p.SenderUnverified || m.Sender != address || m.SenderOpenID != address || m.ClientMessageID != "" || envelope["unverified"] != true {
					t.Errorf("%s, All Mail hidden %v: %+v", name, hidden, m)
				}
			}
			_, to, _ := gmail.Recipients(got["colleague"].Raw["route"].(string))
			if len(to) != 2 || to[0].Email != shared || to[1].Email != "customer@x.example" {
				t.Error("a colleague at a shared address gets the answer too", to)
			}
		}
	})
}

// A mail that came in is not the copy of a send, whatever Message-ID it has.
func TestReceivedMailIsNoCopyOfASend(t *testing.T) {
	both(t, func(w world) {
		source, err := w.a.NewMail("op", []gmail.Person{{Email: "maya@north.example"}}, nil, "Offer")
		if err != nil {
			w.Fatal(err)
		}
		op := uuid.NewString()
		receipt := w.a.PendingReceipt(p.Outbound{Source: source, OperationID: op, Text: "Here it is"})
		raw := "From: " + me + "\r\nTo: maya@north.example\r\nSubject: Offer\r\nMessage-ID: <" + op + "@team.example>\r\n\r\nHere it is\r\n"
		none := func(string) bool { return false }
		w.box.Put(gmailtest.Draft{Raw: raw, Labels: []string{"INBOX"}})
		if found, absent, err := w.a.FindSent(context.Background(), receipt, none); err != nil || found != nil || absent {
			w.Fatal("taken for the copy of the send", found, absent, err)
		}
		sent := w.box.Put(gmailtest.Draft{Raw: raw, Labels: []string{"SENT"}})
		if found, _, err := w.a.FindSent(context.Background(), receipt, none); err != nil || found == nil || found.ID != sent.Hex() {
			w.Fatal(found, err)
		}
	})
}

// The computer's clock runs an hour fast, and is set right later. No mail may be
// skipped meanwhile or after that.
func TestClockThatRunsFast(t *testing.T) {
	both(t, func(w world) {
		titles := func() (out []string) {
			for _, row := range w.poll() {
				out = append(out, row.Title)
			}
			w.ack()
			return
		}
		put := func(subject string, at time.Time) {
			w.box.Put(gmailtest.Draft{From: "Ann <ann@x.example>", To: me, Subject: subject, Text: "Please call", At: at})
		}
		w.s.Clock(time.Hour)
		put("First", ago(3*time.Hour))
		if got := titles(); len(got) != 1 {
			w.Fatal(got)
		}
		put("While it is fast", ago(time.Hour+time.Second))
		if got := titles(); !slices.Equal(got, []string{"While it is fast"}) {
			w.Error("a fast clock hides new mail", got)
		}
		put("Again", ago(time.Hour))
		if got := titles(); !slices.Equal(got, []string{"Again"}) {
			w.Error("a fast clock hides new mail", got)
		}
		w.s.Clock(0)
		put("Right again", ago(40*time.Minute))
		if got := titles(); !slices.Equal(got, []string{"Right again"}) {
			w.Error("skipped after the clock was set right", got)
		}

		// A position that such a clock left behind before Gmail's time was used.
		path := filepath.Join(w.dir, "gmail.state")
		var kept map[string]any
		b, _ := os.ReadFile(path)
		if json.Unmarshal(b, &kept) != nil || kept["watermark"] == nil {
			w.Fatal("no position", string(b))
		}
		kept["watermark"] = time.Now().Add(time.Hour).UnixMilli()
		b, _ = json.Marshal(kept)
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
		for i := range 600 { // More than one poll takes.
			put("Unseen", ago(50*time.Hour-time.Duration(i)*time.Minute))
		}
		put("Old position", ago(40*time.Minute))
		w.a = gmail.NewWithEndpoints(w.dir, w.s.Endpoints())
		var got []string
		for range 5 {
			got = append(got, titles()...)
		}
		if !slices.Contains(got, "Old position") || len(got) < 601 {
			w.Error("a position in the future hides mail", len(got))
		}
	})
}

// A send whose answer was lost is looked up by its time. By a fast clock it
// would count as not sent, and be sent twice.
func TestLostSendIsFoundByAFastClock(t *testing.T) {
	both(t, func(w world) {
		w.s.Clock(time.Hour)
		w.poll()
		w.box.With(func(b *gmailtest.Box) { b.SendFault = "lose" })
		source, err := w.a.NewMail("op", []gmail.Person{{Email: "maya@north.example"}}, nil, "Offer")
		if err != nil {
			w.Fatal(err)
		}
		out := p.Outbound{Source: source, OperationID: uuid.NewString(), Text: "Here it is"}
		receipt := w.a.PendingReceipt(out)
		if d, err := w.a.Deliver(context.Background(), out); err == nil || d.State != "" {
			w.Fatal("the answer was to be lost", d, err)
		}
		list := w.box.Mail()
		sent := list[len(list)-1]
		if at, err := time.Parse(time.RFC1123Z, sent.Header().Get("Date")); w.a.Method() == "oauth" && (err != nil || at.Sub(sent.At).Abs() > time.Minute) {
			w.Error("dated by the wrong clock", sent.Header().Get("Date"), err)
		}
		found, absent, err := w.a.FindSent(context.Background(), receipt, func(string) bool { return false })
		if err != nil || absent || found == nil || found.ID != sent.Hex() {
			w.Error("sent, and not found", found, absent, err)
		}
	})
}
