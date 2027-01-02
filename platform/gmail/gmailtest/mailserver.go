package gmailtest

import (
	"bufio"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type listener struct {
	net.Listener
	mu    sync.Mutex
	conns []net.Conn
}

func listen(config *tls.Config, serve func(net.Conn)) *listener {
	raw, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	l := &listener{Listener: tls.NewListener(raw, config)}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			l.mu.Lock()
			l.conns = append(l.conns, c)
			l.mu.Unlock()
			go func() { defer func() { _ = c.Close() }(); serve(c) }()
		}
	}()
	return l
}
func (l *listener) address() string { return l.Addr().String() }
func (l *listener) close() {
	_ = l.Close()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range l.conns {
		_ = c.Close()
	}
}

type mailbox struct{ name, flags, label string }

var mailboxes = []mailbox{
	{"INBOX", `\HasNoChildren`, "INBOX"}, {"[Gmail]", `\HasChildren \Noselect`, ""}, {"[Gmail]/All Mail", `\All \HasNoChildren`, "*"},
	{"[Gmail]/Drafts", `\Drafts \HasNoChildren`, "DRAFT"}, {"[Gmail]/Sent Mail", `\HasNoChildren \Sent`, "SENT"},
	{"[Gmail]/Spam", `\HasNoChildren \Junk`, "SPAM"}, {"[Gmail]/Trash", `\HasNoChildren \Trash`, "TRASH"},
}

func (b *Box) folder(label string) []*Mail {
	var out []*Mail
	for _, m := range b.mail {
		aside := m.has("SPAM") || m.has("TRASH")
		if label == "*" && !aside || label != "*" && m.has(label) && (!aside || label == "SPAM" || label == "TRASH") {
			out = append(out, m)
		}
	}
	return out
}

var words = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"|(\S+)`)

func split(s string) []string {
	var out []string
	for _, m := range words.FindAllStringSubmatch(s, -1) {
		if m[2] != "" {
			out = append(out, m[2])
		} else {
			out = append(out, strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(m[1]))
		}
	}
	return out
}

func (s *Server) serveIMAP(c net.Conn) {
	r := bufio.NewReader(c)
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(c, format+"\r\n", args...) }
	say("* OK Gimap ready for requests from 127.0.0.1")
	var b *Box
	var open []*Mail
	for {
		l, err := r.ReadString('\n')
		if err != nil {
			return
		}
		tag, line, _ := strings.Cut(strings.TrimRight(l, "\r\n"), " ")
		word, args, _ := strings.Cut(line, " ")
		if word == "UID" {
			next, rest, _ := strings.Cut(args, " ")
			word, args = "UID "+next, rest
		}
		s.mu.Lock()
		if word == "LOGIN" {
			s.Requests = append(s.Requests, "IMAP LOGIN")
		} else {
			s.Requests = append(s.Requests, "IMAP "+line)
		}
		switch {
		case word == "LOGOUT":
			say("* BYE LOGOUT Requested")
			s.mu.Unlock()
			return
		case word == "LOGIN":
			if v := split(args); len(v) == 2 && s.boxes[v[0]] != nil && s.boxes[v[0]].Password == v[1] && !s.boxes[v[0]].Revoked {
				b = s.boxes[v[0]]
				say("* CAPABILITY IMAP4rev1 UNSELECT IDLE NAMESPACE QUOTA ID XLIST CHILDREN X-GM-EXT-1 UIDPLUS")
				say(`%s OK %s authenticated (Success)`, tag, v[0])
			} else {
				say("%s NO [AUTHENTICATIONFAILED] Invalid credentials (Failure)", tag)
			}
		case b == nil:
			say("%s BAD Unknown command", tag)
		case b.ReadFault == "server":
			say("%s NO [UNAVAILABLE] Temporary System Error \"(Failure)", tag)
		case word == "CAPABILITY":
			say("* CAPABILITY IMAP4rev1 X-GM-EXT-1 LIST-STATUS")
			say("%s OK Thats all she wrote!", tag)
		case word == "LIST":
			for _, m := range mailboxes {
				if b.HideAll && m.label == "*" {
					continue
				}
				say(`* LIST (%s) "/" "%s"`, m.flags, m.name)
			}
			say("%s OK Success", tag)
		case word == "EXAMINE":
			i := slices.IndexFunc(mailboxes, func(m mailbox) bool { return m.name == split(args)[0] && m.label != "" })
			if i < 0 {
				say("%s NO [NONEXISTENT] Unknown Mailbox", tag)
				break
			}
			open = b.folder(mailboxes[i].label)
			say(`* FLAGS (\Answered \Flagged \Draft \Deleted \Seen $NotPhishing)`)
			say("* OK [UIDVALIDITY %d] UIDs valid.", b.Validity)
			say("* %d EXISTS", len(open))
			say("* OK [UIDNEXT %d] Predicted next UID.", b.uid+1)
			say("%s OK [READ-ONLY] selected. (Success)", tag)
		case word == "UID SEARCH":
			var uids []string
			for _, m := range open {
				if s.search(m, split(args), open) {
					uids = append(uids, fmt.Sprint(m.UID))
				}
			}
			say("* SEARCH %s", strings.Join(uids, " "))
			say("%s OK SEARCH completed (Success)", tag)
		case word == "UID FETCH":
			set, items, _ := strings.Cut(args, " ")
			// Gmail also tells of a flag that changed meanwhile.
			say(`* 1 FETCH (UID 999999 FLAGS (\Seen))`)
			for i, m := range open {
				if inSet(m.UID, set, 0) {
					m.fetch(c, i+1, items)
				}
			}
			say("%s OK Success", tag)
		default:
			s.problem("IMAP %s", line)
			say("%s BAD Could not parse command", tag)
		}
		s.mu.Unlock()
	}
}

