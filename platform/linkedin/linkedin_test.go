package linkedin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/internal/owner"
	"github.com/alibaba/cc-stand/internal/unipiletest"
	p "github.com/alibaba/cc-stand/platform"
)

type rig struct {
	*testing.T
	a    *Adapter
	fake *unipiletest.Server
	at   time.Time
	dir  string
	api  string
}

const (
	callback = "http://127.0.0.1:18741/api/linkedin/connect/callback"
	anaChat  = "2-YW5hLWNoYXQ="
	anaID    = "ACoAAna0001"
	benID    = "ACoABen0002"
	cleoID   = "ACoACleo0003"
	ownerID  = "ACoAMe0000"
)

func newRig(t *testing.T) *rig {
	t.Helper()
	fake := unipiletest.Demo()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	fake.URL = server.URL
	r := &rig{T: t, fake: fake, at: time.Now(), dir: t.TempDir(), api: server.URL}
	fake.Now = func() time.Time { return r.at }
	r.a = r.open()
	return r
}

func (r *rig) open() *Adapter {
	return NewWith(Options{Dir: r.dir, Key: unipiletest.Key, API: r.api, Transport: http.DefaultTransport, Now: func() time.Time { return r.at }, Jitter: func(d time.Duration) time.Duration { return d / 2 }})
}

// page follows the hosted page to the address it returns the browser to.
func (r *rig) page(link string) url.Values {
	r.Helper()
	c := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Get(link)
	if err != nil {
		r.Fatal(err)
	}
	_ = resp.Body.Close()
	u, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || !strings.HasPrefix(u.String(), callback) {
		r.Fatalf("returned to %q", u)
	}
	return u.Query()
}

func (r *rig) signIn() {
	r.Helper()
	s := NewSignIn(r.a)
	_, link, err := s.Start(r.Context(), nil, callback)
	if err != nil {
		r.Fatal(err)
	}
	g, err := s.Finish(r.Context(), r.page(link))
	if err != nil {
		r.Fatal(err)
	}
	if err := r.a.Install(g); err != nil {
		r.Fatal(err)
	}
}

func (r *rig) list() []p.ActiveConversation {
	r.Helper()
	rows, err := r.a.Conversations(r.Context())
	if err != nil {
		r.Fatal(err)
	}
	return rows
}

func (r *rig) read(s p.Source, from time.Time, auto bool) []p.Message {
	r.Helper()
	var out []p.Message
	res, err := r.a.Read(r.Context(), p.ReadRequest{Source: s, From: from, Buffered: auto}, func(page p.ReadPage) error { out = append(out, page.Messages...); return nil })
	if err != nil || !res.Complete {
		r.Fatalf("read %v %v", res, err)
	}
	return out
}

func out(chat, person, text string) p.Outbound {
	return p.Outbound{Source: p.Source{Type: "user", Profile: ownerID, ConversationID: chat, TargetOpenID: person}, Text: text, OperationID: "op-1"}
}

func TestSignInKeepsAccountAndStateIsUsedOnce(t *testing.T) {
	r := newRig(t)
	s := NewSignIn(r.a)
	id, link, err := s.Start(t.Context(), nil, callback)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Waiting(id) {
		t.Fatal("flow is not waiting")
	}
	q := r.page(link)
	forged := url.Values{"state": {q.Get("state") + "x"}, "account_id": {q.Get("account_id")}}
	if _, err := s.Finish(t.Context(), forged); err == nil {
		t.Fatal("forged state accepted")
	}
	g, err := s.Finish(t.Context(), q)
	if err != nil || g.Flow != id || g.Self.ID != ownerID || g.Self.Name != "Owner Example" {
		t.Fatalf("%+v %v", g, err)
	}
	if _, err := s.Finish(t.Context(), q); err == nil {
		t.Fatal("return accepted twice")
	}
	if err := r.a.Install(g); err != nil {
		t.Fatal(err)
	}
	if again := r.open(); !again.LoggedIn() || again.Self().ID != ownerID {
		t.Fatal("account not restored")
	}
	raw, _ := os.ReadFile(filepath.Join(r.dir, "linkedin.json"))
	info, _ := os.Stat(filepath.Join(r.dir, "linkedin.json"))
	if strings.Contains(string(raw), unipiletest.Key) || info.Mode().Perm() != 0600 {
		t.Fatal("account file holds the key or is readable by others")
	}
}

