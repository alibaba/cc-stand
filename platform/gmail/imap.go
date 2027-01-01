package gmail

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/proxy"

	"github.com/alibaba/cc-stand/internal/owner"
)

// An IMAP client for what this adapter needs: sign in, list folders, search and
// fetch. It never writes to the mailbox: folders are opened with EXAMINE and
// bodies read with BODY.PEEK, so nothing is marked as read.

const (
	connectLimit  = 10 * time.Second
	greetingLimit = 5 * time.Second
	socketLimit   = 20 * time.Second
	literalMax    = 4 << 20
	replyMax      = 64 << 20 // Of one command.
	fetchChunk    = 100
)

// token is one value of an IMAP answer: an atom, a string, NIL or a list.
type token struct {
	kind byte // 'a', 's', 'n', 'l'
	s    string
	list []token
}

func (t token) text() string {
	if t.kind == 'n' {
		return ""
	}
	return t.s
}
func (t token) at(i int) token {
	if t.kind != 'l' || i >= len(t.list) {
		return token{kind: 'n'}
	}
	return t.list[i]
}

var errProtocol = &failure{fault: faultSilent, said: unreadable}

type imapConn struct {
	net.Conn
	r    *bufio.Reader
	tag  int
	left int // Bytes the current command may still read.
	caps map[string]bool
	stop func() bool

	// For reading single messages on a connection that is kept.
	known []folder
	at    string // The folder that is open.
}

func (c *imapConn) byte() (byte, error) {
	if c.left--; c.left < 0 {
		return 0, errProtocol
	}
	return c.r.ReadByte()
}
func (c *imapConn) unread() {
	if c.r.UnreadByte() == nil {
		c.left++
	}
}

func (c *imapConn) rest() (string, error) {
	var b strings.Builder
	for {
		x, err := c.byte()
		if err != nil {
			return "", err
		}
		if x == '\n' {
			return strings.TrimSuffix(b.String(), "\r"), nil
		}
		if b.Len() < 8<<10 {
			b.WriteByte(x)
		}
	}
}

// value reads one value. ok is false at the end of the line or the list.
func (c *imapConn) value(depth int) (t token, ok bool, err error) {
	for {
		x, err := c.byte()
		if err != nil {
			return t, false, err
		}
		switch x {
		case ' ', '\r':
			continue
		case '\n':
			if depth > 0 {
				return t, false, errProtocol
			}
			return t, false, nil
		case ')':
			if depth == 0 {
				return t, false, errProtocol
			}
			return t, false, nil
		case '(':
			t.kind = 'l'
			if depth > 60 {
				// A mail nested to make its reader fail. It is passed over, not
				// followed, so it cannot keep the rest of the mailbox from being read.
				return t, true, c.skip()
			}
			for {
				v, more, err := c.value(depth + 1)
				if err != nil {
					return t, false, err
				}
				if !more {
					return t, true, nil
				}
				t.list = append(t.list, v)
			}
		case '"':
			t.kind = 's'
			var b strings.Builder
			for {
				x, err := c.byte()
				if err != nil {
					return t, false, err
				}
				if x == '"' {
					t.s = b.String()
					return t, true, nil
				}
				if x == '\\' {
					if x, err = c.byte(); err != nil {
						return t, false, err
					}
				}
				if x == '\n' {
					return t, false, errProtocol
				}
				b.WriteByte(x)
			}
		case '{':
			t.kind = 's'
			n := 0
			for {
				x, err := c.byte()
				if err != nil {
					return t, false, err
				}
				if x >= '0' && x <= '9' && n <= literalMax {
					n = n*10 + int(x-'0')
				} else if x == '\n' {
					break
				} else if x != '}' && x != '+' && x != '\r' {
					return t, false, errProtocol
				}
			}
			if n > literalMax || c.left < n {
				return t, false, errProtocol
			}
			c.left -= n
			b := make([]byte, n)
			for at := 0; at < n; {
				_ = c.SetReadDeadline(time.Now().Add(socketLimit))
				k, err := c.r.Read(b[at:])
				if at += k; err != nil {
					return t, false, err
				}
			}
			t.s = string(b)
			return t, true, nil
		}
		// An atom. "BODY[HEADER.FIELDS (FROM)]<0>" is one, blanks and all.
		t.kind = 'a'
		var b strings.Builder
		inside := false
		for {
			if !inside && (x == ' ' || x == '\r' || x == '\n' || x == '(' || x == ')') {
				c.unread()
				break
			}
			if x == '\n' {
				return t, false, errProtocol
			}
			switch x {
			case '[':
				inside = true
			case ']':
				inside = false
			}
			if b.Len() > 8<<10 {
				return t, false, errProtocol
			}
			b.WriteByte(x)
			if x, err = c.byte(); err != nil {
				return t, false, err
			}
		}
		if t.s = b.String(); strings.EqualFold(t.s, "NIL") {
			t = token{kind: 'n'}
		}
		return t, true, nil
	}
}

