package gmail

import (
	"context"
	"encoding/base64"
	"fmt"
	stdhtml "html"
	"maps"
	"math"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

// A mail as its sender made it. The input is a stranger's: it is parsed as a
// browser would, copied element by element from a list of what a mail may hold,
// and written out again. Nothing of the original text is passed on unread.

const (
	htmlReach   = 4 << 20 // Bytes of an HTML part that are shown.
	elementsMax = 60_000
	picturesMax = 500
	dataPicture = 3 << 20
	tokensMax   = 200_000 // Tags and texts of a page.
)

type element struct {
	tag, text string // A text node has no tag.
	unseen    bool   // Text that is in the page, and that no reader sees.
	old       bool   // History that stays in its place, because an answer follows.
	attrs     map[string]string
	classes   []string
	style     []declaration
	children  []*element
	parent    *element
}

func (n *element) add(c *element) { c.parent = n; n.children = append(n.children, c) }

// walk goes through an element in the order of its text until visit says stop.
func (n *element) walk(visit func(*element) bool) bool {
	if !visit(n) {
		return false
	}
	for _, c := range n.children {
		if !c.walk(visit) {
			return false
		}
	}
	return true
}

// Picture is one picture of a mail. Only its number reaches the client.
type Picture struct {
	Part string // Inside the mail: a MIME part.
	Data []byte // Inside the text itself.
	URL  string // On the internet.
}

// Content is a mail made ready to show.
type Content struct {
	HTML string
	// Sheet says that the sender chose colours, which need the light ground they were made for.
	Sheet     bool
	Pictures  []Picture
	Remote    int // Pictures on the internet, without the trackers.
	Trackers  int
	Truncated bool
	// Unstyled says that the style sheet took too long to follow and was left
	// out, so that words which it hid may show.
	Unstyled bool
	// Seen is the text a reader of the HTML sees, Quoted the history in it.
	Seen, Quoted string
}

var (
	// Dropped with everything in them.
	dropped = set("script style title meta link base head iframe frame frameset noframes object embed applet param svg math template audio video source track canvas select option optgroup datalist textarea input map area dialog slot xmp plaintext listing noembed portal fencedframe progress meter")
	kept    = set(`a abbr acronym address article aside b bdi big blockquote br caption center cite code col colgroup dd del dfn dir div dl dt em
		figcaption figure font footer h1 h2 h3 h4 h5 h6 header hr i img ins kbd li main mark menu nav ol p pre q rt ruby s samp section small span strike strong
		sub sup table tbody td tfoot th thead time tr tt u ul var wbr`)
	void = set("br col hr img wbr")
	// Each attribute with what its value may be.
	plainAttrs = map[string]*regexp.Regexp{
		"align": word, "valign": word, "dir": word, "type": regexp.MustCompile(`^[\w-]{1,20}$`), "nowrap": word, "start": signed, "value": signed, "scope": word,
		"width": size, "height": size, "border": size, "cellpadding": size, "cellspacing": size, "colspan": size, "rowspan": size, "hspace": size, "vspace": size,
		"size": signed, "face": regexp.MustCompile(`^[\p{L}\p{N} ,'"_-]{1,200}$`), "lang": regexp.MustCompile(`^[\w-]{1,20}$`), "reversed": word,
		"id": regexp.MustCompile(`^[\w:.-]{1,200}$`),
	}
	word       = regexp.MustCompile(`^[a-zA-Z-]{0,20}$`)
	size       = regexp.MustCompile(`^\d{1,4}(?:\.\d{1,4})?(?:%|px|pt)?$`)
	signed     = regexp.MustCompile(`^[+-]?\d{1,4}$`)
	classNames = regexp.MustCompile(`^[a-zA-Z_][\w-]{0,100}$`)
	dataURL    = regexp.MustCompile(`(?i)^data:image/(?:png|jpe?g|gif|webp);base64,`)
)

func set(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(s) {
		out[w] = true
	}
	return out
}

type reader struct {
	out   Content
	count int
	cids  map[string]string // Content-ID to part.
	sheet strings.Builder
	root  *element
	rules []rule
	work  *work
	named map[string]bool // Addresses to write after the words of the links that have them.
}

// readPage reads a page and works out what is seen of it. The app and the text
// that Stand reads both come from here, so that one has the words of the other.
// named holds the addresses that the plain part of the mail spells out.
func readPage(ctx context.Context, page string, cids map[string]string, named map[string]bool) (*reader, bool) {
	long := len(page) > htmlReach
	page = cut(page, htmlReach)
	for _, unstyled := range []bool{false, true} {
		r := &reader{cids: cids, named: maps.Clone(named), work: &work{ctx: ctx, left: styleSteps}}
		r.out.Truncated, r.out.Unstyled = long, unstyled
		if !r.parse(page) {
			return nil, false
		}
		if unstyled {
			// What the elements themselves say takes no longer than the page is long.
			r.rules, r.work.left = nil, math.MaxInt
		}
		foldQuotes(r.root, &work{ctx: ctx, left: foldSteps})
		if !r.steady() {
			return nil, false
		}
		if r.prune() {
			return r, true
		}
		if ctx.Err() != nil {
			return nil, false
		}
	}
	return nil, false
}

// parse copies the allowed part of a page. Its root is a div with what the
// body element said about colours.
func (r *reader) parse(page string) bool {
	doc, short := document(page)
	if doc == nil {
		return false
	}
	r.out.Truncated = r.out.Truncated || short
	r.root = &element{tag: "div", attrs: map[string]string{}, classes: []string{bodyClass}}
	r.copy(doc, r.root)
	r.rules = styleRules(r.sheet.String(), nil)
	return true
}

// document parses a page as a browser does.
func document(page string) (doc *html.Node, short bool) {
	page, short = calm(page)
	doc, err := html.ParseWithOptions(strings.NewReader(page), html.ParseOptionEnableScripting(false))
	if err != nil {
		// Elements nested deeper than the parser follows, as after years of replies.
		doc, _ = html.ParseWithOptions(strings.NewReader(flatten(page)), html.ParseOptionEnableScripting(false))
	}
	return doc, short
}

var (
	formatting = set("a b big code em font i nobr s small strike strong tt u")
	cells      = set("td th caption")
	walls      = set("table td th caption object applet marquee template select")
)

// calm takes out what makes a small page a huge one. A browser opens every
// element for the look of words that was not closed again and again, with all
// its attributes, in each paragraph that follows. How many are open is counted
// here, too high rather than too low, and the page ends where they cost too much.
func calm(page string) (out string, short bool) {
	const openMax, costMax = 100, 1_500_000
	type opened struct {
		name string
		wall bool // Closed neither from outside nor from inside.
		cost int
	}
	var open []opened
	count, cost, at := 0, 0, 0
	shut := func(from int, b *strings.Builder) {
		for i := len(open) - 1; i >= from; i-- {
			if !open[i].wall {
				b.WriteString("</" + open[i].name + ">")
				count -= open[i].cost
			}
		}
		open = open[:from]
	}
	wall := func() int { return lastIndex(open, func(o opened) bool { return o.wall }) }
	z := html.NewTokenizer(strings.NewReader(page))
	var b strings.Builder
	skip := false // Until the end of a style sheet that comes too late.
	for tokens := 0; ; tokens++ {
		kind, raw := z.Next(), z.Raw()
		if kind == html.ErrorToken {
			return b.String(), false
		}
		if cost += count; tokens > tokensMax || cost > costMax {
			return b.String(), true
		}
		late := at > styleFrom
		at += len(raw)
		if kind != html.StartTagToken && kind != html.EndTagToken && kind != html.SelfClosingTagToken {
			if !skip {
				b.Write(raw)
			}
			continue
		}
		tag := string(raw) // The tokenizer uses its memory again.
		low, more := z.TagName()
		name := string(low)
		if kind == html.EndTagToken {
			if skip && name == "style" {
				skip = false
				continue
			}
			top := wall()
			switch {
			case name == "svg" || name == "math":
				tag, name = "</object>", "object"
				if top >= 0 && open[top].name == name {
					shut(top, &b)
				}
			case formatting[name]:
				for i := len(open) - 1; i > top; i-- {
					if open[i].name == name {
						count -= open[i].cost
						open = slices.Delete(open, i, i+1)
						break
					}
				}
			case walls[name]:
				if name == "table" && top > 0 && cells[open[top].name] {
					top = lastIndex(open[:top], func(o opened) bool { return o.wall })
				}
				if top >= 0 && open[top].name == name {
					shut(top, &b)
				}
			}
			b.WriteString(tag)
			continue
		}
		attributes := 0
		for more {
			_, _, more = z.TagAttr()
			attributes++
		}
		switch {
		case name == "noscript":
			z.NextIsNotRawText()
		case name == "svg" || name == "math":
			// Drawings have rules of their own for what a tag means, and none is shown.
			if kind == html.SelfClosingTagToken {
				continue
			}
			tag, name = "<object>", "object"
		case late && (name == "style" || name == "body" || name == "html"):
			skip = name == "style"
			continue
		}
		if walls[name] {
			if top := wall(); top >= 0 && cells[name] && cells[open[top].name] {
				shut(top, &b)
			}
			open = append(open, opened{name, true, 0})
		} else if formatting[name] {
			if i := lastIndex(open, func(o opened) bool { return o.wall || o.name == "a" }); name == "a" && i >= 0 && !open[i].wall {
				count -= open[i].cost // The next link ends the one before.
				open = slices.Delete(open, i, i+1)
			}
			if len(open) > openMax {
				continue
			}
			open = append(open, opened{name, false, 1 + attributes/2})
			count += 1 + attributes/2
		}
		b.WriteString(tag)
	}
}

func lastIndex[T any](list []T, is func(T) bool) int {
	for i := len(list) - 1; i >= 0; i-- {
		if is(list[i]) {
			return i
		}
	}
	return -1
}

const deepest = 400

// flatten leaves out the boxes that lie deeper than the parser goes. What is in
// them stays.
func flatten(page string) string {
	z := html.NewTokenizer(strings.NewReader(page))
	var out strings.Builder
	var open []bool // Whether each open element is written.
	for {
		kind := z.Next()
		raw := z.Raw()
		switch kind {
		case html.ErrorToken:
			return out.String()
		case html.StartTagToken:
			name, _ := z.TagName()
			if !void[string(name)] {
				if open = append(open, len(open) < deepest); len(open) > deepest {
					continue
				}
			}
		case html.EndTagToken:
			if n := len(open); n > 0 {
				written := open[n-1]
				if open = open[:n-1]; !written {
					continue
				}
			}
		}
		out.Write(raw)
	}
}

func (r *reader) copy(from *html.Node, into *element) {
	for n := from.FirstChild; n != nil; n = n.NextSibling {
		if r.count++; r.count > elementsMax {
			r.out.Truncated = true
			return
		}
		switch n.Type {
		case html.TextNode:
			if text := clean(n.Data); text != "" {
				into.add(&element{text: text})
			}
		case html.ElementNode:
			if n.Data == "style" && n.Namespace == "" {
				if n.FirstChild != nil && r.sheet.Len() < styleReach {
					r.sheet.WriteString(n.FirstChild.Data + "\n")
				}
				continue
			}
			if n.Namespace != "" || dropped[n.Data] && n.Data != "head" {
				continue
			}
			switch {
			case n.Data == "head":
				r.styles(n)
			case n.Data == "body":
				r.attributes(n, into)
				r.copy(n, into)
			case kept[n.Data]:
				e := &element{tag: n.Data, attrs: map[string]string{}}
				if r.attributes(n, e) {
					into.add(e)
					r.copy(n, e)
				}
			default:
				// An unknown element, a form or a custom one: what is in it counts. What
				// the sender lets his reader open is open here.
				block := n.Data == "button" || n.Data == "form" || n.Data == "fieldset" || n.Data == "details" || n.Data == "summary"
				if block || slices.ContainsFunc(n.Attr, func(a html.Attribute) bool { return a.Key == "style" || a.Key == "class" || a.Key == "hidden" }) {
					e := &element{tag: map[bool]string{true: "div", false: "span"}[block], attrs: map[string]string{}}
					r.attributes(n, e)
					into.add(e)
					r.copy(n, e)
					continue
				}
				r.copy(n, into)
			}
		default:
			if n.Type == html.DocumentNode {
				r.copy(n, into)
			}
		}
	}
}

func (r *reader) styles(head *html.Node) {
	for n := head.FirstChild; n != nil; n = n.NextSibling {
		if n.Type == html.ElementNode && n.Data == "style" && n.FirstChild != nil && r.sheet.Len() < styleReach {
			r.sheet.WriteString(n.FirstChild.Data + "\n")
		}
	}
}

func (r *reader) attributes(n *html.Node, e *element) bool {
	raw := map[string]string{}
	for _, a := range n.Attr {
		if _, twice := raw[a.Key]; !twice && a.Namespace == "" {
			raw[a.Key] = a.Val
		}
	}
	for name, allowed := range plainAttrs {
		if v, ok := raw[name]; ok && allowed.MatchString(strings.TrimSpace(v)) && (name != "id" || strings.TrimSpace(v) != mailID) {
			e.attrs[name] = strings.TrimSpace(v)
		}
	}
	for _, name := range strings.Fields(cut(raw["class"], 2000)) {
		if len(e.classes) < 60 && classNames.MatchString(name) && !strings.HasPrefix(name, "cc-stand-") {
			e.classes = append(e.classes, name)
		}
	}
	for attr, property := range map[string]string{"bgcolor": "background-color", "color": "color", "text": "color"} {
		if c, ok := parseColour(raw[attr]); ok && raw[attr] != "" && (attr != "text" || n.Data == "body") {
			e.style = append(e.style, declaration{property, c.String(), false})
		}
	}
	list, ground := declarations(raw["style"])
	e.style = append(e.style, list...)
	if _, hidden := raw["hidden"]; hidden {
		e.style = append(e.style, declaration{"display", "none", true})
	}
	if ground = firstOf(ground, raw["background"]); ground != "" && n.Data != "img" {
		if i := r.picture(ground, false); i >= 0 {
			e.attrs["data-cc-stand-ground"] = fmt.Sprint(i)
		}
	}
	switch n.Data {
	case "a":
		r.link(raw["href"], e)
	case "img":
		small := func(name string) bool {
			px, ok := pixels(strings.TrimSuffix(strings.TrimSpace(raw[name]), "px") + "px")
			return ok && px <= 2
		}
		for _, d := range e.style {
			px, ok := pixels(d.value)
			if (d.name == "width" || d.name == "height" || d.name == "max-width" || d.name == "max-height") && ok && px <= 2 && raw[d.name] == "" {
				raw[d.name] = "1"
			}
			if d.name == "display" && d.value == "none" {
				raw["width"], raw["height"] = "1", "1"
			}
		}
		if alt := line(cut(raw["alt"], 1000)); alt != "" {
			e.attrs["alt"] = alt
		}
		i := r.picture(raw["src"], small("width") && small("height"))
		if i < 0 {
			return false
		}
		e.attrs["data-cc-stand-picture"] = fmt.Sprint(i)
	}
	return true
}

// picture notes one picture and returns its number, or -1 for a tracker and
// for what is no picture.
func (r *reader) picture(address string, tiny bool) int {
	address = strings.TrimSpace(address)
	var p Picture
	switch low := strings.ToLower(cut(address, 40)); {
	case strings.HasPrefix(low, "cid:"):
		id, err := url.PathUnescape(address[4:])
		if err != nil {
			id = address[4:]
		}
		p.Part = r.cids[strings.Trim(id, "<>")]
	case strings.HasPrefix(low, "data:"):
		if hit := dataURL.FindString(address); hit != "" && len(address) < dataPicture {
			p.Data, _ = base64.StdEncoding.DecodeString(strings.Join(strings.Fields(address[len(hit):]), ""))
		}
	default:
		u := webAddress(address)
		if u == nil {
			return -1
		}
		if tiny || tracks(u) {
			r.out.Trackers++
			return -1
		}
		p.URL = u.String()
	}
	if p.Part == "" && p.Data == nil && p.URL == "" || len(r.out.Pictures) >= picturesMax {
		return -1
	}
	if i := slices.IndexFunc(r.out.Pictures, func(q Picture) bool { return p.Data == nil && q.URL == p.URL && q.Part == p.Part && q.Data == nil }); i >= 0 {
		return i
	}
	if p.URL != "" {
		r.out.Remote++
	}
	r.out.Pictures = append(r.out.Pictures, p)
	return len(r.out.Pictures) - 1
}

// webAddress reads an http or https address the way a browser does: blanks and
// controls inside do not count, a name and password are left out.
func webAddress(s string) *url.URL {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(cut(s, 8000)))
	if strings.HasPrefix(s, "//") {
		s = "https:" + s
	}
	s = strings.ReplaceAll(s, " ", "%20")
	u, err := url.Parse(s)
	if err != nil {
		// A stray "%" in the query is common in mail.
		if u, err = url.Parse(strayPercent.ReplaceAllString(s, "%25$1")); err != nil {
			return nil
		}
	}
	u.Scheme = strings.ToLower(u.Scheme)
	host, err := idna.Lookup.ToASCII(u.Hostname())
	if u.Scheme != "http" && u.Scheme != "https" || u.Opaque != "" || err != nil || host == "" || strings.ContainsAny(host, "%\\\"'<> ") {
		return nil
	}
	if port := u.Port(); port != "" {
		host += ":" + port
	}
	u.Host, u.User = strings.ToLower(host), nil
	return u
}

