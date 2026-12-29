package main

// A check for slow work under a lock, beside TestLockOrder and built on the same scan.
//
// A lock that is held while its holder waits for something outside the program (a node's
// connection, a web request, a program it started, a sleep, a channel nobody may read) holds up
// everybody who needs that lock for as long as the wait lasts; with the controller's main lock
// that is every page and every node. TestNoWaitingUnderLock reads the package's source and fails
// when a function that holds one of the controller's locks does such a thing itself or calls a
// method of the package that does, to any depth.
//
// Like TestLockOrder it reads source without a type checker, so it knows waits by what they look
// like (waitCalls and waitMethods below, a channel send or receive, a select without a default).
// It follows calls to methods of the package (c.helper(), t.helper()) but not to plain functions
// of the package, and it cannot see a wait behind an interface. A pass is not proof. A finding
// that was looked at and is safe goes in waitAllow with the reason.

import (
	"fmt"
	"go/ast"
	"go/token"
	"sort"
	"strings"
	"testing"
)

// waitCalls are package functions that wait for something outside the program, as "pkg.Func".
var waitCalls = map[string]string{
	"time.Sleep":        "sleeps",
	"http.Get":          "makes a web request",
	"http.Post":         "makes a web request",
	"http.Head":         "makes a web request",
	"io.Copy":           "copies a stream",
	"io.CopyN":          "copies a stream",
	"io.ReadAll":        "reads a stream to its end",
	"net.Dial":          "opens a connection",
	"net.DialTimeout":   "opens a connection",
	"net.LookupHost":    "asks the name service",
	"net.LookupIP":      "asks the name service",
	"wsjson.Write":      "writes to a connection",
	"wsjson.Read":       "reads from a connection",
	"writeMoving":       "writes to a node's connection",
	"downloadResumable": "downloads a file",
	"writeJSON":         "writes the answer to the browser",
	"http.Error":        "writes the answer to the browser",
	"http.ServeFile":    "writes the answer to the browser",
	"http.ServeContent": "writes the answer to the browser",
	"w.Write":           "writes the answer to the browser",
}

// waitMethods are methods that wait whatever they are called on, by name. Names that are also
// common for quick things (Write, Read, Close, Wait on a sync.Cond) are left out on purpose.
var waitMethods = map[string]string{
	"Do":             "makes a web request",
	"Run":            "runs a program and waits for it",
	"Output":         "runs a program and waits for it",
	"CombinedOutput": "runs a program and waits for it",
	"RoundTrip":      "makes a web request",
	"DialContext":    "opens a connection",
	"Shutdown":       "waits for a server to end",
}

// waitOwn are methods of this package that wait, as "Type.name", where the scan cannot see it
// from their body (the wait is behind an interface or another package).
var waitOwn = map[string]string{
	"nodeConn.send":      "writes to a node's connection",
	"nodeConn.writeHeld": "writes to a node's connection",
}

// waitLocks are the controller's locks the check is about. The node's state locks are checked too: they are
// named in nodeLockKind (nodeguard_test.go), beside the turn locks, which are held through long work on purpose.
var waitLocks = map[string]bool{
	"Controller.mu": true, "Controller.chatMu": true, "Task.mu": true, "Chat.mu": true, "Project.mu": true,
	"Stash.mu": true, "fairLine.mu": true, "userStore.mu": true,
}

// waitNever are methods of this package that look like a wait and are not, as "Type.name", with the reason. Their
// callers are not charged with them.
var waitNever = map[string]string{
	"JobRec.notifyWaiter":   "the waiter's channel has room for one result and is taken off the list before the send",
	"Task.deliverAnswerFor": "the question's channel has room for one answer and is taken off the list before the send",
}

// waitAllow lists findings that were looked at and are safe, as "file.go: Func: holds L and ...".
var waitAllow = map[string]string{
	"controller_api.go: Controller.handleTokenStatus: holds Controller.mu and writes the answer to the browser": "six short fields; the server keeps an answer this small until the handler has returned",
	"model_upload.go: Controller.handleUploadStart: holds Controller.mu and writes the answer to the browser":   "the names of one model's files; the server keeps an answer this small until the handler has returned",
}

