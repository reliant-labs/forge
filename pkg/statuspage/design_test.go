package statuspage

// These tests hold the page's design to its promises, reading the rendered
// page through css_test.go's resolver: every text, icon, bar and focus ring
// meets its contrast in every theme, colour scheme and in print, whatever
// the accent; the accent is decoration only; a state never reads by colour
// alone; and the page carries nothing of Reliant's into another app's page.

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"
)

// mode is one way a visitor sees the page.
type mode struct {
	name   string
	scheme string
	print  bool
}

var modes = []mode{{"light", "light", false}, {"dark", "dark", false}, {"print/light", "light", true}, {"print/dark", "dark", true}}

// contrastDoc is fullDoc with every state, impact, incident and maintenance
// step on the page, so every text style is drawn at least once.
func contrastDoc() Document {
	d := fullDoc()
	d.Components = append(d.Components, Component{Name: "Billing", State: StateMaintenance, Days: days("2026-11-25", 5, 0.95, nil)})
	d.Components[4].Days[4].Maintenance = true
	d.Incidents[0].Updates = append(d.Incidents[0].Updates, IncidentUpdate{Status: IncidentMonitoring, Body: "Watching.", At: at("2026-11-25T13:40:00Z")})
	d.Incidents = append(d.Incidents, Incident{
		ID: "inc-3", Title: "Everything is down", Impact: ImpactCritical, Status: IncidentInvestigating, StartedAt: at("2026-11-25T12:00:00Z"),
		Updates: []IncidentUpdate{{Status: IncidentInvestigating, Body: "Looking.", At: at("2026-11-25T12:01:00Z")}},
	})
	d.Maintenance = append(d.Maintenance, Maintenance{
		ID: "m-3", Title: "Billing move", Status: MaintenanceInProgress, Components: []string{"Billing"},
		StartsAt: at("2026-11-25T12:00:00Z"), EndsAt: at("2026-11-25T15:00:00Z"),
		Updates: []MaintenanceUpdate{{Status: MaintenanceInProgress, Body: "Started.", At: at("2026-11-25T12:00:00Z")}},
	})
	return d
}

// signature identifies what the cascade can see of n: its own and its
// ancestors' tags and classes, and each one's previous sibling's. Nodes with
// one signature resolve alike, so each is checked once.
func signature(n *html.Node) string {
	var b strings.Builder
	for e := n; e != nil; e = parentElement(e) {
		fmt.Fprintf(&b, "%s.%s", e.Data, strings.Join(classes(e), "."))
		if p := previousElement(e); p != nil {
			fmt.Fprintf(&b, "+%s.%s", p.Data, strings.Join(classes(p), "."))
		}
		b.WriteByte('<')
	}
	return b.String()
}

// colourIn is the first #hex or var() colour in a value such as a border or
// box-shadow shorthand, resolved from n.
func (s sheet) colourIn(n *html.Node, v string) (rgb, string) {
	s.t.Helper()
	v = s.resolve(n, v)
	m := regexp.MustCompile(`#[0-9a-fA-F]{3,6}\b`).FindString(v)
	if m == "" {
		s.t.Fatalf("no colour in %q", v)
	}
	return parseHex(s.t, m), m
}

// lowest tracks the lowest contrast seen per kind, for the PR's report.
type lowest map[string]float64

func (l lowest) see(kind string, r float64) {
	if v, ok := l[kind]; !ok || r < v {
		l[kind] = r
	}
}

