package gmail

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/smtp"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alibaba/cc-stand/internal/owner"
	p "github.com/alibaba/cc-stand/platform"
)

const (
	sessionLimit = 75 * time.Second
	pollLimit    = 4 * time.Minute // The first one reads a month.
	smtpLimit    = 45 * time.Second
	answerLimit  = 5 * time.Minute // The end of a large mail may still be on its way.
	folderBatch  = 500
	sinceMargin  = 36 * time.Hour // The server's dates are whole days, in its own zone.
	sectionReach = bodyReach * 4 / 3
)

// imapBox reads over IMAP and sends over SMTP. Gmail's extensions give the same
// message and thread ids as its API, so an account can change its way of
// signing in and keep its conversations.
type imapBox struct {
	at    Endpoints
	grant credential
	own   func(string) bool

	// One connection for reading single mails. It stays for a moment, because
	// who opens a conversation reads several.
	readMu sync.Mutex
	kept   *imapConn
	idle   *time.Timer
}

const keepFor = 45 * time.Second

func (b *imapBox) read(ctx context.Context, work func(*imapConn) error) error {
	b.readMu.Lock()
	defer b.readMu.Unlock()
	if b.idle != nil {
		b.idle.Stop()
	}
	for {
		old := b.kept != nil
		if !old {
			c, err := openIMAP(context.WithoutCancel(ctx), b.at, b.grant.Email, b.grant.Password, 10*time.Minute)
			if err != nil {
				return err
			}
			b.kept = c
		}
		c := b.kept
		stop := context.AfterFunc(ctx, func() { _ = c.Close() })
		err := work(c)
		var f *failure
		// A connection opened earlier may not know of a mail that came since.
		stale := old && errors.Is(err, errGone)
		if stop() && !stale && (err == nil || errors.As(err, &f) && f.fault == faultRefused) {
			b.idle = time.AfterFunc(keepFor, func() {
				b.readMu.Lock()
				defer b.readMu.Unlock()
				if b.kept == c {
					b.kept = nil
					c.close()
				}
			})
			return err
		}
		c.close()
		b.kept = nil
		if !old || ctx.Err() != nil {
			return err
		}
	}
}

func (b *imapBox) session(ctx context.Context, limit time.Duration, work func(*imapConn) error) error {
	c, err := openIMAP(ctx, b.at, b.grant.Email, b.grant.Password, limit)
	if err != nil {
		return err
	}
	defer c.close()
	return work(c)
}

func number(hex string) string {
	n, err := strconv.ParseUint(hex, 16, 64)
	if err != nil {
		return ""
	}
	return strconv.FormatUint(n, 10)
}
func hexID(decimal string) string {
	n, err := strconv.ParseUint(decimal, 10, 64)
	if err != nil || n == 0 {
		return ""
	}
	return strconv.FormatUint(n, 16)
}

func params(t token) map[string]string {
	out := map[string]string{}
	for i := 0; i+1 < len(t.list); i += 2 {
		out[strings.ToLower(t.list[i].s)] = t.list[i+1].text()
	}
	return out
}

// structure turns a BODYSTRUCTURE into parts.
func structure(t token, id string, depth int) *part {
	n := &part{id: id}
	if t.kind != 'l' || len(t.list) == 0 || depth > 30 {
		n.kind = "application/octet-stream"
		return n
	}
	if t.list[0].kind == 'l' {
		i := 0
		for ; i < len(t.list) && t.list[i].kind == 'l'; i++ {
			child := strconv.Itoa(i)
			if depth > 0 {
				child = id + "." + child
			}
			n.parts = append(n.parts, structure(t.list[i], child, depth+1))
		}
		n.kind = "multipart/" + strings.ToLower(t.at(i).text())
		return n
	}
	n.kind = strings.ToLower(t.at(0).text() + "/" + t.at(1).text())
	about := params(t.at(2))
	n.charset, n.cid, n.encoding, n.flowed = about["charset"], t.at(3).text(), t.at(5).text(), strings.EqualFold(about["format"], "flowed")
	n.size, _ = strconv.ParseInt(t.at(6).text(), 10, 64)
	if strings.EqualFold(n.encoding, "base64") {
		n.size = n.size * 3 / 4 // As sent, with its line ends. Close enough to show.
	}
	i := 8
	if strings.HasPrefix(n.kind, "text/") {
		i = 9
	} else if n.kind == "message/rfc822" {
		i = 11
	}
	disposition := t.at(i)
	n.disposition = strings.ToLower(disposition.at(0).text())
	file := params(disposition.at(1))
	n.name = headerText(firstOf(extended(file, "filename"), extended(about, "name")))
	return n
}

