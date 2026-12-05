package main

import (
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
	{`licence`, "license"},
	{`colour`, "color"},
	{`\bgrey\b`, "gray"},
	{`\be\.g\.`, "for example"},
	{`(?i)saved chats?\b`, "saved task"},
	{`Settings ›`, "Settings → Section"},
	{`(?i)on its card|on a node.s card|on the node.s card`, "in its details"},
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
	light := cssTokens(css[strings.Index(css, ":root {"):strings.Index(css, "/* Theme:")])
	di := strings.Index(css, `:root[data-theme="dark"]`)
	dark := cssTokens(css[di : di+900])
	merged := map[string]string{}
	for k, v := range light {
		merged[k] = v
	}
	for k, v := range dark {
		merged[k] = v
	}
	for _, th := range []struct {
		name string
		tok  map[string]string
	}{{"light", light}, {"dark", merged}} {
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
