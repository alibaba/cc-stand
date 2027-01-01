package gmail

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/quotedprintable"
	"regexp"
	"slices"
	"strings"
	"time"

	p "github.com/alibaba/cc-stand/platform"
	"github.com/google/uuid"
)

// part is one MIME part. Its id counts children from 0 ("0", "1.0"), as
// Gmail's API does, with "0" for a message of a single part.
type part struct {
	id, kind, name, disposition, cid string
	charset, encoding                string
	flowed                           bool // Lines that end in a blank go on (RFC 3676).
	size                             int64
	data                             []byte // Decoded, when it came with the message.
	attachment                       string // The API's short-lived handle for a larger one.
	parts                            []*part
}

func (n *part) walk(visit func(*part)) {
	visit(n)
	if n.kind != "message/rfc822" {
		for _, c := range n.parts {
			c.walk(visit)
		}
	}
}
func (n *part) find(id string) *part {
	var hit *part
	n.walk(func(c *part) {
		if c.id == id && len(c.parts) == 0 {
			hit = c
		}
	})
	return hit
}
func (n *part) isFile() bool {
	return len(n.parts) == 0 && !strings.HasPrefix(n.kind, "multipart/") && (n.name != "" || n.disposition == "attachment" || !strings.HasPrefix(n.kind, "text/"))
}

// text finds the first part of this kind that is the message itself.
func (n *part) text(kind string) *part {
	var hit *part
	n.walk(func(c *part) {
		if hit == nil && c.kind == kind && c.name == "" && c.disposition != "attachment" && len(c.parts) == 0 {
			hit = c
		}
	})
	return hit
}
func (n *part) string() string {
	if n == nil {
		return ""
	}
	return n.upTo(bodyReach)
}
func (n *part) upTo(reach int) string {
	s := decodeUpTo(n.data, n.charset, reach)
	if n.flowed {
		s = unflow(s)
	}
	return s
}

type headers map[string][]string

func (h headers) get(name string) string {
	if v := h[strings.ToLower(name)]; len(v) > 0 {
		return cut(v[0], headerReach)
	}
	return ""
}
func (h headers) has(name string) bool { return len(h[strings.ToLower(name)]) > 0 }

// These are all that is read of a header, over either connection.
var headerNames = []string{"From", "Reply-To", "To", "Cc", "Subject", "Date", "Message-ID", "In-Reply-To", "References",
	"List-Unsubscribe", "List-Id", "List-Post", "Precedence", "Auto-Submitted", "X-Auto-Response-Suppress", "X-Failed-Recipients", "Content-Type"}

type mail struct {
	id, thread             string
	at                     time.Time
	labels                 []string // Gmail's names: SENT, INBOX, UNREAD, SPAM, TRASH, DRAFT, CATEGORY_*.
	head                   headers
	body                   *part
	from                   Person
	replyTo, to, cc        []Person
	subject                string
	messageID              string
	references             []string
	text, quoted           string
	truncated, bulk, robot bool
	self                   bool // Sent from this mailbox.
	claimed                bool // Names an address of the owner without that proof.
	failed                 []string
	files                  []p.Attachment
}

func (m *mail) label(name string) bool { return slices.Contains(m.labels, name) }

var (
	noReply       = regexp.MustCompile(`^(?:.*[._+-])?(?:no|do-?not|donot)[._-]?reply(?:[._+-].*)?$|^(?:mailer-daemon|postmaster|bounces?|notifications?|notify|alerts?|newsletters?|updates|digest)(?:[+-].*)?$`)
	bounceFrom    = regexp.MustCompile(`(?i)\b(?:mailer-daemon|postmaster)\b`)
	bounceSubject = regexp.MustCompile(`(?i)^(?:delivery status notification|undeliverable|undelivered mail|mail delivery (?:failed|failure|subsystem)|returned mail|delivery failure)`)
	failedField   = regexp.MustCompile(`(?im)^(?:final|original)-recipient\s*:\s*(?:[a-z0-9-]{1,40}\s*;\s*)?<?([^\s<>;]{1,64}@[^\s<>;]{1,255})>?`)
	replyPrefix   = regexp.MustCompile(`(?i)^(?:(?:re|aw|sv|antw|回复|回覆|答复)\s*(?:\[\d+\])?\s*[:：]\s*)+`)
)

