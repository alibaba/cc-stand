package gmail

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/internal/owner"
)

// outgoing is one mail as it goes out: the text as written plus the same text
// as HTML. Gmail breaks the lines of a plain text body at about 70 characters,
// and mail programs show the HTML one, which reflows to the reader's screen.
type outgoing struct {
	from Person
	Route
	text      string
	messageID string
	date      time.Time
	file      string          // Path of one attachment. Its base name is the file's name.
	report    context.Context // Takes the upload's progress.
}

const (
	lineWidth = 76
	wordBytes = 39 // 52 base64 characters, 64 with "=?UTF-8?B?" and "?=".
)

func ascii(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r > '~' })
}

// encodeWords writes RFC 2047 words, split between characters and folded.
func encodeWords(s string) string {
	var out []string
	chunk := ""
	for _, r := range s {
		if len(chunk)+len(string(r)) > wordBytes {
			out = append(out, chunk)
			chunk = ""
		}
		chunk += string(r)
	}
	out = append(out, chunk)
	for i, w := range out {
		out[i] = "=?UTF-8?B?" + base64.StdEncoding.EncodeToString([]byte(w)) + "?="
	}
	return strings.Join(out, "\r\n ")
}

// fold breaks a header at blanks so that its lines stay near 78 characters.
func fold(name, value string) string {
	var out strings.Builder
	out.WriteString(name + ":")
	width := len(name) + 1
	for _, w := range strings.Split(value, " ") {
		if width+1+len(w) > 78 && width > len(name)+1 {
			out.WriteString("\r\n")
			width = 0
		}
		out.WriteString(" " + w)
		width += 1 + len(w)
	}
	return out.String() + "\r\n"
}

func header(name, value string) string {
	value = line(value) // Never a line break: no header can be injected.
	if ascii(value) {
		return fold(name, value)
	}
	return name + ": " + encodeWords(value) + "\r\n"
}

func (p Person) mailbox() string {
	name := line(p.Name)
	switch {
	case name == "":
		return p.Email
	case ascii(name):
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(name) + `" <` + p.Email + ">"
	}
	return encodeWords(name) + " <" + p.Email + ">"
}

// addresses writes a To or Cc line, folded between people.
func addresses(name string, list []Person) string {
	out := name + ":"
	for i, who := range list {
		if i > 0 {
			out += ",\r\n"
		}
		out += " " + who.mailbox()
	}
	return out + "\r\n"
}

var link = regexp.MustCompile(`https?://[^\s<>"']+`)

func toHTML(text string) string {
	var out strings.Builder
	out.WriteString(`<div dir="ltr">`)
	for i, l := range strings.Split(text, "\n") {
		if i > 0 {
			out.WriteString("<br>\r\n")
		}
		last := 0
		for _, at := range link.FindAllStringIndex(l, -1) {
			url := l[at[0]:at[1]]
			for url != "" && (strings.ContainsRune(".,;:!?", rune(url[len(url)-1])) || url[len(url)-1] == ')' && !strings.Contains(url, "(")) {
				url = url[:len(url)-1]
			}
			out.WriteString(html.EscapeString(l[last:at[0]]) + `<a href="` + html.EscapeString(url) + `">` + html.EscapeString(url) + "</a>")
			last = at[0] + len(url)
		}
		out.WriteString(html.EscapeString(l[last:]))
	}
	return out.String() + "</div>"
}

func (o *outgoing) recipients() []string {
	var list []string
	for _, who := range append(append([]Person{}, o.To...), o.Cc...) {
		list = append(list, who.Email)
	}
	return list
}

func NotAddress(text string) owner.Said {
	return owner.Say("gmail.not_address", "“{address}” is not an email address.", "address", text)
}

func (o *outgoing) check() error {
	if len(o.To) == 0 || len(o.To)+len(o.Cc) > 100 {
		return owner.Say("gmail.recipients", "Choose between 1 and 100 recipients.")
	}
	for _, who := range append(append([]Person{o.from}, o.To...), o.Cc...) {
		if !validAddress(who.Email) || !ascii(who.Email) {
			return NotAddress(who.Email)
		}
	}
	if strings.TrimSpace(o.text) == "" && o.file == "" {
		return owner.Say("gmail.no_text", "Write a message first.")
	}
	return nil
}

