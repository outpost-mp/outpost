package mcppkg

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func sum(c string) string {
	return "sha512-" + base64.StdEncoding.EncodeToString([]byte(strings.Repeat(c, 64)))
}

func tarball(name, v string) string {
	return npmHost + name + "/-/" + name[strings.LastIndexByte(name, '/')+1:] + "-" + v + ".tgz"
}

// stub answers like the registries for a few made-up packages.
func stub(answers map[string]string) *Checker {
	return &Checker{Now: func() time.Time { return now }, Fetch: func(_ context.Context, u string, _ int64) ([]byte, error) {
		if a, ok := answers[u]; ok {
			return []byte(a), nil
		}
		return nil, errors.New("not found: " + u)
	}}
}

func npmDoc(name, version, hash, date, bin string) string {
	return fmt.Sprintf(`{"name":%q,"time":{%q:%q},"versions":{%q:{"bin":%s,"dist":{"tarball":%q,"integrity":%q}}}}`,
		name, version, date, version, bin, tarball(name, version), hash)
}

type entry = map[string]any

func npmFile(change func(map[string]entry)) []byte {
	m := map[string]entry{
		"":                                 {"dependencies": map[string]string{"@a/server": "*"}, "scripts": "x"},
		"node_modules/@a/server":           {"version": "1.2.0", "resolved": tarball("@a/server", "1.2.0"), "integrity": sum("a"), "bin": map[string]string{"server": "dist/i.js"}, "funding": "x"},
		"node_modules/b":                   {"version": "2.0.0", "resolved": tarball("b", "2.0.0"), "integrity": sum("b"), "hasInstallScript": true},
		"node_modules/b/node_modules/@c/d": {"version": "0.1.0", "inBundle": true, "resolved": "https://registry.npmjs.org/evil/-/evil-1.0.0.tgz", "integrity": "sha512-xx"},
	}
	if change != nil {
		change(m)
	}
	b, _ := json.Marshal(map[string]any{"lockfileVersion": 3, "packages": m})
	return b
}

func npmAnswers() map[string]string {
	return map[string]string{
		npmHost + "@a%2fserver": npmDoc("@a/server", "1.2.0", sum("a"), "2026-11-01T00:00:00Z", `{"server":"./dist/i.js","other":"o.js"}`),
		npmHost + "b":           npmDoc("b", "2.0.0", sum("b"), "2026-01-01T00:00:00Z", `null,"bundleDependencies":["@c/d"]`),
	}
}

func TestNPM(t *testing.T) {
	p := &Program{Registry: NPM, Package: "@a/server"}
	l, err := stub(npmAnswers()).NPM(context.Background(), p, "node 22", npmFile(nil))
	if err != nil {
		t.Fatal(err)
	}
	if l.Main.Version != "1.2.0" || l.Start != "node_modules/@a/server/dist/i.js" || len(l.Deps) != 1 || !l.Deps[0].Scripts || l.Youngest().Name != "@a/server" {
		t.Errorf("%+v", l)
	}
	if s := string(l.Files); strings.Contains(s, "funding") || strings.Contains(s, "scripts") || !strings.Contains(s, "@c/d") {
		t.Errorf("the list was not cleaned: %s", s)
	}
	if s := string(l.Files); strings.Contains(s, "evil") || !strings.Contains(s, `"bundleDependencies":["@c/d"]`) {
		t.Errorf("what is shipped inside a package was taken from the node: %s", s)
	}
	again, _ := stub(npmAnswers()).NPM(context.Background(), p, "node 22", npmFile(nil))
	other, _ := stub(npmAnswers()).NPM(context.Background(), p, "node 24", npmFile(nil))
	if l.ID() != again.ID() || l.ID() == other.ID() || len(l.ID()) != 40 {
		t.Error("the folder name does not follow the list and the runtime")
	}
}

// An alias is common deep in a tree (string-width-cjs is string-width). It is checked as what it is.
func TestNPMAlias(t *testing.T) {
	l, err := stub(npmAnswers()).NPM(context.Background(), &Program{Registry: NPM, Package: "@a/server"}, "node 22", npmFile(func(m map[string]entry) {
		m["node_modules/b-cjs"] = entry{"name": "b", "version": "2.0.0", "resolved": tarball("b", "2.0.0"), "integrity": sum("b")}
	}))
	if err != nil || len(l.Deps) != 2 || l.Deps[1].Name != "b" || !strings.Contains(string(l.Files), `"name":"b"`) {
		t.Errorf("%+v, %v", l, err)
	}
}

