package main

// Rules of the node's code, held by tests that read the source.
//
// A design review of the node (2026-12-24, docs/roadmap/node-design-guards.md) found the node's locks in good
// order and its rules for server programs written down in notes only. The node runs five kinds of server program,
// each with a manager of its own, and a rule about server programs in general (ask whether the node is leaving,
// wait for a process once, stop it before the node is replaced) has to be written into each. These tests hold the
// rules that were notes:
//
//   - every lock the Node reaches is a state lock (a few lines, never waits) or a turn lock (one long operation at
//     a time), by a table; the state locks are checked by TestNoWaitingUnderLock, and none is held while a turn
//     lock is taken;
//   - every field of the Node and of the five managers has its guard written down, and is used under it
//     (the scan of fieldguard_test.go);
//   - every structure that keeps a child program is on a list, asks whether the node is leaving where the list
//     says, is stopped by stopServers, and waits for its process only where the list says;
//   - the reader of the connection takes a job's or a request's place in line itself, and calls only what is
//     known to be quick.
//
// All of them read source without types, as TestLockOrder does: a pass is not proof.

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

// ---------- which kind of lock ----------

const (
	lockState = "state" // guards fields; held for a few lines; nothing waits while it is held
	lockTurn  = "turn"  // lets one long operation run at a time; taken with no state lock held
	lockSend  = "send"  // one writer on the connection to the controller; waits on the network by design
)

// nodeLockKind names the kind of every lock the Node reaches through its fields, as "Type.field".
var nodeLockKind = map[string]string{
	"Node.mu":            lockState,
	"gpuMemory.mu":       lockState,
	"Node.endMu":         lockTurn, // whoever ends or replaces this process
	"stopSignals.mu":     lockState,
	"childSet.mu":        lockState,
	"Node.fpMu":          lockState, // who this node is (cfg, otherCfg)
	"Node.specMu":        lockState, // speccheck.json and specHelp
	"Node.moeMu":         lockState, // moecheck.json and moeHelp
	"Node.fetchMu":       lockState,
	"Node.kvDropMu":      lockState,
	"Node.connMu":        lockSend,
	"Node.helloMu":       lockTurn, // one hello is built and sent at a time
	"Node.beatMu":        lockTurn, // one heartbeat is sent at a time
	"Node.toolMu":        lockTurn, // one toolchain or tool install at a time
	"Node.toolUse":       lockTurn, // read by every command that runs, written while a tool is swapped
	"Node.verifyMu":      lockTurn, // one model is hashed at a time
	"Node.kvMu":          lockTurn, // one chat cache file operation at a time
	"Node.pauseMu":       lockTurn, // one change of the pause, with its file, at a time
	"Node.roomMu":        lockTurn, // one room check, with its clean-up, at a time
	"Node.storeMu":       lockTurn, // the package store's folder: measured or removed under it
	"llamaMgr.mu":        lockState,
	"llamaMgr.yieldMu":   lockState,
	"llamaMgr.yieldTurn": lockTurn, // one look at the other programs, with its unload, at a time
	"restState.mu":       lockState,
	"gameWatch.mu":       lockState,
	"llamaMgr.wakeMu":    lockTurn, // one reload of an idle-unloaded model at a time
	"vllmMgr.mu":         lockState,
	"vllmMgr.opMu":       lockTurn, // one load or stop at a time
	"vllmMgr.stepMu":     lockTurn, // one program of an install at a time
	"vllmMgr.wakeMu":     lockTurn,
	"gpuBench.turn":      lockTurn, // one timing of the graphics card at a time
	"gpuBench.mu":        lockState,
	"rpcMgr.mu":          lockState,
	"rpcMgr.opMu":        lockTurn, // a start or a stop from beginning to end
	"embedMgr.mu":        lockState,
	"embedMgr.callMu":    lockTurn, // one batch at a time
	"sdMgr.mu":           lockState,
	"sdMgr.runMu":        lockTurn, // one picture job at a time
	"extEngine.mu":       lockState,
	"extEngine.attachMu": lockTurn, // one attach or detach at a time
	"nodeMCP.mu":         lockState,
	"nodeMCP.tryMu":      lockTurn, // one try of a sealed space at a time
	"nodeMCP.installMu":  lockTurn, // one install of a program at a time
	"nodeMail.mu":        lockState,
	"copyTurns.mu":       lockState,
	"copyTurn.mu":        lockTurn, // one copy of the same thing at a time (oneCopy)
	"statSampler.mu":     lockState,
	"nvidiaPower.mu":     lockState,
	"tailBuf.mu":         lockState,
	"peerState.mu":       lockState,
	"pyLibsState.mu":     lockState,
	"nodeSleep.mu":       lockState,
	"tuneState.mu":       lockState,
	"opQueue.mu":         lockState,
	"toolCache.mu":       lockState,
}

// structField is one field of a struct as the source declares it.
type structField struct{ name, typ string }

// typeText is a field's type as written: *exec.Cmd, sync.Mutex, map[string]*Task.
func typeText(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return "*" + typeText(t.X)
	case *ast.SelectorExpr:
		return typeText(t.X) + "." + t.Sel.Name
	case *ast.MapType:
		return "map[" + typeText(t.Key) + "]" + typeText(t.Value)
	case *ast.ArrayType:
		return "[]" + typeText(t.Elt)
	case *ast.ChanType:
		return "chan " + typeText(t.Value)
	case *ast.FuncType:
		return "func"
	}
	return "?"
}

// nodeSource is the package's own source (no tests), parsed once per test that asks.
type nodeSource struct {
	fset    *token.FileSet
	files   map[string]*ast.File
	structs map[string][]structField // type -> its fields
	where   map[string]string        // type -> the file that declares it
	funcs   map[string]*ast.FuncDecl // "Type.name", or ".name" for a plain function
}

