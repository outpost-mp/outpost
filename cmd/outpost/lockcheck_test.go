package main

// A lock check that runs with the unit tests, so it needs nobody to read the code for it.
//
// sync.Mutex is not reentrant, and the controller has one big lock (c.mu) plus a lock per task,
// chat and project. Two mistakes have frozen the whole controller before:
//
//  1. a method that holds a lock calls a helper that takes the same lock (c.mu held, c.nodeLabel());
//  2. two code paths take the same two locks in opposite orders (p.mu then c.chatMu in one place,
//     c.chatMu then p.mu in another).
//
// This test reads the package's source (go/ast, no type checker) and fails on both. It knows a
// variable's type from the method receiver, from parameters, and from the getters (c.getChat,
// c.getProject, c.getTask). It walks each function in order, tracking which locks are held;
// function literals (goroutines, callbacks, deferred closures) start with nothing held. Helpers
// whose name ends in "Locked" are expected to be called with the lock held and are not followed.
//
// It cannot see everything (locks reached through interfaces or other packages, a lock handed to
// another function), so a pass is not proof. A false alarm goes in lockCheckAllow with the reason.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"sort"
	"strings"
	"testing"
)

// lockCheckAllow lists findings that were looked at and are not real, as "file.go: Func: text".
var lockCheckAllow = map[string]string{
	"node_llama_idle.go: llamaMgr.idleCheck: holds llamaMgr.mu and calls l.finishCold(), which locks llamaMgr.mu again": "goCold, called just before, releases l.mu",
	"node_llama_idle.go: llamaMgr.unloadNow: holds llamaMgr.mu and calls l.finishCold(), which locks llamaMgr.mu again": "goCold, called just before, releases l.mu",
}

// lockCheckNever lists orders that are not allowed at all, whether or not the opposite order
// exists today, as {held, taken} with the reason. Artifacts: stashStatusLocked is called with
// Stash.mu held and takes Controller.mu (through embedModel), so Stash.mu comes first; taking a
// Stash lock while c.mu is held would close the loop and freeze the controller.
var lockCheckNever = []struct {
	held, taken, why string
}{
	{"Controller.mu", "Stash.mu", "the Artifacts lock is taken before c.mu (stashStatusLocked, embedModel); never take a Stash.mu while holding c.mu"},
}

// lockTypes are the types whose locks are tracked, with the getter that returns each.
var lockGetters = map[string]string{"getChat": "Chat", "getProject": "Project", "getTask": "Task"}

type lockFunc struct {
	file  string
	recv  string // receiver type, "" for a plain function
	name  string
	decl  *ast.FuncDecl
	takes map[string]bool // locks it takes itself or through same-package methods, as "Type.field"
}

type lockScan struct {
	fset  *token.FileSet
	funcs map[string]*lockFunc // "Type.name"
	edges map[[2]string]string // held -> taken, with one place it happens
	self  []string
}

func baseType(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.StarExpr:
		return baseType(t.X)
	case *ast.Ident:
		return t.Name
	}
	return ""
}

// selPath turns c.gens.mu into ["c", "gens", "mu"].
func selPath(e ast.Expr) []string {
	switch t := e.(type) {
	case *ast.Ident:
		return []string{t.Name}
	case *ast.SelectorExpr:
		if p := selPath(t.X); p != nil {
			return append(p, t.Sel.Name)
		}
	}
	return nil
}

func isMutexName(s string) bool { return s == "mu" || strings.HasSuffix(s, "Mu") }

// lockCall reports x.<...>.mu.Lock() style calls: the variable, the lock's field path and the method.
func lockCall(call *ast.CallExpr) (root, field, op string, ok bool) {
	sel, isSel := call.Fun.(*ast.SelectorExpr)
	if !isSel || len(call.Args) != 0 {
		return
	}
	switch sel.Sel.Name {
	case "Lock", "RLock", "Unlock", "RUnlock":
	default:
		return
	}
	p := selPath(sel.X)
	if len(p) < 2 || !isMutexName(p[len(p)-1]) {
		return
	}
	return p[0], strings.Join(p[1:], "."), sel.Sel.Name, true
}