// checkContrast holds every text, state icon, state bar and (with
// focus-visible in force) focus ring on the page to its minimum.
func checkContrast(t *testing.T, css sheet, doc *html.Node, low lowest) {
	t.Helper()
	body := findAll(doc, func(n *html.Node) bool { return n.Type == html.ElementNode && n.Data == "body" })[0]
	seen := map[string]bool{}
	once := func(kind string, n *html.Node) bool {
		k := kind + signature(n)
		if seen[k] {
			return false
		}
		seen[k] = true
		return true
	}
	for _, txt := range texts(body) {
		el := parentElement(txt)
		if slices.Contains(classes(el), "sr") { // read aloud, never drawn
			continue
		}
		if !once("text", el) {
			continue
		}
		fg, fgv := css.textColour(el)
		bg, bgv := css.backdrop(el)
		r := contrast(fg, bg)
		low.see("text", r)
		if r < 4.5 {
			t.Errorf("text %q in <%s class=%q> is %s on %s: %.2f:1, want 4.5:1", strings.TrimSpace(txt.Data), el.Data, classes(el), fgv, bgv, r)
		}
	}
	for _, ic := range findAll(body, byClass("icon")) {
		if !once("icon", ic) {
			continue
		}
		fg, fgv := css.textColour(ic)
		bg, bgv := css.backdrop(ic)
		r := contrast(fg, bg)
		low.see("icon", r)
		if r < 3 {
			t.Errorf("icon in %v is %s on %s: %.2f:1, want 3:1", classes(parentElement(ic)), fgv, bgv, r)
		}
	}
	for _, bar := range findAll(body, func(n *html.Node) bool {
		return n.Type == html.ElementNode && (slices.Contains(classes(n), "bar") || slices.Contains(classes(n), "swatch"))
	}) {
		cls := classes(bar)
		if !once("bar", bar) {
			continue
		}
		bg, bgv := css.backdrop(parentElement(bar))
		if slices.ContainsFunc(cls, func(c string) bool { return c == "b-ok" || c == "b-warn" || c == "b-bad" }) {
			v, _ := css.cascaded(bar, "background", "background-color")
			fg, fgv := css.colourIn(bar, v)
			r := contrast(fg, bg)
			low.see("bar", r)
			if r < 3 {
				t.Errorf("bar %v is %s on %s: %.2f:1, want 3:1", cls, fgv, bgv, r)
			}
		}
		if slices.Contains(cls, "b-maint") {
			v, ok := css.cascaded(bar, "box-shadow")
			if !ok {
				t.Fatalf("bar %v has no maintenance band", cls)
			}
			fg, fgv := css.colourIn(bar, v)
			r := contrast(fg, bg)
			low.see("bar", r)
			if r < 3 {
				t.Errorf("maintenance band on %v is %s on %s: %.2f:1, want 3:1", cls, fgv, bgv, r)
			}
		}
	}
	if css.pseudo["focus-visible"] {
		for _, a := range findAll(body, func(n *html.Node) bool { return n.Type == html.ElementNode && n.Data == "a" }) {
			if !once("focus", a) {
				continue
			}
			v, ok := css.cascaded(a, "outline")
			if !ok || !strings.Contains(v, "solid") || length(t, strings.Fields(v)[0]) < 2 {
				t.Errorf("link %v has focus outline %q, want a solid ring at least 2px", classes(parentElement(a)), v)
				continue
			}
			fg, fgv := css.colourIn(a, v)
			bg, bgv := css.backdrop(a)
			r := contrast(fg, bg)
			low.see("focus", r)
			if r < 3 {
				t.Errorf("focus ring on a link in %v is %s on %s: %.2f:1, want 3:1", classes(parentElement(a)), fgv, bgv, r)
			}
		}
	}
}

// awkwardAccents would break the page if the accent reached any text,
// state or ring: white, black, yellow and the palettes' own backgrounds.
var awkwardAccents = []string{"", "#ffffff", "#000000", "#ffff00", light.panel, light.canvas, dark.panel, dark.canvas}

// TestContrast: in each theme value, colour scheme and in print, at rest,
// hovered and focused, with any accent, every text meets 4.5:1 and every
// state icon, state-carrying bar and focus ring meets 3:1 against what it
// is drawn on. It logs the lowest ratio of each kind per theme.
func TestContrast(t *testing.T) {
	for _, theme := range Themes {
		low := map[bool]lowest{false: {}, true: {}} // screen, print
		for _, accent := range awkwardAccents {
			d := contrastDoc()
			d.Page.Theme, d.Page.AccentColor = theme, accent
			out, err := Render(d)
			if err != nil {
				t.Fatal(err)
			}
			p := parsePage(t, out.Index)
			for _, m := range modes {
				for _, pseudo := range [][]string{nil, {"hover", "focus-visible"}} {
					t.Run(fmt.Sprintf("%s/accent=%s/%s/%v", theme, accent, m.name, pseudo), func(t *testing.T) {
						checkContrast(t, p.as(t, m.scheme, m.print, pseudo...), p.doc, low[m.print])
					})
				}
			}
		}
		for medium, l := range map[string]lowest{"screen": low[false], "print": low[true]} {
			t.Logf("theme %s, %s: lowest text %.2f:1, icon %.2f:1, bar %.2f:1, focus ring %.2f:1", theme, medium, l["text"], l["icon"], l["bar"], l["focus"])
		}
	}
}

