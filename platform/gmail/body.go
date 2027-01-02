package gmail

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	"github.com/alibaba/cc-stand/internal/owner"
)

// Body is what a mail holds, as it was sent. It is a stranger's text: it goes
// through Render before anybody sees it, and never to a model.
type Body struct {
	HTML  string `json:"html,omitempty"`
	Plain string `json:"plain,omitempty"`
	// Pictures names the parts of the pictures that the HTML shows by Content-ID.
	Pictures map[string]string `json:"pictures,omitempty"`
	// Proved says that the mail comes from the site of the address in From.
	Proved bool `json:"proved,omitempty"`
	// Cut says that the mail goes on where this ends.
	Cut bool `json:"cut,omitempty"`
}

const plainReach = 1 << 20

var errGone = &failure{fault: faultRefused, code: 404, said: owner.Say("gmail.mail_gone", "Gmail no longer has this mail.")}

// Gone says that the mailbox answered, and that the mail is not in it.
func Gone(err error) bool {
	var f *failure
	return errors.As(err, &f) && f.code == 404
}

// Body reads a mail again, with its HTML part.
func (a *Adapter) Body(ctx context.Context, profile, message string) (Body, error) {
	b, grant, err := a.current()
	if err != nil || profile != grant.Email || message == "" {
		return Body{}, cli.Reject()
	}
	if a.HistoryLimited() {
		return Body{}, &failure{fault: faultLimited, said: waiting}
	}
	m, err := b.body(ctx, message)
	if a.note(b, err) != nil {
		return Body{}, err
	}
	out := Body{Pictures: map[string]string{}, Proved: m.proved()}
	if n := m.body.text("text/html"); n != nil {
		out.HTML, out.Cut = n.upTo(htmlReach), len(n.data) > htmlReach
	}
	if n := m.body.text("text/plain"); n != nil {
		out.Plain = n.upTo(plainReach)
		out.Cut = out.Cut || out.HTML == "" && len(n.data) > plainReach
	}
	m.body.walk(func(n *part) {
		if id := strings.Trim(strings.TrimSpace(n.cid), "<>"); id != "" && len(n.parts) == 0 && (strings.HasPrefix(n.kind, "image/") || n.kind == "application/octet-stream") {
			if _, twice := out.Pictures[id]; !twice {
				out.Pictures[id] = n.id
			}
		}
	})
	return out, nil
}

// Part writes a picture that came with a mail.
func (a *Adapter) Part(ctx context.Context, profile, message, part string, w io.Writer, limit int64) error {
	b, grant, err := a.current()
	if err != nil || profile != grant.Email {
		return cli.Reject()
	}
	return a.note(b, b.picture(ctx, message, part, &limited{w, limit}))
}

// Split parts a plain mail from the history below it. Quotes that have an
// answer under them stay in their place.
func Split(plain string) (text, quoted string) {
	lines := strings.Split(plain, "\n")
	marked := func(l string) bool { return strings.HasPrefix(strings.TrimLeft(l, " \t"), ">") }
	end := quoteStart(lines)
	if end < 0 {
		end = len(lines)
	}
	quote := false
	for _, l := range lines[end:] {
		quote = quote || marked(l)
		if quote && !marked(l) && strings.TrimSpace(l) != "" {
			end = len(lines)
			break
		}
	}
	for end > 0 && (marked(lines[end-1]) || strings.TrimSpace(lines[end-1]) == "") {
		end--
	}
	if text = tidy(strings.Join(lines[:end], "\n")); text == "" {
		return tidy(plain), ""
	}
	return text, tidy(strings.Join(lines[end:], "\n"))
}

// bare leaves out what a header says in comments and quotes. A sender can have
// put any words there, such as in the name of his mailbox.
func bare(s string) string {
	var out strings.Builder
	depth, quoted := 0, false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' && (quoted || depth > 0):
			i++
		case c == '"' && depth == 0:
			quoted = !quoted
		case quoted:
		case c == '(':
			depth++
		case c == ')' && depth > 0:
			depth--
		case depth == 0:
			out.WriteByte(c)
		}
	}
	return out.String()
}

// proved reads the note that Gmail itself put above all others. Below it, a
// sender can have written any other.
func (m *mail) proved() bool {
	list := people(m.head.get("From"))
	if len(list) != 1 || len(m.head["from"]) != 1 {
		return false
	}
	_, from, _ := strings.Cut(list[0].Email, "@")
	server, note, _ := strings.Cut(bare(strings.ToLower(m.head.get("Authentication-Results"))), ";")
	if strings.TrimSpace(server) != "mx.google.com" {
		return false
	}
	proved := false
	for _, clause := range strings.Split(note, ";") {
		words := strings.Fields(clause)
		if len(words) == 0 {
			continue
		}
		// The site that a clause speaks of. The part before the "@" is the sender's to choose.
		of := func(names ...string) string {
			for _, w := range words[1:] {
				if name, value, ok := strings.Cut(w, "="); ok && slices.Contains(names, name) {
					return site(value[strings.LastIndexByte(value, '@')+1:])
				}
			}
			return ""
		}
		switch words[0] {
		case "dmarc=pass":
			by := of("header.from")
			proved = proved || by == "" || by == site(from)
		case "dmarc=fail":
			return false
		case "dkim=pass":
			proved = proved || of("header.i", "header.d") == site(from)
		}
	}
	return proved
}
