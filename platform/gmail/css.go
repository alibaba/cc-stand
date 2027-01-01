package gmail

import (
	"context"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Styles of a mail. What a rule may hold and which selectors it may have is
// listed here, and nothing else gets through. Only what this file can evaluate
// itself is kept, and written out as it was understood: words that the app hides
// are words that Stand does not read.

const (
	styleReach = 100_000 // Bytes of all style sheets of a mail.
	styleFrom  = 100_000 // A sheet has to begin within these bytes of the page, so that the text, which is read from less of it, knows the same sheets.
	rulesMax   = 2_000
	pageWidth  = 640 // Rules for a window of some width are settled for this one.

	// Steps that one mail may cost. A large newsletter takes less than a tenth.
	styleSteps = 3_000_000
	foldSteps  = 1_500_000
)

// work is what may still be spent on one mail. Counted steps give the same
// result on a slow computer as on a fast one.
type work struct {
	ctx         context.Context
	left, asked int
}

func (w *work) spend(n int) bool {
	if w.left -= n; w.left < 0 {
		return false
	}
	if w.asked++; w.asked&1023 == 0 && w.ctx.Err() != nil {
		w.left = -1
		return false
	}
	return true
}

type declaration struct {
	name, value string
	important   bool
}

var (
	cssNames  = map[string]bool{}
	listMarks = set("none disc circle square decimal decimal-leading-zero lower-alpha lower-latin upper-alpha upper-latin lower-roman upper-roman")
)

func init() {
	for _, name := range strings.Fields(`
		color background-color background-repeat background-position background-size
		font-family font-size font-style font-weight font-variant line-height letter-spacing word-spacing
		text-align text-decoration text-decoration-line text-decoration-color text-decoration-style text-transform vertical-align white-space
		word-break overflow-wrap word-wrap hyphens direction
		border border-top border-right border-bottom border-left border-color border-style border-width
		border-top-color border-right-color border-bottom-color border-left-color
		border-top-style border-right-style border-bottom-style border-left-style
		border-top-width border-right-width border-bottom-width border-left-width
		border-radius border-top-left-radius border-top-right-radius border-bottom-left-radius border-bottom-right-radius
		border-collapse border-spacing caption-side empty-cells table-layout
		padding padding-top padding-right padding-bottom padding-left margin margin-top margin-right margin-bottom margin-left
		width min-width max-width height min-height max-height box-sizing
		display visibility opacity float clear`) {
		cssNames[name] = true
	}
}

var (
	cssComment = regexp.MustCompile(`(?s)/\*.*?(?:\*/|$)|<!--|-->`)
	// Escapes can spell any forbidden word, functions can fetch or compute, and
	// units of the window would make a frame grow with itself.
	cssForbidden = regexp.MustCompile(`(?i)[\\<>{}@;]|url\s*\(|expression|javascript|script\s*:|(?:var|env|attr|element|image|image-set|cross-fade|paint|counter|calc)\s*\(|[\d.](?:[sld]?v(?:w|h|i|b|min|max)|cq\w+)\b`)
	cssURL       = regexp.MustCompile(`(?i)url\(\s*(?:"([^"]*)"|'([^']*)'|([^)"']*))\s*\)`)
	cssNumber    = regexp.MustCompile(`(?i)-?[\d.]+(?:px|pt|em|rem|in|cm|mm|pc|ex|ch)`)
	cssDigits    = `(?:\d{1,4}(?:\.\d{0,6})?|\.\d{1,6})`
	fontSizes    = regexp.MustCompile(`^(?:0|` + cssDigits + `(?:px|pt|em|rem|%|in|cm|mm|pc|ex|ch)|xx-small|x-small|small|medium|large|x-large|xx-large|smaller|larger|inherit)$`)
	lineHeights  = regexp.MustCompile(`^(?:normal|inherit|` + cssDigits + `(?:px|pt|em|rem|%|in|cm|mm|pc)?)$`)
	opacities    = regexp.MustCompile(`^(` + cssDigits + `)(%?)$`)
	// The short form in its order: marks, size, line height, family.
	fontShort = regexp.MustCompile(`(?i)^((?:(?:normal|italic|oblique|bold|bolder|lighter|small-caps|[1-9]00)\s+)*)([^\s/]+)(?:\s*/\s*([^\s/]+))?\s+(\S.*)$`)
	families  = regexp.MustCompile(`^(?:"[^"'\\<>{};\x00-\x1f]*"|'[^"'\\<>{};\x00-\x1f]*'|-?[\p{L}_][\p{L}\p{N}_ -]*)(?:\s*,\s*(?:"[^"'\\<>{};\x00-\x1f]*"|'[^"'\\<>{};\x00-\x1f]*'|-?[\p{L}_][\p{L}\p{N}_ -]*))*$`)
	anyColour = regexp.MustCompile(`(?i)#[0-9a-f]{3,8}\b|(?:rgb|hsl)a?\([^()]*\)|\b[a-z]{3,20}\b`)
	displays  = regexp.MustCompile(`^(?:none|block|inline|inline-block|list-item|table(?:-(?:row|cell|row-group|header-group|footer-group|caption))?|inline-table|contents|flow-root)$`)
)

// tight tells a line height that puts lines on top of each other.
func tight(v string) bool {
	share := strings.TrimRight(v, "%em")
	n, err := strconv.ParseFloat(share, 64)
	switch {
	case strings.HasSuffix(v, "%"):
		return err == nil && n < 80
	case err == nil && !strings.HasSuffix(v, "cm") && !strings.HasSuffix(v, "mm"):
		return n < 0.8
	}
	px, known := pixels(v)
	return known && px < 8
}

func pixels(v string) (float64, bool) {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "0" {
		return 0, true
	}
	i := 0
	for i < len(v) && (v[i] >= '0' && v[i] <= '9' || v[i] == '.' || v[i] == '-') {
		i++
	}
	n, err := strconv.ParseFloat(v[:i], 64)
	if err != nil {
		return 0, false
	}
	unit, known := map[string]float64{"px": 1, "pt": 4. / 3, "em": 16, "rem": 16, "in": 96, "cm": 37.8, "mm": 3.78, "pc": 16, "ex": 8, "ch": 8}[strings.TrimSpace(v[i:])]
	return n * unit, known
}

// declarations reads what stands between the braces of a rule or in a style
// attribute. picture is the address of a background picture.
func declarations(s string) (out []declaration, picture string) {
	s = cssComment.ReplaceAllString(cut(s, 20_000), " ")
	for _, part := range splitOutside(s, ';') {
		name, value, ok := strings.Cut(part, ":")
		name, value = strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(value)
		if !ok || value == "" || len(value) > 1000 {
			continue
		}
		important := false
		if i := strings.LastIndexByte(value, '!'); i >= 0 {
			if !strings.EqualFold(strings.TrimSpace(value[i+1:]), "important") {
				continue
			}
			value, important = strings.TrimSpace(value[:i]), true
		}
		low := strings.ToLower(value)
		add := func(name, value string) { out = append(out, declaration{name, value, important}) }
		switch name {
		case "background", "background-image":
			hit := cssURL.FindStringSubmatch(value)
			if hit != nil {
				picture = hit[1] + hit[2] + strings.TrimSpace(hit[3])
			}
			// Of all this only a colour is kept, of a gradient its first.
			rest := cssURL.ReplaceAllString(low, " ")
			plain, first := "", ""
			for _, word := range splitOutside(rest, ' ') {
				word = strings.Trim(word, ",")
				if c, known := parseColour(word); known {
					plain = c.String()
				} else if strings.Contains(word, "gradient(") && first == "" {
					first = someGround
					for _, one := range anyColour.FindAllString(word[strings.Index(word, "gradient(")+9:], 40) {
						if c, known := parseColour(one); known && c.a > 0 {
							first = c.String()
							break
						}
					}
				}
			}
			if c, _ := parseColour(first); first != "" && (c.a == 1 || plain == "") {
				plain = first
			}
			if plain != "" && (name == "background" || first != "") {
				add("background-color", plain)
			}
			continue
		case "color", "background-color":
			if c, known := parseColour(low); known {
				add(name, c.String())
			} else if name == "color" && low == "inherit" {
				add(name, low)
			}
			continue
		case "font":
			hit := fontShort.FindStringSubmatch(value)
			if hit == nil || !fontSizes.MatchString(strings.ToLower(hit[2])) || hit[3] != "" && !lineHeights.MatchString(strings.ToLower(hit[3])) {
				continue
			}
			weight, style := "normal", "normal"
			for _, word := range strings.Fields(strings.ToLower(hit[1])) {
				switch {
				case word == "italic" || word == "oblique":
					style = word
				case word != "normal" && word != "small-caps":
					weight = word
				}
			}
			lineHeight := strings.ToLower(hit[3])
			if lineHeight == "" || tight(lineHeight) {
				lineHeight = "normal"
			}
			add("font-weight", weight)
			add("font-style", style)
			add("font-size", strings.ToLower(hit[2]))
			add("line-height", lineHeight)
			if families.MatchString(hit[4]) {
				add("font-family", hit[4])
			}
			continue
		case "font-size":
			if !fontSizes.MatchString(low) {
				continue
			}
		case "line-height":
			if !lineHeights.MatchString(low) || tight(low) {
				continue
			}
		case "font-family":
			if families.MatchString(value) {
				add(name, value)
			}
			continue
		case "opacity":
			if !opacities.MatchString(low) {
				continue
			}
		case "visibility":
			if low == "collapse" {
				low = "hidden"
			}
			if low != "hidden" && low != "visible" {
				continue
			}
			value = low
		case "letter-spacing", "word-spacing":
			if n, known := pixels(low); low != "normal" && (!known || n < -1.5 || n > 60) {
				continue
			}
		case "vertical-align":
			if n, known := pixels(low); known && math.Abs(n) > 20 || strings.HasSuffix(low, "%") {
				continue
			}
		case "list-style", "list-style-type":
			kind := ""
			for _, word := range strings.Fields(low) {
				if listMarks[word] && (kind == "" || kind == "none") {
					kind = word
				}
			}
			if kind == "" && name == "list-style" {
				kind = "disc"
			}
			if kind != "" {
				add("list-style-type", kind)
			}
			continue
		case "mso-hide":
			if low == "all" {
				out = append(out, declaration{"display", "none", true})
			}
			continue
		case "position", "clip", "clip-path", "left", "top", "right", "transform", "text-indent":
			// None of these is kept. Where they serve to hide something, it stays hidden.
			add("-"+name, low)
			continue
		case "overflow", "overflow-x", "overflow-y":
			// Nothing is cut off in the app. A box of no size hides all in it.
			add("-overflow", low)
			continue
		case "display":
			if low == "inline-flex" || low == "flex" || low == "grid" || low == "-webkit-box" {
				value = "block"
			} else if !displays.MatchString(low) {
				continue
			}
		}
		if strings.HasPrefix(name, "margin") || strings.HasPrefix(name, "padding") || name == "border-spacing" {
			// Room around something, not a way out of the page.
			if slices.ContainsFunc(cssNumber.FindAllString(value, 20), func(n string) bool { px, _ := pixels(n); return px < 0 || px > 300 }) || strings.Contains(value, "-") {
				continue
			}
		}
		if !cssNames[name] || cssForbidden.MatchString(value) || strings.Count(value, "(") != strings.Count(value, ")") || strings.ContainsAny(value, "\"'") || clean(value) != value {
			continue
		}
		if slices.ContainsFunc(cssNumber.FindAllString(value, 20), func(n string) bool { px, _ := pixels(n); return math.Abs(px) > 4000 }) {
			continue
		}
		add(name, value)
	}
	return out, picture
}

// splitOutside splits at a character that is not inside quotes or brackets.
func splitOutside(s string, at byte) (out []string) {
	depth, start := 0, 0
	var quote byte
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '(':
			depth++
		case c == ')' && depth > 0:
			depth--
		case c == at && depth == 0:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// someGround lies under a picture until it shows, and where a colour is not
// known. Black and white words can both be read on it.
const someGround = "#75757f"

func styleText(list []declaration) string {
	var b strings.Builder
	for _, d := range list {
		if d.name[0] == '-' {
			continue
		}
		b.WriteString(d.name + ":" + d.value)
		if d.important {
			b.WriteString("!important")
		}
		b.WriteByte(';')
	}
	return b.String()
}

// A compound is one step of a selector: tag, id and classes.
type compound struct {
	tag, id string
	classes []string
	child   bool // Joined to the step before with ">".
	link    bool // ":link"
	body    bool
}
type selector struct {
	steps  []compound
	weight int
	// For what a pointer does, such as ":hover". Not evaluated.
	pointer string
}

type rule struct {
	selectors []selector
	list      []declaration
	order     int
}

var (
	stepPattern = regexp.MustCompile(`^(\*|[a-zA-Z][a-zA-Z0-9]*)?((?:[.#][a-zA-Z_][\w-]*)*)(:hover|:link|:visited|:active)?$`)
	namePattern = regexp.MustCompile(`[.#][\w-]+`)
	mediaWidth  = regexp.MustCompile(`^\(\s*(min|max)-(device-)?width\s*:\s*([\d.]+\s*(?:px|em|rem|pt))\s*\)$`)
)

// What the sender calls the body is the outermost element of his page here.
const (
	bodyClass = "cc-stand-body"
	mailID    = "mail" // Of the client's element around the page.
)

func (s selector) String() string {
	var b strings.Builder
	for i, c := range s.steps {
		if c.child {
			b.WriteByte('>')
		} else if i > 0 {
			b.WriteByte(' ')
		}
		if c.tag == "" && c.id == "" && len(c.classes) == 0 && !c.link {
			b.WriteString(":where(." + bodyClass + ",." + bodyClass + " *)") // Not the elements around the page.
		} else if c.tag == "" {
			b.WriteByte('*')
		}
		b.WriteString(c.tag)
		for _, name := range c.classes {
			b.WriteString("." + name)
		}
		if c.id != "" {
			b.WriteString("#" + c.id)
		}
		if c.link {
			b.WriteString(":link")
		}
	}
	return b.String() + s.pointer
}

func parseSelector(s string) (out selector, ok bool) {
	s = strings.ReplaceAll(s, ">", " > ")
	child, atEnd := false, 0
	for _, word := range strings.Fields(s) {
		if word == ">" {
			if child || len(out.steps) == 0 {
				return out, false
			}
			child = true
			continue
		}
		hit := stepPattern.FindStringSubmatch(word)
		if hit == nil || word == "" || len(out.steps) >= 12 || len(hit[2]) > 400 {
			return out, false
		}
		step := compound{tag: strings.ToLower(hit[1]), child: child, link: hit[3] == ":link"}
		if step.tag == "html" {
			// The page has no such element in the app. Its styles go to the body.
			if len(out.steps) > 0 {
				return out, false
			}
			step.tag = "body"
		} else if n := len(out.steps); step.tag == "body" && n == 1 && out.steps[0].body && hit[2] == "" {
			child = false
			continue
		}
		if step.tag == "body" {
			step.tag, step.body = "", true
			step.classes = append(step.classes, bodyClass)
			out.weight += 100
		}
		if step.tag == "*" {
			step.tag = ""
		} else if step.tag != "" {
			out.weight++
		}
		for _, name := range namePattern.FindAllString(hit[2], -1) {
			if name[0] == '#' {
				if name[1:] == mailID {
					return out, false
				}
				step.id = name[1:]
				out.weight += 10_000
			} else {
				if strings.HasPrefix(name, ".cc-stand-") {
					return out, false
				}
				step.classes = append(step.classes, name[1:])
				out.weight += 100
			}
		}
		if hit[3] != "" {
			out.weight += 100
		}
		if hit[3] != "" && hit[3] != ":link" {
			if out.pointer != "" {
				return out, false
			}
			out.pointer = hit[3]
			atEnd = len(out.steps)
		}
		out.steps = append(out.steps, step)
		child = false
	}
	return out, len(out.steps) > 0 && !child && (out.pointer == "" || atEnd == len(out.steps)-1)
}

// styleRules reads a style sheet. A rule with one selector that is not
// understood loses that selector, as in a browser it would lose them all.
func styleRules(s string, into []rule) []rule {
	return styleBlock(cssComment.ReplaceAllString(cut(s, styleReach), " "), into, 0)
}

func styleBlock(s string, into []rule, depth int) []rule {
	for len(into) < rulesMax {
		open := strings.IndexAny(s, "{;")
		if open < 0 {
			return into
		}
		head := strings.TrimSpace(s[:open])
		if s[open] == ';' { // "@import …;" and stray text.
			s = s[open+1:]
			continue
		}
		body, rest := braces(s[open+1:])
		s = rest
		if strings.HasPrefix(head, "@") {
			name, query, _ := strings.Cut(head[1:], " ")
			if strings.EqualFold(name, "media") && depth == 0 && holds(query) {
				into = styleBlock(body, into, depth+1)
			}
			continue
		}
		list, picture := declarations(body)
		if picture != "" && !slices.ContainsFunc(list, func(d declaration) bool { return d.name == "background-color" }) {
			list = append(list, declaration{"background-color", someGround, false})
		}
		if len(list) == 0 || len(head) > 4000 {
			continue
		}
		r := rule{list: list, order: len(into)}
		for _, one := range strings.Split(head, ",") {
			if sel, ok := parseSelector(one); ok {
				r.selectors = append(r.selectors, sel)
			}
		}
		if len(r.selectors) > 0 {
			into = append(into, r)
		}
	}
	return into
}

// holds settles a media query, once and for the app and the text alike. One for
// print, for a dark theme or of an unknown kind does not hold.
func holds(query string) bool {
	for _, one := range strings.Split(strings.ToLower(query), ",") {
		all := true
		for _, part := range strings.Split(one, " and ") {
			part = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(part), "only "))
			hit := mediaWidth.FindStringSubmatch(part)
			if hit == nil {
				all = all && (part == "all" || part == "screen")
				continue
			}
			width := float64(pageWidth)
			if hit[2] != "" {
				width = 1440
			}
			n, known := pixels(hit[3])
			all = all && known && (hit[1] == "min" && width >= n || hit[1] == "max" && width <= n)
		}
		if all {
			return true
		}
	}
	return false
}