// TestAccentIsDecorationOnly: the accent colour reaches the page as one
// custom property, used by one border, and never as a colour, outline,
// background or state; with no accent there is no stripe at all.
func TestAccentIsDecorationOnly(t *testing.T) {
	for _, accent := range awkwardAccents[1:] {
		d := fullDoc()
		d.Page.AccentColor = accent
		out, err := Render(d)
		if err != nil {
			t.Fatal(err)
		}
		p := parsePage(t, out.Index)
		uses := 0
		for _, r := range p.rules {
			for _, decl := range r.decls {
				switch {
				case decl.prop == "--accent":
					if decl.value != accent {
						t.Errorf("--accent is %q, want %q", decl.value, accent)
					}
				case strings.Contains(decl.value, "var(--accent)"):
					uses++
					if decl.prop != "border-top" || !slices.Equal(r.selectors, []string{"body"}) {
						t.Errorf("%s{%s:%s}: the accent is only the stripe at the top of the page", strings.Join(r.selectors, ","), decl.prop, decl.value)
					}
				case strings.Contains(strings.ToLower(decl.value), accent) && !strings.HasPrefix(decl.prop, "--"):
					t.Errorf("%s{%s:%s} uses the accent's value", strings.Join(r.selectors, ","), decl.prop, decl.value)
				}
			}
		}
		if uses != 1 {
			t.Errorf("accent %s is used %d times, want once (the stripe)", accent, uses)
		}
	}
	out, err := Render(minimalDoc())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out.Index), "--accent") {
		t.Error("a page with no accent still draws an accent")
	}
}

// TestThemes: dark and light emit only their palette and say so in
// color-scheme and theme-color; auto carries both, switched by the
// visitor's preference; a fixed theme ignores the visitor's preference.
func TestThemes(t *testing.T) {
	for _, tc := range []struct {
		theme        Theme
		scheme       string
		hasDark      bool
		hasLight     bool
		themeColours int
	}{
		{ThemeAuto, "light dark", true, true, 2},
		{"", "light dark", true, true, 2},
		{ThemeDark, "dark", true, false, 1},
		{ThemeLight, "light", false, true, 1},
	} {
		d := fullDoc()
		d.Page.Theme = tc.theme
		out, err := Render(d)
		if err != nil {
			t.Fatal(err)
		}
		page := string(out.Index)
		screen, _, _ := strings.Cut(page, "@media print") // print is always light
		if got := strings.Contains(screen, "--canvas:"+dark.canvas); got != tc.hasDark {
			t.Errorf("theme %q: dark palette present %v, want %v", tc.theme, got, tc.hasDark)
		}
		if got := strings.Contains(screen, "--canvas:"+light.canvas); got != tc.hasLight {
			t.Errorf("theme %q: light palette present %v, want %v", tc.theme, got, tc.hasLight)
		}
		if !strings.Contains(page, `<meta name="color-scheme" content="`+tc.scheme+`">`) {
			t.Errorf("theme %q: want color-scheme %q", tc.theme, tc.scheme)
		}
		if n := strings.Count(page, `<meta name="theme-color"`); n != tc.themeColours {
			t.Errorf("theme %q: %d theme-color metas, want %d", tc.theme, n, tc.themeColours)
		}
		p := parsePage(t, out.Index)
		body := findAll(p.doc, func(n *html.Node) bool { return n.Type == html.ElementNode && n.Data == "body" })[0]
		for _, scheme := range []string{"light", "dark"} {
			bg, _ := p.as(t, scheme, false).backdrop(body)
			want := scheme
			if tc.theme == ThemeDark || tc.theme == ThemeLight {
				want = string(tc.theme)
			}
			wantBG := parseHex(t, light.canvas)
			if want == "dark" {
				wantBG = parseHex(t, dark.canvas)
			}
			if bg != wantBG {
				t.Errorf("theme %q, visitor prefers %s: canvas %v, want the %s canvas", tc.theme, scheme, bg, want)
			}
		}
	}
	if err := ValidateTheme("sepia"); err == nil {
		t.Error("theme sepia is accepted")
	}
}

