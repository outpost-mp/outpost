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
// variable's type from the method receiver, from parameters, from the getters (c.getChat,
// c.getProject, c.getTask) and from struct fields (tk := c.tasks[id], for _, t := range c.tasks,
// &Task{}). It walks each function in order, tracking which locks are held; function literals
// (goroutines, callbacks, deferred closures) start with nothing held. A method whose name ends in
// "Locked" is walked with its receiver's mu held (lockedGuard names the few that mean another
// lock), so a lock it takes itself is charged to that lock; a caller is charged with what a
// "Locked" callee takes, apart from the callee's own guard (so a helper that lets go of its guard
// to take a task's lock is reported at its callers: allow it there with the reason).
//
// It cannot see everything (locks reached through interfaces or other packages, a lock handed to
// another function), so a pass is not proof. A false alarm goes in lockCheckAllow with the reason.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"sort"
	"strings"
	"testing"
)

// lockCheckAllow lists findings that were looked at and are not real, as "file.go: Func: text".
var lockCheckAllow = map[string]string{}

// lockCheckNever lists orders that are not allowed at all, whether or not the opposite order
// exists today, as {held, taken} with the reason. Artifacts: stashStatusLocked is called with
// Stash.mu held and takes Controller.mu (through embedModel), so Stash.mu comes first; taking a
// Stash lock while c.mu is held would close the loop and freeze the controller.
var lockCheckNever = []struct {
	held, taken, why string
}{
	{"Controller.mu", "Stash.mu", "the Artifacts lock is taken before c.mu (stashStatusLocked, embedModel); never take a Stash.mu while holding c.mu"},
	{"Controller.mu", "Task.mu", "task code holds t.mu and then takes c.mu (c.nodeLabel); never take a t.mu while holding c.mu"},
	{"Controller.mu", "Chat.mu", "chat code holds ch.mu and then takes c.mu; never take a ch.mu while holding c.mu"},
	{"Controller.mu", "Project.mu", "project code holds p.mu and then takes c.mu; never take a p.mu while holding c.mu"},
	{"Controller.mu", "Controller.chatMu", "c.chatMu is taken before c.mu; never take c.chatMu while holding c.mu"},
}

// lockedGuard names the lock a "...Locked" method is called with, as "Type.name" -> "Type.field",
// where it is not the receiver's own mu.
var lockedGuard = map[string]string{
	"Controller.beginAnswerLocked": "Chat.mu",      // called with ch.mu held
	"vllmMgr.stopLocked":           "vllmMgr.opMu", // needs opMu

	"Controller.beginProjectResearchLocked": "Chat.mu",
	"Controller.saveCadLocked":              "Controller.cad.mu",
	"Controller.saveGenSettingsLocked":      "Controller.gens.mu",
	"Controller.connLoadLocked":             "Controller.conn.mu",
	"Controller.connSaveLocked":             "Controller.conn.mu",
	"Controller.apiLoadLocked":              "Controller.apis.mu",
	"Controller.apiSaveLocked":              "Controller.apis.mu",
	"Controller.sshLoadLocked":              "Controller.sshs.mu",
	"Controller.sshSaveLocked":              "Controller.sshs.mu",
	"Controller.saveGroupsLocked":           "Controller.groupMu",
	"Controller.kvLoadLocked":               "Controller.kvMu",
	"Controller.kvSaveLocked":               "Controller.kvMu",
	"Controller.settledSaveLocked":          "runtimeCache.stMu",
	"Controller.writeAuditLocked":           "Controller.auditMu",
}