func TestSignInReturnsWithoutState(t *testing.T) {
	r := newRig(t)
	s := NewSignIn(r.a)
	id, link, _ := s.Start(t.Context(), nil, callback)
	g, err := s.Finish(t.Context(), r.page(link+"?cancel=1"))
	if err == nil || g.Flow != id || !strings.Contains(err.Error(), "cancelled") || s.Waiting(id) {
		t.Fatalf("%+v %v", g, err)
	}
	// The same Unipile workspace may hold this member already, for another
	// client. The connector then names that account and it is used as is.
	r.fake.Do(func() { r.fake.Accounts = append(r.fake.Accounts, r.fake.SignIn) })
	_, link, _ = s.Start(t.Context(), nil, callback)
	g, err = s.Finish(t.Context(), r.page(link))
	if err != nil || g.Account != "acc_00000000000000000000000001" {
		t.Fatalf("existing account: %+v %v", g, err)
	}
	if len(r.fake.Calls("DELETE", "")) != 0 {
		t.Fatal("an account was deleted")
	}
	// Two waiting pages: a return without state could belong to either.
	for range 2 {
		if _, _, err := s.Start(t.Context(), nil, callback); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Finish(t.Context(), url.Values{"error_type": {"canceled"}}); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatal("ambiguous return was attributed", err)
	}
}

func TestSignInExpiresAndChecksTheAccount(t *testing.T) {
	r := newRig(t)
	s := NewSignIn(r.a)
	_, link, _ := s.Start(t.Context(), nil, callback)
	q := r.page(link)
	r.at = r.at.Add(31 * time.Minute)
	if _, err := s.Finish(t.Context(), q); err == nil {
		t.Fatal("expired state accepted")
	}
	_, link, _ = s.Start(t.Context(), nil, callback)
	q = r.page(link)
	q.Del("error_type")
	q.Set("account_id", "acc_99999999999999")
	if _, err := s.Finish(t.Context(), q); err == nil {
		t.Fatal("unknown account accepted")
	}
}

func TestSignInFallsBackToLocalhost(t *testing.T) {
	r := newRig(t)
	r.fake.Faults = []*unipiletest.Fault{{Path: "/auth/link", Status: 400, Detail: "redirect_uri must not be an IP", Times: 1}}
	if _, _, err := NewSignIn(r.a).Start(t.Context(), nil, callback); err != nil {
		t.Fatal(err)
	}
	calls := r.fake.Calls("POST", "/auth/link")
	if len(calls) != 2 || !strings.Contains(calls[1].Body, "http://localhost:18741/") {
		t.Fatalf("%+v", calls)
	}
}

func TestReconnectSettlesWithoutTheBrowserComingBack(t *testing.T) {
	r := newRig(t)
	r.signIn()
	r.list()
	r.fake.Do(func() { r.fake.Accounts[0].Status = "disconnected" })
	r.at = r.at.Add(2 * time.Hour)
	if _, err := r.a.Conversations(t.Context()); err == nil || !strings.Contains(err.Error(), "Sign in again") || !r.a.NeedsSignIn() {
		t.Fatalf("ended session: %v", err)
	}
	s := NewSignIn(r.a)
	id, link, err := s.Start(t.Context(), r.a, callback)
	if err != nil {
		t.Fatal(err)
	}
	calls := r.fake.Calls("POST", "/auth/link")
	if !strings.Contains(calls[len(calls)-1].Body, "acc_00000000000000000000000001") {
		t.Fatal("reconnect did not name the account")
	}
	if _, done := s.Recheck(t.Context(), id); done {
		t.Fatal("still disconnected")
	}
	r.page(link) // The owner signed in, but the redirect never reached us.
	if _, done := s.Recheck(t.Context(), id); done {
		t.Fatal("rechecked twice within seconds")
	}
	r.at = r.at.Add(time.Minute)
	g, done := s.Recheck(t.Context(), id)
	if !done || r.a.Install(g) != nil || !r.a.LoggedIn() {
		t.Fatal("reconnect not noticed")
	}
}