// braces returns what stands before the brace that closes the open one.
func braces(s string) (body, rest string) {
	depth := 1
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			if depth--; depth == 0 {
				return s[:i], s[i+1:]
			}
		}
	}
	return s, ""
}

func sheetText(rules []rule) string {
	var b strings.Builder
	for _, r := range rules {
		if text := styleText(r.list); text != "" {
			for i, sel := range r.selectors {
				if i > 0 {
					b.WriteByte(',')
				}
				b.WriteString(sel.String())
			}
			b.WriteString("{" + text + "}\n")
		}
	}
	return b.String()
}

func (c compound) matches(n *element) bool {
	if c.tag != "" && c.tag != n.tag || c.id != "" && c.id != n.attrs["id"] || c.link && (n.tag != "a" || n.attrs["href"] == "") {
		return false
	}
	return !slices.ContainsFunc(c.classes, func(name string) bool { return !slices.Contains(n.classes, name) })
}
func (c compound) cost(n *element) int { return 1 + len(c.classes)*(1+len(n.classes)/8) }

// matches goes up from the element once for each step, with all the places that
// the steps so far allow, nearest first. No place is tried twice for a step.
func (s selector) matches(n *element, w *work) bool {
	last := len(s.steps) - 1
	if !w.spend(s.steps[last].cost(n)) || !s.steps[last].matches(n) {
		return false
	}
	at := []*element{n}
	for i := last; i > 0; i-- {
		var next []*element
		up := s.steps[i-1]
		if s.steps[i].child {
			for _, place := range at {
				if place.parent != nil && w.spend(up.cost(place.parent)) && up.matches(place.parent) {
					next = append(next, place.parent)
				}
			}
		} else {
			// The nearest is as good as any, unless a ">" is still to come.
			all := slices.ContainsFunc(s.steps[:i], func(c compound) bool { return c.child })
			for place := at[0].parent; place != nil && w.spend(up.cost(place)); place = place.parent {
				if up.matches(place) {
					if next = append(next, place); !all {
						break
					}
				}
			}
		}
		if len(next) == 0 {
			return false
		}
		at = next
	}
	return true
}

