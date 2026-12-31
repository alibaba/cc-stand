// Package gmail reads and sends mail of one Google mailbox, through Gmail's API
// or through IMAP and SMTP with an app password. A mail thread is a
// conversation, a mail is a message in it.
package gmail

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	"github.com/alibaba/cc-stand/internal/owner"
	p "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/slackcli"
)

const (
	maxFile     = 24 << 20 // Gmail takes 25 MB of files, about 35 MB as sent.
	downloadMax = 100 << 20
	// A mail that Gmail does not show in Sent after this time was not sent.
	absentAfter = 10 * time.Minute
	fileLimit   = 30 * time.Minute // For handing over a mail with a file.
	newThread   = "new:"           // Conversation id of a mail that has no thread yet.
)

// Endpoints are the only hosts this adapter talks to. Tests point them at a
// server of their own.
type Endpoints struct {
	Auth, Token, API, Upload string
	IMAP, SMTP               string
	HTTP                     http.RoundTripper
	TLS                      *tls.Config
	Proxy                    func(context.Context, string) (*url.URL, error)
	Settle                   time.Duration
}

func (e Endpoints) settle() time.Duration {
	if e.Settle > 0 {
		return e.Settle
	}
	return time.Second
}

func google() Endpoints {
	return Endpoints{
		Auth: "https://accounts.google.com/o/oauth2/v2/auth", Token: "https://oauth2.googleapis.com/token",
		API: "https://gmail.googleapis.com/gmail/v1/users/me/", Upload: "https://gmail.googleapis.com/upload/gmail/v1/users/me/",
		IMAP: "imap.gmail.com:993", SMTP: "smtp.gmail.com:465",
		HTTP: slackcli.SharedTransport(), Proxy: slackcli.ProxyFor,
	}
}

type Adapter struct {
	at        Endpoints
	path      string
	envID     string
	envSecret string

	pollMu sync.Mutex // One poll at a time. Held before mu.
	mu     sync.Mutex
	grant  credential
	box    box
	state  state
	next   *state             // Where to go on once the hub has stored the last poll.
	cache  map[string][]*mail // Read and not yet acknowledged.
	unread map[string]int
	seen   map[string]bool

	lost       bool
	limited    time.Time
	diagnostic owner.Said
}

func init() {
	p.DefaultRegistry.MustRegister(p.Definition{Type: "gmail", DisplayName: "Gmail", New: func(opts map[string]any) (p.Transport, error) {
		dir, _ := opts["dir"].(string)
		if !filepath.IsAbs(dir) {
			return nil, errors.New("请为 Gmail 的 options.dir 指定独立的绝对路径")
		}
		return New(dir), nil
	}})
}

func New(dir string) *Adapter {
	a := NewWithEndpoints(dir, google())
	a.envID, a.envSecret = strings.TrimSpace(os.Getenv("CC_STAND_GOOGLE_CLIENT_ID")), strings.TrimSpace(os.Getenv("CC_STAND_GOOGLE_CLIENT_SECRET"))
	return a
}
func NewWithEndpoints(dir string, at Endpoints) *Adapter {
	return open(&Adapter{at: at, path: filepath.Join(dir, "gmail.secret")})
}

// Account is the adapter of another mailbox, kept in a file of its own.
func (a *Adapter) Account(key string) *Adapter {
	if !validKey.MatchString(key) {
		return nil
	}
	return open(&Adapter{at: a.at, envID: a.envID, envSecret: a.envSecret, path: filepath.Join(filepath.Dir(a.path), "gmail-"+key+".secret")})
}

func open(a *Adapter) *Adapter {
	var saved credential
	if readPrivate(a.path, &saved) && saved.valid() {
		a.use(saved)
	}
	readPrivate(a.statePath(), &a.state)
	return a
}

// use needs mu, or an adapter nobody else has yet.
func (a *Adapter) use(c credential) {
	a.grant, a.lost, a.limited, a.diagnostic = c, false, time.Time{}, owner.Said{}
	a.next, a.cache, a.unread, a.seen = nil, map[string][]*mail{}, nil, map[string]bool{}
	a.box = a.open(c)
}
func (a *Adapter) open(c credential) box {
	if c.Password != "" {
		return &imapBox{at: a.at, grant: c, own: a.owns}
	}
	return &apiBox{at: a.at, grant: c, own: a.owns, save: a.renewed}
}
func (a *Adapter) statePath() string { return strings.TrimSuffix(a.path, ".secret") + ".state" }