// write sends the message in RFC 5322 form. It can be called more than once
// and always gives the same bytes.
func (o *outgoing) write(w io.Writer) error {
	id, _, _ := strings.Cut(strings.Trim(o.messageID, "<>"), "@")
	id = regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(id, "")
	inner, outer := "=_"+id, "=_f"+id // "_" never occurs in base64.
	var b bytes.Buffer
	b.WriteString(addresses("From", []Person{o.from}) + addresses("To", o.To))
	if len(o.Cc) > 0 {
		b.WriteString(addresses("Cc", o.Cc))
	}
	b.WriteString(header("Subject", o.Subject))
	b.WriteString("Date: " + o.date.UTC().Format("Mon, 02 Jan 2006 15:04:05 +0000") + "\r\n")
	b.WriteString("Message-ID: " + o.messageID + "\r\n")
	if ids := messageIDs(o.InReplyTo); len(ids) > 0 {
		b.WriteString("In-Reply-To: " + ids[0] + "\r\n")
	}
	if ids := messageIDs(strings.Join(o.References, " ")); len(ids) > 0 {
		b.WriteString(fold("References", strings.Join(ids, " ")))
	}
	b.WriteString("MIME-Version: 1.0\r\n")
	if o.file != "" {
		b.WriteString("Content-Type: multipart/mixed;\r\n boundary=\"" + outer + "\"\r\n\r\n--" + outer + "\r\n")
	}
	if o.text != "" {
		b.WriteString("Content-Type: multipart/alternative;\r\n boundary=\"" + inner + "\"\r\n\r\n")
		for _, body := range [][2]string{{"plain", strings.ReplaceAll(o.text, "\n", "\r\n")}, {"html", toHTML(o.text)}} {
			b.WriteString("--" + inner + "\r\nContent-Type: text/" + body[0] + "; charset=UTF-8\r\nContent-Transfer-Encoding: base64\r\n\r\n")
			if err := encodeLines(&b, strings.NewReader(body[1])); err != nil {
				return err
			}
		}
		b.WriteString("--" + inner + "--\r\n")
		if o.file != "" {
			b.WriteString("--" + outer + "\r\n")
		}
	}
	if _, err := w.Write(b.Bytes()); err != nil || o.file == "" {
		return err
	}
	f, err := os.Open(o.file)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	name := line(filepath.Base(o.file))
	if _, err = io.WriteString(w, fileHeader(name, fileType(name, f))); err != nil {
		return err
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err = encodeLines(w, f); err != nil {
		return err
	}
	_, err = io.WriteString(w, "--"+outer+"--\r\n")
	return err
}

// fileHeader names a file twice: RFC 2231 for every current mail program, and
// a plain name for the few that read nothing else.
func fileHeader(name, kind string) string {
	simple := strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	out := "Content-Type: " + kind + ";\r\n name=\"" + simple + "\"\r\nContent-Transfer-Encoding: base64\r\nContent-Disposition: attachment;\r\n filename=\"" + simple + "\""
	if simple != name {
		// Percent-encoded in segments, so that no line grows past what mail allows.
		rest := percent(name)
		if len(rest) <= 60 {
			out += ";\r\n filename*=UTF-8''" + rest
		} else {
			for i := 0; rest != ""; i++ {
				n := min(len(rest), 54)
				if n < len(rest) {
					for back := 1; back <= 2; back++ {
						if rest[n-back] == '%' {
							n -= back
							break
						}
					}
				}
				prefix := ""
				if i == 0 {
					prefix = "UTF-8''"
				}
				out += fmt.Sprintf(";\r\n filename*%d*=%s%s", i, prefix, rest[:n])
				rest = rest[n:]
			}
		}
	}
	return out + "\r\n\r\n"
}

func percent(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~", c) >= 0 {
			out.WriteByte(c)
		} else {
			fmt.Fprintf(&out, "%%%02X", c)
		}
	}
	return out.String()
}

func fileType(name string, f io.Reader) string {
	kind, _, _ := mime.ParseMediaType(mime.TypeByExtension(strings.ToLower(filepath.Ext(name))))
	if kind == "" {
		var head [512]byte
		n, _ := io.ReadFull(f, head[:])
		kind, _, _ = mime.ParseMediaType(http.DetectContentType(head[:n]))
	}
	return firstOf(kind, "application/octet-stream")
}

func encodeLines(w io.Writer, r io.Reader) error {
	raw := make([]byte, lineWidth/4*3*200)
	var out []byte
	for {
		n, err := io.ReadFull(r, raw)
		out = out[:0]
		for at := 0; at < n; at += lineWidth / 4 * 3 {
			out = base64.StdEncoding.AppendEncode(out, raw[at:min(n, at+lineWidth/4*3)])
			out = append(out, '\r', '\n')
		}
		if _, e := w.Write(out); e != nil {
			return e
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (o *outgoing) size() (int64, error) {
	var n counter
	err := o.write(&n)
	return int64(n), err
}

type counter int64

func (c *counter) Write(b []byte) (int, error) { *c += counter(len(b)); return len(b), nil }