func inSet(uid uint32, set string, newest uint32) bool {
	for _, p := range strings.Split(set, ",") {
		from, to, both := strings.Cut(p, ":")
		lo, _ := strconv.ParseUint(from, 10, 32)
		hi := lo
		if both {
			hi, _ = strconv.ParseUint(to, 10, 32)
		}
		if to == "*" {
			hi = uint64(newest)
		}
		if lo > hi {
			lo, hi = hi, lo
		}
		if uint64(uid) >= lo && uint64(uid) <= hi {
			return true
		}
	}
	return false
}

func (s *Server) search(m *Mail, terms []string, open []*Mail) bool {
	for i := 0; i < len(terms); i++ {
		arg := func() string { i++; return terms[min(i, len(terms)-1)] }
		ok := false
		switch terms[i] {
		case "UID":
			ok = inSet(m.UID, arg(), open[len(open)-1].UID)
		case "UNSEEN":
			ok = m.has("UNREAD")
		case "SINCE":
			day, err := time.Parse("2-Jan-2006", arg())
			ok = err == nil && !m.At.UTC().Before(day)
		case "X-GM-THRID":
			ok = arg() == strconv.FormatUint(m.Thread, 10)
		case "X-GM-MSGID":
			ok = arg() == strconv.FormatUint(m.ID, 10)
		case "HEADER":
			name := arg()
			ok = strings.Contains(m.root.header.Get(name), arg())
		default:
			s.problem("IMAP SEARCH %s", terms[i])
		}
		if !ok {
			return false
		}
	}
	return true
}

var itemPattern = regexp.MustCompile(`BODY\.PEEK\[([^\]]*)\](?:<(\d+)\.(\d+)>)?|[A-Z0-9-]+`)

