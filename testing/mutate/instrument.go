//go:build linux

package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"sort"
	"strings"
)

// mutant is one small break in the code. All mutants are compiled into one test program; the
// environment variable OUTPOST_MUTANT picks the one that is live, so nothing is rebuilt between runs.
type mutant struct {
	ID   int    `json:"id"`
	File string `json:"file"` // relative to the module root
	Line int    `json:"line"`
	Col  int    `json:"col"`
	Func string `json:"func"`
	Op   string `json:"op"`
	Src  string `json:"src"` // the code that is broken, on one line
}

// key names a mutant across runs (the id changes when any earlier code does).
func (m mutant) key() string { return fmt.Sprintf("%s:%d:%d:%s", m.File, m.Line, m.Col, m.Op) }

// opText says in words what each kind of break does.
var opText = map[string]string{
	"if-false":  "condition treated as false",
	"if-true":   "condition treated as true",
	"loop-skip": "loop never entered",
	"and-drop":  "this part of the && treated as true",
	"or-drop":   "this part of the || treated as false",
	"bound":     "boundary moved by one (< and <=, > and >=)",
	"arith":     "+ and -, or * and /, swapped",
	"ret-not":   "returned bool flipped",
	"ret-noerr": "error swallowed (returns nil)",
	"delete":    "statement removed",
}

// edit wraps src[start:end] in prefix and suffix. A replacement of an operator has only repl.
type edit struct {
	start, end     int
	prefix, suffix string
	repl           bool
	seq            int
}

type instrumenter struct {
	fset  *token.FileSet
	info  *types.Info
	src   []byte
	file  string // relative name for the report
	fn    string
	next  *int
	muts  []mutant
	edits []edit
}

func (in *instrumenter) off(p token.Pos) int { return in.fset.Position(p).Offset }

func (in *instrumenter) text(n ast.Node) string {
	return string(in.src[in.off(n.Pos()):in.off(n.End())])
}

func (in *instrumenter) add(n ast.Node, op string) int {
	id := *in.next
	*in.next++
	p := in.fset.Position(n.Pos())
	s := strings.Join(strings.Fields(in.text(n)), " ")
	if r := []rune(s); len(r) > 160 {
		s = string(r[:160]) + "…"
	}
	in.muts = append(in.muts, mutant{ID: id, File: in.file, Line: p.Line, Col: p.Column, Func: in.fn, Op: op, Src: s})
	return id
}

func (in *instrumenter) wrap(n ast.Node, prefix, suffix string) {
	in.edits = append(in.edits, edit{start: in.off(n.Pos()), end: in.off(n.End()), prefix: prefix, suffix: suffix, seq: len(in.edits)})
}

// plainBool reports whether e is a bool worked out at run time (not a constant, not a named bool type).
func (in *instrumenter) plainBool(e ast.Expr) bool {
	tv, ok := in.info.Types[e]
	if !ok || tv.Value != nil {
		return false
	}
	b, ok := tv.Type.(*types.Basic)
	return ok && b.Info()&types.IsBoolean != 0
}

// pure reports whether e can be worked out a second time without a side effect.
func (in *instrumenter) pure(e ast.Expr) bool {
	ok := true
	ast.Inspect(e, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if tv := in.info.Types[x.Fun]; tv.IsType() {
				return true
			}
			if id, isID := x.Fun.(*ast.Ident); isID && (id.Name == "len" || id.Name == "cap") {
				return true
			}
			ok = false
		case *ast.UnaryExpr:
			if x.Op == token.ARROW {
				ok = false
			}
		case *ast.FuncLit:
			ok = false
		}
		return ok
	})
	return ok
}

func hasFuncLit(e ast.Node) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			found = true
		}
		return !found
	})
	return found
}

func hasShift(e ast.Node) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if b, ok := n.(*ast.BinaryExpr); ok && (b.Op == token.SHL || b.Op == token.SHR) {
			found = true
		}
		return !found
	})
	return found
}

