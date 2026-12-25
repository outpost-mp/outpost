package mcppkg

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A node works out which versions a program needs, because npm and uv know the rules. It is not believed:
// the controller asks the registry itself about every package on the list, and what gets installed is the
// list the controller wrote from the answers.

// MinAge is how long a version must have been out. Most bad releases are found and taken down sooner.
const MinAge = 14 * 24 * time.Hour

const (
	maxLock  = 2 << 20
	maxDeps  = 1500
	maxFetch = 64 << 20 // npm's record of a package with thousands of versions
	npmHost  = "https://registry.npmjs.org/"
)

// Dep is one package of a list.
type Dep struct {
	Name      string    `json:"name"`
	Version   string    `json:"version"`
	Published time.Time `json:"published"`
	Scripts   bool      `json:"scripts,omitempty"` // has an install script, which is never run
}

// Lock is a checked list: exactly what to install.
type Lock struct {
	Registry string `json:"registry"`
	Runtime  string `json:"runtime"` // what it was worked out for, such as "python 3.12 linux/amd64"
	Main     Dep    `json:"main"`
	Deps     []Dep  `json:"deps"`            // everything else, by name
	Start    string `json:"start,omitempty"` // npm: the file to start, relative to the install folder
	Files    []byte `json:"files"`           // package-lock.json, or a requirements file with hashes
}

// ID names the folder the list is installed in: another list, or another runtime, is another folder.
func (l *Lock) ID() string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\n%s\n%s\n", l.Registry, l.Runtime, l.Start)
	h.Write(l.Files)
	return hex.EncodeToString(h.Sum(nil))[:40]
}

// Youngest is the newest release on the list.
func (l *Lock) Youngest() Dep {
	y := l.Main
	for _, d := range l.Deps {
		if d.Published.After(y.Published) {
			y = d
		}
	}
	return y
}

// Checker asks the registries.
type Checker struct {
	// Fetch gets a registry address, at most max bytes. It must not follow a redirect to another host.
	Fetch func(ctx context.Context, url string, max int64) ([]byte, error)
	Now   func() time.Time
	Young bool // the admin accepted versions younger than MinAge
}

func (c *Checker) old(d Dep) error {
	if d.Published.IsZero() {
		return fmt.Errorf("%s %s: the registry does not say when it was published", d.Name, d.Version)
	}
	if !c.Young && c.Now().Sub(d.Published) < MinAge {
		return fmt.Errorf("%s %s was published less than %d days ago", d.Name, d.Version, int(MinAge.Hours()/24))
	}
	return nil
}

// each runs f for every item, a few at a time, and stops at the first error.
func each[T any](ctx context.Context, items []T, f func(context.Context, T) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	slots := make(chan struct{}, 6)
	for _, it := range items {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			if err := f(ctx, it); err != nil {
				cancel(err)
			}
		}()
	}
	wg.Wait()
	return context.Cause(ctx)
}

// ---- npm ----

type npmEntry struct {
	at, name string
	m        map[string]json.RawMessage
	version  string
	dep      Dep
	around   *npmEntry // for one shipped inside another package: that package
}

func (e *npmEntry) text(k string) string {
	var s string
	_ = json.Unmarshal(e.m[k], &s)
	return s
}

func (e *npmEntry) is(k string) bool {
	v, ok := e.m[k]
	return ok && string(v) != "false" && string(v) != "null"
}

// npmKeep are the parts of a lock entry that npm needs to install it.
var npmKeep = []string{"name", "version", "resolved", "integrity", "inBundle", "bundleDependencies", "dependencies", "optionalDependencies",
	"peerDependencies", "peerDependenciesMeta", "optional", "peer", "bin", "engines", "os", "cpu", "libc", "hasInstallScript"}

// PackageJSON is the package.json that goes with a list for npm.
func (l *Lock) PackageJSON() []byte { return packageJSON(l.Main) }