func (m *Mail) fetch(w io.Writer, seq int, items string) {
	var out strings.Builder
	literal := func(name, v string) { fmt.Fprintf(&out, "%s {%d}\r\n%s", name, len(v), v) }
	for i, item := range itemPattern.FindAllStringSubmatch(items, -1) {
		if i > 0 {
			out.WriteString(" ")
		}
		switch {
		case item[0] == "UID":
			fmt.Fprintf(&out, "UID %d", m.UID)
		case item[0] == "FLAGS":
			flags := []string{}
			if !m.has("UNREAD") {
				flags = append(flags, `\Seen`)
			}
			if m.has("DRAFT") {
				flags = append(flags, `\Draft`)
			}
			fmt.Fprintf(&out, "FLAGS (%s)", strings.Join(flags, " "))
		case item[0] == "INTERNALDATE":
			fmt.Fprintf(&out, "INTERNALDATE %q", m.At.UTC().Format("_2-Jan-2006 15:04:05 +0000"))
		case item[0] == "X-GM-MSGID":
			fmt.Fprintf(&out, "X-GM-MSGID %d", m.ID)
		case item[0] == "X-GM-THRID":
			fmt.Fprintf(&out, "X-GM-THRID %d", m.Thread)
		case item[0] == "X-GM-LABELS":
			var labels []string
			for _, l := range m.Labels {
				if v := map[string]string{"INBOX": `"\\Inbox"`, "SENT": `"\\Sent"`, "DRAFT": `"\\Draft"`}[l]; v != "" {
					labels = append(labels, v)
				}
			}
			fmt.Fprintf(&out, "X-GM-LABELS (%s)", strings.Join(labels, " "))
		case item[0] == "BODYSTRUCTURE":
			out.WriteString("BODYSTRUCTURE " + m.root.structure())
		case strings.HasPrefix(item[1], "HEADER.FIELDS ("):
			var head strings.Builder
			for _, name := range strings.Fields(strings.Trim(item[1][len("HEADER.FIELDS "):], "()")) {
				for _, v := range m.root.header[textproto.CanonicalMIMEHeaderKey(name)] {
					// Long values come back folded.
					fmt.Fprintf(&head, "%s: %s\r\n", textproto.CanonicalMIMEHeaderKey(name), strings.ReplaceAll(v, "> <", ">\r\n <"))
				}
			}
			literal("BODY["+item[1]+"]", head.String()+"\r\n")
		case item[1] != "":
			var data string
			m.root.walk(func(n *node) {
				if n.section() == item[1] {
					data = string(n.raw)
				}
			})
			name := "BODY[" + item[1] + "]"
			if item[2] != "" {
				from, _ := strconv.Atoi(item[2])
				count, _ := strconv.Atoi(item[3])
				data = data[min(from, len(data)):min(from+count, len(data))]
				name += "<" + item[2] + ">"
			}
			literal(name, data)
		}
	}
	_, _ = fmt.Fprintf(w, "* %d FETCH (%s)\r\n", seq, out.String())
}

func (n *node) section() string {
	if n.id == "" {
		if len(n.parts) > 0 {
			return "TEXT"
		}
		return "1"
	}
	parts := strings.Split(n.id, ".")
	for i, p := range parts {
		x, _ := strconv.Atoi(p)
		parts[i] = strconv.Itoa(x + 1)
	}
	return strings.Join(parts, ".")
}

func (n *node) structure() string {
	list := func(m map[string]string) string {
		if len(m) == 0 {
			return "NIL"
		}
		var out []string
		for k, v := range m {
			if strings.ContainsFunc(v, func(r rune) bool { return r > '~' }) {
				k, v = k+"*", "UTF-8''"+escape(v)
			}
			out = append(out, fmt.Sprintf("%q %q", strings.ToUpper(k), v))
		}
		slices.Sort(out)
		return "(" + strings.Join(out, " ") + ")"
	}
	major, minor, _ := strings.Cut(strings.ToUpper(n.kind), "/")
	if len(n.parts) > 0 {
		out := "("
		for _, c := range n.parts {
			out += c.structure()
		}
		return out + fmt.Sprintf(" %q %s NIL NIL)", minor, list(n.params))
	}
	value := func(name string) string {
		if v := n.header.Get(name); v != "" {
			return strconv.Quote(v)
		}
		return "NIL"
	}
	encoding := strings.ToUpper(n.header.Get("Content-Transfer-Encoding"))
	if encoding == "" {
		encoding = "7BIT"
	}
	out := fmt.Sprintf("(%q %q %s %s NIL %q %d", major, minor, list(n.params), value("Content-Id"), encoding, len(n.raw))
	if major == "TEXT" {
		out += fmt.Sprintf(" %d", strings.Count(string(n.raw), "\n"))
	} else if n.kind == "message/rfc822" {
		out += ` ("" "a (lone) subject" NIL NIL NIL NIL NIL NIL NIL "<x@y>") ("TEXT" "PLAIN" NIL NIL NIL "7BIT" 2 1 NIL NIL NIL) 3`
	}
	disposition := "NIL"
	if n.dispose != "" {
		about := map[string]string{}
		if n.name != "" {
			about["filename"] = n.name
		}
		disposition = fmt.Sprintf("(%q %s)", strings.ToUpper(n.dispose), list(about))
	}
	return out + " NIL " + disposition + " NIL)"
}

