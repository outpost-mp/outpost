// Command leftovers writes the test file that testing/leftovers.sh adds to cmd/outpost: after every test it reads and
// writes back each package variable that some test assigns as a whole (name = value). One element or field of a variable
// that a test changes is not covered.
package main

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// safe names variables that tests change without a race, which the check cannot see.
var safe = map[string]string{
	"sleepSysNow":        "changed under sleepSysMu (setSleepSys)",
	"statusHoldMax":      "changed under the lock of threadReports",
	"threadReportWindow": "changed under the lock of threadReports",
	"watchdog":           "every name that starts so: the tests that change them wait for the watchdogs of earlier tests first (waitWatchdogs)",
}

// emptied names caches that a test may replace with an empty one: no later test reads what was in them.
var emptied = map[string]string{
	"webCache": "pages read lately (weblookup.go)",
}

func main() {
	state := len(os.Args) > 2 && os.Args[1] == "-state" // the check split_test.sh adds: see stateCheck below
	files, err := filepath.Glob(filepath.Join(os.Args[len(os.Args)-1], "*.go"))
	must(err)
	fset := token.NewFileSet()
	vars := map[string]bool{}
	var swappables, flags []string // flags: the atomic.Bool variables, which the program sets as well as the tests
	var tests []*ast.File
	for _, f := range files {
		ok, err := build.Default.MatchFile(filepath.Dir(f), filepath.Base(f))
		must(err)
		if !ok {
			continue
		}
		a, err := parser.ParseFile(fset, f, nil, 0)
		must(err)
		if strings.HasSuffix(f, "_test.go") {
			tests = append(tests, a)
			continue
		}
		for _, d := range a.Decls {
			if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.VAR {
				for _, s := range g.Specs {
					v := s.(*ast.ValueSpec)
					t, _ := v.Type.(*ast.SelectorExpr)
					for i, n := range v.Names {
						if t != nil && t.Sel.Name == "Bool" && fmt.Sprint(t.X) == "atomic" {
							flags = append(flags, n.Name)
						}
						vars[n.Name] = n.Name != "_"
						if i < len(v.Values) {
							if c, ok := v.Values[i].(*ast.CallExpr); ok {
								if f, ok := c.Fun.(*ast.Ident); ok && f.Name == "swappableOf" {
									swappables = append(swappables, n.Name)
								}
							}
						}
					}
				}
			}
		}
	}
	changed := map[string]bool{}
	for _, a := range tests {
		for _, d := range a.Decls {
			if f, ok := d.(*ast.FuncDecl); !ok || f.Name.Name == "init" || f.Name.Name == "TestMain" {
				continue // before the first test
			}
			ast.Inspect(d, func(n ast.Node) bool {
				if as, ok := n.(*ast.AssignStmt); ok && as.Tok == token.ASSIGN {
					for _, l := range as.Lhs {
						if id, ok := l.(*ast.Ident); ok && id.Obj == nil && vars[id.Name] && !isSafe(id.Name) {
							changed[id.Name] = true
						}
					}
				}
				return true
			})
		}
	}
	if state {
		vars := slices.DeleteFunc(slices.Sorted(maps.Keys(changed)), func(n string) bool { return emptied[n] != "" })
		stateCheck(vars, slices.Sorted(slices.Values(swappables)), slices.Sorted(slices.Values(flags)))
		return
	}
	fmt.Print("package main\n\nimport \"testing\"\n\n//go:noinline\nfunc leftoverRead[T any](p *T) T { return *p }\n\n//go:noinline\nfunc leftoverWrite[T any](p *T, v T) { *p = v }\n\nfunc init() {\n\ttesting.AfterEach = func() {\n")
	for _, n := range slices.Sorted(maps.Keys(changed)) {
		fmt.Printf("\t\tleftoverWrite(&%s, leftoverRead(&%s))\n", n, n)
	}
	fmt.Print("\t}\n}\n")
}

// stateCheck writes the test file of testing/state_check.sh: before and after every test it notes what the next test
// would inherit, and names what differs.
func stateCheck(vars, swappables, flags []string) {
	os.Stdout.WriteString(`package main

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"outpost/internal/netguard"
)

// stateOf is a value in a form that can be compared: what a function, pointer or map is, not what is in it.
func stateOf(v reflect.Value) string {
	switch v.Kind() {
	case reflect.Func, reflect.Chan, reflect.Map, reflect.Pointer, reflect.UnsafePointer:
		return fmt.Sprint(v.Pointer())
	case reflect.Slice:
		return fmt.Sprint(v.Pointer(), v.Len())
	case reflect.Interface:
		if v.IsNil() {
			return "nil"
		}
		return v.Elem().Type().String() + " " + stateOf(v.Elem())
	}
	return fmt.Sprintf("%v", v)
}

// ignoredSignals is what the system says: signal.Ignored is false for some that are still ignored.
func ignoredSignals() string {
	if os.Getenv("OUTPOST_RESET_CHILD")+os.Getenv("OUTPOST_RESTORE_CHILD") != "" {
		return "" // a process of its own, which ignores them for real
	}
	b, _ := os.ReadFile("/proc/self/status")
	_, rest, _ := strings.Cut(string(b), "SigIgn:")
	line, _, _ := strings.Cut(rest, "\n")
	return strings.TrimSpace(line)
}

func sharedState() map[string]string {
	dir, _ := os.Getwd()
	env := os.Environ()
	slices.Sort(env)
	m := map[string]string{
		"local-only mode (netguard.SetOn)": fmt.Sprint(netguard.On()),
		"the working folder":               dir,
		"the environment":                  strings.Join(env, "\n"),
		"ignored signals":                  ignoredSignals(), // every program started afterwards ignores them too
		"where the log goes":               stateOf(reflect.ValueOf(log.Writer())),
		"http.DefaultTransport":            stateOf(reflect.ValueOf(&http.DefaultTransport).Elem()),
`)
	for _, n := range vars {
		fmt.Printf("\t\t%q: stateOf(reflect.ValueOf(&%s).Elem()),\n", n, n)
	}
	for _, n := range swappables {
		fmt.Printf("\t\t%q: stateOf(reflect.ValueOf(%s.p.Load()).Elem()),\n", n, n)
	}
	for _, n := range flags {
		fmt.Printf("\t\t%q: fmt.Sprint(%s.Load()),\n", n, n)
	}
	fmt.Print(`	}
	return m
}

func init() {
	testing.StateCheck = func() func() string {
		was := sharedState()
		return func() string {
			var left []string
			for name, is := range sharedState() {
				if is != was[name] {
					left = append(left, name)
				}
			}
			if len(left) == 0 {
				return ""
			}
			slices.Sort(left)
			return "left changed for the tests that run after it: " + strings.Join(left, ", ") +
				"\nput it back with t.Cleanup (testing/README.md, \"Tests that fail at random\")"
		}
	}
}
`)
}

func isSafe(name string) bool {
	return safe[name] != "" || strings.HasPrefix(name, "watchdog")
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "leftovers:", err)
		os.Exit(1)
	}
}
