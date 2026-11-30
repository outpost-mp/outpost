package main

import (
	"io/fs"
	"path"
	"regexp"
	"strings"
	"testing"
)

// The web UI is plain script files loaded by <script> tags, in order, with no
// build step. Nothing type-checks that, so a file that is not listed in
// index.html would silently never run. This keeps the page and the folder in step.
func TestWebScriptsAreAllLoadedInOrder(t *testing.T) {
	html, err := webFS.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, m := range regexp.MustCompile(`<script src="([^"]+)"></script>`).FindAllStringSubmatch(string(html), -1) {
		listed = append(listed, m[1])
	}
	files, err := fs.Glob(webFS, "web/*.js")
	if err != nil {
		t.Fatal(err)
	}
	onDisk := map[string]bool{}
	for _, f := range files {
		onDisk[path.Base(f)] = true
	}
	inPage := map[string]bool{}
	for _, n := range listed {
		if inPage[n] {
			t.Errorf("%s is loaded twice", n)
		}
		inPage[n] = true
		if !onDisk[n] {
			t.Errorf("index.html loads %s, which does not exist", n)
		}
	}
	for n := range onDisk {
		if !inPage[n] {
			t.Errorf("web/%s is not loaded by index.html, so it would never run", n)
		}
	}
	idx := func(n string) int {
		for i, s := range listed {
			if s == n {
				return i
			}
		}
		return -1
	}
	// guard.js reads app.js globals only when called; app.js defines the helpers
	// everything else uses; boot.js starts the UI and must come after every page.
	if idx("app.js") < 0 || idx("boot.js") != len(listed)-1 {
		t.Errorf("boot.js must be the last script and app.js must be loaded: %v", listed)
	}
	for _, n := range listed {
		if n != "theme.js" && n != "guard.js" && n != "app.js" && idx(n) < idx("app.js") {
			t.Errorf("%s is loaded before app.js", n)
		}
	}
	// Each file is its own script, so each opts into strict mode on its own.
	for _, f := range files {
		b, _ := webFS.ReadFile(f)
		// images.js predates the split and runs in sloppy mode; making it strict
		// is a separate, behaviour-affecting change.
		if f != "web/images.js" && !strings.HasPrefix(string(b), "'use strict';") {
			t.Errorf("%s does not start with 'use strict';", f)
		}
	}
}

// The UI uses the styled askConfirm / askText dialogs (confirm.js) instead of the
// browser's confirm(), alert() and prompt(), which show a native popup with the
// controller address. This fails if one comes back in any web script.
func TestNoNativePopups(t *testing.T) {
	files, err := fs.Glob(webFS, "web/*.js")
	if err != nil {
		t.Fatal(err)
	}
	native := regexp.MustCompile(`(^|[^.\w$])(window\.)?(confirm|alert|prompt)\s*\(`)
	for _, f := range files {
		src, err := webFS.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(src), "\n") {
			code := line
			if j := strings.Index(code, "//"); j >= 0 && !strings.Contains(code[:j], "'") && !strings.Contains(code[:j], "\"") {
				code = code[:j]
			}
			if native.MatchString(code) {
				t.Errorf("%s:%d uses a native popup; use askConfirm or askText from confirm.js: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}

// dialogs.js declares a global open(id) that replaces window.open, so any other
// script calling window.open runs the dialog opener and throws "ov is null".
// New-tab actions use openTab from app.js instead.
func TestNoWindowOpen(t *testing.T) {
	files, err := fs.Glob(webFS, "web/*.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		src, err := webFS.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(src), "\n") {
			code := line
			if j := strings.Index(code, "//"); j >= 0 {
				code = code[:j]
			}
			if strings.Contains(code, "window.open(") {
				t.Errorf("%s:%d calls window.open, which dialogs.js shadows; use openTab from app.js: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}

// Scripts share globals, so a top-level function or variable named like a
// browser API (open, close, print, find, ...) silently replaces it for every
// file. That broke "Open in new tab" once (open shadowed window.open).
func TestWebScriptsDoNotShadowBrowserGlobals(t *testing.T) {
	bad := regexp.MustCompile(`(?m)^(?:async\s+)?(?:function\s+|(?:const|let|var)\s+)(open|close|print|alert|confirm|prompt|find|stop|focus|blur|fetch|name|status|length|history|location|event|top|parent|self|origin|scroll|screen|external|opener|frames|closed|document|navigator|performance|crypto|toolbar|menubar|statusbar|scrollbars|personalbar)\b`)
	files, _ := fs.Glob(webFS, "web/*.js")
	for _, f := range files {
		b, err := webFS.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range bad.FindAllStringSubmatch(string(b), -1) {
			t.Errorf("%s declares a top-level %q, which shadows the browser's own window.%s; give it another name", f, m[1], m[1])
		}
	}
}
