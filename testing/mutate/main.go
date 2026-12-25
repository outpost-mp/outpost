//go:build linux

// Command mutate breaks the code on purpose, one small break at a time, and reports the breaks no test
// notices. See testing/README.md ("Mutation testing"). It edits no source file, but it runs the tests with
// broken code as the current user, and a broken program can write or delete files a test would never touch:
// run it as shown there, on a machine or container that can be thrown away, never on a cluster machine.
//
//	go run ./testing/mutate -files 'controller_auth|userdata' -out /tmp/mutate
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type pkgInfo struct {
	Dir, ImportPath, Name, Export string
	GoFiles, TestGoFiles          []string
	XTestGoFiles                  []string
	Module                        *struct{ Path, Dir string }
	DepOnly                       bool
}

// test is one top-level test in one package's test program.
type test struct {
	Pkg  int     `json:"pkg"`
	Name string  `json:"name"`
	Secs float64 `json:"secs"`
	Hits []int   `json:"hits"`
	Bad  bool    `json:"bad"` // failed with nothing broken: not used
}

type result struct {
	mutant
	Status string  `json:"status"` // killed, timeout, survived, untested, slow (only tests that -slow left out)
	By     string  `json:"by,omitempty"`
	Tests  int     `json:"tests"`
	Secs   float64 `json:"secs"`
	Flaky  string  `json:"flaky,omitempty"` // tests that failed once and then passed with the same mutant
	Slow   int     `json:"slow,omitempty"`  // tests left out by -slow
}

type runner struct {
	root, out string
	pkgs      []pkgInfo
	bins      []string
	muts      []mutant
	tests     []test
	slow      float64
	only      *regexp.Regexp // -tests: the tests to run (nil: all)
	runSeq    int
	mu        sync.Mutex
}

func main() {
	var (
		pkgs   = flag.String("pkgs", "./cmd/outpost,./internal/...,./transfer", "packages to break, comma separated")
		files  = flag.String("files", "", "only breaks in files whose path matches this expression")
		funcs  = flag.String("funcs", "", "only breaks in functions whose name matches this expression")
		ops    = flag.String("ops", "", "only these kinds of break, comma separated")
		since  = flag.String("since", "", "only breaks in lines that differ from this commit or branch")
		tests  = flag.String("tests", "", "with -retry: run only the tests whose name matches this expression, such as the ones just added")
		sample = flag.Int("sample", 0, "try at most this many, picked at random")
		seed   = flag.Int64("seed", 1, "seed for -sample")
		jobs   = flag.Int("j", 2*runtime.NumCPU(), "test programs to run at the same time")
		slow   = flag.Float64("slow", 0, "leave out tests that take longer than this many seconds (0: none, but they always run last)")
		out    = flag.String("out", "/tmp/outpost-mutate", "folder for the build, the record of tests and results.jsonl")
		retry  = flag.Bool("retry", false, "try only the breaks that no test noticed last time, again (after adding tests)")
		list   = flag.Bool("list", false, "only count the breaks per file")
		report = flag.Bool("report", false, "try nothing, only show the results so far")
	)
	flag.Parse()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-stop
		giveUp(errors.New("interrupted"))
	}()
	r := &runner{out: *out, slow: *slow}
	want, err := newFilter(*files, *funcs, *ops)
	if err == nil && *since != "" {
		want.lines, err = changedLines(*since)
	}
	if err == nil && *tests != "" {
		r.only, err = regexp.Compile(*tests)
		if err == nil && !*retry {
			err = errors.New("-tests needs -retry: a break that only the other tests notice would be listed as not noticed")
		}
	}
	switch {
	case err != nil:
	case *report:
		var all []result
		if all, err = r.results(); err == nil {
			show(slices.DeleteFunc(all, func(x result) bool { return !want.match(x.mutant) }))
		}
	default:
		err = r.run(*pkgs, want, *sample, *seed, *jobs, *retry, *list)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "mutate:", err)
		os.Exit(1)
	}
}

// filter picks breaks by file, function, kind and line.
type filter struct {
	file, fn *regexp.Regexp
	ops      string
	lines    map[string]bool // "file:line" of the lines to break (nil: all)
}