func (s *lockScan) load(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		n := e.Name()
		if !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(s.fset, n, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			lf := &lockFunc{file: n, name: fd.Name.Name, decl: fd, takes: map[string]bool{}}
			if fd.Recv != nil && len(fd.Recv.List) == 1 {
				lf.recv = baseType(fd.Recv.List[0].Type)
			}
			s.funcs[lf.recv+"."+lf.name] = lf
		}
	}
}

// varTypes is what the function's own signature says about its variables.
func varTypes(fd *ast.FuncDecl) map[string]string {
	vt := map[string]string{}
	add := func(fl *ast.FieldList) {
		if fl == nil {
			return
		}
		for _, f := range fl.List {
			if bt := baseType(f.Type); bt != "" {
				for _, n := range f.Names {
					vt[n.Name] = bt
				}
			}
		}
	}
	add(fd.Recv)
	add(fd.Type.Params)
	return vt
}

// learn records the type of variables assigned from a getter: ch := c.getChat(id).
func learn(vt map[string]string, st ast.Stmt) {
	as, ok := st.(*ast.AssignStmt)
	if !ok || len(as.Lhs) == 0 || len(as.Rhs) != 1 {
		return
	}
	call, ok := as.Rhs[0].(*ast.CallExpr)
	if !ok {
		return
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return
	}
	if typ := lockGetters[sel.Sel.Name]; typ != "" {
		if id, ok := as.Lhs[0].(*ast.Ident); ok {
			vt[id.Name] = typ
		}
	}
}

// directTakes fills lf.takes with the locks the function itself takes on typed variables (not inside literals).
func (s *lockScan) directTakes(lf *lockFunc) {
	vt := varTypes(lf.decl)
	ast.Inspect(lf.decl.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit, *ast.GoStmt:
			return false // runs later or on another goroutine
		case *ast.AssignStmt:
			learn(vt, x)
		case *ast.CallExpr:
			if root, field, op, ok := lockCall(x); ok && (op == "Lock" || op == "RLock") && vt[root] != "" {
				lf.takes[vt[root]+"."+field] = true
			}
		}
		return true
	})
}

// callee finds the package method a call like c.nodeLabel(...) names.
func (s *lockScan) callee(vt map[string]string, call *ast.CallExpr) *lockFunc {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || vt[id.Name] == "" {
		return nil
	}
	return s.funcs[vt[id.Name]+"."+sel.Sel.Name]
}

// spread follows calls, so a function also "takes" what the methods it calls take (three hops).
func (s *lockScan) spread() {
	for hop := 0; hop < 3; hop++ {
		for _, lf := range s.funcs {
			vt := varTypes(lf.decl)
			ast.Inspect(lf.decl.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.FuncLit, *ast.GoStmt:
					return false // runs later or on another goroutine
				case *ast.AssignStmt:
					learn(vt, x)
				case *ast.CallExpr:
					if c := s.callee(vt, x); c != nil && c != lf && !strings.HasSuffix(c.name, "Locked") {
						for k := range c.takes {
							lf.takes[k] = true
						}
					}
				}
				return true
			})
		}
	}
}

type heldSet map[string]bool

func (h heldSet) clone() heldSet {
	c := heldSet{}
	for k := range h {
		c[k] = true
	}
	return c
}

func endsFlow(list []ast.Stmt) bool {
	if len(list) == 0 {
		return false
	}
	switch x := list[len(list)-1].(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.BranchStmt:
		return x.Tok == token.CONTINUE || x.Tok == token.BREAK || x.Tok == token.GOTO
	case *ast.ExprStmt:
		if c, ok := x.X.(*ast.CallExpr); ok {
			if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "panic" {
				return true
			}
		}
	}
	return false
}

