// Package gmailtest is a Gmail of its own on loopback for tests: the REST API,
// Google's token endpoint, IMAP and SMTP over one set of mailboxes. It accepts
// only what the real services take and records what the client asked for.
package gmailtest

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/http"
	"net/http/httptest"
	netmail "net/mail"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alibaba/cc-stand/platform/gmail"
)

const (
	ClientID     = "123456781234-test.apps.googleusercontent.com"
	ClientSecret = "made-up-client-secret-12345678"
)

type Server struct {
	mu     sync.Mutex
	boxes  map[string]*Box
	next   uint64
	http   *httptest.Server
	imap   *listener
	smtp   *listener
	codes  map[string]code
	expiry int

	Behind   time.Duration // How far this server's clock is behind the computer's.
	Requests []string      // "GET /gmail/…?…", "IMAP UID SEARCH …", "SMTP RCPT …", never a credential.
	Problems []string      // What the real service would not take.
}

type code struct{ email, challenge, redirect string }

// Box is one mailbox. Its fields are changed through With.
type Box struct {
	s        *Server
	Email    string
	Name     string
	Aliases  []string
	Password string // App password.
	Refresh  string
	access   string
	mail     []*Mail
	uid      uint32
	Validity uint32

	Scope      string // Granted at the next sign-in. Empty: everything asked for.
	Revoked    bool
	SendFault  string // "refuse", "limit", "lose" (sent, no answer), "drop" (not sent, no answer), "server" (HTTP 500, not sent)
	ReadFault  string // "limit", "server", "disabled"
	BadThread  string // The API fails for this thread alone.
	RefuseRcpt []string
	HideAll    bool // "Show in IMAP" is off for All Mail.
	NoSentCopy bool
	SlowAnswer time.Duration // Between taking a mail over SMTP and saying so.
	Sends      int
}

// Mail is one stored message. Raw is as received.
type Mail struct {
	ID, Thread uint64
	UID        uint32
	Raw        []byte
	Labels     []string
	At         time.Time
	root       *node
}

func (m *Mail) Hex() string         { return strconv.FormatUint(m.ID, 16) }
func (m *Mail) Header() http.Header { return http.Header(m.root.header) }
func (m *Mail) has(l string) bool   { return slices.Contains(m.Labels, l) }

// Text is the decoded text/plain part.
func (m *Mail) Text(kind string) string {
	var out string
	m.root.walk(func(n *node) {
		if n.kind == kind && out == "" && n.name == "" {
			out = string(n.data())
		}
	})
	return out
}
func (m *Mail) File(name string) []byte {
	var out []byte
	m.root.walk(func(n *node) {
		if n.name == name {
			out = n.data()
		}
	})
	return out
}

type node struct {
	header                  textproto.MIMEHeader
	id, kind, name, dispose string
	params                  map[string]string
	raw                     []byte // Still encoded.
	parts                   []*node
}

func (n *node) walk(f func(*node)) {
	f(n)
	for _, c := range n.parts {
		c.walk(f)
	}
}
func (n *node) data() []byte {
	var r io.Reader = bytes.NewReader(n.raw)
	switch strings.ToLower(n.header.Get("Content-Transfer-Encoding")) {
	case "base64":
		r = base64.NewDecoder(base64.StdEncoding, r)
	case "quoted-printable":
		r = quotedprintable.NewReader(r)
	}
	b, _ := io.ReadAll(r)
	return b
}

func parse(header textproto.MIMEHeader, body io.Reader, id string) (*node, error) {
	n := &node{header: header, id: id, kind: "text/plain"}
	if v := header.Get("Content-Type"); v != "" {
		kind, params, err := mime.ParseMediaType(v)
		if err != nil {
			return nil, err
		}
		n.kind, n.params = kind, params
	}
	disposition, about, _ := mime.ParseMediaType(header.Get("Content-Disposition"))
	n.dispose, n.name = disposition, about["filename"]
	if n.name == "" {
		n.name = n.params["name"]
	}
	if !strings.HasPrefix(n.kind, "multipart/") {
		var err error
		n.raw, err = io.ReadAll(body)
		return n, err
	}
	r := multipart.NewReader(body, n.params["boundary"])
	for i := 0; ; i++ {
		p, err := r.NextRawPart()
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
		child := strconv.Itoa(i)
		if id != "" {
			child = id + "." + child
		}
		c, err := parse(p.Header, p, child)
		if c != nil {
			n.parts = append(n.parts, c)
		}
		if err != nil {
			return n, err
		}
	}
}