// skip reads to the end of a list whose "(" is read.
func (c *imapConn) skip() error {
	for open := 1; open > 0; {
		x, err := c.byte()
		if err != nil {
			return err
		}
		switch x {
		case '(':
			open++
		case ')':
			open--
		case ' ':
		case '\r', '\n':
			return errProtocol
		default:
			c.unread()
			if _, _, err = c.value(0); err != nil {
				return err
			}
		}
	}
	return nil
}

type refused struct{ code, text string }

func (e refused) Error() string { return "refused: " + e.text }

// command sends one line and hands every untagged answer to each.
func (c *imapConn) command(line string, each func([]token)) error {
	c.tag++
	tag := fmt.Sprintf("A%d", c.tag)
	_ = c.SetWriteDeadline(time.Now().Add(socketLimit))
	if _, err := io.WriteString(c.Conn, tag+" "+line+"\r\n"); err != nil {
		return silent(err)
	}
	c.left = replyMax
	for {
		_ = c.SetReadDeadline(time.Now().Add(socketLimit))
		head, ok, err := c.value(0)
		if err != nil {
			return silent(err)
		}
		if !ok {
			continue
		}
		if head.s == "+" {
			if _, err = c.rest(); err != nil {
				return silent(err)
			}
			continue
		}
		mark, ok, err := c.value(0)
		if err != nil || !ok {
			return silent(err)
		}
		word := strings.ToUpper(mark.s)
		if mark.kind == 'a' && slices.Contains([]string{"OK", "NO", "BAD", "BYE", "PREAUTH"}, word) {
			// Free text. It may hold a lone quote or bracket.
			text, err := c.rest()
			if err != nil {
				return silent(err)
			}
			if head.s == tag {
				if word == "OK" {
					return nil
				}
				code := ""
				if s := strings.TrimSpace(text); strings.HasPrefix(s, "[") {
					code, _, _ = strings.Cut(s[1:], "]")
				}
				return refused{strings.ToUpper(strings.TrimSpace(code)), cut(clean(strings.TrimSpace(text)), 200)}
			}
			if each != nil {
				each([]token{mark, {kind: 's', s: strings.TrimSpace(text)}})
			}
			continue
		}
		values := []token{mark}
		for {
			v, more, err := c.value(0)
			if err != nil {
				return silent(err)
			}
			if !more {
				break
			}
			values = append(values, v)
		}
		if head.s == "*" && each != nil {
			each(values)
		}
	}
}

func silent(err error) error {
	var f *failure
	if errors.As(err, &f) {
		return f
	}
	return &failure{fault: faultSilent, said: silence.With("The connection broke off.")}
}

