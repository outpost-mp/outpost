package mcppkg

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Tests that mutation testing (testing/mutate) showed were missing: what a node or a registry says is refused
// when it does not add up, and what an admin reads about a program is what gets installed.

// Every way an answer of npm or a list of a node can be wrong, one at a time.
func TestNPMRefusesWhatDoesNotAddUp(t *testing.T) {
	const b = "node_modules/b"
	short := "sha512-" + base64.StdEncoding.EncodeToString([]byte("short"))
	notBase64 := "sha512-" + strings.Repeat("!", 88)
	withHash := func(h string) (func(map[string]entry), func(map[string]string)) {
		return func(m map[string]entry) { m[b]["integrity"] = h },
			func(a map[string]string) { a[npmHost+"b"] = strings.ReplaceAll(a[npmHost+"b"], sum("b"), h) }
	}
	shortList, shortDoc := withHash(short)
	oddList, oddDoc := withHash(notBase64)
	for name, tc := range map[string]struct {
		change func(map[string]entry)
		answer func(map[string]string)
		p      Program
		want   string
	}{
		"a hash that is too short": {change: shortList, answer: shortDoc, want: "hash"},
		"a hash that is no hash":   {change: oddList, answer: oddDoc, want: "hash"},
		"npm sends no JSON":        {answer: func(a map[string]string) { a[npmHost+"b"] = `{"name":"b",` }, want: "cannot be read"},
		"npm sends another package": {answer: func(a map[string]string) {
			a[npmHost+"b"] = strings.Replace(a[npmHost+"b"], `"name":"b"`, `"name":"c"`, 1)
		}, want: "cannot be read"},
		"npm does not say when": {answer: func(a map[string]string) {
			a[npmHost+"b"] = strings.Replace(a[npmHost+"b"], `"time":{"2.0.0"`, `"time":{"1.0.0"`, 1)
		}, want: "does not say when"},
		"a version npm describes oddly": {answer: func(a map[string]string) {
			a[npmHost+"b"] = strings.Replace(a[npmHost+"b"], `"dist":{`, `"dist":7,"x":{`, 1)
		}, want: "npm has no b"},
		"dots in a name":                         {change: func(m map[string]entry) { m["node_modules/b..c"] = m[b] }, want: "place"},
		"no slash before":                        {change: func(m map[string]entry) { m["node_modules/bnode_modules/c"] = m[b] }, want: "place"},
		"an alias with dirt":                     {change: func(m map[string]entry) { m[b]["name"] = "../b" }, want: "false name"},
		"the wrong version of the right package": {p: Program{Version: "1.2.1"}, want: "does not have"},
	} {
		tc.p.Registry, tc.p.Package = NPM, "@a/server"
		a := npmAnswers()
		if tc.answer != nil {
			tc.answer(a)
		}
		if _, err := stub(a).NPM(context.Background(), &tc.p, "", npmFile(tc.change)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	p := &Program{Registry: NPM, Package: "@a/server"}
	many := npmFile(func(m map[string]entry) {
		for i := range maxDeps {
			m[fmt.Sprintf("node_modules/x%d", i)] = m[b]
		}
	})
	if _, err := stub(npmAnswers()).NPM(context.Background(), p, "", many); err == nil || !strings.Contains(err.Error(), "more than 1500") {
		t.Errorf("too many packages: %v", err)
	}
	old := strings.Replace(string(npmFile(nil)), `"lockfileVersion":3`, `"lockfileVersion":1`, 1)
	for name, file := range map[string]string{"no JSON": "x", "an older form": old, "too large": string(npmFile(nil)) + strings.Repeat(" ", maxLock)} {
		if _, err := stub(npmAnswers()).NPM(context.Background(), p, "", []byte(file)); err == nil || !strings.Contains(err.Error(), "cannot be read") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The version asked for is accepted when the list has it, and a false or null mark is no mark.
	marks := npmFile(func(m map[string]entry) { m[b]["link"], m["node_modules/@a/server"]["inBundle"] = nil, false })
	if _, err := stub(npmAnswers()).NPM(context.Background(), &Program{Registry: NPM, Package: "@a/server", Version: "1.2.0"}, "", marks); err != nil {
		t.Error(err)
	}
}

// What a package ships inside itself is for npm to say: the words of the node about it are dropped, and a package
// that npm says ships nothing has no such words left. The shipped one gets no address or hash of its own.
func TestNPMTakesOnlyNpmsWordForBundles(t *testing.T) {
	for _, none := range []string{`null`, `false`, `[]`} {
		a := npmAnswers()
		a[npmHost+"b"] = npmDoc("b", "2.0.0", sum("b"), "2026-01-01T00:00:00Z", `null,"bundleDependencies":`+none)
		l, err := stub(a).NPM(context.Background(), &Program{Registry: NPM, Package: "@a/server"}, "", npmFile(func(m map[string]entry) {
			delete(m, "node_modules/b/node_modules/@c/d")
			m["node_modules/b"]["bundleDependencies"] = []string{"evil"}
		}))
		if err != nil || strings.Contains(string(l.Files), "bundleDependencies") {
			t.Errorf("%s: %v %s", none, err, l.Files)
		}
	}
	l, err := stub(npmAnswers()).NPM(context.Background(), &Program{Registry: NPM, Package: "@a/server"}, "", npmFile(nil))
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Packages map[string]map[string]any `json:"packages"`
	}
	if err := json.Unmarshal(l.Files, &out); err != nil {
		t.Fatal(err)
	}
	in := out.Packages["node_modules/b/node_modules/@c/d"]
	if in == nil || in["integrity"] != nil || in["resolved"] != nil {
		t.Errorf("a shipped package kept the node's words: %v", in)
	}
}

// The list an admin sees names each package once, in order, and says which release is the youngest.
func TestListIsInOrderAndNamesTheYoungest(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 1, d, 0, 0, 0, 0, time.UTC) }
	l := &Lock{Main: Dep{Name: "m", Published: day(2)}, Deps: []Dep{{Name: "z", Version: "1.0.0", Published: day(1)}, {Name: "b", Version: "2.0.0", Published: day(9)},
		{Name: "b", Version: "1.0.0", Published: day(3)}, {Name: "z", Version: "1.0.0", Published: day(1)}}}
	sortDeps(l)
	got := ""
	for _, d := range l.Deps {
		got += d.Name + d.Version + " "
	}
	if got != "b1.0.0 b2.0.0 z1.0.0 " || l.Youngest().Version != "2.0.0" {
		t.Errorf("%s youngest %+v", got, l.Youngest())
	}
}