var strayPercent = regexp.MustCompile(`%([^0-9a-fA-F]|[0-9a-fA-F][^0-9a-fA-F]|.?$)`)

func (r *reader) link(address string, e *element) {
	address = strings.TrimSpace(address)
	if strings.HasPrefix(address, "#") {
		if id := address[1:]; plainAttrs["id"].MatchString(id) {
			e.attrs["href"] = "#" + id
		}
		return
	}
	if len(address) > 7 && strings.EqualFold(address[:7], "mailto:") {
		to, query, _ := strings.Cut(address[7:], "?")
		to, err := url.PathUnescape(to)
		if err != nil {
			return
		}
		var list []string
		for _, one := range strings.Split(to, ",") {
			if one = strings.TrimSpace(one); validAddress(one) {
				list = append(list, one)
			}
		}
		if len(list) == 0 {
			return
		}
		e.attrs["href"] = "mailto:" + strings.Join(list, ",")
		if q, err := url.ParseQuery(query); err == nil && q.Get("subject") != "" {
			e.attrs["href"] += "?subject=" + url.PathEscape(cut(line(q.Get("subject")), 300))
		}
		return
	}
	if u := webAddress(address); u != nil {
		e.attrs["href"] = u.String()
	}
}

// site is the part of a host that somebody registered.
func site(host string) string {
	host, _, _ = strings.Cut(strings.ToLower(host), ":")
	if s, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		return s
	}
	return host
}