func Start() *Server {
	s := &Server{boxes: map[string]*Box{}, codes: map[string]code{}, next: 0x18f0000000000000, expiry: 3600}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", s.token)
	mux.HandleFunc("GET /auth", s.auth)
	mux.HandleFunc("/gmail/v1/users/me/", s.api)
	mux.HandleFunc("/upload/gmail/v1/users/me/", s.api)
	s.http = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		w.Header().Set("Date", s.now().UTC().Format(http.TimeFormat))
		s.mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	cert := &tls.Config{Certificates: s.http.TLS.Certificates}
	s.imap = listen(cert, s.serveIMAP)
	s.smtp = listen(cert, s.serveSMTP)
	return s
}
func (s *Server) now() time.Time { return time.Now().Add(-s.Behind) }

// Clock sets how far this server is behind the computer's clock.
func (s *Server) Clock(behind time.Duration) { s.mu.Lock(); defer s.mu.Unlock(); s.Behind = behind }

func (s *Server) Close() { s.http.Close(); s.imap.close(); s.smtp.close() }

func (s *Server) Endpoints() gmail.Endpoints {
	pool := s.http.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	return gmail.Endpoints{Auth: s.http.URL + "/auth", Token: s.http.URL + "/token", API: s.http.URL + "/gmail/v1/users/me/", Upload: s.http.URL + "/upload/gmail/v1/users/me/",
		IMAP: s.imap.address(), SMTP: s.smtp.address(), HTTP: s.http.Client().Transport, TLS: &tls.Config{RootCAs: pool}, Settle: 10 * time.Millisecond}
}

func (s *Server) problem(format string, args ...any) {
	s.Problems = append(s.Problems, fmt.Sprintf(format, args...))
}

// Add makes a mailbox. The password is an app password of 16 letters.
func (s *Server) Add(email, name string) *Box {
	s.mu.Lock()
	defer s.mu.Unlock()
	sum := sha256.Sum256([]byte(email))
	password := strings.Map(func(r rune) rune { return 'a' + r%26 }, string([]rune(fmt.Sprintf("%x", sum))[:16]))
	b := &Box{s: s, Email: email, Name: name, Password: password, Refresh: "made-up-refresh-" + email, Validity: 7}
	s.boxes[email] = b
	return b
}

// With changes a box while the server runs.
func (b *Box) With(f func(*Box)) { b.s.mu.Lock(); defer b.s.mu.Unlock(); f(b) }

// Draft describes a message to put into a mailbox.
type Draft struct {
	From, To, Cc, Subject, Text, HTML string
	Headers                           []string
	Labels                            []string // INBOX and UNREAD when nil.
	Thread                            uint64
	At                                time.Time
	Files                             map[string][]byte
	Raw                               string
}

// Put stores a message as if it had arrived.
func (b *Box) Put(d Draft) *Mail {
	b.s.mu.Lock()
	defer b.s.mu.Unlock()
	if d.At.IsZero() {
		d.At = time.Now()
	}
	raw := d.Raw
	if raw == "" {
		var w strings.Builder
		id := fmt.Sprintf("<m%d@mail.example>", b.s.next)
		for _, h := range [][2]string{{"From", d.From}, {"To", d.To}, {"Cc", d.Cc}, {"Subject", mime.BEncoding.Encode("UTF-8", d.Subject)}, {"Message-ID", id}} {
			if h[1] != "" {
				fmt.Fprintf(&w, "%s: %s\r\n", h[0], h[1])
			}
		}
		fmt.Fprintf(&w, "Date: %s\r\n", d.At.Format(time.RFC1123Z))
		for _, h := range d.Headers {
			w.WriteString(h + "\r\n")
		}
		w.WriteString("MIME-Version: 1.0\r\n")
		var body bytes.Buffer
		part := func(kind, text string) string {
			return "Content-Type: text/" + kind + "; charset=UTF-8\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString([]byte(text)) + "\r\n"
		}
		text := part("plain", d.Text)
		if d.HTML != "" {
			text = part("html", d.HTML)
			if d.Text != "" {
				text = "Content-Type: multipart/alternative; boundary=alt\r\n\r\n--alt\r\n" + part("plain", d.Text) + "--alt\r\n" + part("html", d.HTML) + "--alt--\r\n"
			}
		}
		if len(d.Files) > 0 {
			body.WriteString("Content-Type: multipart/mixed; boundary=mix\r\n\r\n--mix\r\n" + text)
			var names []string
			for name := range d.Files {
				names = append(names, name)
			}
			slices.Sort(names)
			for _, name := range names {
				kind := mime.TypeByExtension(name[strings.LastIndex(name, "."):])
				fmt.Fprintf(&body, "--mix\r\nContent-Type: %s\r\nContent-Transfer-Encoding: base64\r\nContent-Disposition: attachment; filename=%q\r\n\r\n%s\r\n", kind, name, base64.StdEncoding.EncodeToString(d.Files[name]))
			}
			body.WriteString("--mix--\r\n")
		} else {
			body.WriteString(text)
		}
		raw = w.String() + body.String()
	}
	labels := d.Labels
	if labels == nil {
		labels = []string{"INBOX", "UNREAD"}
	}
	m, err := b.store([]byte(raw), d.Thread, labels, d.At)
	if err != nil {
		panic(err)
	}
	return m
}

