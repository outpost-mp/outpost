package main

import (
	"fmt"
	"go/ast"
	"sort"
	"strings"
	"testing"
)

// A clean-up step that takes a lock must not wait for ever after a panic (crash.go): the lock may be
// the one the failed code still holds, and then the program neither goes on nor ends. This test
// reads the source for deferred calls that take one of the package's locks, directly or through a
// method, and fails on one that does not begin with
//
//	if p := recover(); p != nil {
//		defer crashAfterCleanup("what", p)()
//	}
//
// (or c.crashSurvived, for work that ends alone). For `defer c.x()` the lines belong at the top of x.
//
// It follows methods the way TestLockOrder does, so a clean-up that locks through a plain function,
// an interface, a callback or a function kept in a variable or field (defer run.release()) is not
// seen; api_core.go's release has the lines by hand.

// crashCheckSkip is the node side, which is not checked here: a node that fails ends, and its
// launcher or service starts it again. The Controller's own methods are checked wherever they are
// (node_ask.go and others hold some).
func crashCheckSkip(lf *lockFunc) bool {
	if lf.recv == "Controller" {
		return false
	}
	for _, p := range []string{"node", "tray", "install", "service_", "relaunch", "hw", "update.go", "main.go"} {
		if strings.HasPrefix(lf.file, p) {
			return true
		}
	}
	return false
}

// crashCheckAllow: deferred steps that take a lock and need no check, each with the reason.
var crashCheckAllow = map[string]string{
	"once.go Controller.runOnce": "the lock is the table's own (sentOnce.mu), taken only inside its short methods, never by the handler that failed; the panic goes on up to crashGuard",
}

// startsWithCrashCheck reports whether a function body begins with the recover line.
func startsWithCrashCheck(body *ast.BlockStmt) bool {
	if body == nil || len(body.List) == 0 {
		return false
	}
	is, ok := body.List[0].(*ast.IfStmt)
	if !ok || is.Init == nil || len(is.Body.List) == 0 {
		return false
	}
	as, ok := is.Init.(*ast.AssignStmt)
	if !ok || len(as.Rhs) != 1 {
		return false
	}
	call, ok := as.Rhs[0].(*ast.CallExpr)
	if !ok {
		return false
	}
	if id, ok := call.Fun.(*ast.Ident); !ok || id.Name != "recover" {
		return false
	}
	switch st := is.Body.List[0].(type) {
	case *ast.DeferStmt: // defer crashAfterCleanup("what", p)()
		if inner, ok := st.Call.Fun.(*ast.CallExpr); ok {
			if id, ok := inner.Fun.(*ast.Ident); ok {
				return id.Name == "crashAfterCleanup"
			}
		}
	case *ast.ExprStmt: // c.crashSurvived(...): work that ends alone
		if c, ok := st.X.(*ast.CallExpr); ok {
			if f, ok := c.Fun.(*ast.SelectorExpr); ok {
				return f.Sel.Name == "crashSurvived"
			}
		}
	}
	return false
}

// litTakesLock reports whether a deferred function literal takes a lock itself or through a method.
func (s *lockScan) litTakesLock(vt map[string]string, fl *ast.FuncLit) bool {
	takes := false
	ast.Inspect(fl.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.GoStmt:
			return false // another goroutine: it can wait
		case *ast.CallExpr:
			if _, _, op, ok := lockCall(x); ok && (op == "Lock" || op == "RLock") {
				takes = true
			}
			if c := s.callee(vt, x); c != nil && len(c.takes) > 0 {
				takes = true
			}
		}
		return true
	})
	return takes
}