// styles finds the rules of an element without trying each one on it.
type styles struct {
	byName map[string][]found // Rules with parents and without, by tag, "#id" or ".class".
	any    []found
	// What the rules without parents say of a kind of element, worked out once.
	kinds map[string]values
}
type values struct {
	of  map[string]string
	won map[string]rank
}
type rank struct{ important, weight, order int }
type found struct {
	rule *rule
	sel  selector
}

func index(rules []rule) *styles {
	s := &styles{byName: map[string][]found{}, kinds: map[string]values{}}
	for i := range rules {
		r := &rules[i]
		for _, sel := range r.selectors {
			if sel.pointer != "" {
				continue
			}
			last, f := sel.steps[len(sel.steps)-1], found{r, sel}
			switch {
			case last.id != "":
				s.byName["#"+last.id] = append(s.byName["#"+last.id], f)
			case len(last.classes) > 0:
				s.byName["."+last.classes[0]] = append(s.byName["."+last.classes[0]], f)
			case last.tag != "":
				s.byName[last.tag] = append(s.byName[last.tag], f)
			default:
				s.any = append(s.any, f)
			}
		}
	}
	return s
}

func (v values) put(list []declaration, weight, order int) {
	for _, d := range list {
		r := rank{0, weight, order}
		if d.important {
			r.important = 1
		}
		old, set := v.won[d.name]
		if !set || r.important > old.important || r.important == old.important && (r.weight > old.weight || r.weight == old.weight && r.order >= old.order) {
			v.of[d.name], v.won[d.name] = strings.ToLower(d.value), r
		}
	}
}