// TestCanonicalTheme: auto is written as no theme, so a page that never
// chose one and one that chose auto have the same status.json.
func TestCanonicalTheme(t *testing.T) {
	a, b := fullDoc(), fullDoc()
	a.Page.Theme, b.Page.Theme = ThemeAuto, ""
	ra, err := Render(a)
	if err != nil {
		t.Fatal(err)
	}
	rb, err := Render(b)
	if err != nil {
		t.Fatal(err)
	}
	if string(ra.JSON) != string(rb.JSON) || strings.Contains(string(ra.JSON), `"theme"`) {
		t.Errorf("theme auto changes status.json:\n%s", ra.JSON)
	}
	d := fullDoc()
	d.Page.Theme = ThemeDark
	rd, err := Render(d)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rd.JSON), `"theme": "dark"`) {
		t.Error("a fixed theme is not in status.json")
	}
}

// TestNoReliantBranding: another app's page carries no name, link, logo or
// brand colour of Reliant's, in any theme.
func TestNoReliantBranding(t *testing.T) {
	for _, theme := range Themes {
		d := fullDoc()
		d.Page.Theme = theme
		out, err := Render(d)
		if err != nil {
			t.Fatal(err)
		}
		for name, file := range out.Files() {
			low := strings.ToLower(string(file))
			for _, bad := range []string{"reliant", "0d8cff", "5cb0ff", "geist"} {
				if strings.Contains(low, bad) {
					t.Errorf("theme %s: %s mentions %q", theme, name, bad)
				}
			}
		}
	}
}

// TestStaleNotice: with no script, a tab left open says so after ten
// minutes: the line is hidden at first (visibility, so a screen reader
// skips it too) and an animation shows it, a keyframe that moves nothing
// (so reduced motion keeps it), and print leaves it out. Its words are true
// whenever they are read (CSS off, reader mode, a crawler), and its reveal
// is never announced as an alert.
func TestStaleNotice(t *testing.T) {
	out, err := Render(fullDoc())
	if err != nil {
		t.Fatal(err)
	}
	p := parsePage(t, out.Index)
	stale := findAll(p.doc, byClass("stale"))
	if len(stale) != 1 || texts(stale[0])[0].Data != "If this page has been open for a while, reload it for the current status." {
		t.Fatal("want one stale notice, conditional so it is true on a fresh page too")
	}
	for e := stale[0]; e != nil; e = parentElement(e) {
		for _, a := range e.Attr {
			if a.Key == "aria-live" || (a.Key == "role" && (a.Val == "alert" || a.Val == "status" || a.Val == "log")) {
				t.Errorf("<%s %s=%q> announces the stale notice when it appears", e.Data, a.Key, a.Val)
			}
		}
	}
	css := p.at(t, 1280)
	if v, _ := css.cascaded(stale[0], "visibility"); v != "hidden" {
		t.Errorf("the stale notice starts with visibility %q, want hidden", v)
	}
	anim, _ := css.cascaded(stale[0], "animation")
	f := strings.Fields(anim)
	if len(f) != 4 || f[2] != "600s" || f[3] != "forwards" {
		t.Fatalf("the stale notice's animation is %q, want <name> <duration> 600s forwards", anim)
	}
	var shows bool
	for _, r := range p.rules {
		if r.keyframes != f[0] {
			continue
		}
		for _, d := range r.decls {
			if d.prop == "visibility" && d.value == "visible" {
				shows = true
			}
			if d.prop == "transform" || d.prop == "opacity" {
				t.Errorf("@keyframes %s animates %s: reduced motion should keep the notice, so it must not move or fade", f[0], d.prop)
			}
		}
	}
	if !shows {
		t.Errorf("@keyframes %s does not make the notice visible", f[0])
	}
	if v, _ := p.as(t, "light", true).cascaded(stale[0], "display"); v != "none" {
		t.Errorf("the stale notice prints (display %q)", v)
	}
	if strings.Contains(string(out.Index), `http-equiv="refresh"`) {
		t.Error("the page refreshes itself, which WCAG 2.2.1 refuses")
	}
}