func TestNpmStartRefusesOddPrograms(t *testing.T) {
	for _, bin := range []string{`{"a":"."}`, `{"a":"x\ny"}`, `{"a":"x\\y"}`, `{"b":"b.js","c":"c.js"}`, `""`, `null`} {
		if got, err := npmStart(&Program{Package: "a"}, json.RawMessage(bin)); err == nil {
			t.Errorf("%s starts %q", bin, got)
		}
	}
	if _, err := npmStart(&Program{Package: "a", Command: "b"}, json.RawMessage(`{"z":"only.js"}`)); err == nil {
		t.Error("another program than the one asked for")
	}
}

func TestPyPIRefusesWhatDoesNotAddUp(t *testing.T) {
	h := func(c string) string { return strings.Repeat(c, 64) }
	const at = "https://pypi.org/pypi/my-server/1.0/json"
	good := pyDoc("my-server", pyFile("bdist_wheel", "m.whl", h("a"), "2026-01-01T00:00:00Z", ""))
	for name, tc := range map[string]struct{ doc, req, version, want string }{
		"no JSON":           {doc: good[:40], want: "cannot be read"},
		"no answer":         {doc: "-", want: "not found"},
		"withdrawn":         {doc: strings.Replace(good, `"version"`, `"yanked":true,"version"`, 1), want: "withdrawn"},
		"not a wheel's end": {doc: strings.ReplaceAll(good, "m.whl", "m.zip"), want: "no ready-made"},
		"a wheel in name":   {doc: strings.ReplaceAll(good, "bdist_wheel", "sdist"), want: "no ready-made"},
		"another version":   {version: "2.0", want: "does not have"},
		"only the others":   {req: "dep==1.0 --hash=sha256:" + h("a"), want: "does not have"},
		"no version":        {req: "my-server==latest", want: "unexpected line"},
		"a hash of nothing": {req: "--hash=sha256:" + h("a"), want: "unexpected line"},
		"too large":         {req: strings.Repeat("#\n", maxLock/2+1), want: "cannot be read"},
		"too long a line":   {req: strings.Repeat("#", 100<<10), want: "too long"},
	} {
		if tc.doc == "" {
			tc.doc = good
		}
		if tc.req == "" {
			tc.req = "# made by uv\nmy-server==1.0 --hash=sha256:" + h("a")
		}
		a := map[string]string{at: tc.doc, "https://pypi.org/pypi/dep/1.0/json": strings.Replace(good, "my-server", "dep", 1)}
		if tc.doc == "-" {
			delete(a, at)
		}
		_, err := stub(a).PyPI(context.Background(), &Program{Registry: PyPI, Package: "my-server", Version: tc.version}, "", []byte(tc.req))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	var many strings.Builder
	for i := range maxDeps + 1 {
		fmt.Fprintf(&many, "p%d==1.0\n", i)
	}
	if _, err := stub(nil).PyPI(context.Background(), &Program{Package: "p1"}, "", []byte(many.String())); err == nil || !strings.Contains(err.Error(), "more than 1500") {
		t.Errorf("too many packages: %v", err)
	}
	// Two files of one version: both stay, and its date is that of the later one.
	two := pyDoc("my-server", pyFile("bdist_wheel", "a.whl", h("b"), "2026-02-01T00:00:00Z", ""), pyFile("bdist_wheel", "b.whl", h("a"), "2026-01-01T00:00:00Z", ""))
	l, err := stub(map[string]string{at: two}).PyPI(context.Background(), &Program{Package: "my-server", Version: "1.0"}, "", []byte("my-server==1.0 --hash=sha256:"+h("b")+" --hash=sha256:"+h("a")))
	if err != nil || l.Main.Published.Month() != time.February || string(l.Files) != "my-server==1.0 --hash=sha256:"+h("a")+" --hash=sha256:"+h("b")+"\n" {
		t.Errorf("%v %+v", err, l)
	}
}

func TestNewest(t *testing.T) {
	c := stub(map[string]string{
		npmHost + "@a%2fb":                `{"dist-tags":{"latest":"2.1.0","next":"3.0.0"},"time":{"2.1.0":"2026-11-30T00:00:00Z","3.0.0":"2026-11-30T00:00:00Z"}}`,
		npmHost + "odd":                   `{"dist-tags":{"latest":"new"}}`,
		npmHost + "cut":                   `{"dist-tags":`,
		"https://pypi.org/pypi/a-b/json":  `{"info":{"version":"2.0"},"urls":[{"upload_time_iso_8601":"2026-11-02T00:00:00Z"},{"upload_time_iso_8601":"2026-11-05T00:00:00Z"},{"upload_time_iso_8601":"2026-11-03T00:00:00Z"}]}`,
		"https://pypi.org/pypi/odd/json":  `{"info":{"version":"new"}}`,
		"https://pypi.org/pypi/cut/json":  `{"info":`,
		"https://pypi.org/pypi/none/json": `{}`,
	})
	for _, tc := range []struct{ reg, name, version, day string }{{NPM, "@a/b", "2.1.0", "2026-11-30"}, {PyPI, "A_b", "2.0", "2026-11-05"}} {
		d, err := c.Newest(context.Background(), tc.reg, tc.name)
		if err != nil || d.Name != tc.name || d.Version != tc.version || d.Published.Format("2006-01-02") != tc.day {
			t.Errorf("%s: %+v %v", tc.name, d, err)
		}
	}
	for _, tc := range [][2]string{{NPM, "odd"}, {NPM, "cut"}, {NPM, "gone"}, {PyPI, "odd"}, {PyPI, "cut"}, {PyPI, "none"}, {PyPI, "gone"}} {
		if d, err := c.Newest(context.Background(), tc[0], tc[1]); err == nil || d.Version != "" {
			t.Errorf("%v: %+v %v", tc, d, err)
		}
	}
}

// The first refusal is the one that is told, and nothing new is asked after it.
func TestCheckingStopsAtTheFirstRefusal(t *testing.T) {
	asked, first := 0, errors.New("no")
	items := make([]int, 500)
	gate := make(chan struct{}, 1)
	gate <- struct{}{}
	err := each(context.Background(), items, func(ctx context.Context, _ int) error {
		<-gate
		asked++
		gate <- struct{}{}
		return first
	})
	if !errors.Is(err, first) || asked > 50 {
		t.Errorf("%v after %d", err, asked)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := each(ctx, items, func(context.Context, int) error { return nil }); err == nil {
		t.Error("a check that was called off passed")
	}
}

// Forms of the setup text that READMEs use, beyond the usual one.
func TestParseMoreForms(t *testing.T) {
	long := strings.Repeat("n", 60)
	for in, want := range map[string]Program{
		`{"mcp":{"servers":{"x":{"command":"npx","args":["a"]}}}}`:  {Registry: NPM, Package: "a", Label: "x"},
		`{"mcp":{"x":{"command":"npx","args":["a"]}}}`:              {Registry: NPM, Package: "a", Label: "x"},
		`{"mcpServers":{"servers":{"command":"npx","args":["a"]}}}`: {Registry: NPM, Package: "a", Label: "servers"},
		`{"` + long + `":{"command":"npx","args":["a"]}}`:           {Registry: NPM, Package: "a", Label: long[:40]},
		`{"command":"CMD.EXE","args":["/C","npx","a"]}`:             {Registry: NPM, Package: "a"},
		"npx\ta\t b":                                      {Registry: NPM, Package: "a", Args: []string{"b"}},
		`npx a "it's" 'say "x"' ""`:                       {Registry: NPM, Package: "a", Args: []string{"it's", `say "x"`, ""}},
		"uvx thing@1.2":                                   {Registry: PyPI, Package: "thing", Version: "1.2"},
		"uvx thing@latest --port 80":                      {Registry: PyPI, Package: "thing", Args: []string{"--port", "80"}},
		"npx a --token --verbose":                         {Registry: NPM, Package: "a", Args: []string{"--token", "--verbose"}},
		"npx a https://user@files.example.com/x":          {Registry: NPM, Package: "a", Args: []string{"https://user@files.example.com/x"}},
		"npx a abcdefghijklmnopqrstuvwxyzabcdefghijklmno": {Registry: NPM, Package: "a", Args: []string{"abcdefghijklmnopqrstuvwxyzabcdefghijklmno"}},
		"npx a 12345678901234567890123456789012":          {Registry: NPM, Package: "a", Args: []string{"12345678901234567890123456789012"}},
	} {
		got, err := Parse(in)
		if err != nil {
			t.Errorf("%s: %v", in, err)
			continue
		}
		if len(got.Args) == 0 {
			got.Args = nil
		}
		if !reflect.DeepEqual(*got, want) {
			t.Errorf("%s: %+v", in, *got)
		}
	}
	for in, want := range map[string]string{
		`{"mcpServers":[1]}`:                             "complete",
		`{"mcp":{"servers":7}}`:                          "complete",
		`{"mcpServers":{"a":7}}`:                         "complete",
		`{"type":"sse","command":"npx","args":["a"]}`:    "web address",
		`{"type":"stdio","url":"https://x.example.com"}`: "web address",
		`{"command":"","args":["a"]}`:                    "no \"command\"",
		`$ `:                                             "one plain npx or uvx line",
		`npx a --opt=ghp_abcdefghijklmnop1234`:           "argument 1",
		`npx a@` + "1.0.0-" + strings.Repeat("a", 80):    "name of a program",
		`uvx a==1.x`:                                     "exact version",
		"npx a " + strings.Repeat("x", maxArg+1):         "argument 1",
		"npx a x\x7fy":                                   "argument 1",
		"npx a" + strings.Repeat(" b", maxArgs+1):        "too many arguments",
		"npx " + strings.Repeat("a", 215):                "name of a package",
		"uvx " + strings.Repeat("a", 215):                "name of a package",
		`{"command":"cmd","args":["/k","npx","a"]}`:      "npx or uvx",
	} {
		if p, err := Parse(in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%.80s: %v (%+v), want %q", in, err, p, want)
		}
	}
}

// Check is what stands between a page's request and a node, whatever Parse would have made.
func TestCheckRefuses(t *testing.T) {
	env := func(n int) (out []EnvVar) {
		for i := range n {
			out = append(out, EnvVar{Name: fmt.Sprintf("A%d", i)})
		}
		return out
	}
	ok := func(p Program) Program { p.Package = "a"; return p }
	for want, ps := range map[string][]Program{
		"npm and PyPI":       {ok(Program{}), ok(Program{Registry: "git"})},
		"no Python version":  {ok(Program{Registry: NPM, Python: "3.12"})},
		"exact version":      {ok(Program{Registry: PyPI, Version: ">=1"}), ok(Program{Registry: NPM, Version: "1"})},
		"name of a program":  {ok(Program{Registry: NPM, Command: "../x"}), ok(Program{Registry: PyPI, Version: "1." + strings.Repeat("0", 70)})},
		"too many settings":  {ok(Program{Registry: NPM, Env: env(maxEnv + 1)})},
		"name of a setting":  {ok(Program{Registry: NPM, Env: []EnvVar{{Name: "A"}, {Name: "A"}}})},
		"too long or cannot": {ok(Program{Registry: NPM, Env: []EnvVar{{"A", strings.Repeat("x", maxValue+1)}}}), ok(Program{Registry: NPM, Env: []EnvVar{{"A", "x\x00"}}})},
	} {
		for _, p := range ps {
			if err := p.Check(); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%.120s: %v, want %q", fmt.Sprintf("%+v", p), err, want)
			}
		}
	}
	p := ok(Program{Registry: NPM, Command: "run", Args: make([]string, maxArgs), Env: env(maxEnv)})
	p.Env[0].Value = strings.Repeat("x", maxValue)
	if err := p.Check(); err != nil {
		t.Errorf("at the limits: %v", err)
	}
}

func TestNewestOld(t *testing.T) {
	day := func(n int) string { return now.AddDate(0, 0, -n).Format(time.RFC3339) }
	wheel := func(n int, more string) string {
		return fmt.Sprintf(`[{"packagetype":"bdist_wheel","upload_time_iso_8601":%q%s}]`, day(n), more)
	}
	c := stub(map[string]string{
		npmHost + "weekly": fmt.Sprintf(`{"dist-tags":{"latest":"1.10.0"},"versions":{"1.8.0":{},"1.9.0":{},"1.9.5":{"deprecated":"broken"},"1.10.0":{},"2.0.0-beta.1":{},"3.0.0":{}},
			"time":{"1.8.0":%q,"1.9.0":%q,"1.9.5":%q,"1.9.9":%q,"1.10.0":%q,"2.0.0-beta.1":%q,"3.0.0":%q}}`, day(40), day(30), day(20), day(20), day(5), day(20), day(20)),
		npmHost + "slow": fmt.Sprintf(`{"dist-tags":{"latest":"1.1.0"},"versions":{"1.0.0":{},"1.1.0":{}},"time":{"1.0.0":%q,"1.1.0":%q}}`, day(90), day(60)),
		npmHost + "new":  fmt.Sprintf(`{"dist-tags":{"latest":"1.0.0"},"versions":{"1.0.0":{}},"time":{"1.0.0":%q}}`, day(2)),
		"https://pypi.org/pypi/weekly/json": fmt.Sprintf(`{"info":{"version":"1.10"},"urls":[{"upload_time_iso_8601":%q}],"releases":{"1.8":%s,"1.9.post1":%s,"1.9":%s,"1.9.1":%s,"1.9.2rc1":%s,"1.9.3":[],"1.10":%s}}`,
			day(5), wheel(40, ""), wheel(25, ""), wheel(30, ""), wheel(20, `,"yanked":true`), wheel(20, ""), wheel(5, "")),
	})
	for _, tc := range []struct{ reg, name, want string }{{NPM, "weekly", "1.9.0"}, {NPM, "slow", "1.1.0"}, {NPM, "new", "1.0.0"}, {PyPI, "weekly", "1.9.post1"}} {
		if d, err := c.NewestOld(context.Background(), tc.reg, tc.name); err != nil || d.Version != tc.want || d.Name != tc.name {
			t.Errorf("%s %s: %+v %v", tc.reg, tc.name, d, err)
		}
	}
	for _, s := range []string{"1.9 1.10", "1.0 1.0.1", "1.0 1.0.post0", "2024.1 1!0.1", "1.0.0 1.0.1-rc.1"} {
		a, b, _ := strings.Cut(s, " ")
		if compareVer(a, b) >= 0 || compareVer(b, a) <= 0 {
			t.Error(s)
		}
	}
	if compareVer("1.0", "1.0.0") != 0 {
		t.Error("1.0 is 1.0.0")
	}
}