// of returns the value each property has on an element, its own style included.
func (s *styles) of(n *element, w *work) map[string]string {
	keys := make([]string, 0, len(n.classes)+2)
	keys = append(keys, n.tag)
	if id := n.attrs["id"]; id != "" {
		keys = append(keys, "#"+id)
	}
	for _, name := range n.classes {
		keys = append(keys, "."+name)
	}
	each := func(alone bool, try func(found)) {
		for _, f := range s.any {
			if !w.spend(1) {
				return
			}
			if len(f.sel.steps) == 1 == alone {
				try(f)
			}
		}
		for _, key := range keys {
			for _, f := range s.byName[key] {
				if !w.spend(1) {
					return
				}
				if len(f.sel.steps) == 1 == alone {
					try(f)
				}
			}
		}
	}
	kind := strings.Join(keys, " ")
	base, known := s.kinds[kind]
	if !known {
		base = values{map[string]string{}, map[string]rank{}}
		each(true, func(f found) {
			if f.sel.matches(n, w) && w.spend(10*len(f.rule.list)) {
				base.put(f.rule.list, f.sel.weight, f.rule.order)
			}
		})
		if len(s.kinds) < 2000 {
			s.kinds[kind] = base
		}
	}
	out := values{maps.Clone(base.of), maps.Clone(base.won)}
	each(false, func(f found) {
		if f.sel.matches(n, w) && w.spend(10*len(f.rule.list)) {
			out.put(f.rule.list, f.sel.weight, f.rule.order)
		}
	})
	out.put(n.style, 1<<30, 0)
	return out.of
}

