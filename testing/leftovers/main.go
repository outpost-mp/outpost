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

func main() {
	files, err := filepath.Glob(filepath.Join(os.Args[1], "*.go"))
	must(err)
	fset := token.NewFileSet()
	vars := map[string]bool{}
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
					for _, n := range s.(*ast.ValueSpec).Names {
						vars[n.Name] = n.Name != "_"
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
	fmt.Print("package main\n\nimport \"testing\"\n\n//go:noinline\nfunc leftoverRead[T any](p *T) T { return *p }\n\n//go:noinline\nfunc leftoverWrite[T any](p *T, v T) { *p = v }\n\nfunc init() {\n\ttesting.AfterEach = func() {\n")
	for _, n := range slices.Sorted(maps.Keys(changed)) {
		fmt.Printf("\t\tleftoverWrite(&%s, leftoverRead(&%s))\n", n, n)
	}
	fmt.Print("\t}\n}\n")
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