func newFilter(files, funcs, ops string) (f filter, err error) {
	if f.file, err = regexp.Compile(files); err != nil {
		return f, err
	}
	f.fn, err = regexp.Compile(funcs)
	f.ops = ops
	return f, err
}

func (f filter) match(m mutant) bool {
	if f.lines != nil && !f.lines[m.File+":"+strconv.Itoa(m.Line)] {
		return false
	}
	return f.file.MatchString(m.File) && f.fn.MatchString(m.Func) && (f.ops == "" || strings.Contains(","+f.ops+",", ","+m.Op+","))
}

var hunkHead = regexp.MustCompile(`^@@ -\S+ \+(\d+)(?:,(\d+))? @@`)

// changedLines lists the lines of Go code, as "file:line", that are new or different in the working tree since
// the point where it left rev. The paths are relative to the module, as in a mutant.
func changedLines(rev string) (map[string]bool, error) {
	run := func(name string, args ...string) (string, error) {
		c := exec.Command(name, args...)
		c.Stderr = os.Stderr
		b, err := c.Output()
		if err != nil {
			return "", fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
		}
		return strings.TrimSpace(string(b)), nil
	}
	mod, err := run("go", "env", "GOMOD")
	if err != nil {
		return nil, err
	}
	git := func(args ...string) (string, error) { // names as they are, whatever the user's git settings say
		return run("git", append([]string{"-C", filepath.Dir(mod), "-c", "core.quotePath=false"}, args...)...)
	}
	base, err := git("merge-base", rev, "HEAD")
	if err != nil {
		return nil, fmt.Errorf("-since %s: %w", rev, err)
	}
	diff, err := git("diff", "-U0", "--relative", "--no-color", "--no-ext-diff", "--src-prefix=a/", "--dst-prefix=b/", base, "--", "*.go")
	if err != nil {
		return nil, err
	}
	lines, file := map[string]bool{}, ""
	for l := range strings.SplitSeq(diff, "\n") {
		if f, is := strings.CutPrefix(l, "+++ b/"); is {
			file = f
		}
		if m := hunkHead.FindStringSubmatch(l); m != nil {
			at, _ := strconv.Atoi(m[1])
			n := 1
			if m[2] != "" {
				n, _ = strconv.Atoi(m[2])
			}
			for i := range n {
				lines[file+":"+strconv.Itoa(at+i)] = true
			}
		}
	}
	added, err := git("ls-files", "--others", "--exclude-standard", "--", "*.go") // not known to git yet: all of it is new
	if err != nil {
		return nil, err
	}
	for _, f := range strings.FieldsFunc(added, func(c rune) bool { return c == '\n' }) {
		b, err := os.ReadFile(filepath.Join(filepath.Dir(mod), f))
		if err != nil {
			return nil, err
		}
		for i := range strings.Count(string(b), "\n") + 1 {
			lines[f+":"+strconv.Itoa(i+1)] = true
		}
	}
	return lines, nil
}

func (r *runner) run(pkgs string, want filter, sample int, seed int64, jobs int, retry, list bool) error {
	if err := os.MkdirAll(r.out, 0o755); err != nil {
		return err
	}
	if err := r.build(strings.Split(pkgs, ",")); err != nil {
		return err
	}
	fmt.Printf("%d breaks in %d packages\n", len(r.muts), len(r.pkgs))
	var picked []mutant
	for _, m := range r.muts {
		if want.match(m) {
			picked = append(picked, m)
		}
	}
	if list {
		n := map[string]int{}
		for _, m := range picked {
			n[m.File]++
		}
		for _, f := range sortedKeys(n) {
			fmt.Printf("%6d %s\n", n[f], f)
		}
		return nil
	}
	if err := r.learn(jobs); err != nil {
		return err
	}
	if sample > 0 && sample < len(picked) && !retry {
		rand.New(rand.NewSource(seed)).Shuffle(len(picked), func(i, j int) { picked[i], picked[j] = picked[j], picked[i] })
		picked = picked[:sample]
	}
	return r.tryAll(picked, jobs, retry)
}

