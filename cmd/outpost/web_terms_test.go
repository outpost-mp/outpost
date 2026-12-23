package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Guards for docs/DESIGN.md: the words and tokens the web UI must not drift from. When one of these fails,
// fix the string (the table in docs/DESIGN.md says what to write instead); do not loosen the test.

var bannedUI = []struct{ re, say string }{
	{`(?i)licence`, "license"},
	{`(?i)colour`, "color"},
	{`(?i)\bgrey\b`, "gray"},
	{`(?i)\be\.g\.`, "for example"},
	{`(?i)saved chats?\b`, "saved task"},
	{`Settings ›`, "Settings → Section"},
	{`(?i)on its card|on a node.s card|on the node.s card`, "in its details"},
	{`(?i)\bnode cards?\b`, "the node's details"},
	{`(?i)\bturn on exec\b|\bwith exec\b|\bexec on\b`, "Allow commands"},
	{`(?i)publish to updates`, "Publish release"},
	{`(?i)\bsettings,? pictures\b`, "Settings → Images"},
	{`(?i)chat and pictures`, "Chat and images"},
	{`class="send"`, `class="primary"`},
}

func webSources(t *testing.T) map[string]string {
	t.Helper()
	files, _ := filepath.Glob("../../web/*.js")
	files = append(files, "../../web/index.html")
	out := map[string]string{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Base(f)] = string(b)
	}
	return out
}

func TestWebUIBannedWords(t *testing.T) {
	for name, src := range webSources(t) {
		for i, line := range strings.Split(src, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "//") { // comments may use any word
				continue
			}
			for _, b := range bannedUI {
				if regexp.MustCompile(b.re).MatchString(line) {
					t.Errorf("web/%s:%d uses %q, write %q (docs/DESIGN.md)", name, i+1, b.re, b.say)
				}
			}
		}
	}
}

// Text the page shows that comes from the controller or a node: the same spelling, in every string of the Go code.
func TestGoStringsUseUISpelling(t *testing.T) {
	words := regexp.MustCompile(`(?i)licence|colour|\bgrey\b`)
	files, _ := filepath.Glob("*.go")
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			l, ok := n.(*ast.BasicLit)
			if !ok || l.Kind != token.STRING {
				return true
			}
			// Prompts for a model are not UI text, and a lookup may need the other spelling.
			if m := words.FindString(l.Value); m != "" && !goSpellingAllow[name] {
				t.Errorf("%s has %q in a string: write license, color, gray (docs/DESIGN.md)", fset.Position(l.Pos()), m)
			}
			return true
		})
	}
}

// goSpellingAllow are files whose matches were looked at: text for a model, or words to recognize, not to show.
var goSpellingAllow = map[string]bool{"visual.go": true}

// Color emoji look different on every OS and ignore the theme: icons are SVG symbols (docs/DESIGN.md).
// The reaction picker is the exception, because there the emoji is the content.
func TestWebUIHasNoColorEmoji(t *testing.T) {
	emoji := regexp.MustCompile("[\U0001F300-\U0001FAFF]")
	for name, src := range webSources(t) {
		for i, line := range strings.Split(src, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "//") || strings.Contains(line, "CHAT_GOOD") {
				continue
			}
			if m := emoji.FindString(line); m != "" {
				t.Errorf("web/%s:%d has the color emoji %s: use an SVG symbol from the sprite (docs/DESIGN.md)", name, i+1, m)
			}
		}
	}
}

func TestStyleHasNoColorFallbacks(t *testing.T) {
	b, err := os.ReadFile("../../web/style.css")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`var\(--[a-z-]+,\s*#[0-9a-fA-F]{3,8}\)`)
	for i, line := range strings.Split(string(b), "\n") {
		if m := re.FindString(line); m != "" {
			t.Errorf("web/style.css:%d has a hard-coded fallback %s: the tokens always exist, drop it", i+1, m)
		}
	}
}