// extended reads a parameter in its plain or RFC 2231 form.
func extended(values map[string]string, name string) string {
	if v := values[name]; v != "" {
		return v
	}
	joined := values[name+"*"]
	for i := 0; joined == "" || i > 0; i++ {
		v, ok := values[fmt.Sprintf("%s*%d*", name, i)]
		if !ok {
			if v, ok = values[fmt.Sprintf("%s*%d", name, i)]; !ok {
				break
			}
		}
		joined += v
	}
	if joined == "" {
		return ""
	}
	_, decoded := contentType("a/b; " + name + "*=" + joined)
	return firstOf(decoded[name], joined)
}

func section(id string) string {
	out := strings.Split(id, ".")
	for i, s := range out {
		n, _ := strconv.Atoi(s)
		out[i] = strconv.Itoa(n + 1)
	}
	return strings.Join(out, ".")
}

var overview = "UID FLAGS INTERNALDATE X-GM-MSGID X-GM-THRID X-GM-LABELS BODYSTRUCTURE BODY.PEEK[HEADER.FIELDS (" + strings.ToUpper(strings.Join(headerNames, " ")) + ")]"

// headerLines unfolds: a line that starts with a blank goes on with the last one.
func headerLines(raw string) headers {
	out := headers{}
	for _, l := range strings.Split(strings.NewReplacer("\r\n ", " ", "\r\n\t", " ").Replace(raw), "\r\n") {
		if name, value, ok := strings.Cut(l, ":"); ok {
			name = strings.ToLower(strings.TrimSpace(name))
			out[name] = append(out[name], strings.TrimSpace(value))
		}
	}
	return out
}

// heads reads everything about these messages but their text.
func (b *imapBox) heads(c *imapConn, f folder, uids []uint32) (map[uint32]*mail, error) {
	out := map[uint32]*mail{}
	err := c.fetch(uids, overview, func(uid uint32, item func(string) token) {
		m := &mail{id: hexID(item("X-GM-MSGID").s), thread: hexID(item("X-GM-THRID").s), head: headers{}}
		if m.id == "" || m.thread == "" {
			return
		}
		m.at, _ = time.Parse("_2-Jan-2006 15:04:05 -0700", strings.TrimSpace(item("INTERNALDATE").s))
		unread := true
		for _, t := range item("FLAGS").list {
			switch strings.ToLower(t.s) {
			case "\\seen":
				unread = false
			case "\\draft":
				m.labels = append(m.labels, "DRAFT")
			}
		}
		if unread {
			m.labels = append(m.labels, "UNREAD")
		}
		for _, t := range item("X-GM-LABELS").list {
			switch strings.ToLower(t.s) {
			case "\\sent", "\\inbox":
				m.labels = append(m.labels, strings.ToUpper(t.s[1:]))
			case "\\draft", "\\drafts":
				m.labels = append(m.labels, "DRAFT")
			}
		}
		switch f.use {
		case "Junk":
			m.labels = append(m.labels, "SPAM")
		case "Trash":
			m.labels = append(m.labels, "TRASH")
		case "Sent":
			m.labels = append(m.labels, "SENT")
		case "Inbox":
			m.labels = append(m.labels, "INBOX") // Gmail leaves out the label of the open folder.
		}
		m.head = headerLines(item("BODY[HEADER").text())
		m.body = structure(item("BODYSTRUCTURE"), "0", 0)
		out[uid] = m
	})
	return out, err
}