func sortedKeys[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// build writes the instrumented sources, and compiles one test program per package.
func (r *runner) build(patterns []string) error {
	args := append([]string{"list", "-deps", "-export", "-json=Dir,ImportPath,Name,Export,GoFiles,TestGoFiles,XTestGoFiles,Module,DepOnly"}, patterns...)
	cmd := exec.Command("go", args...)
	cmd.Stderr = os.Stderr
	data, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("go list: %w", err)
	}
	exports := map[string]string{}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	for {
		var p pkgInfo
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return err
		}
		exports[p.ImportPath] = p.Export
		if !p.DepOnly && p.Module != nil && len(p.GoFiles) > 0 {
			r.pkgs = append(r.pkgs, p)
		}
	}
	if len(r.pkgs) == 0 {
		return errors.New("no packages")
	}
	r.root = r.pkgs[0].Module.Dir
	rtPath := r.pkgs[0].Module.Path + "/internal/mutrt"
	src := filepath.Join(r.out, "mutate-src")
	if err := os.RemoveAll(src); err != nil {
		return err
	}
	overlay := map[string]string{}
	put := func(path string, body []byte) error {
		rel, err := filepath.Rel(r.root, path)
		if err != nil {
			return err
		}
		to := filepath.Join(src, rel)
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		overlay[path] = to
		return os.WriteFile(to, body, 0o644)
	}
	if err := put(filepath.Join(r.root, "internal", "mutrt", "mutrt.go"), []byte(rtSource)); err != nil {
		return err
	}
	next := 0
	for _, p := range r.pkgs {
		fset := token.NewFileSet()
		imp := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
			for _, v := range []string{path, r.pkgs[0].Module.Path + "/vendor/" + path} {
				if f := exports[v]; f != "" {
					return os.Open(f)
				}
			}
			return nil, fmt.Errorf("no export data for %s", path)
		})
		var parsed []*ast.File
		var bodies [][]byte
		for _, name := range p.GoFiles {
			path := filepath.Join(p.Dir, name)
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			f, err := parser.ParseFile(fset, path, b, parser.ParseComments|parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			parsed, bodies = append(parsed, f), append(bodies, b)
		}
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}}
		if _, err := (&types.Config{Importer: imp}).Check(p.ImportPath, fset, parsed, info); err != nil {
			return fmt.Errorf("type check %s: %w", p.ImportPath, err)
		}
		for i, f := range parsed {
			path := filepath.Join(p.Dir, p.GoFiles[i])
			rel, _ := filepath.Rel(r.root, path)
			body, muts := instrument(fset, info, f, bodies[i], rel, &next)
			r.muts = append(r.muts, muts...)
			if err := put(path, body); err != nil {
				return err
			}
		}
		if err := put(filepath.Join(p.Dir, "zz_mutant_shim.go"), fmt.Appendf(nil, rtShim, p.Name, rtPath)); err != nil {
			return err
		}
	}
	ov, _ := json.Marshal(map[string]any{"Replace": overlay})
	ovFile := filepath.Join(r.out, "overlay.json")
	if err := os.WriteFile(ovFile, ov, 0o644); err != nil {
		return err
	}
	for i, p := range r.pkgs {
		if len(p.TestGoFiles)+len(p.XTestGoFiles) == 0 {
			r.bins = append(r.bins, "")
			continue
		}
		bin := filepath.Join(r.out, fmt.Sprintf("%d-%s.test", i, p.Name))
		c := exec.Command("go", "test", "-c", "-vet=off", "-overlay", ovFile, "-o", bin, p.ImportPath)
		c.Dir = r.root
		if b, err := c.CombinedOutput(); err != nil {
			return fmt.Errorf("build %s: %w\n%s", p.ImportPath, err, b)
		}
		r.bins = append(r.bins, bin)
	}
	return nil
}