func readNodeSource(t *testing.T) *nodeSource {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	ns := &nodeSource{fset: token.NewFileSet(), files: map[string]*ast.File{}}
	for _, e := range entries {
		n := e.Name()
		if !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(ns.fset, n, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ns.files[n] = f
	}
	ns.index()
	return ns
}

// nodeSourceOf is readNodeSource for one small source text (the tests of the tests).
func nodeSourceOf(t *testing.T, src string) *nodeSource {
	t.Helper()
	ns := &nodeSource{fset: token.NewFileSet(), files: map[string]*ast.File{}}
	f, err := parser.ParseFile(ns.fset, "f.go", "package main\n"+src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	ns.files["f.go"] = f
	ns.index()
	return ns
}

func (ns *nodeSource) index() {
	ns.structs, ns.where, ns.funcs = map[string][]structField{}, map[string]string{}, map[string]*ast.FuncDecl{}
	for name, f := range ns.files {
		for _, d := range f.Decls {
			switch x := d.(type) {
			case *ast.GenDecl:
				for _, sp := range x.Specs {
					ts, ok := sp.(*ast.TypeSpec)
					if !ok {
						continue
					}
					st, ok := ts.Type.(*ast.StructType)
					if !ok {
						continue
					}
					var fs []structField
					for _, fl := range st.Fields.List {
						for _, nm := range fl.Names {
							fs = append(fs, structField{nm.Name, typeText(fl.Type)})
						}
					}
					ns.structs[ts.Name.Name], ns.where[ts.Name.Name] = fs, name
				}
			case *ast.FuncDecl:
				if x.Body == nil {
					continue
				}
				recv := ""
				if x.Recv != nil && len(x.Recv.List) == 1 {
					recv = baseType(x.Recv.List[0].Type)
				}
				ns.funcs[recv+"."+x.Name.Name] = x
			}
		}
	}
}

// owned is the Node and every struct it reaches through its fields, to any depth.
func (ns *nodeSource) owned() map[string]bool {
	owned := map[string]bool{"Node": true}
	for todo := []string{"Node"}; len(todo) > 0; {
		typ := todo[0]
		todo = todo[1:]
		for _, f := range ns.structs[typ] {
			for _, word := range strings.FieldsFunc(f.typ, func(r rune) bool { return r == '*' || r == '[' || r == ']' || r == ' ' }) {
				if _, ok := ns.structs[word]; ok && !owned[word] && word != "Controller" {
					owned[word] = true
					todo = append(todo, word)
				}
			}
		}
	}
	return owned
}

func isLockType(typ string) bool { return typ == "sync.Mutex" || typ == "sync.RWMutex" }

func TestNodeLocksHaveAKind(t *testing.T) {
	ns := readNodeSource(t)
	have := map[string]bool{}
	for typ := range ns.owned() {
		for _, f := range ns.structs[typ] {
			if !isLockType(f.typ) {
				continue
			}
			k := typ + "." + f.name
			have[k] = true
			if nodeLockKind[k] == "" {
				t.Errorf("%s (%s) has no line in nodeLockKind (nodeguard_test.go): say whether it is a state lock, "+
					"which guards fields for a few lines and never waits, or a turn lock, which lets one long operation run at a time", k, ns.where[typ])
			}
		}
	}
	if len(have) < 30 {
		t.Fatalf("found %d locks from the Node; the test is not reading the package", len(have))
	}
	for k := range nodeLockKind {
		if !have[k] {
			t.Errorf("nodeLockKind names %s, which the Node no longer reaches: take the line out", k)
		}
	}
}

// lockOwner turns a lock as the walk names it (Node.sd.runMu, by the way it was reached) into the lock as its
// type declares it (sdMgr.runMu).
func (s *lockScan) lockOwner(key string) string {
	parts := strings.Split(key, ".")
	typ := parts[0]
	for _, mid := range parts[1 : len(parts)-1] {
		if typ = s.fields[typ+"."+mid]; typ == "" {
			return key
		}
	}
	return typ + "." + parts[len(parts)-1]
}

// nodeStateLock reports whether a held lock is one of the node's state locks (TestNoWaitingUnderLock asks).
func (s *lockScan) nodeStateLock(key string) bool { return nodeLockKind[s.lockOwner(key)] == lockState }

// turnUnderState lists the places that take a turn lock, or the send lock, while a state lock of the node is held.
func turnUnderState(s *lockScan) []string {
	s.check()
	var out []string
	for pair, where := range s.edges {
		held, taken := nodeLockKind[s.lockOwner(pair[0])], nodeLockKind[s.lockOwner(pair[1])]
		if held == lockState && (taken == lockTurn || taken == lockSend) {
			out = append(out, where)
		}
	}
	sort.Strings(out)
	return out
}

// TestNoTurnLockUnderANodeStateLock: a turn lock is held for as long as a model takes to hash or a program to
// install, and the send lock for as long as the network takes. Whoever waits for one of them with a state lock in
// hand holds up the heartbeat, the hello and the reader of the connection for that long.
func TestNoTurnLockUnderANodeStateLock(t *testing.T) {
	s := newLockScan()
	s.load(t)
	for _, m := range turnUnderState(s) {
		t.Errorf("%s\n    A state lock is held for a few lines only: let it go before the turn lock (or the send lock) is taken.", m)
	}
}

func TestTurnUnderStateSeesMistakes(t *testing.T) {
	const types = `
type Node struct { mu sync.Mutex; verifyMu sync.Mutex; connMu sync.Mutex; sd *sdMgr; jobs map[string]int }
type sdMgr struct { mu sync.Mutex; runMu sync.Mutex }
func (n *Node) verify() { n.verifyMu.Lock(); defer n.verifyMu.Unlock() }
func (n *Node) send() { n.connMu.Lock(); defer n.connMu.Unlock() }
`
	for _, x := range []struct{ name, src, want string }{
		{"a turn lock under a state lock", `func (n *Node) f() { n.mu.Lock(); n.verifyMu.Lock(); n.verifyMu.Unlock(); n.mu.Unlock() }`, "holds Node.mu and locks Node.verifyMu"},
		{"through a helper", `func (n *Node) f() { n.mu.Lock(); defer n.mu.Unlock(); n.verify() }`, "holds Node.mu and calls n.verify()"},
		{"the send lock under a state lock", `func (n *Node) f() { n.mu.Lock(); n.send(); n.mu.Unlock() }`, "holds Node.mu and calls n.send()"},
		{"a manager's turn lock, reached through a field", `func (n *Node) f() { n.mu.Lock(); n.sd.runMu.Lock(); n.sd.runMu.Unlock(); n.mu.Unlock() }`, "holds Node.mu and locks Node.sd.runMu"},
		{"a state lock under a turn lock", `func (n *Node) f() { n.verifyMu.Lock(); n.mu.Lock(); n.mu.Unlock(); n.verifyMu.Unlock() }`, ""},
		{"one after the other", `func (n *Node) f() { n.mu.Lock(); n.mu.Unlock(); n.verify() }`, ""},
	} {
		s := newLockScan()
		if err := s.add("f.go", []byte("package main\n"+types+x.src)); err != nil {
			t.Fatal(err)
		}
		got := strings.Join(turnUnderState(s), "\n")
		if (x.want == "") != (got == "") || !strings.Contains(got, x.want) {
			t.Errorf("%s: the scan said %q, want %q", x.name, got, x.want)
		}
	}
}

// ---------- which lock guards which field ----------

// fieldGuardSet is the guard table of one type, with the lists the scan of fieldguard_test.go takes.
type fieldGuardSet struct {
	typ          string
	guard        map[string]string // field -> the lock field that guards it ("mu", "connMu"), or gOwn, gStart, gIsLock
	heldByCaller map[string]string // functions called with a lock held that do not say so in their name
	notFollowed  map[string]string // functions whose locking the scan cannot follow: read by hand
	allow        map[string]string // single findings that were looked at, as the finding without its line
}

// fieldsOf builds a guard table from "lock: field field ..." lines.
func fieldsOf(groups map[string]string) map[string]string {
	m := map[string]string{}
	for lock, fields := range groups {
		for _, f := range strings.Fields(fields) {
			m[f] = lock
		}
	}
	return m
}

// nodeFieldGuards names the guard of every field of the Node and of the managers that keep a server program.
var nodeFieldGuards = []fieldGuardSet{
	{
		typ: "Node",
		guard: fieldsOf(map[string]string{
			gIsLock: "toolMu toolUse specMu moeMu fpMu mu connMu fetchMu verifyMu kvMu kvOnce kvDropMu storeMu roomMu pauseMu helloMu beatMu endMu",
			// Set before the node connects and not changed after: who it is on disk, and its managers.
			gStart: "wsMeasured pickPort local dataDir workRoot args storageKick llama sd embed speech ext vllm rerank decide rpc",
			// A type with its own lock, or an atomic.
			gOwn:       "bench tune mail copies stats leaving sleep tools mcp pyLibs peer keepVRAM keepRAM netLock relocking rest games gpuStop gpus beatNo sigs kids",
			"beatMu":   "beatSent",
			"specMu":   "specHelp",
			"moeMu":    "moeHelp",
			"fpMu":     "cfg otherCfg",
			"connMu":   "conn link",
			"fetchMu":  "fetchStops",
			"kvDropMu": "kvGone kvGoneAll",
			gMu: "trialNote trialNoteRead execEnabled sandbox hbSeconds jobs wsLastUsed wsInUse wsClosing opsNow updating restarting " +
				"pause disk down online artifacts busyModels scopes crashes lastCrash metalFailed " +
				"storeBytes", // storeMu guards the store's folder, not this number
		}),
		allow: map[string]string{
			"node.go: runNode: uses n.cfg without n.fpMu":                 "before the node connects: nothing else runs yet",
			"node.go: runNode: uses n.otherCfg without n.fpMu":            "before the node connects: nothing else runs yet",
			"node_control.go: Node.loadPaused: uses n.pause without n.mu": "called once by runNode before anything else runs",
		},
	},
	{
		typ: "llamaMgr",
		guard: fieldsOf(map[string]string{
			gIsLock:   "mu wakeMu yieldMu yieldTurn",
			gStart:    "n pause",
			gOwn:      "rechecking last",
			"yieldMu": "yield",
			gMu: "newest srv port model opts asked ready readyAt hung busy served lastErr ended logTail gen oomAt noRoom epoch seq acted blind " +
				"key fwds idleAfter lastUsed cold kv locked loading checking testing poolProofs failed collapses collapsing reloadedAt nonsense again againErr portTries telling noPics",
		}),
	},
	{
		typ: "vllmMgr",
		guard: fieldsOf(map[string]string{
			gIsLock: "opMu stepMu mu wakeMu",
			gStart:  "n pause",
			gOwn:    "installing last",
			gMu:     "seq wants loadSeq cancelLoad cancelInst srv taking gen model port key ready busy lastErr tail opts cold lastUsed idleAfter note forgot runVer",
		}),
		notFollowed: map[string]string{
			"vllmMgr.chat": "its loop that wakes the model leaves with v.mu held through a break, which the scan does not follow",
		},
	},
	{
		typ: "rpcMgr",
		guard: fieldsOf(map[string]string{
			gIsLock: "mu opMu",
			gStart:  "n grant",
			gOwn:    "ops",
			gMu:     "srv target endpoint token gen tokStop",
		}),
	},
	{
		typ: "embedMgr",
		guard: fieldsOf(map[string]string{
			gIsLock: "callMu mu",
			gStart:  "n speech rerank decide",
			gMu:     "srv port model lastUsed watching loading started tail key",
		}),
	},
	{
		typ: "sdMgr",
		guard: fieldsOf(map[string]string{
			gIsLock: "mu runMu",
			gStart:  "n",
			gMu:     "srv port loaded tail taken crash ended started answered lastUsed busy gen testURL key keyFile",
		}),
	},
}

func TestNodeFieldsHaveAGuard(t *testing.T) {
	ns := readNodeSource(t)
	for _, set := range nodeFieldGuards {
		fields := ns.structs[set.typ]
		if len(fields) < 10 {
			t.Fatalf("read %d fields of %s; the test is not reading the package", len(fields), set.typ)
		}
		have := map[string]bool{}
		for _, f := range fields {
			have[f.name] = true
			if set.guard[f.name] == "" {
				t.Errorf("%s.%s has no line in nodeFieldGuards (nodeguard_test.go): say what guards it", set.typ, f.name)
			}
		}
		for f, g := range set.guard {
			if !have[f] {
				t.Errorf("nodeFieldGuards names %s.%s, which is not a field any more: take it out", set.typ, f)
			}
			if g != gOwn && g != gStart && g != gIsLock && set.guard[g] != gIsLock {
				t.Errorf("nodeFieldGuards says %s.%s is guarded by %q, which is not a lock of %s", set.typ, f, g, set.typ)
			}
		}
	}
}

func TestNodeFieldsAreUsedUnderTheirLock(t *testing.T) {
	s := newLockScan()
	s.load(t)
	for _, set := range nodeFieldGuards {
		used := map[string]bool{}
		for _, m := range fieldGuardScan(s, set.typ, set.guard, orEmpty(set.heldByCaller), map[string]string{}, orEmpty(set.notFollowed)) {
			key := m[:strings.LastIndex(m, " (line")]
			if set.allow[key] != "" {
				used[key] = true
				continue
			}
			t.Error(m)
		}
		for k := range set.allow {
			if !used[k] {
				t.Errorf("nodeFieldGuards allows %q for %s, which the scan no longer finds: take the line out", k, set.typ)
			}
		}
		for _, m := range []map[string]string{set.heldByCaller, set.notFollowed} {
			for k := range m {
				if s.funcs[k] == nil {
					t.Errorf("nodeFieldGuards names the function %q, which the package no longer has: take the line out", k)
				}
			}
		}
	}
}

func orEmpty(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

// TestFieldScanTakesAnyType holds that the scan of fieldguard_test.go works for a type other than the Controller,
// with locks of other names, and follows a call through a field (n.llama.peek()).
func TestFieldScanTakesAnyType(t *testing.T) {
	const types = `
type Node struct { mu sync.Mutex; connMu sync.Mutex; jobs map[string]int; conn *int; llama *llamaMgr }
type llamaMgr struct { mu sync.Mutex; cmd *int; n *Node }
func (l *llamaMgr) nameLocked() *int { return l.cmd }
`
	node := map[string]string{"mu": gIsLock, "connMu": gIsLock, "jobs": gMu, "conn": "connMu", "llama": gStart}
	llama := map[string]string{"mu": gIsLock, "cmd": gMu, "n": gStart}
	for _, x := range []struct {
		name, typ string
		guard     map[string]string
		src, want string
	}{
		{"a Node field with no lock", "Node", node, `func (n *Node) f() int { return n.jobs["a"] }`, "uses n.jobs without n.mu"},
		{"under another lock of the Node", "Node", node, `func (n *Node) f() *int { n.mu.Lock(); defer n.mu.Unlock(); return n.conn }`, "uses n.conn without n.connMu"},
		{"a manager's field after the unlock", "llamaMgr", llama, `func (l *llamaMgr) f() *int { l.mu.Lock(); l.mu.Unlock(); return l.cmd }`, "uses l.cmd without l.mu"},
		{"a manager's helper called with no lock", "llamaMgr", llama, `func (l *llamaMgr) f() *int { return l.nameLocked() }`, "calls nameLocked() without l.mu"},
		{"a manager reached from the Node", "llamaMgr", llama, `func (n *Node) f() { l := n.llama; l.mu.Lock(); l.mu.Unlock(); _ = l.cmd }`, "uses l.cmd without l.mu"},
		{"under its lock", "Node", node, `func (n *Node) f() int { n.mu.Lock(); defer n.mu.Unlock(); return n.jobs["a"] }`, ""},
		{"under the connection's lock", "Node", node, `func (n *Node) f() *int { n.connMu.Lock(); defer n.connMu.Unlock(); return n.conn }`, ""},
		{"a manager's field under its lock", "llamaMgr", llama, `func (l *llamaMgr) f() *int { l.mu.Lock(); defer l.mu.Unlock(); return l.nameLocked() }`, ""},
	} {
		s := newLockScan()
		if err := s.add("f.go", []byte("package main\n"+types+x.src)); err != nil {
			t.Fatal(err)
		}
		got := strings.Join(fieldGuardScan(s, x.typ, x.guard, map[string]string{}, map[string]string{}, map[string]string{}), "\n")
		if (x.want == "") != (got == "") || !strings.Contains(got, x.want) {
			t.Errorf("%s: the scan said %q, want %q", x.name, got, x.want)
		}
	}
}

// ---------- structures that keep a child program ----------

// nodeChildPrograms lists every structure the Node reaches that keeps a server program, with the function that starts it.
//
// The rules, from the faults that made them (docs/roadmap/node-timing-bugs.md):
//   - whatever starts a server program asks whether the node is leaving before the start, and again in the step that
//     makes the process known to its manager: stopServers sets the flag before it stops that manager, so a process is
//     either known in time to be stopped or not kept at all;
//   - exec.Cmd.Wait may be called once: a second call never returns;
//   - stopServers stops every one of them before this process is replaced or ends.
//
// child (node_child.go) keeps the first question and the one Wait for all of them, so what is checked here is that a
// program is only kept as a child, that keep is asked, and that stopServers forgets nobody.
var nodeChildPrograms = map[string]string{
	"llamaMgr": "llamaMgr.start",
	"vllmMgr":  "vllmMgr.runOnce",
	"embedMgr": "embedMgr.ensureOnce",
	"sdMgr":    "sdMgr.ensureOnce",
	"rpcMgr":   "rpcMgr.launchOnce",
	"gpuBench": "gpuBench.run",
}

// callsNamed returns the positions of the calls x.name(...) in a function, in source order.
func callsNamed(fd *ast.FuncDecl, name string) []token.Pos {
	var out []token.Pos
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == name {
				out = append(out, call.Pos())
			}
		}
		return true
	})
	return out
}