func cssTokens(block string) map[string]string {
	m := map[string]string{}
	for _, x := range regexp.MustCompile(`(--[a-z-]+):\s*#([0-9a-fA-F]{6}|[0-9a-fA-F]{3})\b`).FindAllStringSubmatch(block, -1) {
		h := x[2]
		if len(h) == 3 {
			h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
		}
		m[x[1]] = "#" + h
	}
	return m
}

func lum(hex string) float64 {
	ch := func(s string) float64 {
		v, _ := strconv.ParseUint(s, 16, 8)
		c := float64(v) / 255
		if c <= 0.03928 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	h := strings.TrimPrefix(hex, "#")
	return 0.2126*ch(h[0:2]) + 0.7152*ch(h[2:4]) + 0.0722*ch(h[4:6])
}

func contrast(a, b string) float64 {
	x, y := lum(a), lum(b)
	if x < y {
		x, y = y, x
	}
	return (x + 0.05) / (y + 0.05)
}

// Every text color a theme defines must be readable (WCAG AA, 4.5:1) on the surfaces it is drawn on.
func TestThemeTokenContrast(t *testing.T) {
	b, err := os.ReadFile("../../web/style.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	// block is the text of the first rule with this selector, up to its closing brace.
	block := func(sel string) string {
		t.Helper()
		_, rest, ok := strings.Cut(css, sel+" {")
		body, _, ok2 := strings.Cut(rest, "}")
		if !ok || !ok2 {
			t.Fatalf("style.css has no rule %s", sel)
		}
		return body
	}
	over := func(base map[string]string, blocks ...string) map[string]string {
		m := maps.Clone(base)
		for _, b := range blocks {
			maps.Copy(m, cssTokens(b))
		}
		return m
	}
	type theme struct {
		name string
		tok  map[string]string
	}
	light := cssTokens(css[strings.Index(css, ":root {"):strings.Index(css, "/* Theme:")])
	darkRule := block(`:root[data-theme="dark"]`)
	dark := over(light, darkRule)
	themes := []theme{{"light", light}, {"dark", dark}}
	// The same values stand twice, once for "dark" chosen in Settings and once for a dark system: they must not drift.
	twin := func(name, chosen, system string) {
		if a, b := cssTokens(chosen), cssTokens(system); len(a) == 0 || !maps.Equal(a, b) {
			t.Errorf("%s: the dark colors chosen in Settings and those of a dark system differ:\n%v\n%v", name, a, b)
		}
	}
	twin("default", darkRule, block(`:root:not([data-theme="light"])`))
	accents := map[string]bool{}
	for _, m := range regexp.MustCompile(`:root\[data-accent="([a-z]+)"\] \{`).FindAllStringSubmatch(css, -1) {
		accents[m[1]] = true
	}
	if len(accents) < 5 {
		t.Fatalf("found only the accents %v", accents)
	}
	for a := range accents {
		sel := `:root[data-accent="` + a + `"]`
		chosen := block(sel + `[data-theme="dark"]`)
		twin(a, chosen, block(sel+`:not([data-theme="light"])`))
		themes = append(themes, theme{a + " light", over(light, block(sel))}, theme{a + " dark", over(dark, chosen)})
	}
	for _, th := range themes {
		for _, fg := range []string{"--ink", "--muted", "--accent", "--good", "--warn", "--bad"} {
			for _, bg := range []string{"--panel", "--bg"} {
				if th.tok[fg] == "" || th.tok[bg] == "" {
					t.Fatalf("%s theme: missing %s or %s", th.name, fg, bg)
				}
				if c := contrast(th.tok[fg], th.tok[bg]); c < 4.5 {
					t.Errorf("%s theme: %s on %s is %.2f:1 (needs 4.5)", th.name, fg, bg, c)
				}
			}
		}
		if c := contrast(th.tok["--accent-ink"], th.tok["--accent-fill"]); c < 4.5 {
			t.Errorf("%s theme: --accent-ink on --accent-fill is %.2f:1 (needs 4.5)", th.name, c)
		}
	}
}