// runTests runs the named tests of one package with mutant id live (-1: none). It reports whether they
// passed, the test that failed when that is known, and whether the time ran out.
func (r *runner) runTests(pkg int, names []string, id int, hits string, limit time.Duration) (ok bool, failed string, timeout bool, output string) {
	r.mu.Lock()
	r.runSeq++
	mark := fmt.Sprintf("OUTPOST_MUTANT_RUN=%d-%d.", os.Getpid(), r.runSeq)
	tmp := filepath.Join(r.out, "mutate-tmp", strconv.Itoa(r.runSeq))
	r.mu.Unlock()
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		giveUp(err)
	}
	defer func() {
		killMarked(mark)
		_ = os.RemoveAll(tmp)
	}()
	// The memory limit stops a break that allocates without end from taking the machine down.
	c := exec.Command("sh", "-c", `ulimit -d 6000000; exec "$@"`, "sh", r.bins[pkg],
		"-test.run", "^("+strings.Join(names, "|")+")$", "-test.failfast", "-test.v", "-test.count=1",
		"-test.timeout="+(limit+time.Minute).String()) // in case this program is killed and cannot stop them itself
	c.Dir = r.pkgs[pkg].Dir
	c.Env = append(os.Environ(), mark, "TMPDIR="+tmp, "GOMAXPROCS=2")
	if id >= 0 {
		c.Env = append(c.Env, "OUTPOST_MUTANT="+strconv.Itoa(id))
	}
	if hits != "" {
		c.Env = append(c.Env, "OUTPOST_MUTANT_HITS="+hits)
	}
	logFile, err := os.Create(filepath.Join(tmp, ".output"))
	if err != nil {
		giveUp(err)
	}
	defer logFile.Close()
	c.Stdout, c.Stderr = logFile, logFile
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if stopping.Load() {
		select {} // the program is about to end
	}
	if err := c.Start(); err != nil {
		giveUp(err)
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	select {
	case err = <-done:
	case <-time.After(limit):
		timeout = true
		_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
		err = <-done
	}
	b, _ := os.ReadFile(logFile.Name())
	running := ""
	for _, line := range strings.Split(string(b), "\n") {
		if n, is := strings.CutPrefix(line, "=== RUN   "); is {
			running, _, _ = strings.Cut(n, "/")
		}
		if n, is := strings.CutPrefix(line, "--- FAIL: "); is && failed == "" {
			failed, _, _ = strings.Cut(n, " ")
		}
	}
	if failed == "" && err != nil {
		failed = running // a crash or a hang: the test that was running
	}
	if len(b) > 6000 {
		b = b[len(b)-6000:]
	}
	return err == nil && !timeout, failed, timeout, string(b)
}

// stopping is set once test programs are being ended from outside: how they end says nothing about a break.
var stopping atomic.Bool

// giveUp ends the run when a test program cannot be started at all (a full disk, say): counted as a failed
// test, that would look like a break that was noticed. The results so far are kept.
func giveUp(err error) {
	fmt.Fprintln(os.Stderr, "mutate: stopped:", err)
	stopping.Store(true)
	stopAll()
	os.Exit(1)
}

// stopAll ends every test program that is running.
func stopAll() {
	for range 2 { // twice, for one that was just being started
		killMarked(fmt.Sprintf("OUTPOST_MUTANT_RUN=%d-", os.Getpid()))
		time.Sleep(300 * time.Millisecond)
	}
}

