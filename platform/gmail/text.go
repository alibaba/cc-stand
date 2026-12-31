package gmail

import (
	"bytes"
	"context"
	"io"
	"mime"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html/charset"
)

// Everything in this file reads a stranger's text. Each step goes over its
// input once, left to right, and input sizes are bounded by the caller, so a
// message written to be slow to read takes no longer than any other.

const (
	addressMax   = 320 // RFC 5321: 64 before the "@", 255 after it.
	headerReach  = 20_000
	messageIDMax = 995
	textMax      = 40_000
	quotedMax    = 20_000
	bodyReach    = 400_000 // Bytes of a text part that are looked at.
)

type Person struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email"`
}

func (p Person) String() string {
	if p.Name == "" {
		return p.Email
	}
	return p.Name + " <" + p.Email + ">"
}

// clean drops what a text column or a terminal should never see: NUL and other
// controls, invalid UTF-8, and the marks that reverse the direction of text,
// with which a name can be made to read as another.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == utf8.RuneError, unicode.IsControl(r), r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0xfeff:
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
}

func line(s string) string { return strings.Join(strings.Fields(clean(s)), " ") }

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

var words = mime.WordDecoder{CharsetReader: func(label string, r io.Reader) (io.Reader, error) {
	return charset.NewReaderLabel(label, r)
}}

// headerText decodes RFC 2047 words. The API and IMAP both hand over headers as written.
func headerText(s string) string {
	s = cut(s, headerReach)
	if d, err := words.DecodeHeader(s); err == nil {
		s = d
	}
	return line(s)
}

// decodeText turns the bytes of a text part into UTF-8. A declared charset is
// only followed where the bytes are not already valid UTF-8, since Gmail's API
// converts some parts and leaves their header as it was.
func decodeText(b []byte, label string) string { return decodeUpTo(b, label, bodyReach) }

func decodeUpTo(b []byte, label string, reach int) string {
	if len(b) > reach {
		b = b[:reach]
		for i := 0; i < 3 && len(b) > 0 && !utf8.Valid(b[max(0, len(b)-4):]); i++ {
			b = b[:len(b)-1]
		}
	}
	stateful := strings.HasPrefix(strings.ToLower(label), "iso-2022-") && bytes.IndexByte(b, 0x1b) >= 0
	if stateful || !utf8.Valid(b) {
		if label == "" {
			label = "windows-1252"
		}
		if r, err := charset.NewReaderLabel(label, bytes.NewReader(b)); err == nil {
			if d, err := io.ReadAll(r); err == nil {
				b = d
			}
		}
	}
	return strings.ReplaceAll(strings.ReplaceAll(string(b), "\r\n", "\n"), "\r", "\n")
}

func validAddress(s string) bool {
	local, domain, ok := strings.Cut(s, "@")
	return ok && local != "" && len(s) <= addressMax && strings.Contains(domain, ".") &&
		!strings.HasPrefix(domain, ".") && !strings.HasSuffix(domain, ".") && !strings.Contains(domain, "..") &&
		!strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r == 0x7f || strings.ContainsRune("<>()[]\\,;:\"", r) }) &&
		!strings.Contains(domain, "@") && s == clean(s)
}

// ParseAddress reads one address typed by the owner, alone or as "Name <address>".
func ParseAddress(s string) (Person, bool) {
	list := people(s)
	if len(list) != 1 {
		return Person{}, false
	}
	return list[0], true
}

// people reads a From, To, Cc or Reply-To value: names, addresses, groups and
// comments, each address once.
func people(value string) []Person {
	value = cut(value, headerReach)
	out := []Person{}
	seen := map[string]bool{}
	var name, addr, comment strings.Builder
	quoted, angle, depth := false, false, 0
	flush := func() {
		email, label := addr.String(), name.String()
		if email == "" {
			// A bare address, possibly followed by "(Name)".
			for _, w := range strings.Fields(label) {
				if strings.Contains(w, "@") {
					email, label = w, comment.String()
				}
			}
		}
		email = strings.ToLower(strings.Trim(strings.TrimSpace(email), "'"))
		if validAddress(email) && !seen[email] {
			seen[email] = true
			label = strings.Trim(headerText(label), "' ")
			if strings.EqualFold(label, email) {
				label = ""
			}
			out = append(out, Person{cut(label, 200), email})
		}
		name.Reset()
		addr.Reset()
		comment.Reset()
		angle, depth = false, 0
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case quoted && c == '\\' && i+1 < len(value):
			i++
			name.WriteByte(value[i])
		case c == '"' && !angle && depth == 0:
			quoted = !quoted
		case quoted:
			name.WriteByte(c)
		case c == '(' && !angle:
			depth++
		case c == ')' && depth > 0:
			depth--
		case depth > 0:
			comment.WriteByte(c)
		case c == '<':
			angle = true
			addr.Reset()
		case c == '>':
			angle = false
		case c == ',' || c == ';':
			flush()
		case c == ':' && !angle && !strings.Contains(name.String(), "@"):
			name.Reset() // A group's name.
		case angle:
			addr.WriteByte(c)
		default:
			name.WriteByte(c)
		}
	}
	flush()
	return out
}