type colour struct {
	r, g, b int
	a       float64
}

// The names of CSS, each with its value.
var colourNames = func() map[string]colour {
	out := map[string]colour{"transparent": {}, "windowtext": {0, 0, 0, 1}, "window": {255, 255, 255, 1}}
	for _, one := range strings.Fields(`aliceblue:f0f8ff antiquewhite:faebd7 aqua:00ffff aquamarine:7fffd4 azure:f0ffff beige:f5f5dc bisque:ffe4c4 black:000000 blanchedalmond:ffebcd
		blue:0000ff blueviolet:8a2be2 brown:a52a2a burlywood:deb887 cadetblue:5f9ea0 chartreuse:7fff00 chocolate:d2691e coral:ff7f50 cornflowerblue:6495ed cornsilk:fff8dc
		crimson:dc143c cyan:00ffff darkblue:00008b darkcyan:008b8b darkgoldenrod:b8860b darkgray:a9a9a9 darkgreen:006400 darkgrey:a9a9a9 darkkhaki:bdb76b darkmagenta:8b008b
		darkolivegreen:556b2f darkorange:ff8c00 darkorchid:9932cc darkred:8b0000 darksalmon:e9967a darkseagreen:8fbc8f darkslateblue:483d8b darkslategray:2f4f4f
		darkslategrey:2f4f4f darkturquoise:00ced1 darkviolet:9400d3 deeppink:ff1493 deepskyblue:00bfff dimgray:696969 dimgrey:696969 dodgerblue:1e90ff firebrick:b22222
		floralwhite:fffaf0 forestgreen:228b22 fuchsia:ff00ff gainsboro:dcdcdc ghostwhite:f8f8ff gold:ffd700 goldenrod:daa520 gray:808080 green:008000 greenyellow:adff2f
		grey:808080 honeydew:f0fff0 hotpink:ff69b4 indianred:cd5c5c indigo:4b0082 ivory:fffff0 khaki:f0e68c lavender:e6e6fa lavenderblush:fff0f5 lawngreen:7cfc00
		lemonchiffon:fffacd lightblue:add8e6 lightcoral:f08080 lightcyan:e0ffff lightgoldenrodyellow:fafad2 lightgray:d3d3d3 lightgreen:90ee90 lightgrey:d3d3d3
		lightpink:ffb6c1 lightsalmon:ffa07a lightseagreen:20b2aa lightskyblue:87cefa lightslategray:778899 lightslategrey:778899 lightsteelblue:b0c4de lightyellow:ffffe0
		lime:00ff00 limegreen:32cd32 linen:faf0e6 magenta:ff00ff maroon:800000 mediumaquamarine:66cdaa mediumblue:0000cd mediumorchid:ba55d3 mediumpurple:9370db
		mediumseagreen:3cb371 mediumslateblue:7b68ee mediumspringgreen:00fa9a mediumturquoise:48d1cc mediumvioletred:c71585 midnightblue:191970 mintcream:f5fffa
		mistyrose:ffe4e1 moccasin:ffe4b5 navajowhite:ffdead navy:000080 oldlace:fdf5e6 olive:808000 olivedrab:6b8e23 orange:ffa500 orangered:ff4500 orchid:da70d6
		palegoldenrod:eee8aa palegreen:98fb98 paleturquoise:afeeee palevioletred:db7093 papayawhip:ffefd5 peachpuff:ffdab9 peru:cd853f pink:ffc0cb plum:dda0dd
		powderblue:b0e0e6 purple:800080 rebeccapurple:663399 red:ff0000 rosybrown:bc8f8f royalblue:4169e1 saddlebrown:8b4513 salmon:fa8072 sandybrown:f4a460
		seagreen:2e8b57 seashell:fff5ee sienna:a0522d silver:c0c0c0 skyblue:87ceeb slateblue:6a5acd slategray:708090 slategrey:708090 snow:fffafa springgreen:00ff7f
		steelblue:4682b4 tan:d2b48c teal:008080 thistle:d8bfd8 tomato:ff6347 turquoise:40e0d0 violet:ee82ee wheat:f5deb3 white:ffffff whitesmoke:f5f5f5
		yellow:ffff00 yellowgreen:9acd32`) {
		name, hex, _ := strings.Cut(one, ":")
		n, _ := strconv.ParseUint(hex, 16, 32)
		out[name] = colour{int(n >> 16), int(n >> 8 & 255), int(n & 255), 1}
	}
	return out
}()