var (
	lookAlikes = strings.NewReplacer("\u3002", ".", "\uff0e", ".", "\u2024", ".", "\uff61", ".", "\uff0f", "/", "\uff1a", ":", "\uff20", "@")
	siteName   = regexp.MustCompile(`^(?:[\p{L}\p{N}](?:[\p{L}\p{N}-]*[\p{L}\p{N}])?\.)+(?:\p{L}{2,24}|xn--[a-zA-Z0-9-]{2,59})$`)
	fileName   = regexp.MustCompile(`(?i)\.(?:md|zip|mov|sh|py|rs|pl|ps|cc|so)$`)
)

// address reads the site or the mail address that the words of a link name, if
// they name one.
func address(words string) (name, host string) {
	words = lookAlikes.Replace(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, words))
	first := true
	for _, word := range strings.FieldsFunc(words, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("<>()[]{}\"'|,;\u00ab\u00bb\u201c\u201d\u2018\u2019", r)
	}) {
		word = strings.TrimFunc(word, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
		if word == "" {
			continue
		}
		low := strings.ToLower(word)
		web := false
		for _, scheme := range []string{"https:", "http:"} {
			if rest, found := strings.CutPrefix(low, scheme); found {
				low, web = strings.TrimLeft(rest, "/"), true
			}
		}
		if !web && validAddress(low) {
			_, host, _ = strings.Cut(low, "@")
			return low, host
		}
		host, path, _ := strings.Cut(low, "/")
		host, _, _ = strings.Cut(host, "?")
		host, _, _ = strings.Cut(host, "#")
		host = host[strings.LastIndexByte(host, '@')+1:]
		host, _, _ = strings.Cut(host, ":")
		web = web || path != "" || strings.HasPrefix(host, "www.")
		if (web || first && !fileName.MatchString(host)) && siteName.MatchString(host) {
			if ascii, err := idna.Lookup.ToASCII(host); err == nil {
				if _, known := publicsuffix.PublicSuffix(ascii); known {
					return host, ascii
				}
			}
		}
		first = false
	}
	return "", ""
}

