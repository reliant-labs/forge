package statuspage

// These tests read the page the way a browser would, from the rendered
// index.html: they parse its DOM and its stylesheet and resolve properties
// by the cascade (media query, then specificity, then source order, then
// inheritance). The golden files pin the bytes but cannot say whether the
// headline is readable or whether the page fits a phone; these can.
//
// The resolver is deliberately small: it understands the CSS this package
// writes (type, class and :root compound selectors joined by descendant or
// child combinators; width media queries; px, rem and hex colours). A rule
// it cannot read fails the test when that rule declares a property being
// resolved, so a new construct is never silently skipped.

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

// rootFontPx is the browser default the page's rem lengths resolve against
// (the stylesheet sets no root font size).
const rootFontPx = 16

type cssDecl struct{ prop, value string }

type cssRule struct {
	media     string // the @media condition, "" for none
	selectors []string
	decls     []cssDecl
	order     int
}

// parseCSS reads a stylesheet with no comments, nested rules other than
// @media, or strings containing braces: the shape this package writes.
func parseCSS(src string) ([]cssRule, error) {
	var rules []cssRule
	var parse func(s, media string) error
	parse = func(s, media string) error {
		for {
			s = strings.TrimSpace(s)
			if s == "" {
				return nil
			}
			open := strings.IndexByte(s, '{')
			if open < 0 {
				return fmt.Errorf("stray text %q", s)
			}
			prelude := strings.TrimSpace(s[:open])
			if strings.HasPrefix(prelude, "@media") {
				depth, end := 0, -1
				for i := open; i < len(s) && end < 0; i++ {
					switch s[i] {
					case '{':
						depth++
					case '}':
						if depth--; depth == 0 {
							end = i
						}
					}
				}
				if end < 0 {
					return fmt.Errorf("unclosed %q", prelude)
				}
				if err := parse(s[open+1:end], strings.TrimSpace(strings.TrimPrefix(prelude, "@media"))); err != nil {
					return err
				}
				s = s[end+1:]
				continue
			}
			if strings.HasPrefix(prelude, "@") {
				return fmt.Errorf("unsupported at-rule %q", prelude)
			}
			end := strings.IndexByte(s, '}')
			if end < open {
				return fmt.Errorf("unclosed rule %q", prelude)
			}
			r := cssRule{media: media, order: len(rules)}
			for _, sel := range strings.Split(prelude, ",") {
				r.selectors = append(r.selectors, strings.TrimSpace(sel))
			}
			for _, d := range strings.Split(s[open+1:end], ";") {
				if strings.TrimSpace(d) == "" {
					continue
				}
				prop, value, ok := strings.Cut(d, ":")
				if !ok {
					return fmt.Errorf("declaration %q in %q", d, prelude)
				}
				r.decls = append(r.decls, cssDecl{strings.TrimSpace(prop), strings.TrimSpace(value)})
			}
			rules = append(rules, r)
			s = s[end+1:]
		}
	}
	return rules, parse(src, "")
}

var compoundRE = regexp.MustCompile(`^(\*|[a-z][a-z0-9]*)?((?:\.[A-Za-z0-9_-]+)*)(:root)?$`)

type compound struct {
	tag     string // "" or "*" for any
	classes []string
	root    bool
}

// selector is compounds right to left, each with the combinator that joins
// it to the next one leftward (' ' descendant, '>' child).
type selector struct {
	parts       []compound
	combinators []byte
	specificity [3]int
}

func parseSelector(s string) (selector, error) {
	fields := strings.Fields(strings.ReplaceAll(s, ">", " > "))
	var sel selector
	comb := byte(' ')
	for i := len(fields) - 1; i >= 0; i-- {
		f := fields[i]
		if f == ">" {
			comb = '>'
			continue
		}
		m := compoundRE.FindStringSubmatch(f)
		if m == nil {
			return selector{}, fmt.Errorf("unsupported selector %q", s)
		}
		c := compound{tag: m[1], root: m[3] != ""}
		if m[2] != "" {
			c.classes = strings.Split(m[2][1:], ".")
		}
		if len(sel.parts) > 0 {
			sel.combinators = append(sel.combinators, comb)
		}
		comb = ' '
		sel.parts = append(sel.parts, c)
		sel.specificity[1] += len(c.classes)
		if c.root {
			sel.specificity[1]++
		}
		if c.tag != "" && c.tag != "*" {
			sel.specificity[2]++
		}
	}
	if len(sel.parts) == 0 {
		return selector{}, fmt.Errorf("empty selector")
	}
	return sel, nil
}