// cmdWaits counts the calls cmd.Wait() in a function: the wait for a child program.
func cmdWaits(fd *ast.FuncDecl) int {
	n := 0
	ast.Inspect(fd.Body, func(x ast.Node) bool {
		if call, ok := x.(*ast.CallExpr); ok && len(call.Args) == 0 {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Wait" {
				switch r := sel.X.(type) {
				case *ast.Ident: // cmd.Wait(), or c := l.cmd; c.Wait() where the copy keeps the name
					if r.Name == "cmd" {
						n++
					}
				case *ast.SelectorExpr: // l.cmd.Wait()
					if r.Sel.Name == "cmd" {
						n++
					}
				}
			}
		}
		return true
	})
	return n
}

// childProgramFaults checks the list against the source and returns what is wrong.
func childProgramFaults(ns *nodeSource, list map[string]string) []string {
	var bad []string
	owned := ns.owned()
	for typ := range owned {
		for _, f := range ns.structs[typ] {
			if f.typ == "*exec.Cmd" && typ != "child" {
				bad = append(bad, fmt.Sprintf("%s (%s) keeps a program in %s: keep it as a child (node_child.go), which asks whether the node is leaving, waits for it once and stops it", typ, ns.where[typ], f.name))
			}
			if f.typ == "*child" && list[typ] == "" {
				bad = append(bad, fmt.Sprintf("%s (%s) keeps a child program in %s and is not in nodeChildPrograms (nodeguard_test.go): add it there, and stop it in stopServers", typ, ns.where[typ], f.name))
			}
		}
	}
	for typ, name := range list {
		if !owned[typ] {
			bad = append(bad, fmt.Sprintf("nodeChildPrograms names %s, which the Node no longer reaches: take it out", typ))
			continue
		}
		start := ns.funcs[name]
		if start == nil {
			bad = append(bad, fmt.Sprintf("nodeChildPrograms: %s has no function %s", typ, name))
			continue
		}
		bad = append(bad, childUserFaults(name, start)...)
	}
	// Wait, in the files of child and the managers: once, in startChild.
	files := map[string]bool{ns.where["child"]: true}
	for typ := range list {
		files[ns.where[typ]] = true
	}
	for name, fd := range ns.funcs {
		file := ns.fset.Position(fd.Pos()).Filename
		want := 0
		if name == "Node.startChild" {
			want = 1
		}
		if got := cmdWaits(fd); files[file] && got != want {
			bad = append(bad, fmt.Sprintf("%s (%s) calls cmd.Wait() %d times, want %d: exec.Cmd.Wait may be called once for a process, "+
				"and a second call never returns. Wait for the child's exited channel instead", strings.TrimPrefix(name, "."), file, got, want))
		}
	}
	// startChild is called where the list says, and nowhere else.
	from := map[string]bool{}
	for _, name := range list {
		from[name] = true
	}
	for name, fd := range ns.funcs {
		if name != "Node.startChild" && makesChild(fd) {
			bad = append(bad, fmt.Sprintf("%s makes a child itself: only startChild does, or nobody asks whether the node is leaving and nobody waits for the program", strings.TrimPrefix(name, ".")))
		}
		if len(callsNamed(fd, "startChild")) > 0 && !from[name] {
			bad = append(bad, fmt.Sprintf("%s starts a child and is not in nodeChildPrograms: every program the node keeps has one place that starts it", strings.TrimPrefix(name, ".")))
		}
	}
	// stopServers stops every manager the Node holds.
	stop := ns.funcs["Node.stopServers"]
	if stop == nil {
		return append(bad, "Node.stopServers is gone: something must stop every child program before the node is replaced")
	}
	named := map[string]bool{}
	field := func(e ast.Expr) string { // "sd" for n.sd
		if sel, ok := e.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "n" {
				return sel.Sel.Name
			}
		}
		return ""
	}
	ast.Inspect(stop.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr: // n.sd.stop(...): a mention alone, as in "if n.sd != nil", does not count
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "stop" {
				named[field(sel.X)] = true
			}
		}
		return true
	})
	smallToo := len(callsNamed(stop, "stopSmallServers")) > 0
	if f := ns.funcs["Node.stopSmallServers"]; f == nil || len(callsNamed(f, "smallServers")) == 0 || len(callsNamed(f, "stop")) == 0 {
		smallToo = false
	}
	var small []string // the Node's fields that hold one of the small servers
	for _, f := range ns.structs["Node"] {
		typ := strings.TrimPrefix(f.typ, "*")
		if _, ok := list[typ]; !ok {
			continue
		}
		if typ == "embedMgr" {
			small = append(small, f.name)
		}
		if !named[f.name] && !(smallToo && typ == "embedMgr") {
			bad = append(bad, fmt.Sprintf("stopServers does not stop n.%s (%s): its program would outlive the node on an update, a restart or a removal", f.name, typ))
		}
	}
	// The small servers are named one by one in one place, and that names all of them.
	listed := false
	for file, f := range ns.files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			var lists [][]string // each []*embedMgr{...} of the function
			stopped := map[string]bool{}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.CompositeLit:
					if typeText(x.Type) == "[]*embedMgr" {
						var in []string
						for _, el := range x.Elts {
							if p := selPath(el); len(p) == 2 && p[0] == "n" {
								in = append(in, p[1])
							}
						}
						lists = append(lists, in)
					}
				case *ast.CallExpr:
					if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "stop" {
						if p := selPath(sel.X); len(p) == 2 && p[0] == "n" {
							stopped[p[1]] = true
						}
					}
				}
				return true
			})
			for _, in := range lists {
				if fd.Name.Name != "smallServers" {
					bad = append(bad, fmt.Sprintf("%s: %s lists the small model servers itself: use n.smallServers(), or a new one is forgotten here", file, fd.Name.Name))
					continue
				}
				listed = true
				if miss := missing(small, in); len(miss) > 0 {
					bad = append(bad, fmt.Sprintf("%s: %s lists the small model servers without n.%s", file, fd.Name.Name, strings.Join(miss, ", n.")))
				}
			}
			var one []string
			for _, f := range small {
				if stopped[f] {
					one = append(one, f)
				}
			}
			if miss := missing(small, one); len(one) > 0 && len(miss) > 0 {
				bad = append(bad, fmt.Sprintf("%s: %s stops some of the small model servers and not n.%s", file, fd.Name.Name, strings.Join(miss, ", n.")))
			}
		}
	}
	if len(small) > 0 && !listed {
		bad = append(bad, "Node.smallServers does not list the small model servers any more: this check reads its []*embedMgr{...}")
	}
	sort.Strings(bad)
	return bad
}