func (in *instrumenter) binary(e *ast.BinaryExpr) {
	if tv := in.info.Types[e]; tv.Value != nil {
		return
	}
	switch e.Op {
	case token.LAND, token.LOR:
		if !in.plainBool(e) {
			return
		}
		for _, side := range []ast.Expr{e.X, e.Y} {
			if !in.plainBool(side) {
				continue
			}
			if b, ok := side.(*ast.BinaryExpr); ok && b.Op == e.Op {
				continue // a && b && c: the inner pair is handled by its own parts
			}
			if e.Op == token.LAND {
				in.wrap(side, "((", fmt.Sprintf(") || mutM(%d))", in.add(side, "and-drop")))
			} else {
				in.wrap(side, "((", fmt.Sprintf(") && !mutM(%d))", in.add(side, "or-drop")))
			}
		}
	case token.LSS, token.LEQ, token.GTR, token.GEQ:
		if !in.plainBool(e) || hasFuncLit(e) {
			return
		}
		x, y := in.text(e.X), in.text(e.Y)
		if strings.Contains(x+y, "//") || strings.Contains(x+y, "/*") {
			return
		}
		id := in.add(e, "bound")
		same := fmt.Sprintf("(%s) == (%s) && mutM(%d)", x, y, id)
		if !in.pure(e.X) || !in.pure(e.Y) {
			same = fmt.Sprintf("mutM(%d) && (%s) == (%s)", id, x, y)
		}
		if e.Op == token.LSS || e.Op == token.GTR {
			in.wrap(e, "((", ") || ("+same+"))")
		} else {
			in.wrap(e, "((", ") && !("+same+"))")
		}
	case token.ADD, token.SUB, token.MUL, token.QUO:
		t := in.info.Types[e].Type
		b, ok := t.Underlying().(*types.Basic)
		if _, param := t.(*types.TypeParam); param || !ok || b.Info()&(types.IsInteger|types.IsFloat) == 0 || b.Info()&types.IsUntyped != 0 || hasShift(e) {
			return
		}
		fn := map[token.Token]string{token.ADD: "mutAdd", token.SUB: "mutSub", token.MUL: "mutMul", token.QUO: "mutDiv"}[e.Op]
		in.wrap(e, fmt.Sprintf("%s(%d, ", fn, in.add(e, "arith")), ")")
		at := in.off(e.OpPos)
		in.edits = append(in.edits, edit{start: at, end: at + 1, prefix: ",", repl: true, seq: len(in.edits)})
	}
}

// skipCall lists calls whose removal no test should be expected to notice.
func skipCall(name string) bool {
	last := name[strings.LastIndex(name, ".")+1:]
	switch last {
	case "panic", "Close", "Sleep", "Flush", "Sync", "Exit", "Gosched", "KeepAlive", "FreeOSMemory", "Fatal", "Fatalf":
		return true
	}
	return strings.HasPrefix(name, "log.") || strings.HasPrefix(last, "log") || strings.HasPrefix(last, "Log")
}

func (in *instrumenter) removable(s ast.Stmt) bool {
	var call *ast.CallExpr
	switch x := s.(type) {
	case *ast.ExprStmt:
		c, ok := x.X.(*ast.CallExpr)
		if !ok {
			return false // a bare channel receive: removing it is a timing change
		}
		call = c
	case *ast.DeferStmt:
		call = x.Call
	case *ast.GoStmt:
		call = x.Call
	case *ast.AssignStmt:
		if x.Tok == token.DEFINE {
			return false
		}
		for _, l := range x.Lhs {
			if id, ok := l.(*ast.Ident); !ok || id.Name != "_" {
				return true
			}
		}
		return false
	case *ast.IncDecStmt, *ast.SendStmt:
		return true
	case *ast.BranchStmt:
		return x.Tok == token.BREAK || x.Tok == token.CONTINUE
	default:
		return false
	}
	if _, lit := call.Fun.(*ast.FuncLit); lit {
		return true
	}
	return !skipCall(in.text(call.Fun))
}

