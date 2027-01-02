package gmail

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Finding the history below a reply. Each mail program marks it in its own way,
// and the ones that do not still write a line or a block of headers above it.

var (
	quoteClasses = set("gmail_quote yahoo_quoted history-quote-wrapper lark-mail-quote-content protonmail_quote tutanota_quote zmail_extra qmbox")
	quoteIDs     = set("appendonsend divRplyFwdMsg isReplyContent isForwardContent mail-editor-reference-message-container ms-outlook-mobile-reference-message reply-intro replySplit")
	forwardLine  = regexp.MustCompile(`(?i)^(?:-{5,}\s*(?:Forwarded message|转发的邮件|轉寄郵件)\s*-{5,}|Begin forwarded message:|-{3,}\s*转发)`)
	ownLine      = set("div p td blockquote section span font")
)

func isBlank(s string) bool {
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) }) == ""
}

func (n *element) blank(w *work) bool {
	return n.walk(func(c *element) bool { return w.spend(1) && c.tag != "img" && isBlank(c.text) })
}

// lead is the beginning of an element as lines.
func (n *element) lead(w *work, reach int) []string {
	var b strings.Builder
	n.walk(func(c *element) bool {
		if c.tag == "br" || blocks[c.tag] {
			b.WriteByte('\n')
		}
		b.WriteString(blanks.ReplaceAllString(c.text, " "))
		return w.spend(1+len(c.text)/50) && b.Len() < reach
	})
	return strings.Split(tidy(strings.ReplaceAll(b.String(), "\u00a0", " ")), "\n")
}

// above finds the words over a child, down from the child that is given back.
func (n *element) above(i, least int, w *work) (lines []string, from int) {
	line, from := "", i
	for k := i - 1; k >= least; k-- {
		c := n.children[k]
		switch {
		case !w.spend(1), blocks[c.tag] && line != "", c.tag == "br" && line != "", c.tag == "blockquote", len(line) > 1200:
			k = least
		case c.blank(w):
			line = " " + line
			if isBlank(line) {
				line = ""
			}
		case blocks[c.tag]:
			lines = c.lead(w, 50_000)
			return lines[max(0, len(lines)-3):], k
		default:
			line, from = strings.Join(c.lead(w, 1200), " ")+" "+line, k
		}
	}
	return []string{tidy(blanks.ReplaceAllString(line, " "))}, from
}

// says tells a line such as "On … wrote:".
func says(lines []string) bool {
	return quoteStart(lines) == 0 && headerKind(lines[0]) == 0 && !separators.MatchString(lines[0]) && strings.Trim(lines[0], "_") != ""
}

// history is one piece of earlier mail: some children of an element.
type history struct {
	in       *element
	from, to int
	rest     bool // All that follows belongs to it.
}

// findQuotes goes through a page until it meets history without an end.
func findQuotes(root *element, w *work) (hits []history) {
	var scan func(n *element) bool
	scan = func(n *element) (end bool) {
		least := 0
		for i, c := range n.children {
			if !w.spend(1) {
				return true
			}
			if c.tag == "" {
				continue
			}
			marked := c.marked()
			switch {
			case quoteIDs[c.attrs["id"]] || slices.Contains(c.classes, "OutlookMessageHeader"):
				hits = append(hits, history{n, i, len(n.children), true})
				return true
			case c.tag == "blockquote":
				// Without its mark, or a line that says who wrote it, it is a quote of anything.
				lines, from := n.above(i, least, w)
				if at := quoteStart(lines); at >= 0 || marked || strings.EqualFold(c.attrs["type"], "cite") {
					if at != 0 && (from >= i || !slices.Contains(n.children[from].classes, "moz-cite-prefix")) {
						from = i
					}
					hits = append(hits, history{n, from, i + 1, false})
					least = i + 1
					continue
				}
			case marked && !c.answered(w):
				hits = append(hits, history{n, i, i + 1, false})
				least = i + 1
				continue
			case !marked && ownLine[c.tag]:
				if lines := c.lead(w, 900); len(lines[0]) >= 4 && quoteStart(lines) == 0 {
					if says(lines) && (c.introduces(w) || n.quoteAfter(i, w)) {
						break // The line belongs to the quote below it, and not what follows that.
					}
					hits = append(hits, history{n, i, len(n.children), true})
					return true
				}
			}
			if scan(c) {
				return true
			}
		}
		return false
	}
	scan(root)
	return hits
}

// answered: in the box that Gmail puts around a quote, somebody wrote below it.
func (n *element) answered(w *work) bool {
	if !slices.Contains(n.classes, "gmail_quote") || forwardLine.MatchString(n.lead(w, 200)[0]) {
		return false
	}
	quoted := false
	for _, c := range n.children {
		if c.tag == "blockquote" {
			quoted = true
		} else if quoted && !c.blank(w) {
			return true
		}
	}
	return false
}

func (n *element) marked() bool {
	return slices.ContainsFunc(n.classes, func(name string) bool { return quoteClasses[name] })
}

// introduces: the line stands in one element with its quote.
func (n *element) introduces(w *work) bool {
	for _, c := range n.children {
		if !c.blank(w) {
			if c.marked() || c.tag == "div" && c.introduces(w) {
				return true
			}
			break
		}
	}
	i := slices.IndexFunc(n.children, func(c *element) bool { return c.tag == "blockquote" })
	if i < 0 {
		return false
	}
	lines, from := n.above(i, 0, w)
	return says(lines) && !slices.ContainsFunc(n.children[:from], func(c *element) bool { return !c.blank(w) })
}

func (n *element) quoteAfter(i int, w *work) bool {
	for _, c := range n.children[i+1:] {
		if !c.blank(w) {
			return c.tag == "blockquote"
		}
	}
	return false
}

// foldQuotes puts the history into <details>, which opens and closes without a
// script. Quotes with an answer below each stay in their place, and a mail that
// is nothing but history stays as it is.
func foldQuotes(root *element, w *work) {
	hits := findQuotes(root, w)
	begins := map[*element]int{} // Each first child of a quote, and which quote.
	inside := map[*element]bool{}
	for i, h := range hits {
		begins[h.in.children[h.from]] = i
		for _, c := range h.in.children[h.from:h.to] {
			inside[c] = true
		}
	}
	first, last := -1, -1 // Written by the sender, counted by the quotes before it.
	at := 0
	var scan func(n *element)
	scan = func(n *element) {
		if i, begins := begins[n]; begins {
			at = i + 1
		}
		if inside[n] {
			return
		}
		if n.tag == "img" || n.tag == "" && !isBlank(n.text) {
			last = at
			if first < 0 {
				first = at
			}
		}
		for _, c := range n.children {
			scan(c)
		}
	}
	scan(root)
	if last < 0 {
		return
	}
	for i := len(hits) - 1; i >= 0; i-- {
		h := hits[i]
		parts := slices.Clone(h.in.children[h.from:h.to])
		if !h.rest && last > i && (first > i || len(hits) > 1) {
			for _, c := range parts {
				c.old = true
			}
			continue
		}
		box := &element{tag: "details", parent: h.in, attrs: map[string]string{"data-cc-stand-quote": "1"}}
		box.add(&element{tag: "summary", attrs: map[string]string{}})
		if forwardLine.MatchString((&element{tag: "div", children: parts}).lead(w, 200)[0]) {
			box.attrs["open"] = "" // Passed on to be read.
		}
		for _, c := range parts {
			box.add(c)
		}
		h.in.children = slices.Replace(h.in.children, h.from, h.to, box)
	}
}