func (b *Box) store(raw []byte, thread uint64, labels []string, at time.Time) (*Mail, error) {
	msg, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	root, err := parse(textproto.MIMEHeader(msg.Header), msg.Body, "")
	if cut := err == io.ErrUnexpectedEOF && !slices.Contains(labels, "SENT"); err != nil && !cut {
		return nil, err // Others may send what they like, cut off in the middle too.
	}
	b.s.next += 0x11
	b.uid++
	m := &Mail{ID: b.s.next, Thread: thread, UID: b.uid, Raw: raw, Labels: labels, At: at, root: root}
	if m.Thread == 0 {
		// Filed as Gmail does: by the ids it names, under the same subject.
		subject := func(m *Mail) string {
			d, _ := new(mime.WordDecoder).DecodeHeader(m.root.header.Get("Subject"))
			return strings.ToLower(strings.TrimSpace(strings.TrimPrefix(d, "Re: ")))
		}
		for _, old := range b.mail {
			if id := old.root.header.Get("Message-ID"); id != "" && subject(old) == subject(m) && strings.Contains(root.header.Get("References")+root.header.Get("In-Reply-To"), id) {
				m.Thread = old.Thread
			}
		}
		if m.Thread == 0 {
			m.Thread = m.ID
		}
	}
	b.mail = append(b.mail, m)
	return m, nil
}

// Mail lists what the mailbox holds, oldest first.
func (b *Box) Mail() []*Mail { b.s.mu.Lock(); defer b.s.mu.Unlock(); return slices.Clone(b.mail) }

// Drop deletes a message for good.
func (b *Box) Drop(m *Mail) {
	b.s.mu.Lock()
	defer b.s.mu.Unlock()
	b.mail = slices.DeleteFunc(b.mail, func(old *Mail) bool { return old == m })
}

// Label replaces a message's labels.
func (b *Box) Label(m *Mail, labels ...string) {
	b.s.mu.Lock()
	defer b.s.mu.Unlock()
	m.Labels = labels
}

// Seen returns the requests so far and forgets them.
func (s *Server) Seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.Requests
	s.Requests = nil
	return out
}
func (s *Server) Faults() []string { s.mu.Lock(); defer s.mu.Unlock(); return slices.Clone(s.Problems) }