// misnamed marks the links whose words name another site than the one they
// lead to.
func misnamed(root *element) {
	root.walk(func(n *element) bool {
		href := n.attrs["href"]
		if n.tag != "a" || href == "" || href[0] == '#' {
			return true
		}
		says, host := address(cut(n.words(), 500))
		if says == "" {
			return true
		}
		if to, mail := strings.CutPrefix(href, "mailto:"); mail {
			to, _, _ = strings.Cut(to, "?")
			_, domain, _ := strings.Cut(to, "@")
			if strings.Contains(says, "@") && !strings.EqualFold(says, to) || !strings.Contains(says, "@") && site(host) != site(domain) {
				n.attrs["data-cc-stand-says"] = says
			}
		} else if u, err := url.Parse(href); err == nil && site(host) != site(u.Host) {
			n.attrs["data-cc-stand-says"] = says
		}
		return true
	})
}

// words joins the text of an element.
func (n *element) words() string {
	var b strings.Builder
	n.walk(func(c *element) bool {
		if c.tag == "br" {
			b.WriteByte(' ')
		}
		if !c.unseen {
			b.WriteString(c.text)
		}
		return b.Len() < 4000
	})
	return b.String()
}

// Known addresses of pictures that only report an opened mail. The first list
// is of hosts, the second of host and path.
var (
	trackerHosts = set(`mailtrack.io mailfoogae.appspot.com t.yesware.com t.yeswaretracking.com pixel.watch bl-1.com signals.hubspot.com t.sidekickopen01.com
		t.sidekickopen02.com t.sidekickopen04.com t.sidekickopen07.com t.signaux.com track.getsidekick.com t.senal.com sidekickopen.com tracking.cirrusinsight.com
		track.saleshandy.com open.mkt.saleshandy.com track.customer.io mailstat.us my-email-signature.link ping.answerbook.com email81.com yamm-track.appspot.com
		api.mixpanel.com google-analytics.com www.google-analytics.com ssl.google-analytics.com stats.g.doubleclick.net ad.doubleclick.net googleads.g.doubleclick.net
		bat.bing.com pixel.facebook.com pixel.mathtag.com sb.scorecardresearch.com b.scorecardresearch.com pi.pardot.com go.pardot.com mktoresp.com
		email-analytics.com emltrk.com trk.klclick.com ctrk.klclick1.com open.convertkit-mail.com open.convertkit-mail2.com
		tr.cloudmagic.com read.boxbe.com zmail-tracking.com tk0x1.com r.superhuman.com track.mixmax.com email.mixmax.com`)
	trackerPaths = regexp.MustCompile(`(?i)/(?:wf/open|track/open(?:\.php)?|e/o/|open\.aspx|email_open_log|opens?/v?\d*/?track|o\.gif|pixel\.(?:gif|png)|spacer/track|trk/open|tracking/open|email/open|emailopen|mail_open|1x1\.(?:gif|png)|gp/r\.html|imp\?|oo/|wp-content/plugins/[^/]+/includes/track)|/(?:track|open|pixel|beacon)\.(?:gif|png|jpg|php|ashx|aspx)(?:$|\?)`)
)