func classes(n *html.Node) []string {
	for _, a := range n.Attr {
		if a.Key == "class" {
			return strings.Fields(a.Val)
		}
	}
	return nil
}

func parentElement(n *html.Node) *html.Node {
	for p := n.Parent; p != nil; p = p.Parent {
		if p.Type == html.ElementNode {
			return p
		}
	}
	return nil
}

func (c compound) matches(n *html.Node) bool {
	if c.tag != "" && c.tag != "*" && c.tag != n.Data {
		return false
	}
	if c.root && parentElement(n) != nil {
		return false
	}
	have := classes(n)
	for _, want := range c.classes {
		if !slices.Contains(have, want) {
			return false
		}
	}
	return true
}

func (s selector) matchFrom(i int, n *html.Node) bool {
	if !s.parts[i].matches(n) {
		return false
	}
	if i == len(s.parts)-1 {
		return true
	}
	if s.combinators[i] == '>' {
		p := parentElement(n)
		return p != nil && s.matchFrom(i+1, p)
	}
	for p := parentElement(n); p != nil; p = parentElement(p) {
		if s.matchFrom(i+1, p) {
			return true
		}
	}
	return false
}

var mediaRE = regexp.MustCompile(`^\((max|min)-width:\s*([0-9.]+)(px|rem)\)$`)

func mediaMatches(cond string, viewport float64) (bool, error) {
	if cond == "" {
		return true, nil
	}
	m := mediaRE.FindStringSubmatch(cond)
	if m == nil {
		return false, fmt.Errorf("unsupported media query %q", cond)
	}
	v, _ := strconv.ParseFloat(m[2], 64)
	if m[3] == "rem" { // media queries resolve rem against the initial font size
		v *= rootFontPx
	}
	if m[1] == "max" {
		return viewport <= v, nil
	}
	return viewport >= v, nil
}

// sheet is a parsed stylesheet seen at one viewport width.
type sheet struct {
	t        *testing.T
	rules    []cssRule
	viewport float64
}

// cascaded is the winning declared value of any of props on n, by media,
// specificity and order; ok is false if nothing declares one. !important
// and unreadable selectors fail the test.
func (s sheet) cascaded(n *html.Node, props ...string) (value string, ok bool) {
	s.t.Helper()
	var best [3]int
	bestOrder := -1
	for _, r := range s.rules {
		var hit *cssDecl
		for i := range r.decls {
			if slices.Contains(props, r.decls[i].prop) {
				hit = &r.decls[i] // the last one in a rule wins
			}
		}
		if hit == nil {
			continue
		}
		if strings.Contains(hit.value, "!important") {
			s.t.Fatalf("%s{%s:%s}: !important is not modelled", strings.Join(r.selectors, ","), hit.prop, hit.value)
		}
		in, err := mediaMatches(r.media, s.viewport)
		if err != nil {
			s.t.Fatal(err)
		}
		if !in {
			continue
		}
		for _, raw := range r.selectors {
			sel, err := parseSelector(raw)
			if err != nil {
				s.t.Fatalf("%v (it declares %s, so the test cannot ignore it)", err, hit.prop)
			}
			if !sel.matchFrom(0, n) {
				continue
			}
			if bestOrder < 0 || slices.Compare(sel.specificity[:], best[:]) > 0 ||
				(sel.specificity == best && r.order >= bestOrder) {
				best, bestOrder, value, ok = sel.specificity, r.order, hit.value, true
			}
		}
	}
	return value, ok
}

// inherited is prop's value on n, inherited from its ancestors when n
// declares none; "" when no element declares it.
func (s sheet) inherited(n *html.Node, prop string) string {
	for e := n; e != nil; e = parentElement(e) {
		if v, ok := s.cascaded(e, prop); ok {
			return v
		}
	}
	return ""
}

var varRE = regexp.MustCompile(`var\((--[a-z0-9-]+)\)`)

// resolve substitutes var() references as seen from n.
func (s sheet) resolve(n *html.Node, v string) string {
	s.t.Helper()
	for range 10 {
		m := varRE.FindStringSubmatch(v)
		if m == nil {
			return v
		}
		sub := s.inherited(n, m[1])
		if sub == "" {
			s.t.Fatalf("var(%s) is not defined", m[1])
		}
		v = strings.Replace(v, m[0], sub, 1)
	}
	s.t.Fatalf("var() nests too deep in %q", v)
	return ""
}

type rgb [3]float64