// makesChild says whether a function writes out a child{...}.
func makesChild(fd *ast.FuncDecl) bool {
	found := false
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.CompositeLit); ok && lit.Type != nil && typeText(lit.Type) == "child" {
			found = true
		}
		return true
	})
	return found
}

// childUserFaults checks a manager that keeps its program as a child: the program is started with startChild, in one
// place, and keep is asked before it is made known.
func childUserFaults(name string, start *ast.FuncDecl) []string {
	var bad []string
	if n := len(callsNamed(start, "Start")); n > 0 {
		bad = append(bad, fmt.Sprintf("%s calls Start beside startChild: a program started that way is asked nothing and waited for by nobody", name))
	}
	starts := callsNamed(start, "startChild")
	if len(starts) != 1 {
		return append(bad, fmt.Sprintf("%s: %d startChild calls, want the one that starts the program", name, len(starts)))
	}
	kept := false
	for _, p := range callsNamed(start, "keep") {
		kept = kept || p > starts[0]
	}
	if !kept {
		bad = append(bad, fmt.Sprintf("%s does not ask keep() after startChild, in the locked step that makes the program known: "+
			"a program started while stopServers ran outlives the node", name))
	}
	return bad
}

// missing is what of all is not in have.
func missing(all, have []string) []string {
	in := map[string]bool{}
	for _, h := range have {
		in[h] = true
	}
	var out []string
	for _, a := range all {
		if !in[a] {
			out = append(out, a)
		}
	}
	return out
}