// texts reads the text parts, those with the same section in one go.
func (b *imapBox) texts(ctx context.Context, c *imapConn, heads map[uint32]*mail) error {
	wanted := map[string][]uint32{}
	for uid, m := range heads {
		m.body.walk(func(n *part) {
			if n == m.body.text("text/plain") || n == m.body.text("text/html") || n.kind == "message/delivery-status" {
				wanted[n.id] = append(wanted[n.id], uid)
			}
		})
	}
	for id, uids := range wanted {
		slices.Sort(uids)
		for chunk := range slices.Chunk(uids, 20) {
			err := c.fetch(chunk, fmt.Sprintf("UID BODY.PEEK[%s]<0.%d>", section(id), sectionReach), func(uid uint32, item func(string) token) {
				if n := heads[uid].body.find(id); n != nil {
					n.data, _ = decodeWords(n.encoding, strings.NewReader(item("BODY[").text()), bodyReach+4)
				}
			})
			if err != nil {
				return err
			}
		}
	}
	for _, m := range heads {
		m.read(ctx, b.own)
	}
	return ctx.Err()
}

func (b *imapBox) load(ctx context.Context, c *imapConn, f folder, uids []uint32) ([]*mail, error) {
	heads, err := b.heads(c, f, uids)
	if err != nil {
		return nil, err
	}
	for uid, m := range heads {
		if m.label("DRAFT") {
			delete(heads, uid)
		}
	}
	if err = b.texts(ctx, c, heads); err != nil {
		return nil, err
	}
	var out []*mail
	for _, m := range heads {
		out = append(out, m)
	}
	return out, nil
}

func byTime(a, b *mail) int {
	if n := a.at.Compare(b.at); n != 0 {
		return n
	}
	return strings.Compare(a.id, b.id)
}

// whole reads every message of a thread, wherever it is kept.
func (b *imapBox) whole(ctx context.Context, c *imapConn, folders []folder, id string) ([]*mail, error) {
	if number(id) == "" {
		return nil, &failure{fault: faultRefused, said: owner.Say("gmail.thread_gone", "Gmail does not know this conversation.")}
	}
	found := map[string]*mail{}
	for _, f := range folders {
		if _, err := c.examine(f.name); err != nil {
			return nil, err
		}
		uids, err := c.search("X-GM-THRID " + number(id))
		if err != nil {
			return nil, err
		}
		if len(uids) > folderBatch {
			uids = uids[len(uids)-folderBatch:]
		}
		list, err := b.load(ctx, c, f, uids)
		if err != nil {
			return nil, err
		}
		for _, m := range list {
			if found[m.id] == nil {
				found[m.id] = m
			}
		}
	}
	out := []*mail{}
	for _, m := range found {
		out = append(out, m)
	}
	slices.SortFunc(out, byTime)
	return out, nil
}

func (b *imapBox) thread(ctx context.Context, id string) (out []*mail, err error) {
	err = b.session(ctx, sessionLimit, func(c *imapConn) error {
		folders, err := c.folders()
		if err == nil {
			out, err = b.whole(ctx, c, foldersToRead(folders), id)
		}
		return err
	})
	return
}

func since(t time.Time) string { return "SINCE " + t.UTC().Format("2-Jan-2006") }