var (
	hexColour = regexp.MustCompile(`^#?([0-9a-fA-F]{3,4}|[0-9a-fA-F]{6}|[0-9a-fA-F]{8})$`)
	hslColour = regexp.MustCompile(`^hsla?\(\s*(-?[\d.]+)(?:deg)?[\s,]+([\d.]+)%[\s,]+([\d.]+)%(?:[\s,/]+([\d.]+%?))?\s*\)$`)
	rgbColour = regexp.MustCompile(`^rgba?\(\s*([\d.]+%?)[\s,]+([\d.]+%?)[\s,]+([\d.]+%?)(?:[\s,/]+([\d.]+%?))?\s*\)$`)
)

func parseColour(s string) (colour, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if c, ok := colourNames[s]; ok {
		return c, true
	}
	if hit := hexColour.FindStringSubmatch(s); hit != nil {
		h := hit[1]
		if len(h) < 6 {
			long := ""
			for _, c := range h {
				long += string(c) + string(c)
			}
			h = long
		}
		n, _ := strconv.ParseUint(h[:6], 16, 32)
		c := colour{int(n >> 16), int(n >> 8 & 255), int(n & 255), 1}
		if len(h) == 8 {
			a, _ := strconv.ParseUint(h[6:], 16, 32)
			c.a = float64(a) / 255
		}
		return c, true
	}
	if hit := rgbColour.FindStringSubmatch(s); hit != nil {
		part := func(s string, full float64) float64 {
			share := strings.HasSuffix(s, "%")
			n, _ := strconv.ParseFloat(strings.TrimSuffix(s, "%"), 64)
			if share {
				n = n / 100 * full
			}
			return math.Min(n, full)
		}
		c := colour{int(part(hit[1], 255)), int(part(hit[2], 255)), int(part(hit[3], 255)), 1}
		if hit[4] != "" {
			c.a = part(hit[4], 1)
		}
		return c, true
	}
	if hit := hslColour.FindStringSubmatch(s); hit != nil {
		value := func(i int) float64 { n, _ := strconv.ParseFloat(hit[i], 64); return n }
		hue, full, light := math.Mod(math.Mod(value(1), 360)+360, 360), min(value(2), 100)/100, min(value(3), 100)/100
		part := func(n float64) int {
			k := math.Mod(n+hue/30, 12)
			return int(math.Round(255 * (light - full*min(light, 1-light)*max(-1, min(k-3, 9-k, 1)))))
		}
		c := colour{part(0), part(8), part(4), 1}
		if hit[4] != "" {
			if c.a = value(4); strings.HasSuffix(hit[4], "%") {
				n, _ := strconv.ParseFloat(strings.TrimSuffix(hit[4], "%"), 64)
				c.a = n / 100
			}
			c.a = min(c.a, 1)
		}
		return c, true
	}
	return colour{}, false
}

func (c colour) String() string {
	if c.a >= 1 {
		return fmt.Sprintf("#%02x%02x%02x", c.r, c.g, c.b)
	}
	return fmt.Sprintf("rgba(%d,%d,%d,%.3f)", c.r, c.g, c.b, c.a)
}

// over is what is seen when c lies on another colour.
func (c colour) over(under colour) colour {
	mix := func(a, b int) int { return int(float64(a)*c.a + float64(b)*(1-c.a)) }
	return colour{mix(c.r, under.r), mix(c.g, under.g), mix(c.b, under.b), 1}
}
func (c colour) grey() bool { return max(c.r, c.g, c.b)-min(c.r, c.g, c.b) <= 16 }

// contrast is the WCAG ratio, 1 for equal colours and 21 for black on white.
func contrast(a, b colour) float64 {
	light := func(c colour) float64 {
		part := func(n int) float64 {
			v := float64(n) / 255
			if v <= 0.03928 {
				return v / 12.92
			}
			return math.Pow((v+0.055)/1.055, 2.4)
		}
		return 0.2126*part(c.r) + 0.7152*part(c.g) + 0.0722*part(c.b)
	}
	x, y := light(a), light(b)
	return (max(x, y) + 0.05) / (min(x, y) + 0.05)
}