func escape(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if c := s[i]; c > ' ' && c < 0x7f && c != '%' && c != '"' {
			out.WriteByte(c)
		} else {
			fmt.Fprintf(&out, "%%%02X", c)
		}
	}
	return out.String()
}

func (s *Server) serveSMTP(c net.Conn) {
	r := textproto.NewReader(bufio.NewReader(c))
	say := func(line string) { _, _ = fmt.Fprintf(c, "%s\r\n", line) }
	say("220 smtp.gmail.com ESMTP test - gsmtp")
	var b *Box
	var rcpt []string
	for {
		line, err := r.ReadLine()
		if err != nil {
			return
		}
		upper := strings.ToUpper(line)
		s.mu.Lock()
		if !strings.HasPrefix(upper, "AUTH") {
			s.Requests = append(s.Requests, "SMTP "+line)
		}
		switch {
		case strings.HasPrefix(upper, "EHLO"):
			say("250-smtp.gmail.com at your service")
			say("250-SIZE 35882577")
			say("250-8BITMIME")
			say("250 AUTH LOGIN PLAIN XOAUTH2")
		case strings.HasPrefix(upper, "AUTH PLAIN "):
			v, _ := base64.StdEncoding.DecodeString(line[len("AUTH PLAIN "):])
			f := strings.Split(string(v), "\x00")
			if len(f) == 3 && s.boxes[f[1]] != nil && s.boxes[f[1]].Password == f[2] && !s.boxes[f[1]].Revoked {
				b = s.boxes[f[1]]
				say("235 2.7.0 Accepted")
			} else {
				say("535-5.7.8 Username and Password not accepted.")
				say("535 5.7.8 BadCredentials")
			}
		case b == nil && !strings.HasPrefix(upper, "QUIT"):
			say("530 5.7.0 Authentication Required.")
		case strings.HasPrefix(upper, "MAIL FROM:"):
			rcpt = nil
			say("250 2.1.0 OK")
		case strings.HasPrefix(upper, "RCPT TO:"):
			to := strings.Trim(line[len("RCPT TO:"):], "<> ")
			if slices.Contains(b.RefuseRcpt, to) {
				say("550 5.1.1 No such user")
				break
			}
			rcpt = append(rcpt, to)
			say("250 2.1.5 OK")
		case upper == "DATA":
			if len(rcpt) == 0 {
				say("503 5.5.1 Need RCPT before DATA")
				break
			}
			say("354 Go ahead")
			s.mu.Unlock()
			data, err := r.ReadDotBytes()
			s.mu.Lock()
			if err != nil {
				s.mu.Unlock()
				return
			}
			b.Sends++
			if b.SendFault == "refuse" {
				say("552 5.7.0 This message was blocked")
				break
			}
			if b.SendFault == "limit" {
				say("421 4.7.0 Try again later")
				break
			}
			if b.SendFault == "drop" {
				s.mu.Unlock()
				return
			}
			raw := []byte(strings.ReplaceAll(string(data), "\n", "\r\n"))
			if strings.Contains(strings.ToLower(string(raw)), "\r\nbcc:") {
				s.problem("a Bcc header reached the server")
			}
			if b.NoSentCopy {
				_, err = b.store(raw, 0, []string{"TRASHED-BY-TEST"}, time.Now())
				b.mail = b.mail[:len(b.mail)-1]
			} else {
				_, err = s.accept(b, raw, 0, false)
			}
			if err != nil {
				s.problem("bad mail: %v", err)
				say("555 5.5.2 Syntax error")
				break
			}
			if b.SendFault == "lose" {
				s.mu.Unlock()
				return
			}
			time.Sleep(b.SlowAnswer)
			say("250 2.0.0 OK gsmtp")
		case strings.HasPrefix(upper, "QUIT"):
			say("221 2.0.0 closing connection")
			s.mu.Unlock()
			return
		default:
			s.problem("SMTP %s", line)
			say("502 5.5.1 Unrecognized command")
		}
		s.mu.Unlock()
	}
}