// walk goes through statements in order. held is updated in place; branches that return do not
// change what is held afterwards, other branches keep only the locks every one of them still holds.
func (s *lockScan) walk(lf *lockFunc, vt map[string]string, list []ast.Stmt, held heldSet) {
	for _, st := range list {
		s.stmt(lf, vt, st, held)
	}
}

func (s *lockScan) branches(lf *lockFunc, vt map[string]string, bodies [][]ast.Stmt, hasDefault bool, held heldSet) {
	var ends []heldSet
	for _, b := range bodies {
		h := held.clone()
		s.walk(lf, vt, b, h)
		if !endsFlow(b) {
			ends = append(ends, h)
		}
	}
	if !hasDefault {
		ends = append(ends, held.clone())
	}
	if len(ends) == 0 {
		return
	}
	for k := range held {
		for _, e := range ends {
			if !e[k] {
				delete(held, k)
			}
		}
	}
	for k := range ends[0] { // a lock every branch took stays held
		all := true
		for _, e := range ends {
			all = all && e[k]
		}
		if all {
			held[k] = true
		}
	}
}

func (s *lockScan) stmt(lf *lockFunc, vt map[string]string, st ast.Stmt, held heldSet) {
	switch x := st.(type) {
	case *ast.BlockStmt:
		s.walk(lf, vt, x.List, held)
	case *ast.IfStmt:
		if x.Init != nil {
			s.stmt(lf, vt, x.Init, held)
		}
		s.exprs(lf, vt, held, x.Cond)
		bodies := [][]ast.Stmt{x.Body.List}
		hasElse := x.Else != nil
		if hasElse {
			bodies = append(bodies, []ast.Stmt{x.Else})
		}
		s.branches(lf, vt, bodies, hasElse, held)
	case *ast.ForStmt:
		if x.Init != nil {
			s.stmt(lf, vt, x.Init, held)
		}
		s.exprs(lf, vt, held, x.Cond)
		s.branches(lf, vt, [][]ast.Stmt{x.Body.List}, false, held)
	case *ast.RangeStmt:
		s.exprs(lf, vt, held, x.X)
		s.branches(lf, vt, [][]ast.Stmt{x.Body.List}, false, held)
	case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
		var body *ast.BlockStmt
		switch y := x.(type) {
		case *ast.SwitchStmt:
			if y.Init != nil {
				s.stmt(lf, vt, y.Init, held)
			}
			s.exprs(lf, vt, held, y.Tag)
			body = y.Body
		case *ast.TypeSwitchStmt:
			body = y.Body
		case *ast.SelectStmt:
			body = y.Body
		}
		var bodies [][]ast.Stmt
		hasDefault := false
		for _, c := range body.List {
			switch cc := c.(type) {
			case *ast.CaseClause:
				hasDefault = hasDefault || cc.List == nil
				bodies = append(bodies, cc.Body)
			case *ast.CommClause:
				hasDefault = hasDefault || cc.Comm == nil
				bodies = append(bodies, cc.Body)
			}
		}
		s.branches(lf, vt, bodies, hasDefault, held)
	case *ast.LabeledStmt:
		s.stmt(lf, vt, x.Stmt, held)
	case *ast.DeferStmt:
		// A deferred unlock keeps the lock held to the end; other deferred calls run later and are not followed.
	case *ast.GoStmt:
		// Runs on its own goroutine with nothing held; its literal is checked separately.
	case *ast.AssignStmt:
		s.exprs(lf, vt, held, x.Rhs...)
		learn(vt, x)
	case *ast.ExprStmt:
		if call, ok := x.X.(*ast.CallExpr); ok {
			if root, field, op, ok := lockCall(call); ok && vt[root] != "" {
				key := vt[root] + "." + field
				if op == "Lock" || op == "RLock" {
					s.take(lf, held, key, call.Pos(), "locks "+key)
					held[key] = true
				} else {
					delete(held, key)
				}
				return
			}
		}
		s.exprs(lf, vt, held, x.X)
	case *ast.ReturnStmt:
		s.exprs(lf, vt, held, x.Results...)
	case *ast.DeclStmt, *ast.IncDecStmt, *ast.SendStmt, *ast.BranchStmt, *ast.EmptyStmt:
		ast.Inspect(st, func(n ast.Node) bool {
			if e, ok := n.(ast.Expr); ok {
				s.exprs(lf, vt, held, e)
				return false
			}
			return true
		})
	}
}