func TestKeyIsCheckedAndStoredPrivately(t *testing.T) {
	r := newRig(t)
	a := NewWith(Options{Dir: t.TempDir(), API: r.api, Transport: http.DefaultTransport})
	if a.KeyConfigured() || a.SetKey(t.Context(), "test-wrong-key-12345678") == nil {
		t.Fatal("wrong key accepted")
	}
	if err := a.SetKey(t.Context(), "bad\nkey"); err == nil {
		t.Fatal("malformed key accepted")
	}
	if err := a.SetKey(t.Context(), " "+unipiletest.Key+"\n"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(a.dir, "linkedin-key.secret"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	if b := NewWith(Options{Dir: a.dir, API: r.api}); b.serviceKey() != unipiletest.Key {
		t.Fatal("key not restored")
	}
	if a.SetKey(t.Context(), "") != nil || a.KeyConfigured() {
		t.Fatal("key not removed")
	}
	if err := r.a.SetKey(t.Context(), unipiletest.Key); err == nil {
		t.Fatal("environment key replaced")
	}
	// The connector quotes the key it refuses. The error must not.
	r.fake.Faults = []*unipiletest.Fault{{Path: "/accounts/", Status: 400, Detail: "Bad key " + unipiletest.Key}}
	if err := a.SetKey(t.Context(), unipiletest.Key); err == nil || strings.Contains(err.Error(), unipiletest.Key) {
		t.Fatal(err)
	}
}

func TestKeyNamesAndBase(t *testing.T) {
	t.Setenv("CC_STAND_UNIPILE_API_URL", "")
	t.Setenv("UNIPILE_API_URL", "")
	t.Setenv("CC_STAND_UNIPILE_SERVICE_KEY", "")
	t.Setenv("UNIPILE_SERVICE_KEY", "test-generic-key-1234")
	a := New(t.TempDir())
	if a.serviceKey() != "test-generic-key-1234" || !a.EnvironmentManaged() || a.api.base != defaultAPI {
		t.Fatal(a.serviceKey(), a.api.base)
	}
	t.Setenv("CC_STAND_UNIPILE_SERVICE_KEY", "test-own-key-1234")
	if New(t.TempDir()).serviceKey() != "test-own-key-1234" {
		t.Fatal("own name must win")
	}
	for raw, want := range map[string]string{"http://example.com": defaultAPI, "https://user:x@example.com": defaultAPI, "https://example.com/": "https://example.com", "http://127.0.0.1:9": "http://127.0.0.1:9"} {
		if got := apiBase(raw); got != want {
			t.Errorf("%s: %s", raw, got)
		}
	}
}

func TestListAndRead(t *testing.T) {
	r := newRig(t)
	r.signIn()
	rows := r.list()
	if len(rows) != 1 || rows[0].Title != "Ana Example" || rows[0].Source.TargetOpenID != anaID || rows[0].UnreadCount != 1 || rows[0].Raw["buffered"] != true {
		t.Fatalf("%+v", rows)
	}
	if rows[0].Raw["external"] == true {
		t.Fatal("being on LinkedIn alone must not rule out an automatic reply")
	}
	msgs := r.read(rows[0].Source, time.Unix(0, 0), true)
	if len(msgs) != 3 || msgs[0].Content != "Good to meet you at the conference." || !msgs[1].IsSelf || msgs[2].SenderOpenID != anaID || msgs[2].Sender != "Ana Example" {
		t.Fatalf("%+v", msgs)
	}
	if len(r.fake.Calls("GET", "/chats/2-YW5hLWNoYXQ%3D/messages")) != 1 {
		t.Fatal("chat ID not encoded", r.fake.Calls("GET", "/messages"))
	}
	if r.list()[0].Raw["buffered"] != false {
		t.Fatal("read chat still marked as moved")
	}
}

func TestMessagesPageBackToTheLowerBound(t *testing.T) {
	r := newRig(t)
	r.signIn()
	r.fake.Do(func() {
		c := r.fake.Accounts[0].Chats[0]
		c.Messages = nil
		for i := range 130 {
			c.Messages = append(c.Messages, unipiletest.Message{ID: "CLASSIC_" + string(rune('A'+i%26)) + time.Duration(i).String(), SenderID: anaID, Timestamp: r.at.Add(time.Duration(i-130) * time.Minute).UTC().Format(time.RFC3339), Text: "m", IsEvent: i == 129})
		}
	})
	source := r.list()[0].Source
	if got := r.read(source, r.at.Add(-50*time.Minute), true); len(got) != 48 {
		t.Fatalf("incremental read returned %d", len(got))
	}
	if got := r.read(source, time.Unix(0, 0), false); len(got) != 129 {
		t.Fatalf("opened chat returned %d", len(got))
	}
}

func TestReadsArePaced(t *testing.T) {
	r := newRig(t)
	r.signIn()
	r.fake.Do(func() {
		a := r.fake.Accounts[0]
		for i := range 30 {
			id := "2-extra" + time.Duration(i).String()
			a.Chats = append(a.Chats, &unipiletest.Chat{ID: id, Inbox: "CLASSIC_PRIMARY", Person: anaID, Messages: []unipiletest.Message{{ID: "CLASSIC_" + id, SenderID: anaID, Timestamp: r.at.Add(-time.Duration(i+10) * time.Minute).UTC().Format(time.RFC3339), Text: "hi"}}})
		}
	})
	lists := 0
	drain := func() (read int) {
		for _, c := range r.list() {
			if r.a.HistoryLimited() {
				break
			}
			if c.Raw["buffered"] == true {
				r.read(c.Source, time.Unix(0, 0), true)
				read++
			}
		}
		return read
	}
	if n := drain(); n != readsPerBatch {
		t.Fatalf("first batch read %d", n)
	}
	lists = len(r.fake.Calls("GET", "/inboxes/"))
	if r.a.ReadDue(false) == nil {
		t.Fatal("second batch at once")
	}
	r.at = r.at.Add(batchGap)
	if err := r.a.ReadDue(false); err != nil {
		t.Fatal(err)
	}
	if n := drain(); n != readsPerBatch || len(r.fake.Calls("GET", "/inboxes/")) != lists {
		t.Fatalf("second batch read %d or listed again", n)
	}
	for r.at = r.at.Add(batchGap); r.a.ReadDue(false) == nil; r.at = r.at.Add(batchGap) {
		drain()
	}
	if got := len(r.fake.Calls("GET", "/messages")); got != 31 {
		t.Fatalf("read %d of 31", got)
	}
	// From here the clock waits for the hour, with jitter.
	r.at = r.at.Add(50 * time.Minute)
	if r.a.ReadDue(false) == nil {
		t.Fatal("read before the interval")
	}
	r.at = r.at.Add(20 * time.Minute)
	if err := r.a.ReadDue(false); err != nil {
		t.Fatal(err)
	}
	if used := r.a.Used(); used["messages"] != 31 || used["chats"] != lists {
		t.Fatalf("%v", used)
	}
}

func TestADayStaysInsideTheSharedBudget(t *testing.T) {
	r := newRig(t)
	r.signIn()
	if r.a.SetInterval(7) == nil || r.a.SetInterval(30) != nil || r.open().Interval() != 30 {
		t.Fatal("interval not stored")
	}
	r.at = r.at.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
	r.fake.Forget()
	end := r.at.Add(24*time.Hour - time.Second)
	for ; r.at.Before(end); r.at = r.at.Add(30 * time.Second) {
		if r.at.Minute() == 0 && r.at.Second() == 0 {
			r.fake.Say(anaChat, "busy day")
		}
		if r.a.ReadDue(false) != nil {
			continue
		}
		for _, c := range r.list() {
			if c.Raw["buffered"] == true && !r.a.HistoryLimited() {
				r.read(c.Source, r.at.Add(-time.Hour), true)
			}
		}
	}
	lists, reads := len(r.fake.Calls("GET", "/inboxes/")), len(r.fake.Calls("GET", "/messages"))
	if lists < 70 || lists > listsPerDay || reads < 20 || reads > autoReads {
		t.Fatalf("a day took %d lists and %d reads", lists, reads)
	}
	if views := len(r.fake.Calls("GET", "/users/")); views > 1 {
		t.Fatalf("%d profile visits", views)
	}
}

func TestOwnerCannotHammerLinkedIn(t *testing.T) {
	r := newRig(t)
	r.signIn()
	source := r.list()[0].Source
	if r.a.ReadDue(true) == nil {
		t.Fatal("asked again at once")
	}
	r.at = r.at.Add(askedGap)
	if err := r.a.ReadDue(true); err != nil {
		t.Fatal(err)
	}
	if err := r.a.OpenDue(anaChat); err != nil {
		t.Fatal(err)
	}
	r.read(source, time.Unix(0, 0), false)
	if r.a.OpenDue(anaChat) == nil {
		t.Fatal("reopening reads again at once")
	}
	for range openReads {
		r.at = r.at.Add(10 * time.Second)
		r.a.spend("messages", openReads, false)
	}
	r.at = r.at.Add(openGap)
	if r.a.OpenDue(anaChat) == nil {
		t.Fatal("opening goes on past its share")
	}
	// A send still reads the conversation first.
	r.read(source, r.at.Add(-time.Minute), false)
}

func TestBackOff(t *testing.T) {
	for _, c := range []struct {
		name        string
		fault       unipiletest.Fault
		clock, asks time.Duration // Until the clock and the owner may read again.
	}{
		{"limiter names a time", unipiletest.Fault{Status: 429, Type: "api/too_many_requests", RetryAfter: 40}, time.Minute, time.Minute},
		{"LinkedIn asks to wait", unipiletest.Fault{Status: 429, Type: "provider/too_many_requests", RetryAfter: 40}, 3 * time.Hour, 3 * time.Hour},
		{"connector fails", unipiletest.Fault{Status: 503}, 3 * time.Hour, 3 * time.Minute},
		{"no network", unipiletest.Fault{Status: 0}, 6 * time.Minute, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.signIn()
			c.fault.Path = "/inboxes/"
			r.fake.Faults = []*unipiletest.Fault{&c.fault}
			if _, err := r.a.Conversations(t.Context()); err == nil || r.a.Diagnostic().Text == "" {
				t.Fatal("failure not reported", err)
			}
			r.fake.Do(func() { r.fake.Faults = nil })
			if r.a.ReadDue(false) == nil {
				t.Fatal("clock goes on at once")
			}
			start := r.at
			r.at = start.Add(c.clock)
			if err := r.a.ReadDue(false); err != nil {
				t.Fatal(err)
			}
			r.at = start.Add(c.asks)
			if err := r.a.ReadDue(true); err != nil {
				t.Fatal(err)
			}
			if c.fault.Status == 429 {
				r.at = start
				if d, err := r.a.Deliver(t.Context(), out(anaChat, anaID, "hello")); err == nil || d.State != p.DeliveryRejected || !strings.Contains(d.Detail, "pause") {
					t.Fatalf("sent during a pause: %+v", d)
				}
			}
		})
	}
}

// A clock that was far ahead for a while must not stop reads until that date.
func TestClockWasAhead(t *testing.T) {
	for _, restart := range []bool{false, true} {
		for name, status := range map[string]int{"list": 200, "pause": 429, "failure": 503} {
			t.Run(name, func(t *testing.T) {
				r := newRig(t)
				r.signIn()
				r.list()
				start := r.at
				r.at = start.Add(30 * 24 * time.Hour)
				if status == 200 {
					r.list()
				} else {
					r.fake.Faults = []*unipiletest.Fault{{Path: "/inboxes/", Status: status}}
					if _, err := r.a.Conversations(t.Context()); err == nil {
						t.Fatal("fault ignored")
					}
					r.fake.Do(func() { r.fake.Faults = nil })
				}
				r.at = start.Add(2 * time.Hour)
				if restart {
					r.a = r.open()
				}
				if text := r.a.Diagnostic().Text; status == 200 && strings.Contains(text, "Read at") {
					t.Fatal("shows a time that has not come:", text)
				}
				if err := errors.Join(r.a.ReadDue(false), r.a.ReadDue(true)); err != nil {
					t.Fatal(err)
				}
				r.list()
				if err := r.a.ReadDue(false); err == nil {
					t.Fatal("the interval is gone")
				}
			})
		}
	}
}

func TestLongWaitsAreKept(t *testing.T) {
	r := newRig(t)
	r.signIn()
	r.fake.Faults = []*unipiletest.Fault{{Path: "/inboxes/", Status: 429, Type: "api/too_many_requests", RetryAfter: 24 * 3600}}
	if _, err := r.a.Conversations(t.Context()); err == nil {
		t.Fatal("fault ignored")
	}
	r.at = r.at.Add(23 * time.Hour)
	if r.a = r.open(); r.a.ReadDue(true) == nil {
		t.Fatal("a requested wait was dropped")
	}
}

func TestRouteFromTheFutureIsAskedAgain(t *testing.T) {
	r := newRig(t)
	r.signIn()
	start := r.at
	r.at = start.Add(30 * 24 * time.Hour)
	if _, err := r.a.OpenDirect(t.Context(), ownerID, benID); err != nil {
		t.Fatal(err)
	}
	r.at = start.Add(time.Hour)
	r.a = r.open()
	before := r.a.Used()["views"]
	if _, err := r.a.OpenDirect(t.Context(), ownerID, benID); err != nil || r.a.Used()["views"] != before+1 {
		t.Fatal("trusted an answer from the future", err)
	}
}

func TestSendInChatOnce(t *testing.T) {
	r := newRig(t)
	r.signIn()
	d, err := r.a.Deliver(t.Context(), out(anaChat, anaID, "Here they are"))
	if err != nil || d.State != p.DeliveryConfirmed || !strings.HasPrefix(d.MessageID, "CLASSIC_") {
		t.Fatalf("%+v %v", d, err)
	}
	for _, c := range []struct {
		fault unipiletest.Fault
		state p.DeliveryState
	}{
		{unipiletest.Fault{Status: 0, After: true}, p.DeliveryUnknown},
		{unipiletest.Fault{Status: 502, After: true}, p.DeliveryUnknown},
		{unipiletest.Fault{Status: 422, Type: "provider/unprocessable_entity", Detail: "Not  allowed"}, p.DeliveryRejected},
	} {
		r.fake.Forget()
		c.fault.Method, c.fault.Path, c.fault.Times = "POST", "/messages/send", 1
		r.fake.Faults = []*unipiletest.Fault{&c.fault}
		d, err := r.a.Deliver(t.Context(), out(anaChat, anaID, "Again"))
		if err == nil || d.State != c.state || p.IsUnknownMutation(err) != (c.state == p.DeliveryUnknown) {
			t.Fatalf("%d: %+v %v", c.fault.Status, d, err)
		}
		if n := len(r.fake.Calls("POST", "")); n != 1 {
			t.Fatalf("%d: %d attempts", c.fault.Status, n)
		}
		if c.state == p.DeliveryRejected && (d.Said.ID != "linkedin.refused" || d.Said.Detail != "") {
			t.Fatal(d.Detail)
		}
	}
	if _, err := r.a.Deliver(t.Context(), out(anaChat, anaID, " ")); err == nil {
		t.Fatal("empty text sent")
	}
	other := out(anaChat, anaID, "hi")
	other.Source.Profile = "ACoAOther"
	if d, err := r.a.Deliver(t.Context(), other); err == nil || d.State != p.DeliveryRejected {
		t.Fatal("sent from another account")
	}
}

func TestFirstMessageTakesTheRouteLinkedInAllows(t *testing.T) {
	r := newRig(t)
	r.signIn()
	r.fake.Do(func() {
		a := r.fake.Accounts[0]
		a.People = append(a.People, unipiletest.Person{ID: "ACoADan0004", Slug: "dan-example", Name: "Dan Example", Distance: "FIRST_DEGREE"})
	})
	open := func(who string) string {
		t.Helper()
		found, err := r.a.Find(t.Context(), "https://www.linkedin.com/in/"+who+"/?x=1")
		if err != nil {
			t.Fatal(err)
		}
		id, err := r.a.OpenDirect(t.Context(), ownerID, found.ID)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	if got := open("ana-example"); got != anaChat {
		t.Fatal("existing conversation not found", got)
	}
	for _, c := range []struct{ slug, id, kind, path string }{
		{"dan-example", "ACoADan0004", "message", "/chats/send"},
		{"cleo-example", cleoID, "inmail", "/chats/send"},
		{"ben-example", benID, "invite", "/relation-requests"},
	} {
		if got := open(c.slug); got != c.id {
			t.Fatal(got)
		}
		if route, ok := r.a.Outreach(c.id); !ok || route.Kind != c.kind {
			t.Fatalf("%s: %+v", c.slug, route)
		}
		r.fake.Forget()
		d, err := r.a.Deliver(t.Context(), out(c.id, c.id, "Hello from the conference"))
		if err != nil || d.State != p.DeliveryConfirmed {
			t.Fatalf("%s: %+v %v", c.slug, d, err)
		}
		writes := r.fake.Calls("POST", "")
		if len(writes) != 1 || !strings.Contains(writes[0].Path, c.path) || strings.Contains(writes[0].Body, "inmail") != (c.kind == "inmail") {
			t.Fatalf("%s: %+v", c.slug, writes)
		}
		if invited := strings.HasPrefix(d.MessageID, InvitationPrefix); invited != (c.kind == "invite") || (d.Receipt.OpenConversationID == "") != invited {
			t.Fatalf("%s: %+v", c.slug, d)
		}
	}
	// The invitation is out, so a second one is refused before any write.
	r.fake.Forget()
	d, err := r.a.Deliver(t.Context(), out(benID, benID, "Hello again"))
	if err == nil || d.State != p.DeliveryRejected || !strings.Contains(d.Detail, "already pending") || len(r.fake.Calls("POST", "")) != 0 {
		t.Fatalf("%+v %v", d, err)
	}
	if _, err := r.a.Find(t.Context(), "owner-example"); err == nil {
		t.Fatal("wrote to oneself")
	}
}

func TestChangedRouteNeedsAnotherLook(t *testing.T) {
	r := newRig(t)
	r.signIn()
	if _, err := r.a.Find(t.Context(), "ben-example"); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("字", 301)
	if d, _ := r.a.Deliver(t.Context(), out(benID, benID, long)); !strings.Contains(d.Detail, "300") {
		t.Fatalf("%+v", d)
	}
	r.fake.Do(func() { r.fake.Accounts[0].People[1].InMail = true })
	d, err := r.a.Deliver(t.Context(), out(benID, benID, "Hello"))
	if err == nil || d.State != p.DeliveryRejected || !strings.Contains(d.Detail, "InMail credit") {
		t.Fatalf("%+v", d)
	}
	if len(r.fake.Calls("POST", "/send"))+len(r.fake.Calls("POST", "/relation-requests")) != 0 {
		t.Fatal("spent an InMail the owner had not seen")
	}
	if d, err := r.a.Deliver(t.Context(), out(benID, benID, "Hello")); err != nil || d.State != p.DeliveryConfirmed {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestMemberAccountsAreSeparate(t *testing.T) {
	r := newRig(t)
	r.signIn()
	b := r.a.Member("ACoAOther")
	if b.LoggedIn() || b.Install(Grant{Account: "acc_00000000000000000000000002", Self: Person{ID: "ACoAOther", Name: "Other"}}) != nil {
		t.Fatal("second account")
	}
	if !b.LoggedIn() || r.a.Self().ID != ownerID || b.path == r.a.path {
		t.Fatal("accounts share a slot")
	}
	if r.a.Install(Grant{Account: "acc_00000000000000000000000002", Self: Person{ID: "ACoAOther"}}) == nil {
		t.Fatal("slot changed member")
	}
	if r.a.Member("../x") != nil {
		t.Fatal("path in a member ID")
	}
	// The connector may give the same member a new account ID.
	if err := r.a.Install(Grant{Account: "acc_00000000000000000000000003", Self: Person{ID: ownerID, Name: "Owner Example"}}); err != nil {
		t.Fatal(err)
	}
	if id, _ := r.a.snapshot(); id != "acc_00000000000000000000000003" {
		t.Fatal(id)
	}
}

func TestForgettingIsLocalAndRemovingIsNot(t *testing.T) {
	r := newRig(t)
	r.signIn()
	if err := r.a.Forget(); err != nil || r.a.Connected() {
		t.Fatal(err)
	}
	if len(r.fake.Calls("DELETE", "")) != 0 {
		t.Fatal("forgetting deleted the account at the connector")
	}
	r.signIn()
	if err := r.a.Remove(t.Context()); err != nil || r.a.Connected() || len(r.fake.Calls("DELETE", "/accounts/acc_")) != 1 {
		t.Fatal(err)
	}
}

func TestSlug(t *testing.T) {
	for raw, want := range map[string]string{
		"https://www.linkedin.com/in/ana-example/": "ana-example", "linkedin.com/in/ana-example?x=1": "ana-example", "ana-example": "ana-example",
		"https://uk.linkedin.com/in/jos%C3%A9": "josé", "https://linkedin.com.evil.test/in/ana": "", "https://www.linkedin.com/company/x": "", "me": "", "..": "", "a b": "", "": "",
	} {
		if got := Slug(raw); got != want {
			t.Errorf("%q: %q", raw, got)
		}
	}
}

func TestDownload(t *testing.T) {
	r := newRig(t)
	r.signIn()
	r.fake.Do(func() {
		m := &r.fake.Accounts[0].Chats[0].Messages[2]
		m.Text, m.Attachments = "", []map[string]any{{"id": "att1", "type": "file", "file_name": "slides.pdf", "mimetype": "application/pdf", "size": 18}}
	})
	msgs := r.read(r.list()[0].Source, time.Unix(0, 0), true)
	last := msgs[2]
	if len(last.Attachments) != 1 || last.Attachments[0].FileName != "slides.pdf" || last.Content != "" {
		t.Fatalf("%+v", last)
	}
	path := filepath.Join(t.TempDir(), "x")
	if err := r.a.DownloadMedia(t.Context(), last, "att1", path); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); !strings.HasPrefix(string(b), "%PDF") {
		t.Fatal(string(b))
	}
	for r.a.spend("files", filesPerDay, false) {
	}
	err := r.a.DownloadMedia(t.Context(), last, "att1", path+"2")
	if why, _ := owner.Find(err); why.ID != "linkedin.files_used" {
		t.Fatal(err)
	}
}

func TestCancelledCallIsUnknownOnlyForWrites(t *testing.T) {
	r := newRig(t)
	r.signIn()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := r.a.Deliver(ctx, out(anaChat, anaID, "hi"))
	var e *Error
	if !errors.As(err, &e) || !e.OutcomeUnknown() {
		t.Fatal(err)
	}
}