func (b *imapBox) poll(ctx context.Context, from state, seen func(string) bool, now time.Time) (batch, error) {
	out := batch{threads: map[string][]*mail{}, unread: map[string]int{}, next: state{Watermark: now.UnixMilli(), Folders: map[string]cursor{}}}
	first := from.Watermark == 0
	err := b.session(ctx, pollLimit, func(c *imapConn) error {
		all, err := c.folders()
		if err != nil {
			return err
		}
		folders := foldersToRead(all)
		if !slices.ContainsFunc(folders, func(f folder) bool { return f.use == "All" || f.use == "Inbox" }) {
			return &failure{fault: faultSilent, said: noFolder.With("no inbox")}
		}
		if i := slices.IndexFunc(all, func(f folder) bool { return f.use == "Inbox" }); i >= 0 {
			if _, err = c.examine(all[i].name); err != nil {
				return err
			}
			uids, err := c.search("UNSEEN " + since(now.Add(-historySpan)))
			if err != nil {
				return err
			}
			err = c.fetch(uids[max(0, len(uids)-2000):], "UID X-GM-THRID", func(_ uint32, item func(string) token) {
				if id := hexID(item("X-GM-THRID").s); id != "" {
					out.unread[id]++
				}
			})
			if err != nil {
				return err
			}
		}
		fresh := map[string]*mail{}
		for _, f := range folders {
			aside := f.use == "Junk" || f.use == "Trash"
			at, err := c.examine(f.name)
			if err != nil {
				return err
			}
			out.next.Folders[f.name] = at
			old, known := from.Folders[f.name]
			var uids []uint32
			switch {
			case first && aside:
				continue // What the owner threw away before has no place here.
			case first:
				uids, err = c.search(since(now.Add(-historySpan)))
				uids = uids[max(0, len(uids)-3*folderBatch):]
			case known && old.Validity == at.Validity:
				if at.UID <= old.UID {
					continue
				}
				uids, err = c.search(fmt.Sprintf("UID %d:*", old.UID+1))
				// "N:*" names the newest message even when it is older than N.
				uids = slices.DeleteFunc(uids, func(uid uint32) bool { return uid <= old.UID })
			default:
				// A folder that is new or was built again. Its numbers mean
				// something else now, so it is read by date.
				uids, err = c.search(since(from.since(now).Add(-sinceMargin)))
			}
			if err != nil {
				return err
			}
			if !first && len(uids) > folderBatch {
				uids = uids[:folderBatch]
				out.next.Folders[f.name] = cursor{at.Validity, uids[len(uids)-1]}
			}
			heads, err := b.heads(c, f, uids)
			if err != nil {
				return err
			}
			for uid, m := range heads {
				if m.label("DRAFT") || seen(m.id) || aside && len(messageIDs(m.head.get("References")+m.head.get("In-Reply-To"))) == 0 {
					delete(heads, uid)
				}
			}
			if first {
				newest := map[string]time.Time{}
				for _, m := range heads {
					if m.at.After(newest[m.thread]) {
						newest[m.thread] = m.at
					}
				}
				var ids []string
				for id := range newest {
					ids = append(ids, id)
				}
				slices.SortFunc(ids, func(x, y string) int { return newest[y].Compare(newest[x]) })
				keep := ids[:min(len(ids), firstMax)]
				for uid, m := range heads {
					if !slices.Contains(keep, m.thread) {
						delete(heads, uid)
					}
				}
			}
			if err = b.texts(ctx, c, heads); err != nil {
				return err
			}
			for _, m := range heads {
				if fresh[m.id] == nil {
					fresh[m.id] = m
				}
			}
		}
		for _, m := range fresh {
			out.threads[m.thread] = append(out.threads[m.thread], m)
		}
		// A thread that goes on is read whole, so that a conversation which
		// began long ago is not shown as one that begins now.
		if len(out.threads) <= 20 || !first && len(out.threads) <= 60 {
			for id, list := range out.threads {
				if !slices.ContainsFunc(list, func(m *mail) bool { return len(m.references) > 0 || m.label("SPAM") || m.label("TRASH") }) {
					continue
				}
				if out.threads[id], err = b.whole(ctx, c, folders, id); err != nil {
					return err
				}
			}
		}
		for _, list := range out.threads {
			slices.SortFunc(list, byTime)
		}
		return nil
	})
	return out, err
}

// clock: a send over SMTP is looked up by its id and not by its time.
func (b *imapBox) clock(now time.Time) time.Time { return now }

func (b *imapBox) check(ctx context.Context) error {
	if err := b.session(ctx, sessionLimit, func(c *imapConn) error { _, err := c.folders(); return err }); err != nil {
		return err
	}
	_, err := b.smtp(ctx, smtpLimit, nil)
	return err
}

// locate opens the folder that holds a message.
func (b *imapBox) locate(c *imapConn, message string) (uid uint32, found bool, err error) {
	if number(message) == "" {
		return 0, false, nil
	}
	if c.known == nil {
		all, err := c.folders()
		if err != nil {
			return 0, false, err
		}
		c.known = foldersToRead(all)
	}
	for _, f := range c.known {
		if c.at != f.name {
			c.at = ""
			if _, err = c.examine(f.name); err != nil {
				return 0, false, err
			}
			c.at = f.name
		}
		uids, err := c.search("X-GM-MSGID " + number(message))
		if err != nil || len(uids) > 0 {
			return append(uids, 0)[0], err == nil, err
		}
	}
	return 0, false, nil
}