func tracks(u *url.URL) bool {
	host := u.Hostname()
	for h := host; h != ""; _, h, _ = strings.Cut(h, ".") {
		if trackerHosts[h] {
			return true
		}
	}
	return trackerPaths.MatchString(path.Clean("/"+u.Path)+map[bool]string{true: "/"}[strings.HasSuffix(u.Path, "/")]) || trackerPaths.MatchString(u.EscapedPath()+"?"+u.RawQuery)
}

// steady reads the page once more, as it will be written, until it stays the
// same. A browser may put an element elsewhere than it stood among others that
// are left out now, and where it stands says how it looks.
func (r *reader) steady() bool {
	last := ""
	for range 6 {
		var all []*element
		var b strings.Builder
		// The frame around it adds to the depth that a browser follows.
		b.WriteString("<!doctype html>" + strings.Repeat("<div>", 8))
		r.root.skeleton(&b, &all)
		if b.String() == last {
			return true
		}
		last = b.String()
		doc, short := document(last)
		if doc == nil || short {
			return false
		}
		r.root = again(doc, all)
		if r.root == nil {
			return false
		}
	}
	return false
}

func (n *element) skeleton(b *strings.Builder, all *[]*element) {
	if n.tag == "" {
		b.WriteString(stdhtml.EscapeString(n.text))
		return
	}
	fmt.Fprintf(b, "<%s data-n=%d>", n.tag, len(*all))
	*all = append(*all, n)
	if void[n.tag] {
		return
	}
	for _, c := range n.children {
		c.skeleton(b, all)
	}
	b.WriteString("</" + n.tag + ">")
}

// again builds the tree that was read from a skeleton with the elements it stands for.
func again(doc *html.Node, all []*element) (root *element) {
	used := make([]bool, len(all))
	var build func(from *html.Node, into *element)
	build = func(from *html.Node, into *element) {
		for n := from.FirstChild; n != nil; n = n.NextSibling {
			if n.Type == html.TextNode && into != nil {
				into.add(&element{text: n.Data})
			}
			if n.Type != html.ElementNode {
				continue
			}
			e := &element{tag: n.Data, attrs: map[string]string{}}
			for _, a := range n.Attr {
				i, err := strconv.Atoi(a.Val)
				if a.Key != "data-n" || err != nil || i >= len(all) {
					continue
				}
				*e = *all[i]
				e.children, e.parent = nil, nil
				if used[i] { // Opened a second time.
					e.attrs, e.classes, e.style = maps.Clone(e.attrs), slices.Clone(e.classes), slices.Clone(e.style)
				}
				used[i] = true
				if i == 0 && root == nil {
					root = e
				}
			}
			if into != nil {
				into.add(e)
			}
			if into != nil || root == e {
				build(n, e)
			} else {
				build(n, nil)
			}
		}
	}
	build(doc, nil)
	return root
}

// look is how words look: their colour, what they lie on, and their size.
type look struct {
	fg, bg        colour
	size, opacity float64
	hidden        bool
	mark          string // Of list items, by its name in CSS.
}

var (
	sizeNames = map[string]float64{"xx-small": 9, "x-small": 10, "small": 13, "medium": 16, "large": 18, "x-large": 24, "xx-large": 32}
	tagSizes  = map[string]float64{"small": 0.83, "sub": 0.83, "sup": 0.83, "big": 1.2, "rt": 0.5, "pre": 0.92, "code": 0.92, "h1": 2, "h2": 1.5, "h3": 1.17, "h5": 0.83, "h6": 0.67}
	fontSteps = []float64{10, 10, 13, 16, 18, 24, 32, 48} // Of <font size="…">.
)