func TestChildProgramsFollowTheRules(t *testing.T) {
	ns := readNodeSource(t)
	for _, m := range childProgramFaults(ns, nodeChildPrograms) {
		t.Error(m)
	}
	if n := len(nodeChildPrograms); n < 5 {
		t.Fatalf("nodeChildPrograms has %d managers; the node has at least five", n)
	}
}

func TestChildProgramCheckSeesMistakes(t *testing.T) {
	const types = `
type Node struct { embed *embedMgr; speech *embedMgr; sd *sdMgr }
type embedMgr struct { n *Node; srv *child }
type sdMgr struct { n *Node; srv *child }
type child struct { n *Node; cmd *exec.Cmd }
func (n *Node) startChild(cmd *exec.Cmd) (*child, error) {
	if err := cmd.Start(); err != nil { return nil, err }
	go func() { _ = cmd.Wait() }()
	return &child{}, nil
}
func (e *embedMgr) stop() {}
func (m *sdMgr) stop() {}
func (m *sdMgr) ensure() error {
	c, err := m.n.startChild(exec.Command("x"))
	if err != nil { return err }
	if err := c.keep(); err != nil { c.kill(); return err }
	m.srv = c
	return nil
}
`
	const ensure = `
func (e *embedMgr) ensure() error {
	c, err := e.n.startChild(exec.Command("x"))
	if err != nil { return err }
	if err := c.keep(); err != nil { c.kill(); return err }
	e.srv = c
	return nil
}
`
	const stopAll = `
func (n *Node) smallServers() []*embedMgr { return []*embedMgr{n.embed, n.speech} }
func (n *Node) stopSmallServers() { for _, e := range n.smallServers() { e.stop() } }
func (n *Node) stopServers() { n.stopSmallServers(); n.sd.stop() }
`
	const good = types + ensure + stopAll
	list := map[string]string{"embedMgr": "embedMgr.ensure", "sdMgr": "sdMgr.ensure"}
	for _, x := range []struct{ name, src, want string }{
		{"all in order", good, ""},
		{"a manager the Node does not reach", good + `type newMgr struct { cmd *exec.Cmd }
type holder struct { m *newMgr }
`, ""},
		{"a new manager the Node holds", strings.Replace(good, "sd *sdMgr }", "sd *sdMgr; fresh *freshMgr }\ntype freshMgr struct { srv *child }", 1),
			"freshMgr (f.go) keeps a child program in srv and is not in nodeChildPrograms"},
		{"a program that is not a child", strings.Replace(good, "sd *sdMgr }", "sd *sdMgr; fresh *freshMgr }\ntype freshMgr struct { cmd *exec.Cmd }", 1),
			"freshMgr (f.go) keeps a program in cmd"},
		{"keep is not asked", types + strings.Replace(ensure, "if err := c.keep(); err != nil { c.kill(); return err }", "", 1) + stopAll,
			"embedMgr.ensure does not ask keep() after startChild"},
		{"a child started elsewhere", good + `func (e *embedMgr) more() { c, _ := e.n.startChild(nil); e.srv = c }`,
			"embedMgr.more starts a child and is not in nodeChildPrograms"},
		{"a program started beside the child", types + strings.Replace(ensure, "e.srv = c", "e.srv = c; cmd := exec.Command(\"y\"); _ = cmd.Start()", 1) + stopAll,
			"embedMgr.ensure calls Start beside startChild"},
		{"a child made by hand", good + `func (e *embedMgr) more() { e.srv = &child{} }`, "embedMgr.more makes a child itself"},
		{"a second Wait", good + `func (e *embedMgr) again(cmd *exec.Cmd) { _ = cmd.Wait() }`, "embedMgr.again (f.go) calls cmd.Wait() 1 times, want 0"},
		{"a second Wait through the child", good + `func (e *embedMgr) again() { _ = e.srv.cmd.Wait() }`, "embedMgr.again (f.go) calls cmd.Wait() 1 times, want 0"},
		{"stopServers names one and does not stop it", strings.Replace(good, "n.sd.stop()", "if n.sd != nil { }", 1),
			"stopServers does not stop n.sd"},
		{"stopServers leaves one out", strings.Replace(good, "; n.sd.stop()", "", 1),
			"stopServers does not stop n.sd"},
		{"stopServers leaves the small ones out", strings.Replace(good, "n.stopSmallServers(); ", "", 1), "stopServers does not stop n.embed"},
		{"stopSmallServers stops nothing", strings.Replace(good, "{ e.stop() } }\nfunc", "{ _ = e } }\nfunc", 1), "stopServers does not stop n.speech"},
		{"the list of the small servers is short", strings.Replace(good, "{n.embed, n.speech}", "{n.embed}", 1),
			"smallServers lists the small model servers without n.speech"},
		{"a second list of the small servers", good + `func (n *Node) clean() { for _, e := range []*embedMgr{n.embed, n.speech} { e.stop() } }`,
			"clean lists the small model servers itself"},
		{"one small server stopped by name, another not", good + `func (n *Node) install() { n.embed.stop() }`,
			"install stops some of the small model servers and not n.speech"},
	} {
		got := strings.Join(childProgramFaults(nodeSourceOf(t, x.src), list), "\n")
		if (x.want == "") != (got == "") || !strings.Contains(got, x.want) {
			t.Errorf("%s: the check said %q, want %q", x.name, got, x.want)
		}
	}
}