// title is a thread's name: its subject without the marks replies add.
func title(subject string) string {
	return firstOf(strings.TrimSpace(replyPrefix.ReplaceAllString(subject, "")), "(no subject)")
}

func firstOf(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// read fills in everything the hub sees from the headers and parts. own holds
// the account's addresses. Rubbish makes an odd message, never an error. When
// ctx has ended, the text may be missing.
func (m *mail) read(ctx context.Context, own func(string) bool) {
	h := m.head
	if list := people(h.get("From")); len(list) > 0 {
		m.from = list[0]
	}
	m.replyTo, m.to, m.cc = people(h.get("Reply-To")), people(h.get("To")), people(h.get("Cc"))
	m.subject = cut(headerText(h.get("Subject")), 1000)
	if ids := messageIDs(h.get("Message-ID")); len(ids) > 0 {
		m.messageID = ids[0]
	}
	m.references = messageIDs(h.get("References"))
	if len(m.references) == 0 {
		m.references = messageIDs(h.get("In-Reply-To"))
	}
	if m.at.Unix() <= 0 {
		if at, err := parseDate(h.get("Date")); err == nil {
			m.at = at
		}
	}
	// Anyone can write any address into From, and a shared alias has several
	// writers. Gmail puts what this mailbox sent into Sent, whichever program or
	// address it was sent with. Our own Message-ID proves nothing: whoever got a
	// mail knows it.
	m.self = m.label("SENT")
	m.claimed = !m.self && own(m.from.Email)

	local, _, _ := strings.Cut(m.from.Email, "@")
	m.robot = noReply.MatchString(local)
	list := h.has("List-Id") || h.has("List-Post")
	precedence := strings.ToLower(strings.TrimSpace(h.get("Precedence")))
	automatic := strings.ToLower(strings.TrimSpace(h.get("Auto-Submitted")))
	m.bulk = m.robot || list || h.has("List-Unsubscribe") ||
		precedence == "bulk" || precedence == "list" || precedence == "junk" ||
		automatic != "" && automatic != "no" ||
		m.label("CATEGORY_PROMOTIONS") || m.label("CATEGORY_SOCIAL") || m.label("CATEGORY_FORUMS") || m.label("SPAM") || m.label("TRASH")
	if h.has("List-Unsubscribe") && !h.has("List-Post") {
		m.robot = true // A newsletter. On a discussion list the writer is a person.
	}
	if m.self {
		m.bulk, m.robot = false, false
	}

	if m.body == nil {
		m.body = &part{}
	}
	plainPart, htmlPart := m.body.text("text/plain"), m.body.text("text/html")
	m.text, m.quoted, m.truncated = bodyText(ctx, plainPart.string(), htmlPart.string())
	total := 0
	m.body.walk(func(c *part) {
		if !c.isFile() || c.kind == "message/delivery-status" {
			return
		}
		kind := "file"
		if strings.HasPrefix(c.kind, "image/") {
			kind = "image"
		} else if strings.HasPrefix(c.kind, "video/") {
			kind = "video"
		}
		// A signature's logo is no attachment.
		if kind == "image" && c.cid != "" && c.disposition != "attachment" && c.size < 16<<10 {
			return
		}
		if total++; total > 100 {
			return
		}
		name := cut(line(strings.Map(func(r rune) rune {
			if r == '/' || r == '\\' || r == ':' {
				return '_'
			}
			return r
		}, c.name)), 200)
		if name == "" {
			name = map[string]string{"message/rfc822": "message.eml", "text/calendar": "invite.ics"}[c.kind]
		}
		m.files = append(m.files, p.Attachment{Kind: kind, FileName: name, MimeType: c.kind, Size: c.size, ResourceID: c.id})
	})
	if m.text == "" && len(m.files) == 0 {
		m.text = "(This message has no text.)"
	}
	m.failure()
}

func parseDate(s string) (time.Time, error) {
	if i := strings.IndexByte(s, '('); i > 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	for _, layout := range []string{"Mon, 2 Jan 2006 15:04:05 -0700", "2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04:05 MST", "Mon, 2 Jan 2006 15:04 -0700"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("no date")
}

// failure reads a delivery failure notice (RFC 3464, and the looser ones mail
// servers also send): the addresses the owner's mail did not reach.
func (m *mail) failure() {
	report := strings.Contains(strings.ToLower(m.head.get("Content-Type")), "multipart/report")
	bounce := report || bounceFrom.MatchString(m.from.Email) || bounceSubject.MatchString(m.subject)
	if m.self || !bounce {
		return
	}
	m.bulk, m.robot = true, true
	all := strings.Join(m.head["x-failed-recipients"], ",")
	status := ""
	m.body.walk(func(c *part) {
		if c.kind == "message/delivery-status" || c.kind == "text/plain" && status == "" {
			status += c.string() + "\n"
		}
	})
	if strings.Contains(strings.ToLower(m.subject), "delay") || strings.Contains(strings.ToLower(status), "action: delayed") {
		return // Still being tried.
	}
	for _, w := range strings.FieldsFunc(cut(all, headerReach), func(r rune) bool { return r == ',' || r == ';' || r <= ' ' }) {
		m.failed = append(m.failed, strings.ToLower(strings.Trim(w, "<>")))
	}
	// A folded field continues on the next line after a blank.
	status = strings.ReplaceAll(strings.ReplaceAll(status, "\n ", " "), "\n\t", " ")
	for _, hit := range failedField.FindAllStringSubmatch(status, 50) {
		m.failed = append(m.failed, strings.ToLower(hit[1]))
	}
	slices.Sort(m.failed)
	m.failed = slices.DeleteFunc(slices.Compact(m.failed), func(a string) bool { return !validAddress(a) })
	if len(m.failed) > 20 {
		m.failed = m.failed[:20]
	}
}

// Route says whom a reply goes to and how it stays in its thread. It is stored
// with the conversation, shown to the owner, and compared again before a send,
// so a mail never goes to people the owner did not see.
type Route struct {
	Subject    string   `json:"subject"`
	To         []Person `json:"to"`
	Cc         []Person `json:"cc,omitempty"`
	InReplyTo  string   `json:"inReplyTo,omitempty"`
	References []string `json:"references,omitempty"`
}

func (r Route) String() string { b, _ := json.Marshal(r); return string(b) }
func parseRoute(s string) (Route, error) {
	var r Route
	err := json.Unmarshal([]byte(s), &r)
	if err == nil && len(r.To) == 0 {
		err = fmt.Errorf("no recipient")
	}
	return r, err
}

// reply answers everyone on a message, or its writer alone. A reply to the
// owner's own mail goes to the people that one went to.
func (m *mail) reply(own func(string) bool, everyone bool) Route {
	r := Route{Subject: m.subject, InReplyTo: m.messageID}
	if !replyPrefix.MatchString(r.Subject) {
		r.Subject = "Re: " + r.Subject
	}
	r.References = append(slices.Clone(m.references), r.InReplyTo)
	r.References = slices.DeleteFunc(r.References, func(id string) bool { return id == "" })
	// The first message and the latest ones place a mail. Long threads do not need the rest.
	if n := len(r.References); n > 20 {
		r.References = append(r.References[:1:1], r.References[n-19:]...)
	}
	seen := map[string]bool{}
	add := func(list *[]Person, from ...Person) {
		for _, who := range from {
			if who.Email != "" && !own(who.Email) && !seen[who.Email] {
				seen[who.Email] = true
				*list = append(*list, who)
			}
		}
	}
	sender := m.replyTo
	if len(sender) == 0 {
		sender = []Person{m.from}
	}
	if m.self {
		everyone, sender = true, nil
	}
	if m.claimed { // Somebody else at an address of the owner gets the answer too.
		for _, who := range sender {
			seen[who.Email] = who.Email != ""
		}
		r.To, sender = slices.Clone(sender), nil
	}
	add(&r.To, sender...)
	if everyone {
		add(&r.To, m.to...)
		add(&r.Cc, m.cc...)
	}
	if len(r.To) == 0 {
		r.To, r.Cc = r.Cc, nil
	}
	if len(r.To) == 0 { // Mail to oneself.
		r.To = []Person{m.from}
	}
	return r
}

// message is what the hub stores. Everything about mail that other channels do
// not have travels in Raw and is read by the mail reader alone.
func (m *mail) message(profile string, own func(string) bool) p.Message {
	envelope := map[string]any{"subject": m.subject, "from": m.from, "to": nonNil(m.to), "cc": nonNil(m.cc)}
	if len(m.replyTo) > 0 && m.replyTo[0].Email != m.from.Email && !m.self {
		envelope["replyTo"] = m.replyTo
	}
	if m.quoted != "" {
		envelope["quoted"] = m.quoted
	}
	if m.bulk {
		envelope["bulk"] = true
	}
	if m.claimed {
		envelope["unverified"] = true
	}
	if m.truncated {
		envelope["truncated"] = true
	}
	out := p.Message{Platform: "gmail", Profile: profile, ID: m.id, OpenMessageID: m.id, ConversationID: m.thread,
		Sender: firstOf(m.from.Name, m.from.Email), SenderOpenID: m.from.Email, IsSelf: m.self, IsBot: m.robot,
		Content: m.text, Attachments: m.files, CreateTimeUnixMilli: m.at.UnixMilli(),
		Raw: map[string]any{"mail": envelope, "bulk": m.bulk, "route": m.reply(own, true).String(), "sender": m.reply(own, false).String(),
			"inbox": m.label("INBOX"), "toMe": slices.ContainsFunc(m.to, func(who Person) bool { return own(who.Email) }), "failed": m.failed, "messageId": m.messageID}}
	if m.claimed {
		out.Sender, out.SenderKind = m.from.Email, p.SenderUnverified
	}
	if m.self {
		local, _, _ := strings.Cut(strings.Trim(m.messageID, "<>"), "@")
		if uuid.Validate(local) == nil {
			out.ClientMessageID = local
		}
	}
	return out
}

func nonNil(list []Person) []Person {
	if list == nil {
		return []Person{}
	}
	return list
}

// decoder undoes a part's transfer encoding.
func decoder(encoding string, r io.Reader) io.Reader {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, &base64Only{r})
	case "quoted-printable":
		return quotedprintable.NewReader(r)
	}
	return r
}