// lockTypes are the types whose locks are tracked, with the getter that returns each.
// The two that return a node's record are here so that what is read from it has a type: nc := c.peekLiveLocked(id).conn
// is a nodeConn, and a write to it under a lock is seen (blockcheck_test.go).
var lockGetters = map[string]string{"getChat": "Chat", "getProject": "Project", "getTask": "Task",
	"peekLiveLocked": "nodeLive", "liveLocked": "nodeLive", "startChild": "child"}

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
	// underLock, when set, is told every statement and expression that runs with a lock held (blockcheck_test.go).
	underLock func(lf *lockFunc, vt map[string]string, held heldSet, n ast.Node)
	// everyStmt, when set, is told every statement the walk reaches, with what is held at that point, whether or
	// not anything is (fieldguard_test.go). It is called before the statement changes what is held.
	everyStmt func(lf *lockFunc, vt map[string]string, held heldSet, st ast.Stmt)
	// deferred is the locks the function being walked lets go of in a defer it has already passed.
	deferred heldSet
	fields   map[string]string // "Type.field" -> the field's type, or the element type of a map, slice or pointer
	hasMu    map[string]bool   // types with a field named mu
}

func newLockScan() *lockScan {
	return &lockScan{fset: token.NewFileSet(), funcs: map[string]*lockFunc{}, edges: map[[2]string]string{}, deferred: heldSet{},
		fields: map[string]string{}, hasMu: map[string]bool{}}
}

// elemType is the named type behind pointers, maps and slices: map[string]*Task is Task.
func elemType(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.StarExpr:
		return elemType(t.X)
	case *ast.MapType:
		return elemType(t.Value)
	case *ast.ArrayType:
		return elemType(t.Elt)
	case *ast.Ident:
		return t.Name
	}
	return ""
}

// typeOf is the type of an expression as far as the source says it without a type checker: a
// typed variable, a field of one, an element of a map or slice, &T{}, make([]*T, n), a getter.
func (s *lockScan) typeOf(vt map[string]string, e ast.Expr) string {
	switch t := e.(type) {
	case *ast.Ident:
		return vt[t.Name]
	case *ast.ParenExpr:
		return s.typeOf(vt, t.X)
	case *ast.StarExpr:
		return s.typeOf(vt, t.X)
	case *ast.UnaryExpr:
		return s.typeOf(vt, t.X)
	case *ast.IndexExpr:
		return s.typeOf(vt, t.X)
	case *ast.SelectorExpr:
		if x := s.typeOf(vt, t.X); x != "" {
			return s.fields[x+"."+t.Sel.Name]
		}
	case *ast.CompositeLit:
		return elemType(t.Type)
	case *ast.CallExpr:
		if id, ok := t.Fun.(*ast.Ident); ok && id.Name == "make" && len(t.Args) > 0 {
			return elemType(t.Args[0])
		}
		if sel, ok := t.Fun.(*ast.SelectorExpr); ok {
			return lockGetters[sel.Sel.Name]
		}
	}
	return ""
}

// guardOf is the lock a "...Locked" method is called with, "" for any other function.
func (s *lockScan) guardOf(lf *lockFunc) string {
	if !strings.HasSuffix(lf.name, "Locked") {
		return ""
	}
	if g := lockedGuard[lf.recv+"."+lf.name]; g != "" {
		return g
	}
	if s.hasMu[lf.recv] {
		return lf.recv + ".mu"
	}
	return ""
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

// pkgLocks stands for the package as the owner of its package-level locks (a key of varTypes).
const pkgLocks = "package"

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
	if len(p) == 0 || !isMutexName(p[len(p)-1]) {
		return
	}
	if len(p) == 1 { // a lock of the package itself, such as sleepSysMu
		return pkgLocks, p[0], sel.Sel.Name, true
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
		src, err := os.ReadFile(n)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.add(n, src); err != nil {
			t.Fatal(err)
		}
	}
}