// ---------- the reader of the connection ----------

// readerInOrder are the calls that give a request its place in line. The reader of the connection makes them
// itself, in the order the messages arrive: taken inside the goroutine that does the work, a cancel or a stop that
// arrives right behind its request can overtake it (a cancel that found no job to cancel, an unload that ran
// before the load it followed).
var readerInOrder = map[string]bool{"acceptJob": true, "begin": true, "beginLoad": true, "beginBoth": true, "opBegin": true}

// readerQuick lists what the reader of the connection may call itself, with the reason it is quick. Everything
// else runs beside the reader (go ...): while the reader is in a call, no cancel, no settings and no sign of
// life from the controller is read. A node busy in one message for longer than the link may be silent used to
// drop its own connection.
var readerQuick = map[string]string{
	"json.Unmarshal":    "decodes the message it just read",
	"explainErr":        "words for an error",
	"onOff":             "a word",
	"log.Printf":        "a log line",
	"len":               "built in",
	"strings.ToLower":   "a short text",
	"link.reading":      "notes the time",
	"link.handling":     "notes the time",
	"conn.Read":         "the read itself",
	"n.mailConfirmed":   "drops confirmed reports from a list",
	"n.sleepTouch":      "notes the time under the sleep state's lock",
	"n.sleepRefused":    "notes the time under the sleep state's lock",
	"n.acceptJob":       "makes the job known under n.mu; the job runs beside the reader",
	"nextTicket":        "counts up",
	"n.cancelJob":       "calls the job's cancel under n.mu",
	"n.applySettings":   "sets fields under n.mu; what takes long is started beside it",
	"n.closeCacheScope": "a rename under n.mu; the delete runs beside it",
	"n.kvDrop":          "notes the ids; the files are removed beside it",
	"n.cancelTune":      "calls a cancel",
	"n.clearGPUCheck":   "removes three small files and rewrites one",
	"n.opBegin":         "counts an operation under n.mu",
	"n.peerGrant":       "notes a token",
	"n.stopFetch":       "calls a cancel",
	"n.fetchAsked":      "notes the download; it runs beside the reader",
	"n.ext.attached":    "reads a field under the engine's lock",
	"n.vllm.active":     "reads fields under the manager's lock",
	"n.vllm.forget":     "sets two fields under the manager's lock",
	"n.beginBoth":       "takes a ticket under each manager's lock, one after the other",
	"n.llama.beginLoad": "takes a ticket under the manager's lock",
	"n.rpc.ops.add":     "puts the work in a queue that runs beside the reader",
	"n.setPin":          "writes node.json: two small files",
	"n.mcpMessage":      "hands each message to a goroutine or a queue (node_mcp.go)",
	// These two write to the controller. The send lock is held by another writer for as long as its write takes,
	// which the link's own time limit ends.
	"n.opStatus": "one short report; waits at most for the send lock",
	"n.send":     "one short report; waits at most for the send lock",
}