func parseHex(t *testing.T, v string) rgb {
	t.Helper()
	if !regexp.MustCompile(`^#([0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`).MatchString(v) {
		t.Fatalf("colour %q is not #rgb or #rrggbb", v)
	}
	h := v[1:]
	if len(h) == 3 {
		h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
	}
	var c rgb
	for i := range c {
		b, _ := strconv.ParseUint(h[2*i:2*i+2], 16, 8)
		c[i] = float64(b)
	}
	return c
}

// contrast is the WCAG 2 contrast ratio of two colours.
func contrast(a, b rgb) float64 {
	lum := func(c rgb) float64 {
		var l [3]float64
		for i, v := range c {
			v /= 255
			if v <= 0.04045 {
				l[i] = v / 12.92
			} else {
				l[i] = math.Pow((v+0.055)/1.055, 2.4)
			}
		}
		return 0.2126*l[0] + 0.7152*l[1] + 0.0722*l[2]
	}
	la, lb := lum(a), lum(b)
	return (max(la, lb) + 0.05) / (min(la, lb) + 0.05)
}

// textColour is the colour n's text is drawn in.
func (s sheet) textColour(n *html.Node) (rgb, string) {
	v := s.inherited(n, "color")
	if v == "" {
		return rgb{0, 0, 0}, "#000 (initial)"
	}
	v = s.resolve(n, v)
	return parseHex(s.t, v), v
}

// backdrop is the colour behind n's text: the background of the nearest
// element, n or an ancestor, that paints one.
func (s sheet) backdrop(n *html.Node) (rgb, string) {
	for e := n; e != nil; e = parentElement(e) {
		v, ok := s.cascaded(e, "background", "background-color")
		if !ok {
			continue
		}
		v = s.resolve(e, v)
		return parseHex(s.t, v), v
	}
	return rgb{255, 255, 255}, "#fff (canvas)"
}

// parsedPage is a rendered index.html, parsed.
type parsedPage struct {
	doc   *html.Node
	style string
	rules []cssRule
}

func parsePage(t *testing.T, index []byte) parsedPage {
	t.Helper()
	doc, err := html.Parse(bytes.NewReader(index))
	if err != nil {
		t.Fatal(err)
	}
	styles := findAll(doc, func(n *html.Node) bool { return n.Type == html.ElementNode && n.Data == "style" })
	if len(styles) != 1 {
		t.Fatalf("index.html has %d <style> elements, want 1", len(styles))
	}
	var b strings.Builder
	for c := styles[0].FirstChild; c != nil; c = c.NextSibling {
		b.WriteString(c.Data)
	}
	rules, err := parseCSS(b.String())
	if err != nil {
		t.Fatalf("parse the page's CSS: %v", err)
	}
	return parsedPage{doc: doc, style: b.String(), rules: rules}
}

func (p parsedPage) at(t *testing.T, viewport float64) sheet {
	return sheet{t: t, rules: p.rules, viewport: viewport}
}