func (b *imapBox) body(ctx context.Context, message string) (out *mail, err error) {
	err = b.read(ctx, func(c *imapConn) error {
		uid, found, err := b.locate(c, message)
		if err != nil {
			return err
		}
		if !found {
			return errGone
		}
		err = c.fetch([]uint32{uid}, "UID BODYSTRUCTURE BODY.PEEK[HEADER.FIELDS (FROM AUTHENTICATION-RESULTS)]", func(_ uint32, item func(string) token) {
			out = &mail{id: message, head: headerLines(item("BODY[HEADER").text()), body: structure(item("BODYSTRUCTURE"), "0", 0)}
		})
		if err != nil {
			return err
		}
		if out == nil {
			return errGone
		}
		for _, kind := range []string{"text/plain", "text/html"} {
			if n := out.body.text(kind); n != nil {
				if n.data, err = decodeWords(n.encoding, &sectionReader{c: c, uid: uid, section: section(n.id)}, htmlReach+4); err != nil {
					return err
				}
			}
		}
		return nil
	})
	return out, err
}

func (b *imapBox) attachment(ctx context.Context, message, id string, w io.Writer) error {
	return b.session(ctx, 10*time.Minute, func(c *imapConn) error { return b.copyPart(c, message, id, w) })
}

func (b *imapBox) picture(ctx context.Context, message, id string, w io.Writer) error {
	return b.read(ctx, func(c *imapConn) error { return b.copyPart(c, message, id, w) })
}

func (b *imapBox) copyPart(c *imapConn, message, id string, w io.Writer) error {
	missing := &failure{fault: faultRefused, said: noFile}
	uid, found, err := b.locate(c, message)
	if err != nil {
		return err
	}
	if !found {
		return missing
	}
	var n *part
	err = c.fetch([]uint32{uid}, "UID BODYSTRUCTURE", func(_ uint32, item func(string) token) {
		n = structure(item("BODYSTRUCTURE"), "0", 0).find(id)
	})
	if err != nil {
		return err
	}
	if n == nil {
		return missing
	}
	_, err = io.Copy(w, decoder(n.encoding, &sectionReader{c: c, uid: uid, section: section(id)}))
	return err
}

// sectionReader streams one part, a megabyte at a time.
type sectionReader struct {
	c       *imapConn
	uid     uint32
	section string
	off     int
	buf     string
	done    bool
}

func (r *sectionReader) Read(b []byte) (int, error) {
	const step = 1 << 20
	if r.buf == "" && !r.done {
		err := r.c.fetch([]uint32{r.uid}, fmt.Sprintf("UID BODY.PEEK[%s]<%d.%d>", r.section, r.off, step), func(_ uint32, item func(string) token) {
			r.buf = item("BODY[").text()
		})
		if err != nil {
			return 0, err
		}
		r.off += len(r.buf)
		r.done = len(r.buf) < step
	}
	if r.buf == "" {
		return 0, io.EOF
	}
	n := copy(b, r.buf)
	r.buf = r.buf[n:]
	return n, nil
}