// Consent plays the browser: it opens Google's page and agrees for this mailbox.
// It returns the address the browser would be sent to.
func (s *Server) Consent(link, email string) (string, error) {
	res, err := (&http.Client{Transport: s.http.Client().Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Get(link + "&test_account=" + url.QueryEscape(email))
	if err != nil {
		return "", err
	}
	_ = res.Body.Close()
	if res.StatusCode != 302 {
		return "", fmt.Errorf("consent page: HTTP %d", res.StatusCode)
	}
	return res.Header.Get("Location"), nil
}

func (s *Server) auth(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := r.URL.Query()
	back, err := url.Parse(q.Get("redirect_uri"))
	if q.Get("client_id") != ClientID || q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || len(q.Get("code_challenge")) != 43 ||
		q.Get("access_type") != "offline" || q.Get("prompt") != "consent" || q.Get("state") == "" || err != nil || back.Scheme != "http" || back.Hostname() != "127.0.0.1" {
		w.WriteHeader(400)
		return
	}
	email := q.Get("test_account")
	c := fmt.Sprintf("made-up-code-%d", len(s.codes)+1)
	s.codes[c] = code{email, q.Get("code_challenge"), q.Get("redirect_uri")}
	http.Redirect(w, r, q.Get("redirect_uri")+"?"+url.Values{"code": {c}, "state": {q.Get("state")}}.Encode(), http.StatusFound)
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

type object = map[string]any

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = r.ParseForm()
	s.Requests = append(s.Requests, "TOKEN "+r.PostForm.Get("grant_type"))
	if r.PostForm.Get("client_id") != ClientID || r.PostForm.Get("client_secret") != ClientSecret {
		reply(w, 401, object{"error": "invalid_client"})
		return
	}
	var b *Box
	first := r.PostForm.Get("grant_type") == "authorization_code"
	if first {
		c, ok := s.codes[r.PostForm.Get("code")]
		delete(s.codes, r.PostForm.Get("code"))
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if ok && c.redirect == r.PostForm.Get("redirect_uri") && base64.RawURLEncoding.EncodeToString(sum[:]) == c.challenge {
			b = s.boxes[c.email]
			if b != nil {
				b.Revoked = false
			}
		}
	} else {
		for _, x := range s.boxes {
			if x.Refresh == r.PostForm.Get("refresh_token") {
				b = x
			}
		}
	}
	if b == nil || b.Revoked {
		reply(w, 400, object{"error": "invalid_grant", "error_description": "Token has been expired or revoked."})
		return
	}
	s.next++
	b.access = fmt.Sprintf("made-up-access-%d", s.next)
	out := object{"access_token": b.access, "expires_in": s.expiry, "token_type": "Bearer", "scope": "openid https://www.googleapis.com/auth/userinfo.email https://www.googleapis.com/auth/gmail.send https://www.googleapis.com/auth/gmail.readonly"}
	if b.Scope != "" {
		out["scope"] = b.Scope
	}
	if first {
		claims, _ := json.Marshal(object{"name": b.Name, "email": b.Email})
		out["refresh_token"] = b.Refresh
		out["id_token"] = "e30." + base64.RawURLEncoding.EncodeToString(claims) + ".c2ln"
	}
	reply(w, 200, out)
}

func deny(w http.ResponseWriter, status int, reason, message string) {
	reply(w, status, object{"error": object{"code": status, "message": message, "errors": []object{{"reason": reason, "message": message}}}})
}

func (s *Server) api(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	upload := strings.HasPrefix(r.URL.Path, "/upload/")
	path := r.URL.Path[strings.Index(r.URL.Path, "/me/")+4:]
	q, _ := url.QueryUnescape(r.URL.RawQuery)
	s.Requests = append(s.Requests, r.Method+" "+path+"?"+q)
	var b *Box
	for _, x := range s.boxes {
		if x.access != "" && r.Header.Get("Authorization") == "Bearer "+x.access {
			b = x
		}
	}
	if b == nil || b.Revoked {
		deny(w, 401, "authError", "Invalid Credentials")
		return
	}
	if r.Method == "GET" {
		switch b.ReadFault {
		case "limit":
			w.Header().Set("Retry-After", "7")
			deny(w, 429, "rateLimitExceeded", "Too many concurrent requests for user")
			return
		case "server":
			deny(w, 503, "backendError", "Backend Error")
			return
		case "disabled":
			deny(w, 403, "accessNotConfigured", "Gmail API has not been used in project 123456 before or it is disabled.")
			return
		}
	}
	piece := strings.Split(path, "/")
	find := func(id string) *Mail {
		for _, m := range b.mail {
			if m.Hex() == id {
				return m
			}
		}
		return nil
	}
	switch {
	case r.Method == "POST" && path == "messages/send":
		s.sendAPI(w, r, b, body, upload)
	case r.Method != "GET":
		s.problem("%s %s changes a mailbox that is only read", r.Method, path)
		deny(w, 403, "insufficientPermissions", "Request had insufficient authentication scopes.")
	case path == "profile":
		reply(w, 200, object{"emailAddress": b.Email, "messagesTotal": len(b.mail)})
	case path == "settings/sendAs":
		list := []object{{"sendAsEmail": b.Email, "displayName": b.Name, "isPrimary": true}}
		for _, a := range b.Aliases {
			list = append(list, object{"sendAsEmail": a, "displayName": b.Name})
		}
		reply(w, 200, object{"sendAs": list})
	case path == "messages":
		s.list(w, r, b)
	case piece[0] == "threads" && len(piece) == 2 && b.BadThread != "" && b.BadThread == piece[1]:
		deny(w, 400, "failedPrecondition", "Precondition check failed.")
	case piece[0] == "threads" && len(piece) == 2:
		var list []object
		for _, m := range b.mail {
			if strconv.FormatUint(m.Thread, 16) == piece[1] {
				list = append(list, m.json(true))
			}
		}
		if list == nil {
			deny(w, 404, "notFound", "Requested entity was not found.")
			return
		}
		reply(w, 200, object{"id": piece[1], "messages": list})
	case piece[0] == "messages" && len(piece) == 2:
		m := find(piece[1])
		if m == nil {
			deny(w, 404, "notFound", "Requested entity was not found.")
			return
		}
		reply(w, 200, m.json(r.URL.Query().Get("format") != "metadata"))
	case piece[0] == "messages" && len(piece) == 4 && piece[2] == "attachments":
		m := find(piece[1])
		var data []byte
		if m != nil {
			m.root.walk(func(n *node) {
				if "att-"+n.id == piece[3] {
					data = n.data()
				}
			})
		}
		if data == nil {
			deny(w, 404, "notFound", "Requested entity was not found.")
			return
		}
		reply(w, 200, object{"size": len(data), "data": base64.URLEncoding.EncodeToString(data)})
	default:
		s.problem("no such method: %s", path)
		deny(w, 404, "notFound", "Not Found")
	}
}

func (m *Mail) json(full bool) object {
	var part func(n *node, root bool) object
	part = func(n *node, root bool) object {
		headers := []object{}
		for name, values := range n.header {
			for _, v := range values {
				headers = append(headers, object{"name": name, "value": v})
			}
		}
		o := object{"partId": n.id, "mimeType": n.kind, "filename": n.name, "headers": headers}
		if !full {
			delete(o, "partId")
			return o
		}
		data := n.data()
		body := object{"size": len(data)}
		if n.name != "" || strings.HasPrefix(n.kind, "image/") {
			body["attachmentId"] = "att-" + n.id
		} else if len(n.parts) == 0 {
			body["data"] = base64.URLEncoding.EncodeToString(data)
		}
		o["body"] = body
		var parts []object
		for _, c := range n.parts {
			parts = append(parts, part(c, false))
		}
		if parts != nil {
			o["parts"] = parts
		}
		return o
	}
	return object{"id": m.Hex(), "threadId": strconv.FormatUint(m.Thread, 16), "labelIds": m.Labels, "internalDate": strconv.FormatInt(m.At.UnixMilli(), 10), "payload": part(m.root, true)}
}

// matches understands the operators the client uses and no others.
func (s *Server) matches(m *Mail, query string, spam bool) bool {
	if !spam && !strings.Contains(query, "in:sent") && (m.has("SPAM") || m.has("TRASH")) {
		return false
	}
	for _, term := range strings.Fields(query) {
		want := true
		if strings.HasPrefix(term, "-") {
			want, term = false, term[1:]
		}
		name, value, _ := strings.Cut(term, ":")
		n, _ := strconv.ParseInt(value, 10, 64)
		var hit bool
		switch name {
		case "in":
			hit = m.has(map[string]string{"sent": "SENT", "drafts": "DRAFT", "chats": "CHAT", "inbox": "INBOX"}[value])
		case "is":
			hit = value == "unread" && m.has("UNREAD")
		case "after":
			hit = m.At.Unix() >= n
		case "before":
			hit = m.At.Unix() < n
		case "to":
			hit = strings.Contains(strings.ToLower(m.root.header.Get("To")), strings.ToLower(value))
		default:
			s.problem("search operator %q", term)
		}
		if hit != want {
			return false
		}
	}
	return true
}

func (s *Server) list(w http.ResponseWriter, r *http.Request, b *Box) {
	q := r.URL.Query()
	var found []*Mail
	for _, m := range b.mail {
		if s.matches(m, q.Get("q"), q.Get("includeSpamTrash") == "true") {
			found = append(found, m)
		}
	}
	slices.SortStableFunc(found, func(x, y *Mail) int { return y.At.Compare(x.At) })
	size, _ := strconv.Atoi(q.Get("maxResults"))
	if size == 0 || size > 500 {
		size = 100
	}
	from, _ := strconv.Atoi(q.Get("pageToken"))
	out := object{"resultSizeEstimate": len(found)}
	rows := []object{}
	for _, m := range found[min(from, len(found)):min(from+size, len(found))] {
		rows = append(rows, object{"id": m.Hex(), "threadId": strconv.FormatUint(m.Thread, 16)})
	}
	if len(rows) > 0 {
		out["messages"] = rows
	}
	if from+size < len(found) {
		out["nextPageToken"] = strconv.Itoa(from + size)
	}
	reply(w, 200, out)
}

func (s *Server) sendAPI(w http.ResponseWriter, r *http.Request, b *Box, body []byte, upload bool) {
	b.Sends++
	var meta struct {
		Raw      string
		ThreadID string `json:"threadId"`
	}
	var raw []byte
	if upload {
		_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		parts := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		first, err := parts.NextPart()
		if err == nil {
			_ = json.NewDecoder(first).Decode(&meta)
			var second *multipart.Part
			if second, err = parts.NextPart(); err == nil && second.Header.Get("Content-Type") == "message/rfc822" {
				raw, err = io.ReadAll(second)
			}
		}
		if err != nil || r.URL.Query().Get("uploadType") != "multipart" {
			s.problem("bad upload: %v", err)
		}
	} else {
		_ = json.Unmarshal(body, &meta)
		raw, _ = base64.URLEncoding.DecodeString(meta.Raw)
		if len(body) > 5<<20 {
			deny(w, 413, "uploadTooLarge", "Request Entity Too Large")
			return
		}
	}
	switch b.SendFault {
	case "refuse":
		deny(w, 400, "invalidArgument", "Invalid To header")
		return
	case "limit":
		w.Header().Set("Retry-After", "7")
		deny(w, 429, "rateLimitExceeded", "User-rate limit exceeded.")
		return
	case "server":
		deny(w, 500, "backendError", "Internal error encountered.")
		return
	case "drop":
		panic(http.ErrAbortHandler)
	}
	thread, _ := strconv.ParseUint(meta.ThreadID, 16, 64)
	m, err := s.accept(b, raw, thread, true)
	if err != nil {
		s.problem("bad mail: %v", err)
		deny(w, 400, "invalidArgument", "Invalid message")
		return
	}
	if b.SendFault == "lose" {
		panic(http.ErrAbortHandler)
	}
	reply(w, 200, object{"id": m.Hex(), "threadId": strconv.FormatUint(m.Thread, 16), "labelIds": m.Labels})
}

// accept files a sent mail. Over the API Gmail writes a Message-ID of its own
// and breaks the lines of the plain text.
func (s *Server) accept(b *Box, raw []byte, thread uint64, api bool) (*Mail, error) {
	for _, l := range strings.Split(string(raw), "\r\n") {
		if len(l) > 998 || strings.ContainsAny(l, "\n\r") {
			return nil, fmt.Errorf("a line that mail does not allow")
		}
	}
	msg, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"From", "To"} {
		if _, err := msg.Header.AddressList(name); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	if thread != 0 && !slices.ContainsFunc(b.mail, func(m *Mail) bool { return m.Thread == thread }) {
		return nil, fmt.Errorf("no such thread")
	}
	if api {
		s.next++
		head, rest, _ := strings.Cut(string(raw), "\r\n\r\n")
		lines := strings.Split(head, "\r\n")
		for i, l := range lines {
			if strings.HasPrefix(l, "Message-ID:") {
				lines[i] = fmt.Sprintf("Message-ID: <CA%d@mail.gmail.com>", s.next)
			}
		}
		raw = []byte(strings.Join(lines, "\r\n") + "\r\n\r\n" + rewrap(rest))
	}
	return b.store(raw, thread, []string{"SENT"}, s.now())
}

func rewrap(body string) string {
	const mark = "Content-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: base64\r\n\r\n"
	before, rest, ok := strings.Cut(body, mark)
	encoded, after, _ := strings.Cut(rest, "\r\n--")
	text, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, strings.NewReader(encoded)))
	if !ok || err != nil {
		return body
	}
	var out []string
	for _, l := range strings.Split(string(text), "\r\n") {
		for len(l) > 70 {
			at := strings.LastIndexByte(l[:70], ' ')
			if at <= 0 {
				break
			}
			out = append(out, l[:at])
			l = l[at+1:]
		}
		out = append(out, l)
	}
	return before + mark + base64.StdEncoding.EncodeToString([]byte(strings.Join(out, "\r\n"))) + "\r\n--" + after
}