func TestNPMRefuses(t *testing.T) {
	const main, b = "node_modules/@a/server", "node_modules/b"
	for name, tc := range map[string]struct {
		p      Program
		change func(map[string]entry)
		answer func(map[string]string)
		want   string
	}{
		"other hash": {change: func(m map[string]entry) { m[b]["integrity"] = sum("x") }, want: "hash"},
		"weak hash": {change: func(m map[string]entry) { m[b]["integrity"] = "sha1-xx" }, answer: func(a map[string]string) {
			a[npmHost+"b"] = npmDoc("b", "2.0.0", "sha1-xx", "2026-01-01T00:00:00Z", "null")
		}, want: "hash"},
		"other address": {change: func(m map[string]entry) { m[b]["resolved"] = "https://evil.example.net/b.tgz" }, want: "another address"},
		"registry off host": {change: func(m map[string]entry) { m[b]["resolved"] = "https://evil.example.net/b.tgz" }, answer: func(a map[string]string) {
			a[npmHost+"b"] = strings.ReplaceAll(a[npmHost+"b"], tarball("b", "2.0.0"), "https://evil.example.net/b.tgz")
		}, want: "another address"},
		"git":              {change: func(m map[string]entry) { m[b]["version"] = "git+https://example.com/b" }, want: "registry"},
		"link":             {change: func(m map[string]entry) { m[b]["link"] = true }, want: "registry"},
		"false name":       {change: func(m map[string]entry) { m[main]["name"] = "evil" }, want: "false name"},
		"alias of another": {change: func(m map[string]entry) { m[b]["name"] = "@a/server" }, want: "npm has no @a/server 2.0.0"},
		"ships nothing": {answer: func(a map[string]string) {
			a[npmHost+"b"] = npmDoc("b", "2.0.0", sum("b"), "2026-01-01T00:00:00Z", "null")
		}, want: "does not ship"},
		"path":            {change: func(m map[string]entry) { m["../x"] = m[b] }, want: "place"},
		"path inside":     {change: func(m map[string]entry) { m["node_modules/../../x"] = m[b] }, want: "place"},
		"path word":       {change: func(m map[string]entry) { m["x/node_modules/b"] = m[b] }, want: "place"},
		"bundled in none": {change: func(m map[string]entry) { m["node_modules/z"] = entry{"version": "1.0.0", "inBundle": true} }, want: "no hash"},
		"too young": {answer: func(a map[string]string) {
			a[npmHost+"b"] = npmDoc("b", "2.0.0", sum("b"), "2026-11-25T00:00:00Z", "null")
		}, want: "less than 14 days"},
		"no date": {answer: func(a map[string]string) {
			a[npmHost+"b"] = npmDoc("b", "2.0.1", sum("b"), "2026-01-01T00:00:00Z", "null")
		}, want: "npm has no b 2.0.0"},
		"unknown":          {answer: func(a map[string]string) { delete(a, npmHost+"b") }, want: "not found"},
		"not the package":  {p: Program{Package: "c"}, want: "does not have"},
		"not the version":  {p: Program{Package: "@a/server", Version: "9.9.9"}, want: "does not have"},
		"no such command":  {p: Program{Package: "@a/server", Command: "nope"}, want: "no program named nope"},
		"main in a bundle": {change: func(m map[string]entry) { m[main]["inBundle"] = true }, want: "does not have"},
	} {
		tc.p.Registry = NPM
		if tc.p.Package == "" {
			tc.p.Package = "@a/server"
		}
		a := npmAnswers()
		if tc.answer != nil {
			tc.answer(a)
		}
		if _, err := stub(a).NPM(context.Background(), &tc.p, "", npmFile(tc.change)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	c := stub(npmAnswers())
	c.Now = func() time.Time { return time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC) }
	if _, err := c.NPM(context.Background(), &Program{Registry: NPM, Package: "@a/server"}, "", npmFile(nil)); err == nil {
		t.Error("a day old and accepted")
	}
	c.Young = true
	if _, err := c.NPM(context.Background(), &Program{Registry: NPM, Package: "@a/server"}, "", npmFile(nil)); err != nil {
		t.Errorf("young, and allowed by the admin: %v", err)
	}
}

func TestNpmStartStaysInside(t *testing.T) {
	for bin, want := range map[string]string{
		`"../../../etc/x"`: "node_modules/a/etc/x", `{"a":"./b/../c.js"}`: "node_modules/a/c.js", `{"z":"only.js"}`: "node_modules/a/only.js",
	} {
		if got, err := npmStart(&Program{Package: "a"}, json.RawMessage(bin)); err != nil || got != want {
			t.Errorf("%s: %q %v", bin, got, err)
		}
	}
}

func pyDoc(name string, files ...string) string {
	return `{"info":{"name":"` + name + `","version":"1.0"},"urls":[` + strings.Join(files, ",") + `]}`
}

func pyFile(kind, name, hash, date, more string) string {
	return fmt.Sprintf(`{"packagetype":%q,"filename":%q,"url":"https://files.pythonhosted.org/packages/%s","upload_time_iso_8601":%q,"digests":{"sha256":%q}%s}`, kind, name, name, date, hash, more)
}

func TestPyPI(t *testing.T) {
	h := func(c string) string { return strings.Repeat(c, 64) }
	old, young := "2026-01-01T00:00:00.123456Z", "2026-11-30T00:00:00Z"
	req := "My_Server==1.0 \\\n    --hash=sha256:" + h("a") + " \\\n    --hash=sha256:" + h("b") + "\ndep.x==1.0 \\\n    --hash=sha256:" + h("c") + "\n    # via my-server\n"
	base := func() map[string]string {
		return map[string]string{
			"https://pypi.org/pypi/my-server/1.0/json": pyDoc("My.Server", pyFile("bdist_wheel", "my-1.0.whl", h("a"), old, ""), pyFile("sdist", "my-1.0.tar.gz", h("b"), old, "")),
			"https://pypi.org/pypi/dep-x/1.0/json":     pyDoc("dep-x", pyFile("bdist_wheel", "dep-1.0.whl", h("c"), old, "")),
		}
	}
	p := &Program{Registry: PyPI, Package: "my-server"}
	l, err := stub(base()).PyPI(context.Background(), p, "python 3.12", []byte(req))
	if err != nil {
		t.Fatal(err)
	}
	if want := "dep-x==1.0 --hash=sha256:" + h("c") + "\nmy-server==1.0 --hash=sha256:" + h("a") + "\n"; string(l.Files) != want {
		t.Errorf("%s", l.Files)
	}
	if l.Main.Name != "my-server" || len(l.Deps) != 1 {
		t.Errorf("%+v", l)
	}
	for name, tc := range map[string]struct {
		doc  string // of dep-x
		req  string
		want string
	}{
		"young file":     {doc: pyDoc("dep-x", pyFile("bdist_wheel", "d.whl", h("c"), young, "")), want: "less than 14 days"},
		"source only":    {doc: pyDoc("dep-x", pyFile("sdist", "d.tar.gz", h("c"), old, "")), want: "no ready-made"},
		"other hash":     {doc: pyDoc("dep-x", pyFile("bdist_wheel", "d.whl", h("d"), old, "")), want: "no ready-made"},
		"withdrawn file": {doc: pyDoc("dep-x", pyFile("bdist_wheel", "d.whl", h("c"), old, `,"yanked":true`)), want: "no ready-made"},
		"other host":     {doc: strings.ReplaceAll(pyDoc("dep-x", pyFile("bdist_wheel", "d.whl", h("c"), old, "")), "files.pythonhosted.org", "evil.example.net"), want: "no ready-made"},
		"other package":  {doc: pyDoc("evil"), want: "cannot be read"},
		"address":        {req: "x @ https://evil.example.net/x.whl", want: "unexpected line"},
		"option":         {req: "--index-url https://evil.example.net", want: "unexpected line"},
		"marker":         {req: "x==1.0 ; python_version > '3'", want: "unexpected line"},
		"twice":          {req: "my-server==1.0", want: "unexpected line"},
		"range":          {req: "x>=1.0", want: "unexpected line"},
	} {
		a := base()
		if tc.doc != "" {
			a["https://pypi.org/pypi/dep-x/1.0/json"] = tc.doc
		}
		if _, err := stub(a).PyPI(context.Background(), p, "", []byte(req+tc.req+"\n")); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

// Against the real registries, by hand: OUTPOST_LIVE_NPM=package-lock.json OUTPOST_LIVE_PYPI=requirements.txt
// (made with npm and uv) and OUTPOST_LIVE_PACKAGE_NPM / _PYPI for the package names.
func TestLiveRegistries(t *testing.T) {
	c := &Checker{Now: time.Now, Fetch: func(ctx context.Context, u string, max int64) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		return io.ReadAll(io.LimitReader(res.Body, max))
	}}
	for _, r := range []string{NPM, PyPI} {
		up := strings.ToUpper(r)
		file := os.Getenv("OUTPOST_LIVE_" + up)
		if file == "" {
			continue
		}
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		p := &Program{Registry: r, Package: os.Getenv("OUTPOST_LIVE_PACKAGE_" + up)}
		start, check := time.Now(), c.NPM
		if r == PyPI {
			check = c.PyPI
		}
		l, err := check(context.Background(), p, "live", b)
		if err != nil {
			t.Errorf("%s: %v", r, err)
			continue
		}
		t.Logf("%s: %+v and %d more, start %q, youngest %+v, %s", r, l.Main, len(l.Deps), l.Start, l.Youngest(), time.Since(start).Round(time.Millisecond))
		if again, err := check(context.Background(), p, "live", l.Files); err != nil || again.ID() != l.ID() {
			t.Errorf("%s: the cleaned list does not pass again: %v", r, err)
		}
	}
}