func (a *Adapter) renewed(c credential) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.grant.Email == c.Email && a.grant.Password == "" {
		a.grant.Refresh = c.Refresh
		_ = writePrivate(a.path, a.grant)
	}
}

// owns compares addresses the way Google delivers them: dots and what follows
// a plus sign do not matter at gmail.com.
func (a *Adapter) owns(address string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.grant.owns(address)
}

func (a *Adapter) Installed() bool { return true }
func (a *Adapter) HasToken() bool  { a.mu.Lock(); defer a.mu.Unlock(); return a.box != nil }
func (a *Adapter) LoggedIn() bool  { a.mu.Lock(); defer a.mu.Unlock(); return a.box != nil && !a.lost }
func (a *Adapter) Email() string   { a.mu.Lock(); defer a.mu.Unlock(); return a.grant.Email }
func (a *Adapter) Method() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.grant.Password != "" {
		return "app_password"
	}
	return "oauth"
}
func (a *Adapter) Diagnostic() owner.Said { a.mu.Lock(); defer a.mu.Unlock(); return a.diagnostic }

// HistoryLimited holds further reading back while Google asks to wait.
func (a *Adapter) HistoryLimited() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return time.Now().Before(a.limited)
}

// PollInterval: a poll over IMAP signs in anew each time.
func (a *Adapter) PollInterval() time.Duration {
	if a.Method() == "app_password" {
		return time.Minute
	}
	return 30 * time.Second
}

// note keeps what a failure means for the account.
func (a *Adapter) note(used box, err error) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.box != used {
		return err // Connected again meanwhile.
	}
	var f *failure
	if err == nil {
		a.diagnostic, a.lost = owner.Said{}, false
	} else if errors.As(err, &f) {
		a.diagnostic = f.said
		switch f.fault {
		case faultLogin:
			a.lost = true
		case faultLimited:
			a.limited = time.Now().Add(max(f.wait, 5*time.Second))
		}
	}
	return err
}

func (a *Adapter) current() (box, credential, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.box == nil {
		a.diagnostic = signedOut
		return nil, a.grant, cli.Reject()
	}
	return a.box, a.grant, nil
}

func (a *Adapter) ActiveProfileSelectors(context.Context) ([]string, error) {
	_, grant, err := a.current()
	if err != nil {
		return nil, err
	}
	return []string{grant.Email}, nil
}

// Identity needs no request: a grant belongs to one address for good. A grant
// that Google no longer takes has none.
func (a *Adapter) Identity(_ context.Context, profile string) (*p.SelfInfo, error) {
	_, grant, err := a.current()
	if err != nil || profile != "" && profile != grant.Email {
		return nil, cli.Reject()
	}
	if !a.LoggedIn() {
		return nil, cli.Reject()
	}
	return &p.SelfInfo{Name: firstOf(grant.Name, grant.Email), OpenID: grant.Email, Workspace: grant.Email, Source: "gmail"}, nil
}