// smallAnswer reports whether a writeJSON call sends a fixed short answer (an error text, ok: true). The web server
// keeps up to 4 KB of an answer until the handler returns, so such a write waits for nobody.
func smallAnswer(call *ast.CallExpr) bool {
	if len(call.Args) != 3 {
		return false
	}
	lit, ok := call.Args[2].(*ast.CompositeLit)
	if !ok {
		return false
	}
	switch t := lit.Type.(type) {
	case *ast.Ident:
		return t.Name == "ErrInfo"
	case *ast.MapType:
		v, _ := t.Value.(*ast.Ident)
		return v != nil && (v.Name == "string" || v.Name == "bool" || v.Name == "int")
	}
	return false
}

// waitOf says whether a call waits by itself, and for what.
func waitOf(call *ast.CallExpr) string {
	switch f := call.Fun.(type) {
	case *ast.Ident:
		if f.Name == "writeJSON" && smallAnswer(call) {
			return ""
		}
		return waitCalls[f.Name]
	case *ast.SelectorExpr:
		if id, ok := f.X.(*ast.Ident); ok {
			if w := waitCalls[id.Name+"."+f.Sel.Name]; w != "" {
				return w
			}
		}
		if f.Sel.Name == "Do" { // sync.Once has a Do too
			if p := selPath(f.X); len(p) > 0 && strings.Contains(strings.ToLower(p[len(p)-1]), "once") {
				return ""
			}
		}
		if f.Sel.Name == "Encode" { // json.NewEncoder(w).Encode(v) with the browser's w
			if in, ok := f.X.(*ast.CallExpr); ok && len(in.Args) == 1 {
				if id, ok := in.Args[0].(*ast.Ident); ok && id.Name == "w" {
					return "writes the answer to the browser"
				}
			}
		}
		return waitMethods[f.Sel.Name]
	}
	return ""
}

// waitScan finds, for every function, the first wait in it or in what it calls.
type waitScan struct {
	saves bool // look for saves (saveCalls) instead of waits
	s     *lockScan
	waits map[*lockFunc]string // why the function waits, "" if it does not
	found []string
	used  map[string]bool // entries of waitAllow that still match something
}

// inspectNow visits what runs when the statement runs: not function literals, not go statements,
// and not what a select waits for (a select has a way out).
func inspectNow(n ast.Node, f func(ast.Node)) {
	ast.Inspect(n, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit, *ast.GoStmt:
			return false
		case *ast.CommClause:
			for _, st := range x.Body {
				inspectNow(st, f)
			}
			return false
		case nil:
			return false
		}
		f(n)
		return true
	})
}

// nodeWait says whether a node of the syntax tree waits by itself.
func (w *waitScan) nodeWait(vt map[string]string, n ast.Node) string {
	if w.saves {
		return w.nodeSave(vt, n)
	}
	switch x := n.(type) {
	case *ast.SelectStmt:
		for _, c := range x.Body.List {
			if c.(*ast.CommClause).Comm == nil {
				return ""
			}
		}
		return "waits in a select"
	case *ast.SendStmt:
		return "sends on a channel"
	case *ast.UnaryExpr:
		if x.Op == token.ARROW {
			return "waits for a channel"
		}
	case *ast.RangeStmt:
		// "for x := range ch" cannot be told from a range over a slice without types; channels that
		// are ranged over are named ch or end in Ch here.
		if id, ok := x.X.(*ast.Ident); ok && (id.Name == "ch" || strings.HasSuffix(id.Name, "Ch")) {
			return "waits for a channel"
		}
	case *ast.CallExpr:
		if why := waitOf(x); why != "" {
			return why
		}
		if c := w.s.callee(vt, x); c != nil {
			if waitNever[c.recv+"."+c.name] != "" {
				return ""
			}
			if why := waitOwn[c.recv+"."+c.name]; why != "" {
				return why
			}
			if why := w.waits[c]; why != "" {
				sel := x.Fun.(*ast.SelectorExpr)
				return "calls " + recvText(sel.X) + "." + c.name + "(), which " + strings.TrimPrefix(why, "calls ")
			}
		}
	}
	return ""
}