// killMarked stops every process whose environment holds mark: a test program, and what a test left behind
// (fake servers and the like).
func killMarked(mark string) {
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	for _, d := range dirs {
		b, err := os.ReadFile(d + "/environ")
		if err != nil || !strings.Contains(string(b), mark) {
			continue
		}
		if pid, err := strconv.Atoi(filepath.Base(d)); err == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

// learn runs every test on its own once, with nothing broken, and records which breaks each one reaches.
// The record is kept in the out folder and used again while the test programs stay the same.
func (r *runner) learn(jobs int) error {
	stamp, record := "", "tests.json"
	if r.only != nil { // kept apart, so that the record of all tests stays
		stamp, record = r.only.String()+"\n", "tests-chosen.json"
	}
	for _, b := range r.bins {
		if b == "" {
			continue
		}
		out, err := exec.Command("sha256sum", b).Output()
		if err != nil {
			return err
		}
		stamp += string(out)
	}
	file := filepath.Join(r.out, record)
	var saved struct {
		Stamp string `json:"stamp"`
		Tests []test `json:"tests"`
	}
	if b, err := os.ReadFile(file); err == nil && json.Unmarshal(b, &saved) == nil && saved.Stamp == stamp {
		r.tests = saved.Tests
		fmt.Printf("%d tests (recorded earlier)\n", len(r.tests))
		return nil
	}
	for i, b := range r.bins {
		if b == "" {
			continue
		}
		c := exec.Command(b, "-test.list", "^(Test|Fuzz)")
		c.Dir = r.pkgs[i].Dir
		out, err := c.Output()
		if err != nil {
			return fmt.Errorf("list tests of %s: %w", r.pkgs[i].ImportPath, err)
		}
		for _, n := range strings.Fields(string(out)) {
			if r.only == nil || r.only.MatchString(n) {
				r.tests = append(r.tests, test{Pkg: i, Name: n})
			}
		}
	}
	if len(r.tests) == 0 {
		return errors.New("no test to run")
	}
	start := time.Now()
	parallel(jobs, len(r.tests), func(i int) {
		t := &r.tests[i]
		hits := filepath.Join(r.out, fmt.Sprintf("hits-%d", i))
		defer os.Remove(hits)
		for try := 0; try < 2; try++ {
			if os.WriteFile(hits, make([]byte, len(r.muts)+1), 0o644) != nil {
				t.Bad = true
				return
			}
			at := time.Now()
			ok, _, _, out := r.runTests(t.Pkg, []string{t.Name}, -1, hits, 3*time.Minute)
			t.Secs, t.Bad = time.Since(at).Seconds(), !ok
			if ok {
				break
			}
			if try == 1 {
				fmt.Printf("not used, fails with nothing broken: %s\n%s\n", t.Name, out)
			}
		}
		b, _ := os.ReadFile(hits)
		for id, h := range b {
			if h != 0 {
				t.Hits = append(t.Hits, id)
			}
		}
	})
	fmt.Printf("%d tests recorded in %s\n", len(r.tests), time.Since(start).Round(time.Second))
	saved.Stamp, saved.Tests = stamp, r.tests
	b, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	return os.WriteFile(file, b, 0o644)
}

func parallel(jobs, n int, f func(int)) {
	var wg sync.WaitGroup
	next := make(chan int)
	for range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				f(i)
			}
		}()
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
}