// crashCheck returns the deferred steps that take a lock without the recover line, sorted.
func (s *lockScan) crashCheck() (bad []string, seen int) {
	for _, lf := range s.sorted() {
		s.directTakes(lf)
	}
	s.spread()
	for _, lf := range s.sorted() {
		if crashCheckSkip(lf) {
			continue
		}
		vt := varTypes(lf.decl)
		ast.Inspect(lf.decl.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt, *ast.RangeStmt:
				s.learn(vt, x.(ast.Stmt))
			case *ast.FuncLit:
				addFieldTypes(vt, x.Type.Params, x.Type.Results)
			case *ast.DeferStmt:
				where := fmt.Sprintf("%s:%d", lf.file, s.fset.Position(x.Pos()).Line)
				key := lf.file + " " + lf.recv + "." + lf.name
				switch f := x.Call.Fun.(type) {
				case *ast.FuncLit:
					if !s.litTakesLock(vt, f) {
						return true
					}
					seen++
					if !startsWithCrashCheck(f.Body) && crashCheckAllow[key] == "" {
						bad = append(bad, where+": the deferred function takes a lock; begin it with the recover lines (crash.go)")
					}
				default:
					c := s.callee(vt, x.Call)
					if c == nil || len(c.takes) == 0 {
						return true
					}
					seen++
					if !startsWithCrashCheck(c.decl.Body) && crashCheckAllow[key] == "" {
						bad = append(bad, fmt.Sprintf("%s: defer %s.%s takes a lock; begin %s (%s) with the recover lines (crash.go)", where, c.recv, c.name, c.name, c.file))
					}
				}
			}
			return true
		})
	}
	sort.Strings(bad)
	return bad, seen
}

func TestCleanupThatLocksChecksForACrash(t *testing.T) {
	s := newLockScan()
	s.load(t)
	bad, seen := s.crashCheck()
	for _, b := range bad {
		t.Error(b)
	}
	if seen < 30 {
		t.Fatalf("the scan saw %d deferred steps that take a lock; it is not reading the package", seen)
	}
}

// The scan must see each shape: a literal that locks, a literal that locks through a method, a
// deferred method, and must accept the recover line in each place.
func TestCleanupCheckSeesEachShape(t *testing.T) {
	const head = `package main
import "sync"
type Controller struct{ mu sync.Mutex }
func crashAfterCleanup(string, any) func() { return func() {} }
func (c *Controller) end() { c.mu.Lock(); c.mu.Unlock() }
func (c *Controller) endChecked() {
	if p := recover(); p != nil { defer crashAfterCleanup("x", p)() }
	c.mu.Lock(); c.mu.Unlock()
}
`
	for _, tc := range []struct {
		name, body string
		bad        bool
	}{
		{"literal that locks", `func (c *Controller) f() { defer func() { c.mu.Lock(); c.mu.Unlock() }() }`, true},
		{"literal through a method", `func (c *Controller) f() { defer func() { c.end() }() }`, true},
		{"deferred method", `func (c *Controller) f() { defer c.end() }`, true},
		{"inside a goroutine", `func (c *Controller) f() { go func() { defer c.end() }() }`, true},
		{"checked literal", `func (c *Controller) f() { defer func() { if p := recover(); p != nil { defer crashAfterCleanup("f", p)() }; c.end() }() }`, false},
		{"checked method", `func (c *Controller) f() { defer c.endChecked() }`, false},
		{"only gives a lock back", `func (c *Controller) f() { c.mu.Lock(); defer c.mu.Unlock() }`, false},
		{"asks without deferring", `func (c *Controller) f() { defer func() { if p := recover(); p != nil { crashAfterCleanup("f", p) }; c.end() }() }`, true},
		{"recover that goes on", `func (c *Controller) f() { defer func() { if p := recover(); p != nil { println(p) }; c.end() }() }`, true},
	} {
		s := newLockScan()
		if err := s.add("x.go", []byte(head+tc.body)); err != nil {
			t.Fatal(err)
		}
		bad, _ := s.crashCheck()
		if (len(bad) > 0) != tc.bad {
			t.Errorf("%s: %v", tc.name, bad)
		}
	}
}