func packageJSON(d Dep) []byte {
	b, _ := json.Marshal(map[string]any{"name": "sealed", "version": "1.0.0", "private": true, "dependencies": map[string]string{d.Name: d.Version}})
	return b
}

// npmPath splits the place of a package in the tree, "node_modules/a/node_modules/@b/c", into its name and
// the place of the package that holds it.
func npmPath(at string) (name, parent string, ok bool) {
	i := strings.LastIndex(at, "node_modules/")
	if i < 0 {
		return "", "", false
	}
	name, parent = at[i+len("node_modules/"):], strings.TrimSuffix(at[:i], "/")
	if !npmAnyName.MatchString(name) || strings.Contains(name, "..") {
		return "", "", false
	}
	if parent == "" {
		return name, "", true
	}
	_, _, ok = npmPath(parent)
	return name, parent, ok && at[i-1] == '/'
}

// npmAnyName also takes the capital letters that some old packages have.
var npmAnyName = regexp.MustCompile(`^(@[A-Za-z0-9][A-Za-z0-9._-]*/)?[A-Za-z0-9_][A-Za-z0-9._-]*$`)

// NPM checks a package-lock.json that a node made for p.
func (c *Checker) NPM(ctx context.Context, p *Program, runtime string, file []byte) (*Lock, error) {
	var in struct {
		Version  int                                   `json:"lockfileVersion"`
		Packages map[string]map[string]json.RawMessage `json:"packages"`
	}
	if len(file) > maxLock || json.Unmarshal(file, &in) != nil || in.Version != 3 {
		return nil, errors.New("the node's list of packages cannot be read")
	}
	if len(in.Packages) > maxDeps {
		return nil, fmt.Errorf("it needs more than %d other packages", maxDeps)
	}
	all := map[string]*npmEntry{}
	byName := map[string][]*npmEntry{}
	for at, m := range in.Packages {
		if at == "" {
			continue // the made-up package that asks for this one; written again below
		}
		name, _, ok := npmPath(at)
		if !ok {
			return nil, fmt.Errorf("unexpected place in the list: %q", clip(at))
		}
		e := &npmEntry{at: at, name: name, m: m}
		e.version = e.text("version")
		if n := e.text("name"); n != "" && n != name { // an alias: judged, and shown, as the package it really is
			if !npmName.MatchString(n) || at == "node_modules/"+p.Package {
				return nil, fmt.Errorf("%s is another package under a false name (%s)", name, clip(n))
			}
			name, e.name = n, n
		}
		if e.is("link") || !npmVer.MatchString(e.version) {
			return nil, fmt.Errorf("%s does not come from the registry", name)
		}
		all[at] = e
		if !e.is("inBundle") {
			byName[name] = append(byName[name], e)
		}
	}
	main := all["node_modules/"+p.Package]
	if main == nil || main.is("inBundle") || p.Version != "" && main.version != p.Version {
		return nil, fmt.Errorf("the node's list does not have %s", p.Package)
	}
	// A package shipped inside another one has no hash of its own; the one around it does.
	for _, e := range all {
		up := e
		for up.is("inBundle") {
			_, parent, _ := npmPath(up.at)
			next := all[parent]
			if next == nil {
				return nil, fmt.Errorf("%s has no hash", e.name)
			}
			up = next
		}
		if up != e {
			e.around = up
		}
	}
	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	slices.Sort(names)
	var start string
	err := each(ctx, names, func(ctx context.Context, name string) error {
		b, err := c.Fetch(ctx, npmHost+strings.Replace(name, "/", "%2f", 1), maxFetch)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		var doc struct {
			Name     string                     `json:"name"`
			Time     map[string]json.RawMessage `json:"time"`
			Versions map[string]json.RawMessage `json:"versions"`
		}
		if json.Unmarshal(b, &doc) != nil || doc.Name != name {
			return fmt.Errorf("%s: npm's answer cannot be read", name)
		}
		for _, e := range byName[name] {
			var v struct {
				Bin  json.RawMessage `json:"bin"`
				Dist struct {
					Tarball   string `json:"tarball"`
					Integrity string `json:"integrity"`
				} `json:"dist"`
				Scripts map[string]json.RawMessage `json:"scripts"`
				Bundle  json.RawMessage            `json:"bundleDependencies"`
				Bundled json.RawMessage            `json:"bundledDependencies"`
			}
			raw, ok := doc.Versions[e.version]
			if !ok || json.Unmarshal(raw, &v) != nil {
				return fmt.Errorf("npm has no %s %s", name, e.version)
			}
			if e.text("integrity") != v.Dist.Integrity || !goodSHA512(v.Dist.Integrity) {
				return fmt.Errorf("%s %s: its hash is not the one npm gives", name, e.version)
			}
			if e.text("resolved") != v.Dist.Tarball || !strings.HasPrefix(v.Dist.Tarball, npmHost+name+"/-/") {
				return fmt.Errorf("%s %s: it would come from another address than npm's", name, e.version)
			}
			delete(e.m, "bundleDependencies") // what it ships is for npm to say, not the node
			for _, b := range []json.RawMessage{v.Bundled, v.Bundle} {
				if s := string(b); s != "" && s != "null" && s != "false" && s != "[]" {
					e.m["bundleDependencies"] = b
				}
			}
			var when time.Time
			_ = json.Unmarshal(doc.Time[e.version], &when)
			e.dep = Dep{Name: name, Version: e.version, Published: when, Scripts: e.is("hasInstallScript")}
			if err := c.old(e.dep); err != nil {
				return err
			}
			if e == main {
				if start, err = npmStart(p, v.Bin); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, e := range all {
		if e.around == nil {
			continue
		}
		if !e.around.is("bundleDependencies") {
			return nil, fmt.Errorf("%s does not ship %s, as the list says", e.around.name, e.name)
		}
		delete(e.m, "resolved") // it comes out of the package around it, or not at all
		delete(e.m, "integrity")
	}
	l := &Lock{Registry: NPM, Runtime: runtime, Main: main.dep, Start: start}
	out := map[string]any{"": map[string]any{"name": "sealed", "version": "1.0.0", "dependencies": map[string]string{main.name: main.version}}}
	for at, e := range all {
		if e != main && e.dep.Name != "" {
			l.Deps = append(l.Deps, e.dep)
		}
		m := map[string]json.RawMessage{}
		for _, k := range npmKeep {
			if v, ok := e.m[k]; ok {
				m[k] = v
			}
		}
		out[at] = m
	}
	sortDeps(l)
	l.Files, err = json.Marshal(map[string]any{"name": "sealed", "version": "1.0.0", "lockfileVersion": 3, "requires": true, "packages": out})
	return l, err
}

func sortDeps(l *Lock) {
	slices.SortFunc(l.Deps, func(a, b Dep) int {
		if n := strings.Compare(a.Name, b.Name); n != 0 {
			return n
		}
		return strings.Compare(a.Version, b.Version)
	})
	l.Deps = slices.Compact(l.Deps)
}

func goodSHA512(s string) bool {
	b, ok := strings.CutPrefix(s, "sha512-")
	raw, err := base64.StdEncoding.DecodeString(b)
	return ok && err == nil && len(raw) == 64
}

// npmStart finds the file to start: the command asked for, the only one, or the one named like the package.
func npmStart(p *Program, bin json.RawMessage) (string, error) {
	short := p.Package[strings.LastIndexByte(p.Package, '/')+1:]
	cmds := map[string]string{}
	var one string
	if json.Unmarshal(bin, &one) == nil && one != "" {
		cmds[short] = one
	} else {
		_ = json.Unmarshal(bin, &cmds)
	}
	want := p.Command
	if want == "" {
		want = short
	}
	file, ok := cmds[want]
	if !ok && p.Command == "" && len(cmds) == 1 {
		for _, file = range cmds {
			ok = true
		}
	}
	if !ok {
		return "", fmt.Errorf("%s has no program named %s to start", p.Package, want)
	}
	file = path.Clean("/" + file)[1:]
	if file == "" || strings.ContainsAny(file, "\\\x00\n") {
		return "", fmt.Errorf("%s has an odd name for its program", p.Package)
	}
	return "node_modules/" + p.Package + "/" + file, nil
}

// ---- PyPI ----

var (
	reqLine = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)==([^\s;\\]+)$`)
	hashOpt = regexp.MustCompile(`^--hash=sha256:([0-9a-f]{64})$`)
	dashes  = regexp.MustCompile(`[-_.]+`)
)

// PyName is the one spelling PyPI treats all spellings of a name as (PEP 503).
func PyName(s string) string { return strings.ToLower(dashes.ReplaceAllString(s, "-")) }

type pyReq struct {
	name, version string
	hashes        map[string]bool
}

// readReqs reads "name==1.2 --hash=sha256:… --hash=…" items, the form uv writes; nothing else is accepted.
func readReqs(file []byte) ([]*pyReq, error) {
	var out []*pyReq
	seen := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(file))
	sc.Buffer(nil, 64<<10)
	for sc.Scan() {
		l, _, _ := strings.Cut(sc.Text(), " #")
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			continue
		}
		for _, w := range strings.Fields(strings.TrimSuffix(strings.TrimSpace(l), "\\")) {
			if m := hashOpt.FindStringSubmatch(w); m != nil && len(out) > 0 {
				out[len(out)-1].hashes[m[1]] = true
				continue
			}
			m := reqLine.FindStringSubmatch(w)
			if m == nil || !pypiVer.MatchString(m[2]) || seen[PyName(m[1])] {
				return nil, fmt.Errorf("unexpected line in the list: %q", clip(w))
			}
			seen[PyName(m[1])] = true
			out = append(out, &pyReq{name: PyName(m[1]), version: m[2], hashes: map[string]bool{}})
		}
	}
	return out, sc.Err()
}

// PyPI checks a requirements file with hashes that a node made for p. Only ready-made wheels stay on the
// list: building one would run the package's own code.
func (c *Checker) PyPI(ctx context.Context, p *Program, runtime string, file []byte) (*Lock, error) {
	if len(file) > maxLock {
		return nil, errors.New("the node's list of packages cannot be read")
	}
	reqs, err := readReqs(file)
	if err != nil {
		return nil, err
	}
	if len(reqs) > maxDeps {
		return nil, fmt.Errorf("it needs more than %d other packages", maxDeps)
	}
	l := &Lock{Registry: PyPI, Runtime: runtime}
	deps := make([]Dep, len(reqs))
	idx := make([]int, len(reqs))
	keep := make([][]string, len(reqs))
	for i := range idx {
		idx[i] = i
	}
	err = each(ctx, idx, func(ctx context.Context, i int) error {
		r := reqs[i]
		b, err := c.Fetch(ctx, "https://pypi.org/pypi/"+url.PathEscape(r.name)+"/"+url.PathEscape(r.version)+"/json", maxFetch)
		if err != nil {
			return fmt.Errorf("%s: %w", r.name, err)
		}
		var doc struct {
			Info struct {
				Name    string `json:"name"`
				Version string `json:"version"`
				Yanked  bool   `json:"yanked"`
			} `json:"info"`
			URLs []struct {
				Kind     string    `json:"packagetype"`
				URL      string    `json:"url"`
				Filename string    `json:"filename"`
				Yanked   bool      `json:"yanked"`
				Uploaded time.Time `json:"upload_time_iso_8601"`
				Digests  struct {
					SHA256 string `json:"sha256"`
				} `json:"digests"`
			} `json:"urls"`
		}
		if json.Unmarshal(b, &doc) != nil || PyName(doc.Info.Name) != r.name {
			return fmt.Errorf("%s: PyPI's answer cannot be read", r.name)
		}
		if doc.Info.Yanked {
			return fmt.Errorf("%s %s was withdrawn by its author", r.name, r.version)
		}
		d := Dep{Name: r.name, Version: r.version}
		var young error
		for _, f := range doc.URLs {
			if f.Kind != "bdist_wheel" || f.Yanked || !r.hashes[f.Digests.SHA256] || !strings.HasPrefix(f.URL, "https://files.pythonhosted.org/") || !strings.HasSuffix(f.Filename, ".whl") {
				continue
			}
			// Judged by file: a new one can be added to an old version at any time.
			one := Dep{Name: r.name, Version: r.version, Published: f.Uploaded}
			if err := c.old(one); err != nil {
				young = err
				continue
			}
			keep[i] = append(keep[i], f.Digests.SHA256)
			if f.Uploaded.After(d.Published) {
				d.Published = f.Uploaded
			}
		}
		if len(keep[i]) == 0 {
			if young != nil {
				return young
			}
			return fmt.Errorf("%s %s has no ready-made file whose hash is the one PyPI gives", r.name, r.version)
		}
		slices.Sort(keep[i])
		deps[i] = d
		return nil
	})
	if err != nil {
		return nil, err
	}
	var lines []string
	for i, d := range deps {
		if d.Name == PyName(p.Package) {
			l.Main = d
		} else {
			l.Deps = append(l.Deps, d)
		}
		lines = append(lines, d.Name+"=="+d.Version+" --hash=sha256:"+strings.Join(keep[i], " --hash=sha256:"))
	}
	if l.Main.Name == "" || p.Version != "" && l.Main.Version != p.Version {
		return nil, fmt.Errorf("the node's list does not have %s", p.Package)
	}
	slices.Sort(lines)
	sortDeps(l)
	l.Files = []byte(strings.Join(lines, "\n") + "\n")
	return l, nil
}

// Newest is the version the registry offers to people who do not ask for one, however young.
func (c *Checker) Newest(ctx context.Context, registry, name string) (Dep, error) {
	if registry == NPM {
		var doc struct {
			Tags map[string]string    `json:"dist-tags"`
			Time map[string]time.Time `json:"time"`
		}
		b, err := c.Fetch(ctx, npmHost+strings.Replace(name, "/", "%2f", 1), maxFetch)
		if err != nil {
			return Dep{}, err
		}
		if json.Unmarshal(b, &doc) != nil || !npmVer.MatchString(doc.Tags["latest"]) {
			return Dep{}, errors.New("npm's answer cannot be read")
		}
		return Dep{Name: name, Version: doc.Tags["latest"], Published: doc.Time[doc.Tags["latest"]]}, nil
	}
	var doc struct {
		Info struct {
			Version string `json:"version"`
		} `json:"info"`
		URLs []struct {
			Uploaded time.Time `json:"upload_time_iso_8601"`
		} `json:"urls"`
	}
	b, err := c.Fetch(ctx, "https://pypi.org/pypi/"+url.PathEscape(PyName(name))+"/json", maxFetch)
	if err != nil {
		return Dep{}, err
	}
	if json.Unmarshal(b, &doc) != nil || !pypiVer.MatchString(doc.Info.Version) {
		return Dep{}, errors.New("PyPI's answer cannot be read")
	}
	d := Dep{Name: name, Version: doc.Info.Version}
	for _, u := range doc.URLs {
		if u.Uploaded.After(d.Published) {
			d.Published = u.Uploaded
		}
	}
	return d, nil
}

// NewestOld is the newest version that has been out for MinAge, as a look-up would pick it: the registry's own newest
// one, or while that is too young the highest one before it. A package with a release every week always has a newest
// version that is too young. When there is none it is what Newest gives.
func (c *Checker) NewestOld(ctx context.Context, registry, name string) (Dep, error) {
	top, err := c.Newest(ctx, registry, name)
	if err != nil || c.old(top) == nil {
		return top, err
	}
	out := map[string]time.Time{} // versions and when they came out
	if registry == NPM {
		var doc struct {
			Time     map[string]time.Time `json:"time"`
			Versions map[string]struct {
				Deprecated any `json:"deprecated"`
			} `json:"versions"`
		}
		b, err := c.Fetch(ctx, npmHost+strings.Replace(name, "/", "%2f", 1), maxFetch)
		if err != nil {
			return Dep{}, err
		}
		if json.Unmarshal(b, &doc) != nil {
			return Dep{}, errors.New("npm's answer cannot be read")
		}
		for v, x := range doc.Versions { // a withdrawn version is only left in time
			if npmVer.MatchString(v) && !strings.Contains(v, "-") && (x.Deprecated == nil || x.Deprecated == false || x.Deprecated == "") {
				out[v] = doc.Time[v]
			}
		}
	} else {
		var doc struct {
			Releases map[string][]struct {
				Kind     string    `json:"packagetype"`
				Yanked   bool      `json:"yanked"`
				Uploaded time.Time `json:"upload_time_iso_8601"`
			} `json:"releases"`
		}
		b, err := c.Fetch(ctx, "https://pypi.org/pypi/"+url.PathEscape(PyName(name))+"/json", maxFetch)
		if err != nil {
			return Dep{}, err
		}
		if json.Unmarshal(b, &doc) != nil {
			return Dep{}, errors.New("PyPI's answer cannot be read")
		}
		for v, files := range doc.Releases {
			if !pypiVer.MatchString(v) || pyEarly.MatchString(v) {
				continue
			}
			for _, f := range files { // judged by file, as in PyPI
				if f.Kind == "bdist_wheel" && !f.Yanked && c.old(Dep{Published: f.Uploaded}) == nil && f.Uploaded.After(out[v]) {
					out[v] = f.Uploaded
				}
			}
		}
	}
	best := top
	for v, at := range out {
		d := Dep{Name: name, Version: v, Published: at}
		if c.old(d) == nil && compareVer(v, top.Version) < 0 && (best == top || compareVer(v, best.Version) > 0) {
			best = d
		}
	}
	return best, nil
}

var (
	pyEarly = regexp.MustCompile(`\d(a|b|rc)\d|\.dev\d`) // a version before the finished one
	verPart = regexp.MustCompile(`\d+`)
)

// compareVer compares two finished versions by their numbers: PyPI's epoch, the parts between the dots (one that is
// missing is 0) and .postN. The top version may be an early one; it then counts as the finished one.
func compareVer(a, b string) int {
	split := func(v string) (epoch, post int, parts []int) {
		v, _, _ = strings.Cut(v, "+")
		v, _, _ = strings.Cut(v, "-")
		if e, rest, ok := strings.Cut(v, "!"); ok {
			epoch, _ = strconv.Atoi(e)
			v = rest
		}
		v, p, ok := strings.Cut(v, ".post")
		if ok {
			post, _ = strconv.Atoi(verPart.FindString(p))
			post++
		}
		if i := strings.IndexAny(v, "abrd"); i >= 0 {
			v = strings.TrimSuffix(v[:i], ".")
		}
		for _, s := range verPart.FindAllString(v, -1) {
			n, _ := strconv.Atoi(s)
			parts = append(parts, n)
		}
		for len(parts) > 0 && parts[len(parts)-1] == 0 {
			parts = parts[:len(parts)-1]
		}
		return epoch, post, parts
	}
	ea, pa, xa := split(a)
	eb, pb, xb := split(b)
	return cmp.Or(cmp.Compare(ea, eb), slices.Compare(xa, xb), cmp.Compare(pa, pb))
}