// batches splits a mutant's tests into runs: a few quick ones first, because most breaks are noticed at once.
func batches(tests []test) [][]test {
	sort.SliceStable(tests, func(i, j int) bool {
		if tests[i].Pkg != tests[j].Pkg {
			return tests[i].Pkg < tests[j].Pkg
		}
		return tests[i].Secs < tests[j].Secs
	})
	var out [][]test
	size, secs := 6, 0.0
	var cur []test
	for _, t := range tests {
		if len(cur) > 0 && (cur[0].Pkg != t.Pkg || len(cur) >= size || secs+t.Secs > 15) {
			out, cur, secs, size = append(out, cur), nil, 0, 60
		}
		cur, secs = append(cur, t), secs+t.Secs
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

func (r *runner) try(m mutant, tests []test) result {
	res := result{mutant: m, Tests: len(tests)}
	start := time.Now()
	defer func() { res.Secs = time.Since(start).Seconds() }()
	var use []test
	for _, t := range tests {
		if r.slow > 0 && t.Secs > r.slow {
			res.Slow++
			continue
		}
		use = append(use, t)
	}
	if len(use) == 0 {
		res.Status = "untested"
		if res.Slow > 0 {
			res.Status = "slow"
		}
		return res
	}
	for _, b := range batches(use) { // quick tests first, so slow ones only run when nothing else noticed
		for len(b) > 0 {
			var names []string
			secs := 0.0
			for _, t := range b {
				names, secs = append(names, t.Name), secs+t.Secs
			}
			limit := time.Duration((20 + 4*secs) * float64(time.Second))
			ok, failed, timeout, _ := r.runTests(b[0].Pkg, names, m.ID, "", limit)
			if ok {
				break
			}
			if timeout {
				res.Status, res.By = "timeout", failed
				return res
			}
			// A test that fails only because the machine is busy must not count as noticing the break:
			// it has to fail twice.
			check := names
			if failed != "" {
				check = []string{failed}
			}
			if ok, _, _, _ := r.runTests(b[0].Pkg, check, m.ID, "", limit); !ok {
				res.Status, res.By = "killed", failed
				return res
			}
			res.Flaky = strings.TrimSpace(res.Flaky + " " + failed)
			rest := b[:0:0]
			for _, t := range b {
				if t.Name != failed {
					rest = append(rest, t)
				}
			}
			if len(rest) == len(b) {
				break
			}
			b = rest
		}
	}
	res.Status = "survived"
	return res
}

func (r *runner) tryAll(picked []mutant, jobs int, retry bool) error {
	reach := map[int][]test{}
	for _, t := range r.tests {
		if t.Bad {
			continue
		}
		for _, id := range t.Hits {
			reach[id] = append(reach[id], test{Pkg: t.Pkg, Name: t.Name, Secs: t.Secs})
		}
	}
	old, err := r.results()
	if err != nil {
		return err
	}
	tried, missed, last := map[string]bool{}, map[string]bool{}, map[string]result{}
	for _, x := range old {
		last[x.key()] = x
		tried[x.key()], missed[x.key()] = true, !x.noticed()
	}
	var todo []mutant
	for _, m := range picked {
		if retry && missed[m.key()] || !retry && !tried[m.key()] {
			todo = append(todo, m)
		}
	}
	fmt.Printf("%d of %d breaks to try, %d tried earlier\n", len(todo), len(picked), len(tried))
	f, err := os.OpenFile(r.resultsFile(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	count := map[string]int{}
	var all []result
	start := time.Now()
	var mu sync.Mutex
	var writeErr error
	parallel(jobs, len(todo), func(i int) {
		x := r.try(todo[i], reach[todo[i].ID])
		if stopping.Load() {
			return
		}
		if was, is := last[x.key()]; is && r.only != nil && !x.noticed() {
			x = was // the chosen tests say nothing about whether the others reach it
		}
		b, _ := json.Marshal(x)
		mu.Lock()
		defer mu.Unlock()
		if _, err := f.Write(append(b, '\n')); err != nil {
			writeErr = err
		}
		count[x.Status]++
		all = append(all, x)
		if n := len(all); n%200 == 0 {
			fmt.Printf("%d of %d after %s: %v\n", n, len(todo), time.Since(start).Round(time.Second), count)
		}
	})
	if writeErr != nil {
		return writeErr
	}
	show(all)
	fmt.Printf("took %s\n", time.Since(start).Round(time.Second))
	return nil
}

func (x result) noticed() bool { return x.Status == "killed" || x.Status == "timeout" }

func (r *runner) resultsFile() string { return filepath.Join(r.out, "results.jsonl") }

// results reads what earlier runs found; the last word on each break counts.
func (r *runner) results() ([]result, error) {
	f, err := os.Open(r.resultsFile())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	defer f.Close()
	at := map[string]int{}
	var all []result
	s := bufio.NewScanner(f)
	s.Buffer(nil, 1<<20)
	for s.Scan() {
		var x result
		if json.Unmarshal(s.Bytes(), &x) != nil {
			continue // a line cut short by a stopped run
		}
		if i, seen := at[x.key()]; seen {
			all[i] = x
			continue
		}
		at[x.key()] = len(all)
		all = append(all, x)
	}
	return all, s.Err()
}

// show lists the breaks nothing noticed, by file and function, and the totals.
func show(all []result) {
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Col < b.Col
	})
	count := map[string]int{}
	head := ""
	for _, x := range all {
		count[x.Status]++
		if x.noticed() {
			continue
		}
		if h := x.File + " " + x.Func; h != head {
			fmt.Println(h)
			head = h
		}
		what := "not noticed"
		if x.Status == "untested" {
			what = "no test here"
		} else if x.Status == "slow" {
			what = "only slow tests here, left out"
		}
		fmt.Printf("  %d: %s: %s: %s\n", x.Line, what, opText[x.Op], x.Src)
	}
	fmt.Printf("\n%d tried: %d noticed, %d ended in a hang or time limit, %d not noticed, %d reached by no test, %d only by tests that -slow left out\n",
		len(all), count["killed"], count["timeout"], count["survived"], count["untested"], count["slow"])
}