func (l look) apply(n *element, values map[string]string) look {
	if n.tag == "mark" {
		l.fg, l.bg = colourNames["black"], colourNames["yellow"]
	}
	if c, ok := parseColour(values["background-color"]); ok {
		l.bg = c.over(l.bg)
	}
	if c, ok := parseColour(values["color"]); ok {
		l.fg = c
	} else if values["color"] == "" && n.tag == "a" && n.attrs["href"] != "" {
		l.fg = colour{0, 0, 0xee, 1}
	}
	v := values["font-size"]
	number := func(unit string) (float64, bool) {
		s, found := strings.CutSuffix(v, unit)
		x, err := strconv.ParseFloat(s, 64)
		return x, found && err == nil
	}
	if share, ok := number("%"); ok {
		l.size *= share / 100
	} else if x, ok := number("em"); ok {
		l.size *= x
	} else if x, ok := number("ex"); ok {
		l.size *= x / 2
	} else if x, ok := number("ch"); ok {
		l.size *= x / 2
	} else if px, ok := pixels(v); ok {
		l.size = px
	} else if px, ok := sizeNames[v]; ok {
		l.size = px
	} else if step, err := strconv.Atoi(n.attrs["size"]); v == "" && n.tag == "font" && err == nil {
		if n.attrs["size"][0] == '+' || step < 0 {
			step += 3
		}
		l.size = fontSteps[max(0, min(step, 7))]
	} else if v == "smaller" {
		l.size *= 0.83
	} else if v == "larger" {
		l.size *= 1.2
	} else if own := tagSizes[n.tag]; v == "" && own != 0 {
		l.size *= own
	}
	if hit := opacities.FindStringSubmatch(values["opacity"]); hit != nil {
		x, _ := strconv.ParseFloat(hit[1], 64)
		if hit[2] != "" {
			x /= 100
		}
		l.opacity *= min(x, 1)
	}
	if n.tag == "ol" || n.tag == "ul" || n.tag == "li" {
		// The sender's "type" can be of either case, and "a" is not "A".
		if mark := listTypes[n.attrs["type"]]; mark != "" {
			l.mark = mark
		} else if n.tag == "ol" {
			l.mark = "decimal"
		} else if n.tag == "ul" {
			l.mark = "disc"
		}
	}
	if mark := values["list-style-type"]; mark != "" {
		l.mark = mark
	}
	switch values["visibility"] {
	case "hidden":
		l.hidden = true
	case "visible":
		l.hidden = false
	}
	return l
}

var listTypes = map[string]string{"1": "decimal", "a": "lower-alpha", "A": "upper-alpha", "i": "lower-roman", "I": "upper-roman",
	"disc": "disc", "circle": "circle", "square": "square", "none": "none"}

// list counts the items of a list.
type list struct{ next, step, depth int }

// itemMark writes what stands before an item of a list.
func itemMark(kind string, n int) string {
	switch {
	case kind == "none":
		return ""
	case kind == "disc" || kind == "circle" || kind == "square":
		return "• "
	case kind == "decimal-leading-zero" && n >= 0:
		return fmt.Sprintf("%02d. ", n)
	}
	s := ""
	if letters := strings.HasSuffix(kind, "-alpha") || strings.HasSuffix(kind, "-latin"); letters && n > 0 {
		for ; n > 0; n = (n - 1) / 26 {
			s = string(rune('a'+(n-1)%26)) + s
		}
	} else if strings.HasSuffix(kind, "-roman") && n > 0 && n < 4000 {
		for i, value := range []int{1000, 900, 500, 400, 100, 90, 50, 40, 10, 9, 5, 4, 1} {
			for ; n >= value; n -= value {
				s += []string{"m", "cm", "d", "cd", "c", "xc", "l", "xl", "x", "ix", "v", "iv", "i"}[i]
			}
		}
	} else {
		s = strconv.Itoa(n)
	}
	if strings.HasPrefix(kind, "upper-") {
		s = strings.ToUpper(s)
	}
	return s + ". "
}

// unread tells words that nobody can make out: too small, or as good as in the
// colour of what they lie on.
func (l look) unread() bool {
	l.fg.a *= l.opacity
	return l.hidden || l.size < 5 || contrast(l.fg.over(l.bg), l.bg) < 1.25
}

var (
	boxes  = set("table thead tbody tfoot tr td th") // Never smaller than what is in them.
	toDust = regexp.MustCompile(`scale(?:x|y|3d)?\(\s*(?:0*\.?0*)\s*[,)]`)
)

// gone tells an element that takes no part in the page, with all in it.
func gone(n *element, values map[string]string) bool {
	if values["display"] == "none" {
		return true
	}
	small := func(name string) bool {
		if share, found := strings.CutSuffix(values[name], "%"); found {
			x, err := strconv.ParseFloat(share, 64)
			return err == nil && x <= 1
		}
		px, known := pixels(values[name])
		return known && px <= 2
	}
	if over := values["-overflow"]; over != "" && !strings.HasPrefix(over, "visible") && (!boxes[n.tag] || values["display"] != "") {
		if small("height") && !holdsOpen(values["min-height"]) || small("max-height") || small("width") && !holdsOpen(values["min-width"]) || small("max-width") {
			return true
		}
	}
	if at := values["-position"]; at == "absolute" || at == "fixed" {
		for _, side := range []string{"-left", "-top", "-right"} {
			if px, known := pixels(values[side]); known && (px < -200 || px > 3000) {
				return true
			}
		}
		if values["-clip"] != "" || values["-clip-path"] != "" {
			return true
		}
	}
	if px, known := pixels(values["-text-indent"]); known && px < -200 {
		return true
	}
	return toDust.MatchString(values["-transform"])
}