// smtp signs in and hands over one mail, or only signs in when o is nil. Where
// a failure happened says what it means: before the mail was handed over
// nothing was sent, and an answer of the server is its decision. No answer
// after that leaves the outcome open.
func (b *imapBox) smtp(ctx context.Context, limit time.Duration, o *outgoing) (refusedList []string, err error) {
	conn, err := dial(ctx, b.at, b.at.SMTP)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(limit))
	hangUp := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer func() { hangUp() }()
	host, _, _ := strings.Cut(b.at.SMTP, ":")
	offline := func(err error) error {
		var answer *textproto.Error
		if errors.As(err, &answer) {
			return &failure{fault: faultRefused, code: answer.Code, said: owner.Say("gmail.not_taken", "Gmail did not take the mail. Nothing was sent.").With(answer.Msg)}
		}
		return &failure{fault: faultOffline, said: unsent}
	}
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return nil, offline(err)
	}
	if err = c.Hello("localhost"); err != nil {
		return nil, offline(err)
	}
	if err = c.Auth(smtp.PlainAuth("", b.grant.Email, b.grant.Password, host)); err != nil {
		var answer *textproto.Error
		if errors.As(err, &answer) && (answer.Code == 530 || answer.Code == 534 || answer.Code == 535) {
			return nil, &failure{fault: faultLogin, code: answer.Code, said: passwordRefused.With(answer.Msg)}
		}
		return nil, offline(err)
	}
	if o == nil {
		_ = c.Quit()
		return nil, nil
	}
	if err = c.Mail(b.grant.Email); err != nil {
		return nil, offline(err)
	}
	var last error
	for _, to := range o.recipients() {
		if err := c.Rcpt(to); err != nil {
			var answer *textproto.Error
			if !errors.As(err, &answer) {
				return nil, offline(err)
			}
			refusedList, last = append(refusedList, to), err
		}
	}
	if len(refusedList) == len(o.recipients()) {
		return nil, offline(last)
	}
	w, err := c.Data()
	if err != nil {
		return nil, offline(err)
	}
	// Until the final dot the server holds a mail it was not told to send.
	if err = o.write(&sending{Writer: w, ctx: o.report}); err != nil {
		return nil, offline(err)
	}
	if ctx, err = p.CommitTransfer(ctx); err != nil {
		return nil, &failure{fault: faultRefused, said: cancelled}
	}
	// The answer decides whether the mail is out. It gets time of its own,
	// however long the upload took.
	hangUp()
	hangUp = context.AfterFunc(ctx, func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(answerLimit))
	if err = w.Close(); err != nil {
		var answer *textproto.Error
		if errors.As(err, &answer) {
			return nil, offline(err)
		}
		return nil, &failure{fault: faultSilent, said: unconfirmed}
	}
	_ = c.Quit()
	return refusedList, nil
}

type sending struct {
	io.Writer
	ctx  context.Context
	sent int64
}

func (s *sending) Write(b []byte) (int, error) {
	n, err := s.Writer.Write(b)
	s.sent += int64(n)
	p.ReportTransfer(s.ctx, s.sent*3/4)
	return n, err
}

func (b *imapBox) send(ctx context.Context, o *outgoing, thread string) (copyOf, []string, error) {
	limit := smtpLimit
	if o.file != "" {
		limit = fileLimit
	}
	refusedList, err := b.smtp(ctx, limit, o)
	if err != nil {
		return copyOf{}, nil, err
	}
	sent := copyOf{thread: thread, messageID: o.messageID}
	if thread == "" {
		// Gmail files its own copy within moments. Finding it now gives the
		// new conversation its id. Otherwise the next poll does.
		for range 3 {
			found, _, err := b.find(ctx, sentQuery{MessageID: o.messageID, known: func(string) bool { return false }})
			if len(found) > 0 {
				return found[0], refusedList, nil
			}
			if err != nil {
				break
			}
			select {
			case <-ctx.Done():
			case <-time.After(b.at.settle()):
			}
		}
	}
	return sent, refusedList, nil
}

// find searches by the id the mail was built with, which SMTP keeps. Only the copy
// in Sent counts, because whoever got a mail can write its id into another. That it
// is not there is no proof: a server can take a mail and file the copy later.
func (b *imapBox) find(ctx context.Context, q sentQuery) (out []copyOf, absent bool, err error) {
	if len(messageIDs(q.MessageID)) != 1 {
		return nil, false, nil
	}
	err = b.session(ctx, sessionLimit, func(c *imapConn) error {
		folders, err := c.folders()
		if err != nil {
			return err
		}
		for _, f := range foldersToRead(folders) {
			if _, err = c.examine(f.name); err != nil {
				return err
			}
			uids, err := c.search("HEADER Message-ID " + quote(q.MessageID))
			if err != nil {
				return err
			}
			err = c.fetch(uids[:min(len(uids), 20)], "UID X-GM-MSGID X-GM-THRID X-GM-LABELS", func(_ uint32, item func(string) token) {
				sent := f.use == "Sent" || slices.ContainsFunc(item("X-GM-LABELS").list, func(t token) bool { return strings.EqualFold(t.s, "\\sent") })
				if id, thread := hexID(item("X-GM-MSGID").s), hexID(item("X-GM-THRID").s); sent && len(out) == 0 && id != "" && thread != "" {
					out = append(out, copyOf{id, thread, q.MessageID})
				}
			})
			if err != nil || len(out) > 0 {
				return err
			}
		}
		return nil
	})
	return
}