// spread fills waits until nothing changes.
func (w *waitScan) spread() {
	funcs := w.s.sorted()
	for changed := true; changed; {
		changed = false
		for _, lf := range funcs {
			if w.waits[lf] != "" || waitNever[lf.recv+"."+lf.name] != "" {
				continue
			}
			vt := varTypes(lf.decl)
			inspectNow(lf.decl.Body, func(n ast.Node) {
				if st, ok := n.(ast.Stmt); ok {
					switch st.(type) {
					case *ast.AssignStmt, *ast.RangeStmt:
						w.s.learn(vt, st)
					}
				}
				if w.waits[lf] != "" {
					return
				}
				if why := w.nodeWait(vt, n); why != "" {
					if len(why) > 300 { // a long chain: keep the first step and the end
						why = why[:120] + " ... " + why[len(why)-120:]
					}
					w.waits[lf] = why
					changed = true
				}
			})
		}
	}
}

// check walks every function with the lock scan's own walker and reports waits under a lock.
func (w *waitScan) check() []string {
	locks, allow := func(h string) bool { return waitLocks[h] || w.s.nodeStateLock(h) }, waitAllow
	return w.checkFor(locks, allow)
}

func (w *waitScan) checkFor(locks func(string) bool, allow map[string]string) []string {
	s := w.s
	funcs := s.sorted()
	for _, lf := range funcs {
		s.directTakes(lf)
	}
	s.spread()
	w.spread()
	seen := map[string]bool{}
	s.underLock = func(lf *lockFunc, vt map[string]string, held heldSet, n ast.Node) {
		why := w.nodeWait(vt, n)
		if why == "" || waitNever[lf.recv+"."+lf.name] != "" {
			return
		}
		hs := make([]string, 0, len(held))
		for h := range held {
			if locks(h) {
				hs = append(hs, h)
			}
		}
		sort.Strings(hs)
		for _, h := range hs {
			key := fmt.Sprintf("%s: %s: holds %s and %s", lf.file, strings.TrimPrefix(lf.recv+"."+lf.name, "."), h, why)
			if allow[key] != "" {
				w.used[key] = true
				continue
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			w.found = append(w.found, fmt.Sprintf("%s (line %d)", key, s.fset.Position(n.Pos()).Line))
		}
	}
	s.walkAll()
	sort.Strings(w.found)
	return w.found
}

func TestNoWaitingUnderLock(t *testing.T) {
	s := newLockScan()
	s.load(t)
	w := &waitScan{s: s, waits: map[*lockFunc]string{}, used: map[string]bool{}}
	for _, f := range w.check() {
		t.Errorf("%s\n    Do the slow part after the lock is given back; if it is safe as it is, add it to waitAllow (or waitNever) in blockcheck_test.go with the reason.", f)
	}
	slow := 0
	for _, why := range w.waits {
		if why != "" {
			slow++
		}
	}
	if len(s.funcs) < 500 || slow < 100 {
		t.Fatalf("the scan saw %d functions, %d of them waiting; it is not reading the package", len(s.funcs), slow)
	}
	for k := range waitAllow {
		if !w.used[k] {
			t.Errorf("waitAllow has an entry that matches nothing any more: take it off the list\n    %s", k)
		}
	}
	for k := range waitNever {
		if s.funcs[k] == nil {
			t.Errorf("waitNever names %s, which is gone: take it off the list", k)
		}
	}
}

// waitScanOf runs the check over small source texts.
func waitScanOf(t *testing.T, src string) []string {
	t.Helper()
	s := newLockScan()
	if err := s.add("f.go", []byte("package main\n"+src)); err != nil {
		t.Fatal(err)
	}
	w := &waitScan{s: s, waits: map[*lockFunc]string{}, used: map[string]bool{}}
	return w.check()
}

func TestNoWaitingUnderLockSeesWaits(t *testing.T) {
	const types = `
type Controller struct { mu sync.Mutex; conns map[string]*nodeConn; lives map[string]*nodeLive; tasks map[string]*Task }
type Task struct { mu sync.Mutex; ch chan int }
type nodeLive struct{ conn *nodeConn }
func (c *Controller) peekLiveLocked(id string) *nodeLive { return &nodeLive{} }
type nodeConn struct{}
func (nc *nodeConn) send(typ string, body any) error { return nil }
`
	for _, x := range []struct{ name, src, want string }{
		{"a write to a node", `func (c *Controller) f(id string) { c.mu.Lock(); nc := c.conns[id]; nc.send("x", nil); c.mu.Unlock() }`, "writes to a node's connection"},
		{"a write to a node from its record", `func (c *Controller) f(id string) { c.mu.Lock(); nc := c.peekLiveLocked(id).conn; nc.send("x", nil); c.mu.Unlock() }`, "writes to a node's connection"},
		{"a write to a node in a loop over the records", `func (c *Controller) f() { c.mu.Lock(); for _, lv := range c.lives { nc := lv.conn; nc.send("x", nil) }; c.mu.Unlock() }`, "writes to a node's connection"},
		{"a write straight through the record", `func (c *Controller) f(id string) { c.mu.Lock(); c.peekLiveLocked(id).conn.send("x", nil); c.mu.Unlock() }`, "writes to a node's connection"},
		{"a write through the record kept in a name", `func (c *Controller) f(id string) { c.mu.Lock(); lv := c.peekLiveLocked(id); lv.conn.send("x", nil); c.mu.Unlock() }`, "writes to a node's connection"},
		{"a write to a node taken as one of two", `func (c *Controller) f(id string) { c.mu.Lock(); t, nc := c.tasks[id], c.peekLiveLocked(id).conn; _ = t; nc.send("x", nil); c.mu.Unlock() }`, "writes to a node's connection"},
		{"a web request", `func (c *Controller) f(hc *http.Client, r *http.Request) { c.mu.Lock(); defer c.mu.Unlock(); hc.Do(r) }`, "makes a web request"},
		{"a program", `func (c *Controller) f() { c.mu.Lock(); exec.Command("git").Run(); c.mu.Unlock() }`, "runs a program"},
		{"a sleep", `func (t *Task) f() { t.mu.Lock(); time.Sleep(time.Second); t.mu.Unlock() }`, "holds Task.mu and sleeps"},
		{"a send", `func (t *Task) f() { t.mu.Lock(); t.ch <- 1; t.mu.Unlock() }`, "sends on a channel"},
		{"a receive", `func (t *Task) f() int { t.mu.Lock(); defer t.mu.Unlock(); return <-t.ch }`, "waits for a channel"},
		{"a select with no way out", `func (t *Task) f(ctx context.Context) { t.mu.Lock(); select { case <-ctx.Done(): case <-t.ch: }; t.mu.Unlock() }`, "waits in a select"},
		{"a big answer", `func (c *Controller) f(w http.ResponseWriter) { c.mu.Lock(); writeJSON(w, 200, c.tasks); c.mu.Unlock() }`, "writes the answer to the browser"},
		{"through two helpers", `func (c *Controller) f() { c.mu.Lock(); c.a(); c.mu.Unlock() }
func (c *Controller) a() { c.b() }
func (c *Controller) b() { time.Sleep(time.Second) }`, "calls c.a(), which c.b(), which sleeps"},
		{"in a Locked helper", `func (c *Controller) fLocked() { time.Sleep(time.Second) }`, "holds Controller.mu and sleeps"},
		{"the end of a program the node started", `func (c *Controller) f(n *Node) { srv, err := n.startChild(nil); c.mu.Lock(); if err != nil { srv.kill() }; c.mu.Unlock() }
type child struct { exited chan struct{} }
func (c *child) kill() { <-c.exited }`, "calls srv.kill(), which waits for a channel"},
		{"after the lock", `func (c *Controller) f(id string) { c.mu.Lock(); nc := c.conns[id]; c.mu.Unlock(); nc.send("x", nil); time.Sleep(time.Second) }`, ""},
		{"on another goroutine", `func (c *Controller) f(id string) { c.mu.Lock(); nc := c.conns[id]; go nc.send("x", nil); go func() { time.Sleep(time.Second) }(); c.mu.Unlock() }`, ""},
		{"a select with a default", `func (t *Task) f() { t.mu.Lock(); select { case t.ch <- 1: default: }; t.mu.Unlock() }`, ""},
		{"a short answer", `func (c *Controller) f(w http.ResponseWriter) { c.mu.Lock(); writeJSON(w, 409, map[string]string{"error": "no"}); c.mu.Unlock() }`, ""},
		{"once", `func (c *Controller) f(once *sync.Once) { c.mu.Lock(); once.Do(func() {}); c.mu.Unlock() }`, ""},
	} {
		got := strings.Join(waitScanOf(t, types+x.src), "\n")
		if (x.want == "") != (got == "") || !strings.Contains(got, x.want) {
			t.Errorf("%s: found %q, want %q", x.name, got, x.want)
		}
	}
}