// decodeWords undoes the encoding of a text. One that ends without its padding, or has
// the footer of a mailing list below it, is read as far as it goes.
func decodeWords(encoding string, r io.Reader, reach int64) ([]byte, error) {
	if !strings.EqualFold(strings.TrimSpace(encoding), "base64") {
		return io.ReadAll(io.LimitReader(decoder(encoding, r), reach))
	}
	b, err := io.ReadAll(io.LimitReader(&base64Only{r}, reach/3*4))
	if err != nil {
		return nil, err
	}
	b, _, _ = bytes.Cut(b, []byte("="))
	if len(b)%4 == 1 {
		b = b[:len(b)-1]
	}
	out := make([]byte, base64.RawStdEncoding.DecodedLen(len(b)))
	n, _ := base64.RawStdEncoding.Decode(out, b)
	return out[:n], nil
}

// base64Only drops the characters some servers put between the lines.
type base64Only struct{ io.Reader }

func (b *base64Only) Read(buf []byte) (int, error) {
	for {
		n, err := b.Reader.Read(buf)
		keep := 0
		for _, c := range buf[:n] {
			if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/' || c == '=' {
				buf[keep] = c
				keep++
			}
		}
		if keep > 0 || err != nil || len(buf) == 0 {
			return keep, err
		}
	}
}

func contentType(value string) (kind string, params map[string]string) {
	kind, params, err := mime.ParseMediaType(cut(value, 2000))
	if kind == "" || err != nil && kind == "" {
		kind = strings.ToLower(strings.TrimSpace(strings.SplitN(value, ";", 2)[0]))
	}
	if params == nil {
		params = map[string]string{}
	}
	return kind, params
}