// holdsOpen: a least size that leaves room for something.
func holdsOpen(least string) bool {
	px, known := pixels(least)
	return known && px > 2 || strings.HasSuffix(least, "%") && least != "0%"
}

var blocks = set("address article aside blockquote center dd details dir div dl dt figcaption figure footer h1 h2 h3 h4 h5 h6 header hr li main menu nav ol p pre section summary table td th tr ul caption")

// prune takes out what no reader sees, and writes what one does see as text.
// Words that are only faint stay in the page, but not in the text. It fails
// when the style sheet asks for more work than one mail may cost.
func (r *reader) prune() bool {
	index := index(r.rules)
	var text, old strings.Builder
	marked, markedAt := (*strings.Builder)(nil), 0 // Where the mark of an item ends. Its words follow on the same line.
	var visit func(n *element, values map[string]string, l look, in *list, pre, quote bool) bool
	visit = func(n *element, values map[string]string, l look, in *list, pre, quote bool) (seen bool) {
		if r.work.left < 0 {
			return false
		}
		if n.attrs["data-cc-stand-ground"] != "" && values["background-color"] == "" {
			values["background-color"] = someGround
			n.style = append(n.style, declaration{"background-color", someGround, false})
		}
		l = l.apply(n, values)
		quote = quote || n.old || n.attrs["data-cc-stand-quote"] != ""
		b := &text
		if quote {
			b = &old
		}
		pre = pre || n.tag == "pre" || strings.HasPrefix(values["white-space"], "pre")
		if box := blocks[n.tag] && n.tag != "td" && n.tag != "th" && n != r.root; box && b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") && (marked != b || markedAt != b.Len()) {
			b.WriteByte('\n')
		}
		switch n.tag {
		case "ol", "ul":
			in = r.newList(n, in, index)
		case "li":
			if in == nil {
				in = &list{next: 1, step: 1}
			}
			if value, err := strconv.Atoi(n.attrs["value"]); err == nil {
				in.next = value
			}
			if display := values["display"]; (display == "" || display == "list-item") && !l.unread() {
				if mark := itemMark(l.mark, in.next); mark != "" {
					if b.Len() == 0 || strings.HasSuffix(b.String(), "\n") {
						b.WriteString(strings.Repeat("  ", min(in.depth, 10)))
					}
					b.WriteString(mark)
					marked, markedAt = b, b.Len()
				}
			}
			in.next += in.step
		}
		keep := n.children[:0]
		for _, c := range n.children {
			if c.tag != "" {
				of := index.of(c, r.work)
				if gone(c, of) {
					continue
				}
				keep = append(keep, c)
				seen = visit(c, of, l, in, pre, quote) || seen
				continue
			}
			keep = append(keep, c)
			if c.unseen = l.unread(); c.unseen {
				continue
			}
			s := c.text
			if !pre {
				s = blanks.ReplaceAllString(s, " ")
				if last := b.String(); s != "" && s[0] == ' ' && (last == "" || strings.HasSuffix(last, " ") || strings.HasSuffix(last, "\n")) {
					s = s[1:]
				}
			}
			b.WriteString(s)
			seen = seen || !isBlank(s)
		}
		n.children = keep
		if seen && n.tag != "img" && (!boxes[n.tag] || values["display"] != "") {
			n.makeRoom(values)
		}
		if n.tag == "a" && seen {
			if address := r.unsaid(n); address != "" {
				if !strings.HasSuffix(b.String(), "\n") {
					b.WriteByte(' ')
				}
				b.WriteString("<" + address + ">")
			}
		}
		if n.attrs["data-cc-stand-quote"] != "" {
			return seen
		}
		if n.tag == "br" || blocks[n.tag] && n.tag != "td" && n.tag != "th" {
			b.WriteByte('\n')
		} else if n.tag == "td" || n.tag == "th" {
			b.WriteByte(' ')
		}
		return seen
	}
	values := index.of(r.root, r.work)
	if gone(r.root, values) {
		r.root.children = nil
	}
	visit(r.root, values, look{fg: colourNames["black"], bg: colourNames["white"], size: 16, opacity: 1, mark: "disc"}, nil, false, false)
	r.out.Seen = tidy(strings.ReplaceAll(text.String(), "\u00a0", " "))
	r.out.Quoted = tidy(strings.ReplaceAll(old.String(), "\u00a0", " "))
	return r.work.left >= 0
}

func (r *reader) newList(n *element, outer *list, index *styles) *list {
	out := &list{next: 1, step: 1}
	if outer != nil {
		out.depth = outer.depth + 1
	}
	if n.tag != "ol" {
		return out
	}
	if _, reversed := n.attrs["reversed"]; reversed {
		out.next, out.step = 0, -1
		for _, c := range n.children {
			if c.tag == "li" && !gone(c, index.of(c, r.work)) {
				out.next++
			}
		}
	}
	if start, err := strconv.Atoi(n.attrs["start"]); err == nil {
		out.next = start
	}
	return out
}

// unsaid returns the address of a link when the plain part of the mail names it
// and the link's own words do not. Each address is given once.
func (r *reader) unsaid(link *element) string {
	address := link.attrs["href"]
	if strings.HasPrefix(address, "mailto:") {
		address, _, _ = strings.Cut(strings.ToLower(address), "?")
	}
	if !r.named[address] {
		return ""
	}
	delete(r.named, address)
	words := strings.TrimSpace(link.words())
	if strings.Contains(strings.ToLower(words), strings.TrimPrefix(address, "mailto:")) {
		return ""
	}
	if u := webAddress(words); u != nil && u.String() == address {
		return ""
	}
	return address
}