// Conversations polls once and returns the threads that changed. They stay
// until Ack, so one that could not be stored is offered again.
func (a *Adapter) Conversations(ctx context.Context) ([]p.ActiveConversation, error) {
	a.pollMu.Lock()
	defer a.pollMu.Unlock()
	b, grant, err := a.current()
	if err != nil {
		return nil, err
	}
	if !a.HistoryLimited() {
		a.mu.Lock()
		from := a.state
		a.mu.Unlock()
		found, err := b.poll(ctx, from, a.known, time.Now())
		_ = a.note(b, errors.Join(err, found.err))
		if err != nil {
			if kind, _ := faultOf(err); kind != faultLimited {
				return nil, err
			}
		} else {
			a.take(b, found)
		}
	}
	a.mu.Lock()
	threads := maps.Clone(a.cache)
	unread := a.unread
	a.mu.Unlock()
	rows := []p.ActiveConversation{}
	for id, list := range threads {
		last := latest(list)
		ops := []string{}
		bulk := true
		for _, m := range list {
			if op := m.message(grant.Email, a.owns).ClientMessageID; op != "" {
				ops = append(ops, op)
			}
			bulk = bulk && m.bulk && !m.self
		}
		rows = append(rows, p.ActiveConversation{ID: id, Title: title(list[0].subject), UnreadCount: unread[id], LastMessageCreateUnixMilli: list[len(list)-1].at.UnixMilli(),
			Source: p.Source{Type: "mail", ConversationID: id, Profile: grant.Email, Target: last.reply(a.owns, true).String()},
			Raw:    map[string]any{"buffered": true, "bulk": bulk, "operations": ops}})
	}
	slices.SortFunc(rows, func(x, y p.ActiveConversation) int {
		if n := int(y.LastMessageCreateUnixMilli/1000 - x.LastMessageCreateUnixMilli/1000); n != 0 {
			return n
		}
		return strings.Compare(x.ID, y.ID)
	})
	return rows, nil
}

// latest is the mail a reply answers: the newest that is not a notice of a
// failed delivery.
func latest(list []*mail) *mail {
	for i := len(list) - 1; i >= 0; i-- {
		if len(list[i].failed) == 0 && !bounceFrom.MatchString(list[i].from.Email) {
			return list[i]
		}
	}
	return list[len(list)-1]
}

func (a *Adapter) known(id string) bool { a.mu.Lock(); defer a.mu.Unlock(); return a.seen[id] }

func (a *Adapter) take(b box, found batch) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.box != b {
		return
	}
	learned := false
	for id, list := range found.threads {
		aside := true
		for _, m := range list {
			aside = aside && (m.label("SPAM") || m.label("TRASH"))
			// A mail in Sent was written by the owner, whatever address it names.
			if m.label("SENT") && m.from.Email != "" && !a.grant.owns(m.from.Email) && len(a.grant.Aliases) < 50 {
				a.grant.Aliases = append(a.grant.Aliases, m.from.Email)
				learned = true
			}
			// An app password says nothing about the owner's name. Their own mail does.
			if m.label("SENT") && a.grant.Name == "" && m.from.Name != "" {
				a.grant.Name = m.from.Name
				learned = true
			}
		}
		if aside {
			for _, m := range list {
				a.seen[m.id] = true
			}
			continue // Only spam and deleted mail, or nothing.
		}
		slices.SortFunc(list, byTime)
		a.cache[id] = list
	}
	if learned {
		_ = writePrivate(a.path, a.grant)
	}
	a.unread = found.unread
	a.next = nil
	if found.err == nil {
		a.next = &found.next
	}
}

// Unread counts the unread mails of each thread in the inbox. ok is false
// before the first poll.
func (a *Adapter) Unread() (counts map[string]int, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return maps.Clone(a.unread), a.unread != nil
}

// Ack is called once everything the last poll returned is stored.
func (a *Adapter) Ack(context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.seen) > 20_000 {
		a.seen = map[string]bool{}
	}
	for _, list := range a.cache {
		for _, m := range list {
			a.seen[m.id] = true
		}
	}
	a.cache = map[string][]*mail{}
	if a.next == nil {
		return nil
	}
	if writePrivate(a.statePath(), a.next) != nil {
		return cli.Reject()
	}
	a.state, a.next = *a.next, nil
	return nil
}

// Read hands over a whole thread each time. The hub keeps each message once.
func (a *Adapter) Read(ctx context.Context, r p.ReadRequest, page func(p.ReadPage) error) (p.ReadResult, error) {
	b, grant, err := a.current()
	if err != nil || r.Source.Profile != grant.Email {
		return p.ReadResult{}, cli.Reject()
	}
	if strings.HasPrefix(r.Source.ConversationID, newThread) {
		return p.ReadResult{Complete: true}, nil
	}
	a.mu.Lock()
	list, cached := a.cache[r.Source.ConversationID]
	a.mu.Unlock()
	if !r.Buffered || !cached {
		if a.HistoryLimited() {
			return p.ReadResult{}, cli.Reject()
		}
		if list, err = b.thread(ctx, r.Source.ConversationID); a.note(b, err) != nil {
			return p.ReadResult{}, err
		}
		slices.SortFunc(list, byTime)
	}
	out := p.ReadPage{CoveredThrough: r.Through}
	for _, m := range list {
		out.Messages = append(out.Messages, m.message(grant.Email, a.owns))
	}
	if err = page(out); err != nil {
		return p.ReadResult{}, err
	}
	// Only the first sync over IMAP hands over parts of threads.
	_, api := b.(*apiBox)
	whole := api || !cached || !r.Buffered || len(list) > 0 && len(list[0].references) == 0
	return p.ReadResult{Complete: true, Start: whole}, nil
}