var messageID = regexp.MustCompile(`<[^<>\s]+>`)

func messageIDs(value string) []string {
	ids := []string{}
	for _, id := range messageID.FindAllString(cut(value, headerReach), 200) {
		if len(id) <= messageIDMax && id == clean(id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// lower changes ASCII letters alone, so that an index into it is one into s.
func lower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

var blankRuns = regexp.MustCompile(`\n{3,}`)

func tidy(s string) string {
	lines := strings.Split(clean(s), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.TrimSpace(blankRuns.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
}

// Attribution lines that introduce the quoted thread. The word is looked for
// first: a pattern is only tried on a line that can match it.
var attributions = []struct {
	word string
	line *regexp.Regexp
}{
	{"wrote:", regexp.MustCompile(`(?i)^On\b.{4,300}\bwrote:$`)}, // Gmail, Apple Mail, Outlook for Mac
	{"écrit", regexp.MustCompile(`(?i)^Le\b.{4,300}\ba écrit\s?:$`)},
	{"schrieb", regexp.MustCompile(`(?i)^Am\b.{4,300}\bschrieb.{0,120}:$`)},
	{"escribi", regexp.MustCompile(`(?i)^El\b.{4,300}\bescribió:$`)},
	{"escreveu:", regexp.MustCompile(`(?i)^Em\b.{4,300}\bescreveu:$`)},
	{"scritto:", regexp.MustCompile(`(?i)^Il\b.{4,300}\bha scritto:$`)},
	{"schreef", regexp.MustCompile(`(?i)^Op\b.{4,300}\bschreef.{0,120}:$`)},
	// Gmail in Chinese: "Maya <maya@x.example> 于2026年11月4日周三 10:00写道："
	{"写道", regexp.MustCompile(`^.{0,200}(?:于|在).{4,200}写道[:：]$`)},
	{"寫道", regexp.MustCompile(`^.{0,200}(?:於|在).{4,200}寫道[:：]$`)},
	{"メール", regexp.MustCompile(`^.{4,300}のメール[:：]$`)},
}
var separators = regexp.MustCompile(`(?i)^(?:-{2,}\s*(?:Original Message|原始邮件|原始郵件)\s*-{2,}|-{5,}\s*(?:Forwarded message|转发的邮件)\s*-{5,}|Begin forwarded message:|-{3,}\s*(?:回复的原邮件|原始邮件)\s*-{3,})$`)

// headerKind sorts the lines of a header block that a mail program copied into
// the text, in the languages of the app and a few more: 'f' From, 'd' the date, 's' subject, 't' To, 'c' Cc.
func headerKind(line string) byte {
	name, _, ok := strings.Cut(strings.Replace(cut(line, 60), "：", ":", 1), ":")
	if !ok {
		return 0
	}
	switch strings.ToLower(strings.TrimSpace(strings.Trim(name, "* "))) {
	case "from", "发件人", "寄件者", "von", "de", "da", "van", "差出人", "보낸 사람":
		return 'f'
	case "sent", "date", "发送时间", "日期", "寄件日期", "gesendet", "datum", "envoyé", "enviado", "enviado el", "fecha", "data", "inviato", "verzonden", "送信日時", "보낸 날짜":
		return 'd'
	case "subject", "主题", "主旨", "betreff", "objet", "asunto", "assunto", "oggetto", "onderwerp", "件名", "제목":
		return 's'
	case "to", "收件人", "收件者", "an", "à", "para", "a", "aan", "宛先", "받는 사람":
		return 't'
	case "cc", "抄送", "副本", "kopie":
		return 'c'
	}
	return 0
}

func quoteStart(lines []string) int {
	kinds := make([]byte, len(lines))
	for i, l := range lines {
		kinds[i] = headerKind(strings.TrimSpace(l))
	}
	follows := func(from, to int, kind string) bool {
		for i := from; i < min(to, len(lines)); i++ {
			if kinds[i] != 0 && strings.IndexByte(kind, kinds[i]) >= 0 {
				return true
			}
		}
		return false
	}
	for i := range lines {
		l := strings.TrimSpace(lines[i])
		if l == "" || len(l) > 1000 {
			continue
		}
		// Clients wrap a long attribution over up to three lines. The shortest match wins.
		if strings.HasSuffix(l, ":") || strings.HasSuffix(l, "：") {
			joined := ""
			for start := i; start >= 0 && start > i-3; start-- {
				part := strings.TrimSpace(lines[start])
				if part == "" || len(joined)+len(part) > 1200 {
					break
				}
				joined = strings.TrimSpace(part + " " + joined)
				low := lower(joined)
				for _, a := range attributions {
					if strings.Contains(low, a.word) && a.line.MatchString(joined) {
						return start
					}
				}
			}
		}
		if (l[0] == '-' || l[0] == 'B' || l[0] == 'b') && separators.MatchString(l) ||
			len(l) >= 10 && strings.Trim(l, "_") == "" && follows(i+1, i+3, "fdstc") ||
			kinds[i] == 'f' && follows(i+1, i+5, "d") && follows(i+1, i+12, "s") {
			return i
		}
	}
	return -1
}

// stripQuotedReply keeps what the sender newly wrote. A message that is
// nothing but a quote is shown whole.
func stripQuotedReply(text string) (fresh, quoted string) {
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), "\n")
	end := quoteStart(lines)
	if end < 0 {
		end = len(lines)
	}
	var keep, old []string
	for _, l := range lines[:end] {
		if strings.HasPrefix(strings.TrimLeft(l, " \t"), ">") {
			old = append(old, l)
		} else {
			keep = append(keep, l)
		}
	}
	fresh = tidy(strings.Join(keep, "\n"))
	if fresh == "" {
		return tidy(text), ""
	}
	return fresh, tidy(strings.Join(append(old, lines[end:]...), "\n"))
}

func collapse(s string) string { return strings.Join(strings.Fields(s), " ") }

// unflow joins the lines that a mail program broke only for the way (RFC 3676).
func unflow(s string) string {
	var out strings.Builder
	depth, open := 0, false
	for _, l := range strings.Split(s, "\n") {
		text := strings.TrimLeft(l, ">")
		quoted := len(l) - len(text)
		text = strings.TrimPrefix(text, " ")
		if out.Len() > 0 && (!open || quoted != depth) {
			out.WriteByte('\n')
		}
		if !open || quoted != depth {
			out.WriteString(strings.Repeat(">", quoted))
			if quoted > 0 {
				out.WriteByte(' ')
			}
		}
		out.WriteString(text)
		depth, open = quoted, strings.HasSuffix(text, " ") && text != "-- "
	}
	return out.String()
}

var plainAddress = regexp.MustCompile(`(?i)https?://[^\s<>"]{1,300}|(?:mailto:)?[\w.+-]{1,64}@(?:[a-z0-9-]{1,63}\.){1,10}[a-z0-9-]{1,63}`)

// spelledOut lists the addresses in a plain text as a link has them.
func spelledOut(plain string) map[string]bool {
	out := map[string]bool{}
	for _, found := range plainAddress.FindAllString(plain, 1000) {
		if !strings.Contains(found, "://") {
			out["mailto:"+strings.TrimPrefix(strings.ToLower(found), "mailto:")] = true
			continue
		}
		// A bracket or a mark at the end belongs to the address or to the sentence.
		for _, one := range []string{found, strings.TrimRight(found, ".,;:!?'*_"), strings.TrimRight(found, ".,;:!?'*_)]}")} {
			if u := webAddress(one); u != nil && len(u.String()) <= 300 {
				out[u.String()] = true
			}
		}
	}
	return out
}

// bodyText is what the app, its search and Stand read of a mail. Where a mail
// has a page, it is the page's words that a reader sees, because they are what
// the owner has in front of him. Another form of the mail may say anything. Of
// the plain one only the addresses are taken of links that he sees, so that a
// link to a meeting can be found and used.
func bodyText(ctx context.Context, plainPart, htmlPart string) (text, quoted string, truncated bool) {
	r, read := (*reader)(nil), false
	if htmlPart != "" {
		r, read = readPage(ctx, htmlPart, nil, spelledOut(plainPart))
	}
	if read && (r.out.Seen+r.out.Quoted != "" || len(r.out.Pictures) > 0 || strings.TrimSpace(plainPart) == "") {
		text, quoted, truncated = r.out.Seen, r.out.Quoted, r.out.Truncated || len(htmlPart) >= bodyReach
		if quoted == "" {
			text, quoted = stripQuotedReply(text)
		}
		if text == "" {
			text, quoted = quoted, ""
		}
		if r.out.Unstyled && text != "" {
			text = unstyledNote + "\n\n" + text
		}
	} else {
		text, quoted = stripQuotedReply(plainPart)
		truncated = len(plainPart) >= bodyReach
	}
	truncated = truncated || len(text) > textMax || len(quoted) > quotedMax
	return cut(text, textMax), cut(quoted, quotedMax), truncated
}

// Whoever reads the words of such a mail, the owner or Stand, reads this first.
const unstyledNote = "(This mail's style sheet was too long to follow. Its sender may have hidden some of these words.)"