func findAll(n *html.Node, keep func(*html.Node) bool) []*html.Node {
	var out []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if keep(n) {
			out = append(out, n)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return out
}

func byClass(class string) func(*html.Node) bool {
	return func(n *html.Node) bool { return n.Type == html.ElementNode && slices.Contains(classes(n), class) }
}

// texts is every visible text node under n.
func texts(n *html.Node) []*html.Node {
	return findAll(n, func(c *html.Node) bool { return c.Type == html.TextNode && strings.TrimSpace(c.Data) != "" })
}

// TestStateTextContrast: in every state, the overall banner's text and the
// component's state text meet WCAG AA (4.5:1) against what they are drawn
// on, as the cascade resolves them. Both use the s-* classes, which once
// coloured the banner's text with its own background.
func TestStateTextContrast(t *testing.T) {
	for _, s := range States {
		for _, overridden := range []bool{false, true} {
			name := string(s)
			if overridden {
				name += "/set manually"
			}
			t.Run(name, func(t *testing.T) {
				d := minimalDoc()
				d.Components[0].State = s
				d.Components[0].Overridden = overridden
				out, err := Render(d)
				if err != nil {
					t.Fatal(err)
				}
				p := parsePage(t, out.Index)
				css := p.at(t, 1280)

				banners := findAll(p.doc, byClass("banner"))
				if len(banners) != 1 || !slices.Contains(classes(banners[0]), "s-"+string(s)) {
					t.Fatalf("want one banner with class s-%s", s)
				}
				states := findAll(p.doc, byClass("state"))
				if len(states) != 1 || !slices.Contains(classes(states[0]), "s-"+string(s)) {
					t.Fatalf("want one component state with class s-%s", s)
				}
				for _, box := range []*html.Node{banners[0], states[0]} {
					ts := texts(box)
					if len(ts) == 0 {
						t.Fatalf("%s has no text", classes(box))
					}
					for _, txt := range ts {
						el := parentElement(txt)
						fg, fgv := css.textColour(el)
						bg, bgv := css.backdrop(el)
						if r := contrast(fg, bg); r < 4.5 {
							t.Errorf("%v text %q is %s on %s: contrast %.2f:1, want at least 4.5:1", classes(box), strings.TrimSpace(txt.Data), fgv, bgv, r)
						}
					}
				}
			})
		}
	}
}

// length is a px, rem or 0 length in pixels; auto is 0 (an auto margin
// never narrows a box).
func length(t *testing.T, v string) float64 {
	t.Helper()
	switch {
	case v == "0" || v == "auto":
		return 0
	case strings.HasSuffix(v, "rem"):
		f, err := strconv.ParseFloat(strings.TrimSuffix(v, "rem"), 64)
		if err != nil {
			t.Fatalf("length %q", v)
		}
		return f * rootFontPx
	case strings.HasSuffix(v, "px"):
		f, err := strconv.ParseFloat(strings.TrimSuffix(v, "px"), 64)
		if err != nil {
			t.Fatalf("length %q", v)
		}
		return f
	}
	t.Fatalf("length %q is not px, rem or 0", v)
	return 0
}

// inline is the left plus right of a margin or padding shorthand.
func inline(t *testing.T, v string) float64 {
	f := strings.Fields(v)
	switch len(f) {
	case 1:
		return 2 * length(t, f[0])
	case 2, 3:
		return 2 * length(t, f[1])
	case 4:
		return length(t, f[1]) + length(t, f[3])
	}
	t.Fatalf("shorthand %q", v)
	return 0
}

// borderWidth is the width in a border shorthand.
func borderWidth(t *testing.T, v string) float64 {
	for _, f := range strings.Fields(v) {
		if f == "none" || f == "0" {
			return 0
		}
		if strings.HasSuffix(f, "px") || strings.HasSuffix(f, "rem") {
			return length(t, f)
		}
	}
	t.Fatalf("border %q has no width", v)
	return 0
}

// contentWidth is n's content-box width at the sheet's viewport, walking
// down from the root through margins, borders, paddings and max-widths.
func (s sheet) contentWidth(n *html.Node) float64 {
	s.t.Helper()
	var chain []*html.Node
	for e := n; e != nil; e = parentElement(e) {
		chain = append([]*html.Node{e}, chain...)
	}
	avail := s.viewport
	for _, e := range chain {
		for _, p := range []string{
			"width", "min-width", "margin-left", "margin-right", "margin-inline", "padding-left", "padding-right",
			"padding-inline", "border-left", "border-right", "border-inline", "border-width", "position",
		} {
			if v, ok := s.cascaded(e, p); ok {
				s.t.Fatalf("<%s class=%q> declares %s:%s, which this test does not model", e.Data, classes(e), p, v)
			}
		}
		if v, ok := s.cascaded(e, "margin"); ok {
			avail -= inline(s.t, v)
		}
		if v, ok := s.cascaded(e, "max-width"); ok {
			if bs := s.inherited(e, "box-sizing"); bs != "border-box" {
				s.t.Fatalf("<%s class=%q> has max-width but box-sizing %q", e.Data, classes(e), bs)
			}
			avail = min(avail, length(s.t, v))
		}
		if v, ok := s.cascaded(e, "border"); ok {
			avail -= 2 * borderWidth(s.t, v)
		}
		if v, ok := s.cascaded(e, "padding"); ok {
			avail -= inline(s.t, v)
		}
	}
	return avail
}

// TestBarsFitAPhone: at every viewport from 320px up, a component's 90
// daily bars at their minimum width, with the gaps between them, fit the
// component's content box, so the page never scrolls sideways.
func TestBarsFitAPhone(t *testing.T) {
	out, err := Render(fullDoc())
	if err != nil {
		t.Fatal(err)
	}
	p := parsePage(t, out.Index)
	var bars *html.Node
	for _, b := range findAll(p.doc, byClass("bars")) {
		if n := len(findAll(b, byClass("bar"))); n == MaxDays {
			bars = b
			break
		}
	}
	if bars == nil {
		t.Fatalf("fullDoc has no component with %d bars", MaxDays)
	}
	bar := findAll(bars, byClass("bar"))[0]
	for w := 320; w <= 1600; w++ {
		css := p.at(t, float64(w))
		// The <ol> is the flex container: the bars and their gaps share its
		// content box.
		box := css.contentWidth(bars)
		gap, ok := css.cascaded(bars, "gap", "column-gap")
		if !ok {
			t.Fatal(".bars declares no gap")
		}
		minW, ok := css.cascaded(bar, "min-width")
		if !ok {
			t.Fatal(".bar declares no min-width")
		}
		need := MaxDays*length(t, minW) + (MaxDays-1)*length(t, gap)
		if need > box {
			t.Fatalf("at %dpx wide, %d bars of min-width %s with gaps of %s need %.0fpx; the component has %.0fpx", w, MaxDays, minW, gap, need, box)
		}
	}
}

// TestLongStateWrapsBelowTheName: a state too wide to sit beside its
// component's name ("Degraded (set manually)" on a phone) moves to its own
// line and may wrap there, rather than pushing the row out. Text width
// needs a font, so this pins the rules that do it; the layout itself was
// checked in a browser at 320, 390, 768 and 1280px.
func TestLongStateWrapsBelowTheName(t *testing.T) {
	out, err := Render(fullDoc())
	if err != nil {
		t.Fatal(err)
	}
	p := parsePage(t, out.Index)
	css := p.at(t, 320)
	for _, row := range findAll(p.doc, byClass("row")) {
		if v, _ := css.cascaded(row, "flex-wrap"); v != "wrap" {
			t.Errorf(".row has flex-wrap %q, want wrap: a long state pushes the row out", v)
		}
		name := row.FirstChild
		for name != nil && name.Type != html.ElementNode {
			name = name.NextSibling
		}
		// flex:1 starts the name at zero width, so the state keeps its whole
		// width beside it whenever it fits, and leaves the line only when not.
		if v, _ := css.cascaded(name, "flex"); v != "1" {
			t.Errorf("the row's name block has flex %q, want 1", v)
		}
	}
	for _, st := range findAll(p.doc, byClass("state")) {
		if v := css.inherited(st, "white-space"); v == "nowrap" {
			t.Errorf("the state %v cannot wrap on a line of its own", classes(st))
		}
	}
}

// TestCSPAllowsTheInlineStyle: the page's own Content-Security-Policy, read
// from its meta tag, admits the one <style> it carries, by that style's
// hash as rendered, and nothing needs 'unsafe-inline'.
func TestCSPAllowsTheInlineStyle(t *testing.T) {
	accented := fullDoc()
	accented.Page.AccentColor = "#0A0B0C"
	for name, d := range map[string]Document{"full": fullDoc(), "minimal": minimalDoc(), "accented": accented} {
		t.Run(name, func(t *testing.T) {
			out, err := Render(d)
			if err != nil {
				t.Fatal(err)
			}
			p := parsePage(t, out.Index)
			metas := findAll(p.doc, func(n *html.Node) bool {
				if n.Type != html.ElementNode || n.Data != "meta" {
					return false
				}
				for _, a := range n.Attr {
					if a.Key == "http-equiv" && strings.EqualFold(a.Val, "Content-Security-Policy") {
						return true
					}
				}
				return false
			})
			if len(metas) != 1 {
				t.Fatalf("%d CSP meta tags, want 1", len(metas))
			}
			var policy string
			for _, a := range metas[0].Attr {
				if a.Key == "content" {
					policy = a.Val
				}
			}
			directives := map[string][]string{}
			for _, d := range strings.Split(policy, ";") {
				f := strings.Fields(d)
				if len(f) == 0 {
					continue
				}
				if _, dup := directives[strings.ToLower(f[0])]; dup {
					t.Errorf("directive %s appears twice; a browser ignores the second", f[0])
					continue
				}
				directives[strings.ToLower(f[0])] = f[1:]
			}
			styleSrc, ok := directives["style-src"]
			if !ok {
				t.Fatalf("policy %q has no style-src", policy)
			}
			sum := sha256.Sum256([]byte(p.style))
			want := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
			if !slices.Contains(styleSrc, want) {
				t.Errorf("style-src %v does not admit the page's style, which hashes to %s: a browser would drop every rule", styleSrc, want)
			}
			if slices.Contains(styleSrc, "'unsafe-inline'") {
				t.Error("style-src allows 'unsafe-inline'")
			}
			if got := directives["default-src"]; !slices.Equal(got, []string{"'none'"}) {
				t.Errorf("default-src %v, want 'none'", got)
			}
			// A style attribute is not covered by a hash of the <style> element.
			for _, n := range findAll(p.doc, func(n *html.Node) bool { return n.Type == html.ElementNode }) {
				for _, a := range n.Attr {
					if a.Key == "style" {
						t.Errorf("<%s> carries a style attribute the policy refuses", n.Data)
					}
				}
			}
		})
	}
}