func (a *Adapter) Attachments([]string) p.Attachments {
	return p.Attachments{Send: true, WithText: true, MaxBytes: maxFile, Image: p.MediaAsFile, Video: p.MediaAsFile}.Noted(owner.Say("gmail.attached", "Sent as an attachment of the mail."))
}

func (a *Adapter) DownloadMedia(ctx context.Context, m p.Message, id, path string) error {
	b, grant, err := a.current()
	if err != nil || m.Profile != grant.Email || !slices.ContainsFunc(m.Attachments, func(f p.Attachment) bool { return f.ResourceID == id }) {
		return cli.Reject()
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return cli.Reject()
	}
	err = b.attachment(ctx, m.OpenMessageID, id, &limited{f, downloadMax})
	if errors.Join(err, f.Close()) != nil {
		_ = os.Remove(path)
		if _, known := faultOf(err); !known {
			return cli.Reject()
		}
		return a.note(b, err)
	}
	return nil
}

type limited struct {
	io.Writer
	left int64
}

func (l *limited) Write(b []byte) (int, error) {
	if l.left -= int64(len(b)); l.left < 0 {
		return 0, cli.Reject()
	}
	return l.Writer.Write(b)
}

// compose turns an intent into the mail it will be.
func (a *Adapter) compose(o p.Outbound) (*outgoing, string, error) {
	b, grant, err := a.current()
	if err != nil {
		return nil, "", err
	}
	if o.Source.Profile != grant.Email || o.Source.Type != "mail" || o.OperationID == "" {
		return nil, "", cli.Reject()
	}
	target := o.Source.Target
	if o.Original.OpenMessageID != "" {
		field := "sender"
		if o.Thread {
			field = "route"
		}
		target, _ = o.Original.Raw[field].(string)
	}
	route, err := parseRoute(target)
	if err != nil {
		return nil, "", err
	}
	_, domain, _ := strings.Cut(grant.Email, "@")
	mail := &outgoing{from: Person{grant.Name, grant.Email}, Route: route, text: o.Text, messageID: "<" + o.OperationID + "@" + domain + ">", date: b.clock(time.Now())}
	if o.FilePath != "" {
		mail.file, mail.text = o.FilePath, o.Note
	}
	thread := o.Source.ConversationID
	if strings.HasPrefix(thread, newThread) {
		thread = ""
	}
	return mail, thread, mail.check()
}

func (a *Adapter) Prepare(_ context.Context, o p.Outbound) (p.Outbound, error) {
	_, _, err := a.compose(o)
	return o, err
}

func textDigest(text string) string {
	sum := sha256.Sum256([]byte(collapse(text)))
	return hex.EncodeToString(sum[:])
}

func (a *Adapter) receipt(o p.Outbound, mail *outgoing) p.SendReceipt {
	text, _, _ := bodyText(context.Background(), mail.text, toHTML(mail.text))
	q, _ := json.Marshal(sentQuery{To: mail.To[0].Email, Subject: mail.Subject, Since: mail.date.UnixMilli(), Text: textDigest(text), MessageID: mail.messageID, File: mail.file != ""})
	return p.SendReceipt{OpenTaskID: string(q), UUID: mail.messageID, Profile: o.Source.Profile, ConversationID: o.Source.ConversationID}
}

// PendingReceipt is stored before a send begins. With it a send that was cut
// off, by a crash too, can be looked up instead of being repeated.
func (a *Adapter) PendingReceipt(o p.Outbound) p.SendReceipt {
	mail, _, err := a.compose(o)
	if err != nil {
		return p.SendReceipt{}
	}
	return a.receipt(o, mail)
}