// readerFaults checks the loop of the connection's reader in fd: the switch over the message type.
func readerFaults(fd *ast.FuncDecl, quick map[string]string) (bad []string, seen map[string]bool) {
	seen = map[string]bool{}
	var sw *ast.SwitchStmt
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if s, ok := n.(*ast.SwitchStmt); ok && sw == nil && strings.Join(selPath(s.Tag), ".") == "env.Type" {
			sw = s
		}
		return sw == nil
	})
	if sw == nil {
		return []string{"the reader's switch over env.Type was not found: the test is not reading the reader"}, seen
	}
	var loop ast.Node = sw
	ast.Inspect(fd.Body, func(n ast.Node) bool { // the for loop around the switch: what the reader does for every message
		if f, ok := n.(*ast.ForStmt); ok && f.Pos() < sw.Pos() && f.End() >= sw.End() {
			loop = f
		}
		return true
	})
	report := func(m string) {
		for _, b := range bad {
			if b == m {
				return
			}
		}
		bad = append(bad, m)
	}
	var walk func(n ast.Node, beside bool)
	walk = func(n ast.Node, beside bool) {
		ast.Inspect(n, func(x ast.Node) bool {
			switch v := x.(type) {
			case *ast.FuncLit:
				if !beside {
					walk(v.Body, true)
					return false
				}
			case *ast.GoStmt:
				if !beside {
					// The arguments, and a call that makes the function to run (go n.acceptJob(jd)()), are the reader's.
					for _, a := range v.Call.Args {
						walk(a, false)
					}
					if inner, ok := v.Call.Fun.(*ast.CallExpr); ok {
						walk(inner, false)
					} else if lit, ok := v.Call.Fun.(*ast.FuncLit); ok {
						walk(lit.Body, true)
					}
					return false
				}
			case *ast.CallExpr:
				name := recvText(v.Fun)
				last := name[strings.LastIndex(name, ".")+1:]
				if beside {
					if readerInOrder[last] {
						report(fmt.Sprintf("%s() is called inside a goroutine or a callback: the reader takes a request's place in line itself, "+
							"before it reads the next message, or what arrives right behind the request can overtake it", name))
					}
					return true
				}
				if _, conv := v.Fun.(*ast.ArrayType); conv || name == "?" {
					return true
				}
				seen[name] = true
				if quick[name] == "" {
					report(fmt.Sprintf("the reader calls %s() itself: run it beside the reader (go ...), or add it to readerQuick (nodeguard_test.go) "+
						"with the reason it cannot take long. While the reader is in a call nothing the controller sends is read", name))
				}
			}
			return true
		})
	}
	walk(loop, false)
	sort.Strings(bad)
	return bad, seen
}