func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\r", "", "\n", "", "\x00", "").Replace(s) + `"`
}

// dial opens a TLS connection, through the system's proxy where one is set.
func dial(ctx context.Context, at Endpoints, address string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, connectLimit)
	defer cancel()
	offline := &failure{fault: faultOffline, said: silence.With(address)}
	direct := &net.Dialer{Timeout: connectLimit, KeepAlive: 15 * time.Second}
	var via *url.URL
	if at.Proxy != nil {
		via, _ = at.Proxy(ctx, address)
	}
	var raw net.Conn
	var err error
	switch {
	case via == nil:
		raw, err = direct.DialContext(ctx, "tcp", address)
	case strings.HasPrefix(via.Scheme, "socks5"):
		var d proxy.Dialer
		if d, err = proxy.FromURL(via, direct); err == nil {
			raw, err = d.(proxy.ContextDialer).DialContext(ctx, "tcp", address)
		}
	default:
		raw, err = connectThrough(ctx, direct, via, address)
	}
	if err != nil {
		return nil, offline
	}
	host, _, _ := net.SplitHostPort(address)
	config := at.TLS.Clone()
	if config == nil {
		config = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	config.ServerName = host
	conn := tls.Client(raw, config)
	if conn.HandshakeContext(ctx) != nil {
		_ = raw.Close()
		return nil, offline
	}
	return conn, nil
}

func connectThrough(ctx context.Context, d *net.Dialer, via *url.URL, address string) (net.Conn, error) {
	host := via.Host
	if via.Port() == "" {
		host = net.JoinHostPort(via.Hostname(), map[string]string{"https": "443"}[via.Scheme])
		if via.Scheme != "https" {
			host = net.JoinHostPort(via.Hostname(), "80")
		}
	}
	conn, err := d.DialContext(ctx, "tcp", host)
	if err != nil {
		return nil, err
	}
	if via.Scheme == "https" {
		conn = tls.Client(conn, &tls.Config{ServerName: via.Hostname(), MinVersion: tls.VersionTLS12})
	}
	_ = conn.SetDeadline(time.Now().Add(connectLimit))
	head := http.Header{}
	if via.User != nil {
		pass, _ := via.User.Password()
		head.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(via.User.Username()+":"+pass)))
	}
	req := &http.Request{Method: "CONNECT", URL: &url.URL{Opaque: address}, Host: address, Header: head}
	if err = req.Write(conn); err == nil {
		var res *http.Response
		// The server speaks first only after TLS, so nothing of it is buffered here.
		if res, err = http.ReadResponse(bufio.NewReader(conn), req); err == nil && res.StatusCode != 200 {
			err = errors.New("proxy refused")
		}
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

var passwordRefused = owner.Say("gmail.password", "Google refused the app password. Create a new one, check the address, and connect again.")

// openIMAP signs in. limit bounds the whole conversation, whatever the server
// goes on sending.
func openIMAP(ctx context.Context, at Endpoints, user, password string, limit time.Duration) (*imapConn, error) {
	conn, err := dial(ctx, at, at.IMAP)
	if err != nil {
		return nil, err
	}
	timer := time.AfterFunc(limit, func() { _ = conn.Close() })
	cancel := context.AfterFunc(ctx, func() { _ = conn.Close() })
	c := &imapConn{Conn: conn, r: bufio.NewReaderSize(conn, 64<<10), left: 1 << 20, caps: map[string]bool{}, stop: func() bool { cancel(); return timer.Stop() }}
	_ = conn.SetReadDeadline(time.Now().Add(greetingLimit))
	greeting, err := c.rest()
	if err != nil || !strings.HasPrefix(strings.ToUpper(greeting), "* OK") {
		c.close()
		return nil, &failure{fault: faultOffline, said: silence.With("IMAP greeting")}
	}
	caps := func(v []token) {
		if len(v) > 0 && strings.EqualFold(v[0].s, "CAPABILITY") {
			for _, t := range v[1:] {
				c.caps[strings.ToUpper(t.s)] = true
			}
		}
	}
	err = c.command("LOGIN "+quote(user)+" "+quote(password), nil)
	var no refused
	if errors.As(err, &no) {
		c.close()
		switch {
		case no.code == "UNAVAILABLE" || strings.Contains(strings.ToLower(no.text), "too many"):
			return nil, &failure{fault: faultLimited, wait: 10 * time.Minute, said: waiting.With(no.text)}
		case strings.Contains(strings.ToLower(no.text), "not enabled for imap"):
			return nil, &failure{fault: faultLogin, said: owner.Say("gmail.imap_off", "IMAP is off for this mailbox. Turn it on in Gmail’s settings, or connect with Google sign-in.")}
		}
		return nil, &failure{fault: faultLogin, said: passwordRefused.With(no.text)}
	}
	if err == nil {
		err = c.command("CAPABILITY", caps)
	}
	if err != nil {
		c.close()
		return nil, silent(err)
	}
	if !c.caps["X-GM-EXT-1"] {
		c.close()
		return nil, &failure{fault: faultRefused, said: owner.Say("gmail.not_gmail", "This server is not Gmail’s.")}
	}
	return c, nil
}

func (c *imapConn) close() {
	c.stop()
	_ = c.SetDeadline(time.Now().Add(time.Second))
	_, _ = io.WriteString(c.Conn, "ZZ LOGOUT\r\n")
	_ = c.Close()
}

type folder struct {
	name, use string // use: "All", "Junk", "Trash", "Sent", "Drafts", "Inbox" or "".
}

func (c *imapConn) folders() ([]folder, error) {
	var out []folder
	err := c.command(`LIST "" "*"`, func(v []token) {
		if len(v) < 4 || !strings.EqualFold(v[0].s, "LIST") {
			return
		}
		f := folder{name: v[3].text()}
		for _, flag := range v[1].list {
			switch strings.ToLower(flag.s) {
			case "\\noselect", "\\nonexistent":
				return
			case "\\all", "\\junk", "\\trash", "\\sent", "\\drafts":
				f.use = strings.ToUpper(flag.s[1:2]) + strings.ToLower(flag.s[2:])
			}
		}
		if strings.EqualFold(f.name, "INBOX") {
			f.use = "Inbox"
		}
		out = append(out, f)
	})
	if err != nil {
		return nil, listRefused(err)
	}
	return out, nil
}

var noFolder = owner.Say("gmail.folder_refused", "Gmail did not let the app read a folder. Syncing goes on later.")

func listRefused(err error) error {
	var no refused
	if errors.As(err, &no) {
		return &failure{fault: faultSilent, said: noFolder.With(no.text)}
	}
	return err
}

// foldersToRead: the view of all mail with Spam and Trash beside it. There a
// message archived or filed by a filter is in no other folder at all. An
// account that hides that view is read folder by folder.
func foldersToRead(all []folder) []folder {
	whole := slices.ContainsFunc(all, func(f folder) bool { return f.use == "All" })
	order := map[string]int{"All": 0, "Inbox": 0, "Junk": 1, "Trash": 2, "Sent": 3, "": 4}
	out := slices.DeleteFunc(slices.Clone(all), func(f folder) bool {
		return f.use == "Drafts" || whole && f.use != "All" && f.use != "Junk" && f.use != "Trash"
	})
	slices.SortStableFunc(out, func(a, b folder) int { return order[a.use] - order[b.use] })
	return out[:min(len(out), 50)]
}

// examine opens a folder for reading and says where it stands.
func (c *imapConn) examine(name string) (cursor, error) {
	var at cursor
	err := c.command("EXAMINE "+quote(name), func(v []token) {
		if strings.EqualFold(v[0].s, "OK") {
			text := strings.ToUpper(v[1].s)
			_, _ = fmt.Sscanf(text, "[UIDVALIDITY %d]", &at.Validity)
			_, _ = fmt.Sscanf(text, "[UIDNEXT %d]", &at.UID)
		}
	})
	if err != nil {
		return at, listRefused(err)
	}
	if at.Validity == 0 || at.UID == 0 {
		return at, errProtocol
	}
	at.UID-- // The last message there is.
	return at, nil
}

// search never reads a refusal as "nothing new": that would move the cursor
// past mail nobody looked at.
func (c *imapConn) search(query string) ([]uint32, error) {
	var out []uint32
	err := c.command("UID SEARCH "+query, func(v []token) {
		if strings.EqualFold(v[0].s, "SEARCH") {
			for _, t := range v[1:] {
				if n, err := strconv.ParseUint(t.s, 10, 32); err == nil {
					out = append(out, uint32(n))
				}
			}
		}
	})
	if err != nil {
		return nil, listRefused(err)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

func uidSet(uids []uint32) string {
	var parts []string
	for i := 0; i < len(uids); {
		j := i
		for j+1 < len(uids) && uids[j+1] == uids[j]+1 {
			j++
		}
		if i == j {
			parts = append(parts, fmt.Sprint(uids[i]))
		} else {
			parts = append(parts, fmt.Sprintf("%d:%d", uids[i], uids[j]))
		}
		i = j + 1
	}
	return strings.Join(parts, ",")
}

// fetch asks for items of these messages. A server also tells, in the same
// breath, of others whose flags changed. Those are no answer to this.
func (c *imapConn) fetch(uids []uint32, items string, each func(uid uint32, item func(prefix string) token)) error {
	for chunk := range slices.Chunk(uids, fetchChunk) {
		err := c.command("UID FETCH "+uidSet(chunk)+" ("+items+")", func(v []token) {
			if len(v) < 3 || !strings.EqualFold(v[1].s, "FETCH") {
				return
			}
			item := func(prefix string) token {
				for i := 0; i+1 < len(v[2].list); i += 2 {
					if strings.HasPrefix(strings.ToUpper(v[2].list[i].s), prefix) {
						return v[2].list[i+1]
					}
				}
				return token{kind: 'n'}
			}
			uid, err := strconv.ParseUint(item("UID").s, 10, 32)
			if err == nil && slices.Contains(chunk, uint32(uid)) {
				each(uint32(uid), item)
			}
		})
		if err != nil {
			return listRefused(err)
		}
	}
	return nil
}