// makeRoom lets a box grow with its words. In one that is too small they would
// run out over what follows, or under it.
func (n *element) makeRoom(values map[string]string) {
	set := func(name, value string) { n.style = append(n.style, declaration{name, value, true}) }
	if _, known := pixels(values["height"]); known {
		set("height", "auto")
		if values["min-height"] == "" {
			set("min-height", values["height"])
		}
	}
	if _, known := pixels(values["max-height"]); known {
		set("max-height", "none")
	}
	if px, known := pixels(values["width"]); known && px < 20 {
		set("width", "auto")
	}
	if px, known := pixels(values["max-width"]); known && px < 20 {
		set("max-width", "none")
	}
}

var blanks = regexp.MustCompile(`[ \t\r\n\f]+`)

// coloured says whether the sender chose colours of his own. Black on white,
// greys and the blue of a link are what any page has, and can follow the theme.
func coloured(root *element, rules []rule) bool {
	ground := func(v string) bool {
		c, ok := parseColour(v)
		return ok && c.a > 0.02 && (!c.grey() || min(c.r, c.g, c.b) < 0xf0)
	}
	ink := func(v string, link bool) bool {
		c, ok := parseColour(v)
		return ok && !c.grey() && (!link || c.b <= c.r+40)
	}
	own := func(list []declaration, link bool) bool {
		return slices.ContainsFunc(list, func(d declaration) bool {
			switch {
			case strings.HasSuffix(d.name, "radius"):
				return true // Boxes with round corners are a design, buttons above all.
			case d.name == "background-color":
				return ground(d.value)
			case d.name == "color":
				return ink(d.value, link)
			case strings.HasPrefix(d.name, "border") && !strings.HasSuffix(d.name, "collapse") && !strings.HasSuffix(d.name, "spacing"):
				return slices.ContainsFunc(splitOutside(strings.ToLower(d.value), ' '), func(v string) bool { return ink(v, false) })
			}
			return false
		})
	}
	inLink := func(n *element) bool {
		for n != nil && n.tag != "a" {
			n = n.parent
		}
		return n != nil
	}
	found := !root.walk(func(n *element) bool {
		border := n.attrs["border"]
		hasStyle := n.tag == "table" && border != "" && border != "0" || n.attrs["data-cc-stand-ground"] != "" || own(n.style, true) || own(n.style, false) && !inLink(n)
		return !hasStyle
	})
	for _, r := range rules {
		link := slices.ContainsFunc(r.selectors, func(s selector) bool { return s.steps[len(s.steps)-1].tag == "a" })
		found = found || own(r.list, link)
	}
	return found
}

// plainColours takes the ordinary colours out, so that the theme's apply.
func plainColours(root *element, rules []rule) {
	free := func(list []declaration) []declaration {
		return slices.DeleteFunc(list, func(d declaration) bool {
			return d.name == "color" || d.name == "background-color" || strings.HasPrefix(d.name, "border") && strings.HasSuffix(d.name, "color")
		})
	}
	paint := func(list []declaration) {
		for i, d := range list {
			if strings.HasPrefix(d.name, "border") {
				parts := splitOutside(d.value, ' ')
				for k, v := range parts {
					if _, ok := parseColour(v); ok {
						parts[k] = "var(--cc-stand-line)" // Set by the client. No mail can name it.
					}
				}
				list[i].value = strings.Join(parts, " ")
			}
		}
	}
	root.walk(func(n *element) bool {
		n.style = free(n.style)
		paint(n.style)
		// Words in the colour of the ground must not turn up when the colours go.
		n.children = slices.DeleteFunc(n.children, func(c *element) bool { return c.unseen })
		return true
	})
	for i := range rules {
		rules[i].list = free(rules[i].list)
		paint(rules[i].list)
	}
}

func (n *element) write(b *strings.Builder) {
	if n.tag == "" {
		b.WriteString(stdhtml.EscapeString(n.text))
		return
	}
	b.WriteString("<" + n.tag)
	names := make([]string, 0, len(n.attrs))
	for name := range n.attrs {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		b.WriteString(" " + name + "=\"" + stdhtml.EscapeString(n.attrs[name]) + "\"")
	}
	if len(n.classes) > 0 {
		b.WriteString(" class=\"" + strings.Join(n.classes, " ") + "\"")
	}
	if style := styleText(n.style); style != "" {
		b.WriteString(" style=\"" + stdhtml.EscapeString(style) + "\"")
	}
	b.WriteString(">")
	if void[n.tag] {
		return
	}
	for _, c := range n.children {
		c.write(b)
	}
	b.WriteString("</" + n.tag + ">")
}

// Render makes a mail's HTML ready to show. cids names the parts of the
// pictures that came with it. ok is false when there is nothing to show, or
// when ctx ended.
func Render(ctx context.Context, page string, cids map[string]string) (out Content, ok bool) {
	r, read := readPage(ctx, page, cids, nil)
	if !read {
		return Content{}, false
	}
	misnamed(r.root)
	if r.out.Sheet = coloured(r.root, r.rules); !r.out.Sheet {
		plainColours(r.root, r.rules)
	}
	var b strings.Builder
	if css := sheetText(r.rules); css != "" {
		b.WriteString("<style>" + css + "</style>")
	}
	r.root.write(&b)
	r.out.HTML = b.String()
	return r.out, r.out.Seen+r.out.Quoted != "" || len(r.out.Pictures) > 0
}