func TestConnectionReaderStaysQuickAndInOrder(t *testing.T) {
	ns := readNodeSource(t)
	fd := ns.funcs["Node.sessionInner"]
	if fd == nil {
		t.Fatal("Node.sessionInner is gone: point this test at the function that reads the controller's messages")
	}
	bad, seen := readerFaults(fd, readerQuick)
	for _, m := range bad {
		t.Error(m)
	}
	if len(seen) < 20 {
		t.Fatalf("the reader was seen to call %d things; the test is not reading it", len(seen))
	}
	for name := range readerQuick {
		if !seen[name] {
			t.Errorf("readerQuick names %s, which the reader no longer calls: take the line out", name)
		}
	}
}

func TestReaderCheckSeesMistakes(t *testing.T) {
	quick := map[string]string{"json.Unmarshal": "x", "n.acceptJob": "x", "n.cancelJob": "x", "n.llama.beginLoad": "x", "conn.Read": "x"}
	const head = `func (n *Node) sessionInner() {
	for {
		conn.Read()
		switch env.Type {
`
	for _, x := range []struct{ name, src, want string }{
		{"a job made known by the reader", `case "job.dispatch": go n.acceptJob(jd)()`, ""},
		{"a ticket taken by the reader", `case "model.load": want := n.llama.beginLoad(name); go func() { n.loadAsked(ml, want) }()`, ""},
		{"slow work beside the reader", `case "ws.close": go n.closeWorkspace(id)`, ""},
		{"a job made known in its own goroutine", `case "job.dispatch": go func() { n.acceptJob(jd)() }()`, "n.acceptJob() is called inside a goroutine"},
		{"a ticket taken in the goroutine", `case "model.load": go func() { n.loadAsked(ml, n.llama.beginLoad(name)) }()`, "n.llama.beginLoad() is called inside a goroutine"},
		{"a ticket taken in a queued callback", `case "rpc.start": n.cancelJob(func() { n.llama.beginLoad(name) })`, "n.llama.beginLoad() is called inside a goroutine"},
		{"slow work in the reader", `case "ws.close": n.closeWorkspace(id)`, "the reader calls n.closeWorkspace() itself"},
		{"slow work in a condition", `case "x": if json.Unmarshal(b, &v) == nil && n.hashModel(v) { go n.y() }`, "the reader calls n.hashModel() itself"},
		{"slow work as the argument of a go call", `case "x": go n.y(n.hashModel(v))`, "the reader calls n.hashModel() itself"},
	} {
		ns := nodeSourceOf(t, head+x.src+"\n\t\t}\n\t}\n}\n")
		bad, _ := readerFaults(ns.funcs["Node.sessionInner"], quick)
		got := strings.Join(bad, "\n")
		if (x.want == "") != (got == "") || !strings.Contains(got, x.want) {
			t.Errorf("%s: the check said %q, want %q", x.name, got, x.want)
		}
	}
}
