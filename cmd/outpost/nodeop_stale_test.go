package main

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A wait for a node's operation must not take the result of an earlier run of
// the same operation as its own: starting the operation clears the old result.
func TestWaitNodeOpIgnoresEarlierRun(t *testing.T) {
	c := chatController(t)
	c.conns["n"], c.nodeOps = &nodeConn{}, map[string]*nodeOpView{}
	c.setNodeOp("n", OpStatus{Op: "runtime", Target: "linux-x64", State: "done"})
	c.setNodeOp("n", OpStatus{Op: "model.load", Target: "m", State: "ready"}) // another operation since
	if err := c.waitNodeOp(context.Background(), "n", "runtime", "linux-x64", 50*time.Millisecond); err != nil {
		t.Fatalf("the kept result should be readable before a new run starts: %v", err)
	}
	c.setNodeOp("n", OpStatus{Op: "runtime", Target: "linux-x64", State: "downloading"}) // a new run starts
	c.setNodeOp("n", OpStatus{Op: "model.load", Target: "m", State: "ready"})
	if err := c.waitNodeOp(context.Background(), "n", "runtime", "linux-x64", 300*time.Millisecond); err == nil {
		t.Fatal("the new run got the earlier run's result")
	}
}

// Every message that starts an operation the controller then waits for is sent
// after the operation is marked as started (setNodeOp), which is what clears an
// earlier run's result. This reads the source, so a new sender cannot forget it.
func TestWaitedNodeOpsAreMarkedBeforeSending(t *testing.T) {
	sendRe := regexp.MustCompile(`\.send\("(runtime\.install|model\.remove|model\.fetch|model\.push|model\.load|rpc\.start)"`)
	ents, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, e := range ents {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, "node") {
			continue
		}
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(b), "\n")
		for i, l := range lines {
			if !sendRe.MatchString(l) {
				continue
			}
			found++
			from := i - 25
			if from < 0 {
				from = 0
			}
			if !strings.Contains(strings.Join(lines[from:i], "\n"), "setNodeOp(") {
				t.Errorf("%s:%d sends %s without marking the operation as started first (setNodeOp)", name, i+1, sendRe.FindStringSubmatch(l)[1])
			}
		}
	}
	if found < 8 {
		t.Fatalf("found only %d senders; the pattern no longer matches the code", found)
	}
}

// The same from the other side: every wait for an operation comes after a mark for that same operation in the same
// function, whatever message starts it and however it is sent.
func TestWaitedNodeOpsAreMarkedInTheSameFunction(t *testing.T) {
	literal := func(e ast.Expr) string {
		if l, ok := e.(*ast.BasicLit); ok && l.Kind == token.STRING {
			s, _ := strconv.Unquote(l.Value)
			return s
		}
		return ""
	}
	fset := token.NewFileSet()
	files, _ := filepath.Glob("*.go")
	waits := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil || fd.Name.Name == "waitNodeOp" {
				continue
			}
			marked := map[string]bool{} // ast.Inspect goes in source order, so a mark is seen before a later wait
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch sel.Sel.Name {
				case "setNodeOp":
					if st, ok := call.Args[1].(*ast.CompositeLit); ok {
						for _, el := range st.Elts {
							if kv, ok := el.(*ast.KeyValueExpr); ok && kv.Key.(*ast.Ident).Name == "Op" {
								marked[literal(kv.Value)] = true
							}
						}
					}
				case "waitNodeOp", "waitNodeOpState":
					waits++
					if op := literal(call.Args[2]); (op == "" || !marked[op]) && fd.Name.Name != "finishNodeAdopt" { // its caller marks it
						t.Errorf("%s: %s waits for %q without marking that operation as started first (setNodeOp)", fset.Position(call.Pos()), fd.Name.Name, op)
					}
				}
				return true
			})
		}
	}
	if waits < 12 {
		t.Fatalf("found only %d waits; the test no longer matches the code", waits)
	}
}