// exprs checks every call in the expressions against what is held.
func (s *lockScan) exprs(lf *lockFunc, vt map[string]string, held heldSet, es ...ast.Expr) {
	if len(held) == 0 {
		return
	}
	for _, e := range es {
		if e == nil {
			continue
		}
		ast.Inspect(e, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.CallExpr:
				if c := s.callee(vt, x); c != nil && !strings.HasSuffix(c.name, "Locked") {
					for k := range c.takes {
						sel := x.Fun.(*ast.SelectorExpr)
						s.take(lf, held, k, x.Pos(), "calls "+sel.X.(*ast.Ident).Name+"."+c.name+"(), which locks "+k)
					}
				}
			}
			return true
		})
	}
}

// take records that key is taken while held is held.
func (s *lockScan) take(lf *lockFunc, held heldSet, key string, pos token.Pos, what string) {
	where := fmt.Sprintf("%s: %s: ", lf.file, strings.TrimPrefix(lf.recv+"."+lf.name, "."))
	for h := range held {
		if h == key {
			s.self = append(s.self, fmt.Sprintf("%sholds %s and %s again (line %d)", where, h, what, s.fset.Position(pos).Line))
			continue
		}
		if _, ok := s.edges[[2]string{h, key}]; !ok {
			s.edges[[2]string{h, key}] = fmt.Sprintf("%sholds %s and %s (line %d)", where, h, what, s.fset.Position(pos).Line)
		}
	}
}

func TestLockOrder(t *testing.T) {
	s := &lockScan{fset: token.NewFileSet(), funcs: map[string]*lockFunc{}, edges: map[[2]string]string{}}
	s.load(t)
	for _, lf := range s.funcs {
		s.directTakes(lf)
	}
	s.spread()
	for _, lf := range s.funcs {
		s.walk(lf, varTypes(lf.decl), lf.decl.Body.List, heldSet{})
		// Literals (goroutines, callbacks) run with nothing held by this rule; check their bodies too.
		ast.Inspect(lf.decl.Body, func(n ast.Node) bool {
			if fl, ok := n.(*ast.FuncLit); ok {
				vt := varTypes(lf.decl)
				s.walk(lf, vt, fl.Body.List, heldSet{})
			}
			return true
		})
	}
	var bad []string
	seen := map[string]bool{}
	for _, m := range s.self {
		key := m[:strings.LastIndex(m, " (line")]
		if lockCheckAllow[key] == "" && !seen[key] {
			seen[key] = true
			bad = append(bad, "same lock twice: "+m)
		}
	}
	for pair, where := range s.edges {
		rev, ok := s.edges[[2]string{pair[1], pair[0]}]
		if !ok || pair[0] > pair[1] {
			continue
		}
		key := pair[0] + " <-> " + pair[1]
		if lockCheckAllow[key] == "" {
			bad = append(bad, fmt.Sprintf("two orders for %s and %s:\n    %s\n    %s", pair[0], pair[1], where, rev))
		}
	}
	for _, rule := range lockCheckNever {
		if where, ok := s.edges[[2]string{rule.held, rule.taken}]; ok && lockCheckAllow[rule.held+" -> "+rule.taken] == "" {
			bad = append(bad, fmt.Sprintf("%s then %s is not allowed (%s):\n    %s", rule.held, rule.taken, rule.why, where))
		}
	}
	sort.Strings(bad)
	for _, b := range bad {
		t.Error(b)
	}
	if len(s.funcs) < 500 || len(s.edges) == 0 {
		t.Fatalf("the scan saw %d functions and %d lock pairs; it is not reading the package", len(s.funcs), len(s.edges))
	}
}