// TestBarsReadWithoutColour: a bar below 99.9% has a notch cut from its
// top, deeper below 99%, and the legend's swatches are drawn by the same
// rules, so the legend explains the shapes as well as the colours.
func TestBarsReadWithoutColour(t *testing.T) {
	out, err := Render(contrastDoc())
	if err != nil {
		t.Fatal(err)
	}
	p := parsePage(t, out.Index)
	css := p.at(t, 1280)
	shape := map[string]string{}
	for _, class := range []string{"b-ok", "b-warn", "b-bad", "b-none"} {
		bars := findAll(p.doc, func(n *html.Node) bool {
			return slices.Contains(classes(n), "bar") && slices.Contains(classes(n), class)
		})
		swatches := findAll(p.doc, func(n *html.Node) bool {
			return slices.Contains(classes(n), "swatch") && slices.Contains(classes(n), class) && !slices.Contains(classes(n), "b-maint")
		})
		if len(bars) == 0 || len(swatches) != 1 {
			t.Fatalf("%s: %d bars and %d legend swatches, want some and one", class, len(bars), len(swatches))
		}
		b, _ := css.cascaded(bars[0], "clip-path")
		s, _ := css.cascaded(swatches[0], "clip-path")
		if b != s {
			t.Errorf("%s: bar clip-path %q, its legend swatch %q", class, b, s)
		}
		shape[class] = b
	}
	if shape["b-ok"] != "" || shape["b-none"] != "" {
		t.Errorf("a full or empty day is notched: %q", shape)
	}
	if shape["b-warn"] == "" || shape["b-bad"] == "" || shape["b-warn"] == shape["b-bad"] {
		t.Errorf("below 99.9%% and below 99%% must each have their own notch: %q", shape)
	}
	if !strings.Contains(string(out.Index), `<span class="sr">Nov 20: 95.83% available</span>`) {
		t.Error("a bar's day is not readable as text")
	}
	for _, class := range []string{"bar", "swatch"} {
		el := findAll(p.doc, byClass(class))[0]
		if v, _ := p.as(t, "light", true).cascaded(el, "print-color-adjust"); v != "exact" {
			t.Errorf(".%s loses its colour in print (print-color-adjust %q)", class, v)
		}
	}
}

// TestSectionOrder: the page reads as the status site does, with CSS or
// without: banner, components and their legend, maintenance in progress,
// current incidents, scheduled maintenance, past incidents, recent
// maintenance.
func TestSectionOrder(t *testing.T) {
	out, err := Render(contrastDoc())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range regexp.MustCompile(`<h2 id="([a-z-]+)"|class="(legend)"`).FindAllStringSubmatch(string(out.Index), -1) {
		got = append(got, m[1]+m[2])
	}
	want := []string{"overall-h", "components-h", "legend", "in-progress-h", "current-h", "scheduled-h", "history-h", "completed-h"}
	if !slices.Equal(got, want) {
		t.Errorf("sections in order %v, want %v", got, want)
	}
	m, err := Render(minimalDoc())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"No incidents reported.", "No recent incidents."} {
		if !strings.Contains(string(m.Index), want) {
			t.Errorf("a calm page does not say %q", want)
		}
	}
	for _, absent := range []string{"in-progress-h", "scheduled-h", "completed-h"} {
		if strings.Contains(string(m.Index), absent) {
			t.Errorf("a page with no maintenance has section %s", absent)
		}
	}
}

// TestBannerDetail: the banner says what is going on and links to it, as
// the notices now sit below the components.
func TestBannerDetail(t *testing.T) {
	out, err := Render(contrastDoc())
	if err != nil {
		t.Fatal(err)
	}
	page := string(out.Index)
	want := `<p class="detail"><a href="#incident-inc-2">2 incidents</a> and <a href="#maintenance-m-3">maintenance on Billing</a> in progress, below. No current data for Search.</p>`
	if !strings.Contains(page, want) {
		t.Errorf("banner detail is not\n%s\nin\n%s", want, regexp.MustCompile(`<p class="detail">.*</p>`).FindString(page))
	}
	for _, id := range []string{`id="incident-inc-2"`, `id="maintenance-m-3"`} {
		if !strings.Contains(page, id) {
			t.Errorf("the banner links to %s, which the page does not have", id)
		}
	}
	if !strings.Contains(page, `<p class="asof">As of <time datetime="2026-11-25T13:05:00Z">Nov 25, 1:05 PM UTC</time></p>`) {
		t.Error("the banner does not say when it was true")
	}
	calm, err := Render(minimalDoc())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(calm.Index), `class="detail"`) {
		t.Error("a calm page's banner has a detail line")
	}
}