// Deliver sends once.
func (a *Adapter) Deliver(ctx context.Context, o p.Outbound) (p.Delivery, error) {
	rejected := p.Delivery{State: p.DeliveryRejected}
	mail, thread, err := a.compose(o)
	if err != nil {
		return rejected, err
	}
	b, _, err := a.current()
	if err != nil {
		return rejected, err
	}
	receipt := a.receipt(o, mail)
	mail.report = ctx
	if _, api := b.(*apiBox); api {
		if ctx, err = p.CommitTransfer(ctx); err != nil {
			rejected.Explain(cancelled)
			return rejected, err
		}
	}
	sent, refusedList, err := b.send(ctx, mail, thread)
	if a.note(b, err) != nil {
		if kind, _ := faultOf(err); kind == faultSilent {
			return p.Delivery{Receipt: receipt}, err
		}
		rejected.Explain(saidOf(err))
		return rejected, err
	}
	receipt.UUID, receipt.OpenMessageID, receipt.OpenConversationID = sent.messageID, sent.id, sent.thread
	out := p.Delivery{State: p.DeliveryConfirmed, Receipt: receipt, MessageID: sent.id}
	if len(refusedList) > 0 {
		out.Explain(NotDelivered(refusedList))
	}
	return out, nil
}

func NotDelivered(addresses []string) owner.Said {
	return owner.Say("gmail.not_delivered", "Not delivered to {addresses}", "addresses", strings.Join(addresses, ", "))
}

func saidOf(err error) owner.Said {
	if s, ok := owner.Find(err); ok {
		return s
	}
	return unmade.With(err.Error())
}

// Sent is a copy of a mail found in the mailbox.
type Sent struct{ ID, Thread, MessageID string }

// FindSent settles a send whose answer was lost. known tells messages that
// belong to another send. absent proves that this one never happened.
func (a *Adapter) FindSent(ctx context.Context, r p.SendReceipt, known func(string) bool) (found *Sent, absent bool, err error) {
	var q sentQuery
	if json.Unmarshal([]byte(r.OpenTaskID), &q) != nil || q.To == "" {
		return nil, false, cli.Reject()
	}
	b, grant, err := a.current()
	if err != nil || grant.Email != r.Profile || a.HistoryLimited() {
		return nil, false, cli.Reject()
	}
	q.known = known
	list, absent, err := b.find(ctx, q)
	if a.note(b, err) != nil {
		return nil, false, err
	}
	for _, c := range list {
		if !known(c.id) {
			return &Sent{c.id, c.thread, c.messageID}, false, nil
		}
	}
	wait := absentAfter
	if q.File {
		wait += fileLimit
	}
	return nil, absent && b.clock(time.Now()).Sub(time.UnixMilli(q.Since)) > wait, nil
}

// NewMail makes the route of a mail that starts a conversation.
func (a *Adapter) NewMail(id string, to, cc []Person, subject string) (p.Source, error) {
	r := Route{Subject: cut(line(subject), 1000), To: to, Cc: cc}
	if r.Subject == "" {
		return p.Source{}, owner.Say("gmail.no_subject", "Enter a subject.")
	}
	mail := &outgoing{from: Person{Email: a.Email()}, Route: r, text: "-"}
	if err := mail.check(); err != nil {
		return p.Source{}, err
	}
	return p.Source{Type: "mail", ConversationID: newThread + id, Profile: a.Email(), Target: r.String()}, nil
}

// FollowUp is the route after the owner's own mail was sent: the same people,
// and an answer to that mail.
func FollowUp(target, messageID string) string {
	r, err := parseRoute(target)
	if err != nil || len(messageIDs(messageID)) != 1 {
		return target
	}
	if !replyPrefix.MatchString(r.Subject) {
		r.Subject = "Re: " + r.Subject
	}
	r.InReplyTo = messageID
	r.References = append(r.References, messageID)
	return r.String()
}

// Recipients shows a stored route.
func Recipients(target string) (subject string, to, cc []Person) {
	r, _ := parseRoute(target)
	return title(r.Subject), nonNil(r.To), nonNil(r.Cc)
}