// add reads one source file: its functions and the field types of its structs.
func (s *lockScan) add(n string, src []byte) error {
	f, err := parser.ParseFile(s.fset, n, src, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	for _, d := range f.Decls {
		if gd, ok := d.(*ast.GenDecl); ok {
			for _, sp := range gd.Specs {
				ts, ok := sp.(*ast.TypeSpec)
				if !ok {
					continue
				}
				st, ok := ts.Type.(*ast.StructType)
				if !ok {
					continue
				}
				for _, fl := range st.Fields.List {
					et := elemType(fl.Type)
					for _, nm := range fl.Names {
						if nm.Name == "mu" {
							s.hasMu[ts.Name.Name] = true
						}
						if et != "" {
							s.fields[ts.Name.Name+"."+nm.Name] = et
						}
					}
				}
			}
		}
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		lf := &lockFunc{file: n, name: fd.Name.Name, decl: fd, takes: map[string]bool{}}
		if fd.Recv != nil && len(fd.Recv.List) == 1 {
			lf.recv = baseType(fd.Recv.List[0].Type)
		}
		key := lf.recv + "." + lf.name
		if s.funcs[key] != nil { // once per platform (x_linux.go, x_windows.go): walk every one of them
			key += " in " + n
		}
		s.funcs[key] = lf
	}
	return nil
}

// varTypes is what the function's own signature says about its variables.
func varTypes(fd *ast.FuncDecl) map[string]string {
	vt := map[string]string{pkgLocks: pkgLocks}
	addFieldTypes(vt, fd.Recv, fd.Type.Params, fd.Type.Results)
	return vt
}

// addFieldTypes records the types of named receivers, parameters and results.
func addFieldTypes(vt map[string]string, lists ...*ast.FieldList) {
	for _, fl := range lists {
		if fl == nil {
			continue
		}
		for _, f := range fl.List {
			if bt := baseType(f.Type); bt != "" {
				for _, n := range f.Names {
					vt[n.Name] = bt
				}
			}
		}
	}
}

// learn records the type of variables where the source shows it: ch := c.getChat(id),
// tk := c.tasks[id], t := &Task{}, and the value variable of for _, t := range c.tasks.
func (s *lockScan) learn(vt map[string]string, st ast.Stmt) {
	if rs, ok := st.(*ast.RangeStmt); ok {
		if id, ok := rs.Value.(*ast.Ident); ok {
			if typ := s.typeOf(vt, rs.X); typ != "" {
				vt[id.Name] = typ
			}
		}
		return
	}
	as, ok := st.(*ast.AssignStmt)
	if !ok {
		return
	}
	for i, r := range as.Rhs {
		if i >= len(as.Lhs) {
			break
		}
		if id, ok := as.Lhs[i].(*ast.Ident); ok {
			if typ := s.typeOf(vt, r); typ != "" {
				vt[id.Name] = typ
			}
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
		case *ast.AssignStmt, *ast.RangeStmt:
			s.learn(vt, x.(ast.Stmt))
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
	if id, ok := sel.X.(*ast.Ident); ok {
		if vt[id.Name] == "" {
			return nil
		}
		return s.funcs[vt[id.Name]+"."+sel.Sel.Name]
	}
	// n.llama.stop(): a method of what a field holds, as far as the source says the field's type.
	if _, ok := sel.X.(*ast.SelectorExpr); ok {
		if typ := s.typeOf(vt, sel.X); typ != "" {
			return s.funcs[typ+"."+sel.Sel.Name]
		}
	}
	return nil
}

// recvText is how a call's receiver is written, for messages: n, or n.llama.
func recvText(e ast.Expr) string {
	if p := selPath(e); p != nil {
		return strings.Join(p, ".")
	}
	return "?"
}

// calleeTakes is what a caller is charged for calling c: the locks c takes, apart from the one a
// "...Locked" helper is called with (it may release and take that one again).
func (s *lockScan) calleeTakes(c *lockFunc) []string {
	guard := s.guardOf(c)
	var out []string
	for k := range c.takes {
		if k != guard {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// sorted returns the functions in a fixed order, so every run reports the same places.
func (s *lockScan) sorted() []*lockFunc {
	keys := make([]string, 0, len(s.funcs))
	for k := range s.funcs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]*lockFunc, 0, len(keys))
	for _, k := range keys {
		out = append(out, s.funcs[k])
	}
	return out
}

// spread follows calls, so a function also "takes" what the methods it calls take. It runs until
// nothing changes, so the result does not depend on how deep a call chain is or on map order.
func (s *lockScan) spread() {
	funcs := s.sorted()
	for changed := true; changed; {
		changed = false
		for _, lf := range funcs {
			vt := varTypes(lf.decl)
			ast.Inspect(lf.decl.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.FuncLit, *ast.GoStmt:
					return false // runs later or on another goroutine
				case *ast.AssignStmt, *ast.RangeStmt:
					s.learn(vt, x.(ast.Stmt))
				case *ast.CallExpr:
					if c := s.callee(vt, x); c != nil && c != lf {
						for _, k := range s.calleeTakes(c) {
							if !lf.takes[k] {
								lf.takes[k] = true
								changed = true
							}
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
	case *ast.SelectStmt:
		// A select waits until one of its cases runs, so when every case ends the flow, the select does.
		if len(x.Body.List) == 0 {
			return false
		}
		for _, c := range x.Body.List {
			cc, ok := c.(*ast.CommClause)
			if !ok || !endsFlow(cc.Body) {
				return false
			}
			// A break with no label leaves only the select: what follows the select still runs.
			if b, ok := cc.Body[len(cc.Body)-1].(*ast.BranchStmt); ok && b.Tok == token.BREAK && b.Label == nil {
				return false
			}
		}
		return true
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
	if s.everyStmt != nil {
		s.everyStmt(lf, vt, held, st)
	}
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
		if s.underLock != nil && len(held) > 0 {
			s.underLock(lf, vt, held, x)
		}
		s.exprs(lf, vt, held, x.X)
		s.learn(vt, x)
		s.branches(lf, vt, [][]ast.Stmt{x.Body.List}, false, held)
	case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
		if _, sel := st.(*ast.SelectStmt); sel && s.underLock != nil && len(held) > 0 {
			s.underLock(lf, vt, held, st)
		}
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
		// A deferred unlock keeps the lock held to the end. Deferred calls run in reverse order, so one that is
		// deferred after the unlock still runs under the lock.
		if root, field, op, ok := lockCall(x.Call); ok && vt[root] != "" {
			if op == "Unlock" || op == "RUnlock" {
				s.deferred[vt[root]+"."+field] = true
			}
			return
		}
		under := heldSet{}
		for k := range held {
			if s.deferred[k] {
				under[k] = true
			}
		}
		if fl, ok := x.Call.Fun.(*ast.FuncLit); ok {
			saved := s.deferred
			s.deferred = heldSet{}
			s.walk(lf, maps.Clone(vt), fl.Body.List, under)
			s.deferred = saved
			return
		}
		s.exprs(lf, vt, under, x.Call)
	case *ast.GoStmt:
		// Runs on its own goroutine with nothing held; its literal is checked separately.
	case *ast.AssignStmt:
		s.exprs(lf, vt, held, x.Rhs...)
		s.learn(vt, x)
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
		if _, send := st.(*ast.SendStmt); send && s.underLock != nil && len(held) > 0 {
			s.underLock(lf, vt, held, st)
		}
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
			if s.underLock != nil && n != nil {
				if _, lit := n.(*ast.FuncLit); !lit {
					s.underLock(lf, vt, held, n)
				}
			}
			switch x := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.CallExpr:
				if c := s.callee(vt, x); c != nil {
					for _, k := range s.calleeTakes(c) {
						sel := x.Fun.(*ast.SelectorExpr)
						s.take(lf, held, k, x.Pos(), "calls "+recvText(sel.X)+"."+c.name+"(), which locks "+k)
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
	hs := make([]string, 0, len(held))
	for h := range held {
		hs = append(hs, h)
	}
	sort.Strings(hs)
	for _, h := range hs {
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
	s := newLockScan()
	s.load(t)
	for _, b := range s.check() {
		t.Error(b)
	}
	if len(s.funcs) < 500 || len(s.edges) == 0 {
		t.Fatalf("the scan saw %d functions and %d lock pairs; it is not reading the package", len(s.funcs), len(s.edges))
	}
}

// check walks every function that was read and returns what is wrong, sorted.
func (s *lockScan) check() []string {
	funcs := s.sorted()
	for _, lf := range funcs {
		s.directTakes(lf)
	}
	s.spread()
	s.walkAll()
	return s.report()
}

// walkAll walks every function with what it holds.
func (s *lockScan) walkAll() {
	for _, lf := range s.sorted() {
		held := heldSet{}
		if g := s.guardOf(lf); g != "" {
			held[g] = true // a "...Locked" method runs with its lock held
		}
		s.deferred = heldSet{}
		learned := varTypes(lf.decl)
		s.walk(lf, learned, lf.decl.Body.List, held)
		// Literals (goroutines, callbacks) run with nothing held by this rule; check their bodies too.
		ast.Inspect(lf.decl.Body, func(n ast.Node) bool {
			if fl, ok := n.(*ast.FuncLit); ok {
				vt := maps.Clone(learned) // what the function around it found out, and its own parameters
				addFieldTypes(vt, fl.Type.Params, fl.Type.Results)
				s.deferred = heldSet{}
				s.walk(lf, vt, fl.Body.List, heldSet{})
			}
			return true
		})
	}
}

// report returns what the walk found wrong, sorted.
func (s *lockScan) report() []string {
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
	return bad
}

// lockScanOf runs the check over small source texts.
func lockScanOf(t *testing.T, files ...string) []string {
	t.Helper()
	s := newLockScan()
	for i, src := range files {
		if err := s.add(fmt.Sprintf("f%d.go", i), []byte(src)); err != nil {
			t.Fatal(err)
		}
	}
	return s.check()
}

const lockScanTypes = `package p
type Controller struct {
	mu     sync.Mutex
	chatMu sync.Mutex
	tasks  map[string]*Task
	list   []*Task
}
type Task struct{ mu sync.Mutex }
`

// The check must see a lock taken on a value read from a map, a slice or a range, inside a
// "...Locked" helper and in a caller of one (review GC-1: this is how templateViewsLocked hid).
func TestLockOrderSeesMapValuesAndLockedHelpers(t *testing.T) {
	cases := []struct {
		name, src string
		want      []string // a part of each expected report, in order; none means clean
	}{
		{"map value inside a Locked helper", `package p
func (c *Controller) viewsLocked(id string) {
	if tk := c.tasks[id]; tk != nil {
		tk.mu.Lock()
		tk.mu.Unlock()
	}
}`, []string{"Controller.mu then Task.mu is not allowed"}},
		{"range value under the lock", `package p
func (c *Controller) all() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range c.tasks {
		t.mu.Lock()
		t.mu.Unlock()
	}
}`, []string{"Controller.mu then Task.mu is not allowed"}},
		{"slice element and a new value", `package p
func (c *Controller) first() {
	c.mu.Lock()
	t := c.list[0]
	t.mu.Lock()
	t.mu.Unlock()
	c.mu.Unlock()
}`, []string{"Controller.mu then Task.mu is not allowed"}},
		{"a Locked helper's lock is charged to every lock its caller holds", `package p
type Project struct{ mu sync.Mutex }
func (c *Controller) peekLocked() {
	x := c.tasks["a"]
	x.mu.Lock()
	x.mu.Unlock()
}
func (p *Project) outer(c *Controller) {
	p.mu.Lock()
	c.mu.Lock()
	c.peekLocked()
	c.mu.Unlock()
	p.mu.Unlock()
}
func (t *Task) other(p *Project) {
	t.mu.Lock()
	p.mu.Lock()
	p.mu.Unlock()
	t.mu.Unlock()
}`, []string{"Controller.mu then Task.mu is not allowed", "two orders for Project.mu and Task.mu"}},
		{"the opposite order elsewhere is reported as two orders", `package p
func (c *Controller) viewsLocked(id string) {
	tk := c.tasks[id]
	tk.mu.Lock()
	tk.mu.Unlock()
}
func (c *Controller) label() { c.mu.Lock(); c.mu.Unlock() }
func (c *Controller) dispatch(t *Task) {
	t.mu.Lock()
	c.label()
	t.mu.Unlock()
}`, []string{"Controller.mu then Task.mu is not allowed", "two orders for Controller.mu and Task.mu"}},
		{"a literal knows what the function around it found out, and its parameters", `package p
func (c *Controller) label() { c.mu.Lock(); c.mu.Unlock() }
func (c *Controller) run(id string) {
	t := c.getTask(id)
	go func() {
		c.mu.Lock()
		t.mu.Lock()
		t.mu.Unlock()
		c.mu.Unlock()
	}()
}`, []string{"Controller.mu then Task.mu is not allowed"}},
		{"a call deferred after the unlock runs under the lock", `package p
func (c *Controller) label() { c.mu.Lock(); c.mu.Unlock() }
func (c *Controller) bad() {
	c.mu.Lock()
	defer c.mu.Unlock()
	defer c.label()
}`, []string{"same lock twice"}},
		{"a call deferred before the unlock runs after it", `package p
func (c *Controller) label() { c.mu.Lock(); c.mu.Unlock() }
func (c *Controller) good() {
	defer c.label()
	c.mu.Lock()
	defer c.mu.Unlock()
}`, nil},
		{"a package lock counts", `package p
func (c *Controller) one() { sysMu.Lock(); c.mu.Lock(); c.mu.Unlock(); sysMu.Unlock() }
func (c *Controller) two() { c.mu.Lock(); sysMu.Lock(); sysMu.Unlock(); c.mu.Unlock() }`, []string{"two orders for Controller.mu and package.sysMu"}},
		{"chatMu under c.mu", `package p
func (c *Controller) bad() {
	c.mu.Lock()
	c.chatMu.Lock()
	c.chatMu.Unlock()
	c.mu.Unlock()
}`, []string{"Controller.mu then Controller.chatMu is not allowed"}},
		{"a Locked helper that takes its own lock again", `package p
func (c *Controller) label() { c.mu.Lock(); c.mu.Unlock() }
func (c *Controller) fooLocked() { c.label() }`, []string{"same lock twice"}},
		{"a Locked helper that lets go of its lock and takes it back is fine", `package p
func (c *Controller) label() { c.mu.Lock(); c.mu.Unlock() }
func (c *Controller) relockLocked() {
	c.mu.Unlock()
	c.label()
	c.mu.Lock()
}
func (c *Controller) caller() {
	c.mu.Lock()
	c.relockLocked()
	c.mu.Unlock()
}`, nil},
		{"collect under the lock, read each task after it", `package p
func (c *Controller) snaps() {
	c.mu.Lock()
	tasks := map[string]*Task{}
	for id, tk := range c.tasks {
		tasks[id] = tk
	}
	c.mu.Unlock()
	for _, tk := range tasks {
		tk.mu.Lock()
		tk.mu.Unlock()
	}
}`, nil},
	}
	for _, tc := range cases {
		got := lockScanOf(t, lockScanTypes, tc.src)
		ok := len(got) == len(tc.want)
		for i := 0; ok && i < len(got); i++ {
			ok = strings.Contains(got[i], tc.want[i])
		}
		if !ok {
			t.Errorf("%s: reports %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A lock five calls down must reach the top function on every run (review GC-2: three passes over
// a map carried it a different distance each time).
func TestLockOrderFollowsDeepCallChains(t *testing.T) {
	src := `package p
func (c *Controller) a() { c.b() }
func (c *Controller) b() { c.d() }
func (c *Controller) d() { c.e() }
func (c *Controller) e() { c.f() }
func (c *Controller) f() { c.g() }
func (c *Controller) g() { c.mu.Lock(); c.mu.Unlock() }
func (c *Controller) top(t *Task) {
	t.mu.Lock()
	c.a()
	t.mu.Unlock()
}
func (c *Controller) viewsLocked() {
	tk := c.tasks["a"]
	tk.mu.Lock()
	tk.mu.Unlock()
}`
	for i := 0; i < 20; i++ {
		got := lockScanOf(t, lockScanTypes, src)
		if len(got) != 2 || !strings.Contains(got[1], "two orders for Controller.mu and Task.mu") || !strings.Contains(got[1], "calls c.a()") {
			t.Fatalf("run %d: reports %q", i, got)
		}
	}
}