func (in *instrumenter) stmts(list []ast.Stmt) {
	for _, s := range list {
		if in.removable(s) {
			in.wrap(s, fmt.Sprintf("if !mutM(%d) { ", in.add(s, "delete")), " }")
		}
	}
}

func isError(t types.Type) bool {
	return t != nil && types.Identical(t, types.Universe.Lookup("error").Type())
}

func (in *instrumenter) ret(r *ast.ReturnStmt) {
	for i, e := range r.Results {
		tv := in.info.Types[e]
		b, basic := tv.Type.(*types.Basic)
		switch {
		case i == len(r.Results)-1 && isError(tv.Type) && !tv.IsNil():
			in.wrap(e, fmt.Sprintf("mutErr(%d, ", in.add(e, "ret-noerr")), ")")
		case basic && b.Info()&types.IsBoolean != 0:
			in.wrap(e, "((", fmt.Sprintf(") != mutM(%d))", in.add(e, "ret-not")))
		}
	}
}

func (in *instrumenter) visit(n ast.Node) bool {
	switch x := n.(type) {
	case *ast.GenDecl:
		return x.Tok == token.VAR
	case *ast.IfStmt:
		if in.plainBool(x.Cond) {
			f := in.add(x.Cond, "if-false")
			t := in.add(x.Cond, "if-true")
			// mutM is only reached when the answer would really change, so the record of
			// which test reaches a mutant is also the record of which test could notice it.
			in.wrap(x.Cond, "(((", fmt.Sprintf(") && !mutM(%d)) || mutM(%d))", f, t))
		}
	case *ast.ForStmt:
		if x.Cond != nil && in.plainBool(x.Cond) {
			in.wrap(x.Cond, "((", fmt.Sprintf(") && !mutM(%d))", in.add(x.Cond, "loop-skip")))
		}
	case *ast.BinaryExpr:
		in.binary(x)
	case *ast.ReturnStmt:
		in.ret(x)
	case *ast.BlockStmt:
		in.stmts(x.List)
	case *ast.CaseClause:
		in.stmts(x.Body)
	case *ast.CommClause:
		in.stmts(x.Body)
	}
	return true
}

// instrument returns f's source with every mutant in it, dormant, and the list of them.
func instrument(fset *token.FileSet, info *types.Info, f *ast.File, src []byte, name string, next *int) ([]byte, []mutant) {
	in := &instrumenter{fset: fset, info: info, src: src, file: name, next: next}
	for _, d := range f.Decls {
		in.fn = ""
		if fd, ok := d.(*ast.FuncDecl); ok {
			in.fn = fd.Name.Name
		}
		ast.Inspect(d, func(n ast.Node) bool { return n == nil || in.visit(n) })
	}
	return applyEdits(src, in.edits), in.muts
}

// applyEdits writes the edits into src. Edits nest like the syntax tree: of two that start at the
// same place the longer is outside, and of two on the very same code the one added first is outside.
func applyEdits(src []byte, edits []edit) []byte {
	type ins struct {
		at, kind, a, b int // kind: 0 closing text, 1 replacement, 2 opening text
		s              string
	}
	var all []ins
	for _, e := range edits {
		if e.repl {
			all = append(all, ins{at: e.start, kind: 1, s: e.prefix})
			continue
		}
		all = append(all, ins{at: e.start, kind: 2, a: -e.end, b: e.seq, s: e.prefix})
		all = append(all, ins{at: e.end, kind: 0, a: -e.start, b: -e.seq, s: e.suffix})
	}
	sort.Slice(all, func(i, j int) bool {
		x, y := all[i], all[j]
		if x.at != y.at {
			return x.at < y.at
		}
		if x.kind != y.kind {
			return x.kind < y.kind
		}
		if x.a != y.a {
			return x.a < y.a
		}
		return x.b < y.b
	})
	var out bytes.Buffer
	last := 0
	for _, x := range all {
		out.Write(src[last:x.at])
		last = x.at
		out.WriteString(x.s)
		if x.kind == 1 {
			last++ // the one-character operator
		}
	}
	out.Write(src[last:])
	return out.Bytes()
}