// TestMeasuredProblems: a degraded or out component gets a card under the
// current incidents, saying who set its state and, only when the document
// says, since when; it is shown even when a posted incident covers it, as
// on the status site.
func TestMeasuredProblems(t *testing.T) {
	d := fullDoc()
	out, err := Render(d)
	if err != nil {
		t.Fatal(err)
	}
	page := string(out.Index)
	for _, want := range []string{
		`<h3>API: <span class="tone s-outage">`,
		`Detected automatically by our monitors · since <time datetime="2026-11-25T12:50:00Z">Nov 25, 12:50 PM UTC</time> (about 15 minutes)</p>`,
		`<h3>Checkout: <span class="tone s-degraded">`,
		`>Status set by our team</span></p>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("index.html lacks %s", want)
		}
	}
	if strings.Count(page, " · since ") != 1 {
		t.Errorf("want exactly one since: Checkout has none, so none is invented")
	}
	if strings.Contains(page, "<h3>Search:") || strings.Contains(page, "<h3>Website:") {
		t.Error("an operational or no-data component has a problem card")
	}
}

func TestTimes(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0: "a few minutes", 4 * time.Minute: "a few minutes", 8 * time.Minute: "about 10 minutes", 22 * time.Minute: "about 20 minutes",
		23 * time.Minute: "about 25 minutes", 57 * time.Minute: "about 55 minutes", 59 * time.Minute: "about 1 hour", 89 * time.Minute: "about 1 hour",
		91 * time.Minute: "about 2 hours", 47 * time.Hour: "about 47 hours", 49 * time.Hour: "about 2 days", 37 * time.Hour: "about 37 hours",
	} {
		if got := about(d); got != want {
			t.Errorf("about(%v) = %q, want %q", d, got, want)
		}
	}
	for d, want := range map[time.Duration]string{
		30 * time.Second: "1 minute", 45 * time.Minute: "45 minutes", time.Hour: "1 hour", 90 * time.Minute: "1 hour 30 minutes",
		24 * time.Hour: "1 day", 52 * time.Hour: "2 days 4 hours",
	} {
		if got := windowLength(d); got != want {
			t.Errorf("windowLength(%v) = %q, want %q", d, got, want)
		}
	}
	c := newClock(at("2026-12-22T20:41:00Z"))
	for _, tc := range []struct{ got, want string }{
		{c.at(at("2026-12-22T20:41:00Z")), "Dec 22, 8:41 PM UTC"},
		{c.at(at("2025-12-31T23:59:00-01:00")), "Jan 1, 12:59 AM UTC"},
		{c.at(at("2025-12-31T09:05:00Z")), "Dec 31, 2025, 9:05 AM UTC"},
		{c.window(at("2026-12-22T20:11:00Z"), at("2026-12-22T21:41:00Z")), "Dec 22, 8:11 – 9:41 PM UTC"},
		{c.window(at("2026-12-22T11:00:00Z"), at("2026-12-22T13:00:00Z")), "Dec 22, 11:00 AM – 1:00 PM UTC"},
		{c.window(at("2026-12-22T23:00:00Z"), at("2026-12-23T01:00:00Z")), "Dec 22, 11:00 PM – Dec 23, 1:00 AM UTC"},
	} {
		if tc.got != tc.want {
			t.Errorf("got %q, want %q", tc.got, tc.want)
		}
	}
}

// TestHead: description, canonical address and icon, each only when the
// page has what it needs.
func TestHead(t *testing.T) {
	out, err := Render(fullDoc())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<meta name="description" content="Acme status: the current state`,
		`<link rel="canonical" href="https://status.acme.test/">`,
		`<link rel="icon" href="https://acme.test/logo.svg">`,
	} {
		if !strings.Contains(string(out.Index), want) {
			t.Errorf("head lacks %s", want)
		}
	}
	m, err := Render(minimalDoc())
	if err != nil {
		t.Fatal(err)
	}
	for _, absent := range []string{`rel="canonical"`, `rel="icon"`, `class="logo"`} {
		if strings.Contains(string(m.Index), absent) {
			t.Errorf("a page without a URL or logo has %s", absent)
		}
	}
}

// TestUptimeFigure: a component's figure is the document's probe-weighted
// availability when it has one, labelled uptime, else the mean of its days,
// labelled as that mean; both round down.
func TestUptimeFigure(t *testing.T) {
	d := minimalDoc()
	d.Components[0].Days = days("2026-11-25", 3, 1, map[string]*float64{"2026-11-25": avail(0.95)})
	for _, tc := range []struct {
		availability *float64
		want         string
	}{
		{nil, `<span class="uptime">98.33% average daily uptime</span>`},
		{avail(0.99999), `<span class="uptime">99.99% uptime</span>`},
		{avail(1), `<span class="uptime">100% uptime</span>`},
	} {
		d.Components[0].Availability = tc.availability
		out, err := Render(d)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(out.Index), tc.want) {
			t.Errorf("availability %v: want %s", tc.availability, tc.want)
		}
	}
}
