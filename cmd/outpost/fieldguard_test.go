package main

// Which lock guards which field of the Controller, held by a test.
//
// TestLockOrder and TestNoWaitingUnderLock look at what happens while a lock is held. Nothing looked at the opposite
// mistake: a field that c.mu guards, read or changed with no lock held. Two of those stopped the controller before
// (the cluster state encoded after the unlock, the diagnostics zip), and both were found only because the race
// detector happened to run that path.
//
// controllerFieldGuard names the guard of every field. TestControllerFieldsHaveAGuard fails when a field is added
// without a line here, so a new field's guard is a decision and not a comment. TestGuardedFieldsAreUsedUnderTheirLock
// then walks the package with TestLockOrder's scan and fails when a field guarded by one of the Controller's locks is
// used in a place where the scan sees that lock not held.
//
// The scan reads source without types, so it sees only what the source says: a method on the Controller whose
// receiver is used directly (c.jobs, c.settings.X). It does not follow a pointer that was read under the lock and
// used after it, nor a call that is deferred, and it does not look inside callbacks, which may or may not run under
// their caller's lock; the bodies of `go func() {...}()` and time.AfterFunc are looked at, because those never do.
// A function that is only called with the lock held goes in fieldGuardHeldByCaller, one that only runs before the
// controller serves anyone in fieldGuardStartOnly.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"sort"
	"strings"
	"testing"
)

// The guards a field can have.
const (
	gMu     = "mu"      // c.mu
	gChat   = "chatMu"  // c.chatMu
	gKV     = "kvMu"    // c.kvMu
	gGroup  = "groupMu" // c.groupMu
	gShare  = "shareMu" // c.shareMu
	gAudit  = "auditMu" // c.auditMu
	gOwn    = "own"     // the field's type has its own lock, is atomic, or is made once behind a sync.Once
	gStart  = "start"   // set before the controller serves anyone and not changed after (or only by tests)
	gIsLock = "lock"    // the field is a lock, or a sync.Once
)

// controllerFieldGuard names the guard of every field of the Controller.
var controllerFieldGuard = map[string]string{
	// Locks.
	"mu": gIsLock, "auditMu": gIsLock, "setupMu": gIsLock, "settingsTurn": gIsLock, "shareMu": gIsLock, "textMu": gIsLock, "pauseMu": gIsLock, "chatMu": gIsLock, "filesMu": gIsLock,
	"kvMu": gIsLock, "groupMu": gIsLock, "spendOnce": gIsLock, "tryOnce": gIsLock, "cmpOnce": gIsLock,
	"localOnce": gIsLock, "mcpMuxOnce": gIsLock, "healthOnce": gIsLock, "eventsOnce": gIsLock, "cardOnce": gIsLock,
	"modelUseOnce": gIsLock,

	// Set before the controller serves anyone.
	"dataDir": gStart, "listen": gStart, "catShapesKick": gStart, "resumeWake": gStart, "safeMode": gStart, "stoppedAtStart": gStart,
	"setupAllow": gStart, "advertise": gStart, "advertiseAuto": gStart, "rtCache": gStart, "cad": gStart, "gens": gStart, "sealed": gStart, "localNode": gMu, "began": gMu,
	// Tests only.
	"nodeGone": gStart, "inferStub": gStart, "loadStub": gStart, "execStub": gStart, "restartHook": gStart,
	"admitHook": gStart, "pipelineStub": gStart,

	// A type with its own lock, an atomic, or a value made once behind a sync.Once.
	"vllmUp": gOwn, "conn": gOwn, "imports": gOwn, "mcp": gOwn, "sshs": gOwn, "apis": gOwn, "v1State": gOwn, "opWake": gOwn,
	"line": gOwn, "holds": gOwn, "embedTurns": gOwn, "nodeWake": gOwn, "loanKick": gOwn, "askKick": gOwn, "modelShares": gOwn, "hfNote": gOwn, "spend": gOwn, "cmp": gOwn,
	"tryo": gOwn, "local": gOwn, "captures": gOwn, "loginWake": gOwn, "ownBuildC": gOwn, "sentOnce": gOwn,
	"nt": gOwn, "msgr": gOwn, "links": gOwn, "move": gOwn, "recovered": gOwn, "lost": gOwn, "asks": gOwn, "check": gOwn, "storage": gOwn,
	"stash": gOwn, "serving": gOwn, "relUploads": gOwn, "clk": gOwn, "chatSw": gOwn, "place": gOwn,
	"recallIx": gOwn, "memRide": gOwn, "mcpMuxV": gOwn, "trig": gOwn, "health": gOwn,
	"nodeEv": gOwn, "card": gOwn, "stateHub": gOwn, "files": gOwn, "hb": gOwn, "modelUse": gOwn,

	// c.mu.
	"loanStart": gMu, "catShapes": gMu, "copies": gMu, "fingerprint": gMu, "cert": gMu, "caRenewTried": gMu, "repinAcks": gMu,
	"admin": gMu, "users": gMu, "nodes": gMu, "lives": gMu, "energy": gMu,
	"joinCodes": gMu, "sessions": gMu,
	"apiTokens": gMu, "loginFails": gMu, "loginBusy": gMu, "jobs": gMu, "jobOrder": gMu, "forgotten": gMu,
	"releases": gMu, "ghState": gMu, "ghRuns": gMu, "ghRunning": gMu, "ghAllQueued": gMu, "ghWantAll": gMu,
	"settings": gMu, "settingsSaved": gMu, "settingsRev": gMu, "models": gMu, "runtimes": gMu,
	"pipelines": gMu, "poolTry": gMu, "tasks": gMu, "lastBackup": gMu, "rollout": gMu, "holdNo": gMu, "everything": gMu,
	"restartHold": gMu, "modelServes": gMu, "releasing": gMu, "picFail": gMu, "projects": gMu, "apiLoads": gMu,
	"apiFails": gMu, "templates": gMu, "nodesDue": gMu,
	"claudeModelsTry": gMu,

	// Other locks of the Controller.
	"auditHeld": gAudit, "auditDropped": gAudit,
	"shares": gShare, "sharesViewSaved": gShare, "sharesUnsaved": gShare,
	"chats":  gChat,
	"kvRecs": gKV, "kvStale": gKV,
	"groups": gGroup,
}

// fieldGuardHeldByCaller lists functions that are called with a lock of the Controller held and do not say so
// with a name that ends in "Locked" (or whose "Locked" means another lock than c.mu): "Type.name" -> the lock.
// The scan walks each with that lock held until the function lets it go, and fails on a call to one from a place
// where the lock is not held.
var fieldGuardHeldByCaller = map[string]string{
	"settingsChange.modelsLocked":   gMu, // a group of changeSettings, which holds c.mu
	"settingsChange.planningLocked": gMu, // the same
	"settingsChange.updatesLocked":  gMu, // the same
	"Controller.usableNow":          gMu, // "c.mu must be held"
	"Controller.storageRoom":        gMu, // "c.mu must be held"
	"Controller.modelCurrent":       gMu, // "c.mu must be held"
	"Controller.loadOptionsFor":     gMu, // "c.mu must be held"
	"Controller.loadOptionsTarget":  gMu, // loadOptionsFor with a target speed
	"Controller.sweepOfflineNodes":  gMu, // "called from offlineSweeper with c.mu held"
	"Controller.notifyView":         gMu, // part of the settings view, built under c.mu
	"Controller.heartbeatView":      gMu, // called by notifyView
	"Controller.bearerAPIToken":     gMu, // returns an index into c.apiTokens, which only means something under c.mu
	"embeddingNamesLocked":          gMu,
	"tplName":                       gMu,
	"Controller.rankBestFit":        gMu, // "c.mu must be held"
	"Controller.planOnNodeFilter":   gMu, // "c.mu must be held"
	"Controller.bestAllRanked":      gMu, // "c.mu must be held"
	"Controller.chatRoomLocked":     gChat,
	"Controller.kvLoadLocked":       gKV,
	"Controller.kvSaveLocked":       gKV,
	"Controller.saveGroupsLocked":   gGroup,
	"Controller.saveSharesLocked":   gShare,
	"Controller.writeAuditLocked":   gAudit,
}

// fieldGuardStartOnly lists functions that run before the controller serves anyone (or in a command of their own
// that serves nobody), so they use guarded fields with no lock: "Type.name" -> why. The scan fails on a call to
// one from a function that is not on this list.
var fieldGuardStartOnly = map[string]string{
	"main":                          "the program's entry: it picks the command to run",
	"runController":                 "sets the controller up before it listens",
	"runResetPassword":              "the reset-password command: no server runs in this process",
	"Controller.loadNodes":          "start-up",
	"Controller.loadAPITokens":      "start-up",
	"Controller.loadModels":         "start-up",
	"Controller.loadRuntimes":       "start-up",
	"Controller.loadSettings":       "start-up",
	"Controller.loadReleases":       "start-up",
	"Controller.loadProjects":       "start-up",
	"Controller.loadSessions":       "start-up",
	"Controller.loadTasks":          "start-up",
	"Controller.loadTaskShares":     "start-up",
	"Controller.noteMoves":          "start-up",
	"Controller.pruneAddNodeCopies": "called by loadReleases",
}

// fieldGuardNotFollowed lists functions whose locking the scan cannot follow, so it does not look at them:
// "Type.name" -> why. Each was read by hand when its line was added.
var fieldGuardNotFollowed = map[string]string{
	"Controller.loadWithPrefs":      "its waiting loop leaves with c.mu held through a break, which the scan does not follow",
	"Controller.handleInviteAccept": "its helper find() returns with c.mu held when it finds the account",
}

// fieldGuardAllow lists single findings that were looked at and are not faults, as the finding without its line.
var fieldGuardAllow = map[string]string{}

// controllerFields reads the field names of the Controller from controller.go.
func controllerFields(t *testing.T) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "controller.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok || ts.Name.Name != "Controller" {
			return true
		}
		if st, ok := ts.Type.(*ast.StructType); ok {
			for _, fl := range st.Fields.List {
				for _, nm := range fl.Names {
					out = append(out, nm.Name)
				}
			}
		}
		return false
	})
	return out
}

func TestControllerFieldsHaveAGuard(t *testing.T) {
	fields := controllerFields(t)
	if len(fields) < 100 {
		t.Fatalf("read %d fields of the Controller; the test is not reading controller.go", len(fields))
	}
	have := map[string]bool{}
	for _, f := range fields {
		have[f] = true
		if controllerFieldGuard[f] == "" {
			t.Errorf("Controller.%s has no line in controllerFieldGuard (fieldguard_test.go): say what guards it. "+
				"A new feature's state is best one field of a type with its own lock (%q)", f, gOwn)
		}
	}
	for f := range controllerFieldGuard {
		if !have[f] {
			t.Errorf("controllerFieldGuard names %q, which is not a field of the Controller any more: take the line out", f)
		}
	}
}

// fieldGuardScan walks the package and returns every use of a lock-guarded Controller field where the scan sees
// its lock not held, as "file: Func: uses c.field without c.lock (line n)".
func fieldGuardScan(s *lockScan, typ string, guard, heldByCaller, startOnly, notFollowed map[string]string) []string {
	short := strings.ToLower(typ[:1]) // how the messages name a value of the type: c.mu, n.mu
	funcs := s.sorted()
	for _, lf := range funcs {
		s.directTakes(lf)
	}
	s.spread()
	// needMu is the Controller's "...Locked" methods that use a c.mu field themselves. "Locked" names a dozen
	// different locks in this package (a store's, a chat's), so the name alone does not say that c.mu is meant.
	needMu := map[*lockFunc]bool{}
	isHelper := func(lf *lockFunc) bool {
		return lf.recv == typ && strings.HasSuffix(lf.name, "Locked") && heldByCaller[typ+"."+lf.name] == "" &&
			lockedGuard[typ+"."+lf.name] == "" && len(lf.decl.Recv.List[0].Names) == 1
	}
	for changed := true; changed; { // until nothing changes: a helper that needs c.mu only through another helper needs it too
		changed = false
		for _, lf := range funcs {
			if !isHelper(lf) || needMu[lf] {
				continue
			}
			recv := lf.decl.Recv.List[0].Names[0].Name
			vt := varTypes(lf.decl)
			ast.Inspect(lf.decl.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.FuncLit:
					return false
				case *ast.SelectorExpr:
					if id, ok := x.X.(*ast.Ident); ok && id.Name == recv && guard[x.Sel.Name] == gMu {
						needMu[lf] = true
					}
				case *ast.CallExpr:
					if c := s.callee(vt, x); c != nil && needMu[c] {
						needMu[lf] = true
					}
				}
				return !needMu[lf]
			})
			changed = changed || needMu[lf]
		}
	}
	// What the walk has seen each caller-held function do with its lock: let it go, or (for a "Locked" method
	// that means another lock than c.mu) take c.mu itself.
	type callerHeld struct{ released, tookMu bool }
	state := map[*lockFunc]*callerHeld{}
	// calleeOf also finds a plain function of the package, such as tplName(c, id).
	calleeOf := func(vt map[string]string, call *ast.CallExpr) *lockFunc {
		if id, ok := call.Fun.(*ast.Ident); ok {
			return s.funcs["."+id.Name]
		}
		return s.callee(vt, call)
	}
	lits := map[*lockFunc][]litRange{}
	var out []string
	seen := map[string]bool{}
	s.everyStmt = func(lf *lockFunc, vt map[string]string, held heldSet, st ast.Stmt) {
		name := strings.TrimPrefix(lf.recv+"."+lf.name, ".")
		if startOnly[name] != "" || notFollowed[name] != "" {
			return
		}
		lr, ok := lits[lf]
		if !ok {
			lr = litRanges(lf.decl)
			lits[lf] = lr
		}
		if g := heldByCaller[name]; g != "" {
			// The walk starts every "...Locked" method with c.mu held. Here the lock the list names is held instead,
			// from the first statement until the function lets it go, and never inside a literal of its own.
			cs := state[lf]
			if cs == nil {
				cs = &callerHeld{}
				state[lf] = cs
			}
			if es, ok := st.(*ast.ExprStmt); ok {
				if call, ok := es.X.(*ast.CallExpr); ok {
					if root, field, op, ok := lockCall(call); ok && vt[root] == typ {
						if field == g {
							cs.released = op == "Unlock"
						}
						if field == "mu" && op == "Lock" {
							cs.tookMu = true
						}
					}
				}
			}
			held = held.clone()
			if g != gMu && !cs.tookMu {
				delete(held, typ+".mu")
			}
			if !cs.released && innermost(lr, st.Pos()) == nil {
				held[typ+"."+g] = true
			}
		}
		if gs, ok := st.(*ast.GoStmt); ok { // go c.dropLocked(): the call runs later, with nothing held
			if c := calleeOf(vt, gs.Call); c != nil {
				cn := c.recv + "." + c.name
				if g := heldByCaller[cn]; g != "" || needMu[c] {
					if g == "" {
						g = gMu
					}
					key := fmt.Sprintf("%s: %s: calls %s() without %s.%s", lf.file, name, c.name, short, g)
					if !seen[key] {
						seen[key] = true
						out = append(out, fmt.Sprintf("%s (line %d)", key, s.fset.Position(gs.Pos()).Line))
					}
				}
			}
		}
		for _, e := range ownExprs(st) {
			ast.Inspect(e, func(n ast.Node) bool {
				if _, lit := n.(*ast.FuncLit); lit {
					return false // walked as statements of its own
				}
				if call, ok := n.(*ast.CallExpr); ok {
					if c := calleeOf(vt, call); c != nil {
						cn := strings.TrimPrefix(c.recv+"."+c.name, ".")
						why := ""
						if startOnly[cn] != "" {
							why = "calls " + c.name + "(), which is only for the start"
						} else if g := heldByCaller[cn]; g != "" && !held[typ+"."+g] {
							why = "calls " + c.name + "() without " + short + "." + g
						} else if g == "" && needMu[c] && !held[typ+".mu"] {
							why = "calls " + c.name + "() without " + short + ".mu"
						}
						if in := innermost(lr, call.Pos()); why != "" && (in == nil || in.alone) {
							key := fmt.Sprintf("%s: %s: %s", lf.file, name, why)
							if !seen[key] {
								seen[key] = true
								out = append(out, fmt.Sprintf("%s (line %d)", key, s.fset.Position(call.Pos()).Line))
							}
						}
					}
				}
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				id, ok := sel.X.(*ast.Ident)
				if !ok || vt[id.Name] != typ {
					return true
				}
				g := guard[sel.Sel.Name]
				if g == "" || g == gOwn || g == gStart || g == gIsLock {
					return true
				}
				if held[typ+"."+g] {
					return true
				}
				if in := innermost(lr, sel.Pos()); in != nil && !in.alone {
					return true // a callback: it may run under its caller's lock, which this scan cannot tell
				}
				key := fmt.Sprintf("%s: %s: uses %s.%s without %s.%s", lf.file, name, id.Name, sel.Sel.Name, short, g)
				if !seen[key] {
					seen[key] = true
					out = append(out, fmt.Sprintf("%s (line %d)", key, s.fset.Position(sel.Pos()).Line))
				}
				return true
			})
		}
	}
	s.walkAll()
	sort.Strings(out)
	return out
}

// litRange is one function literal: where it is, and whether it surely runs with nothing held (the body of a go
// statement or of time.AfterFunc).
type litRange struct {
	from, to int
	alone    bool
}

func litRanges(fd *ast.FuncDecl) []litRange {
	var out []litRange
	alone := map[*ast.FuncLit]bool{}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.GoStmt:
			if fl, ok := x.Call.Fun.(*ast.FuncLit); ok {
				alone[fl] = true
			}
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "AfterFunc" && len(x.Args) == 2 {
				if fl, ok := x.Args[1].(*ast.FuncLit); ok {
					alone[fl] = true
				}
			}
		case *ast.FuncLit:
			out = append(out, litRange{int(x.Pos()), int(x.End()), alone[x]})
		}
		return true
	})
	return out
}

// innermost is the smallest literal around pos, nil when pos is in the function's own body.
func innermost(lr []litRange, pos token.Pos) *litRange {
	var best *litRange
	for i := range lr {
		r := &lr[i]
		if int(pos) >= r.from && int(pos) < r.to && (best == nil || r.to-r.from < best.to-best.from) {
			best = r
		}
	}
	return best
}

// ownExprs is the expressions a statement evaluates itself, without the statements nested in it (the walk
// reaches those one by one).
func ownExprs(st ast.Stmt) []ast.Node {
	var out []ast.Node
	add := func(es ...ast.Expr) {
		for _, e := range es {
			if e != nil {
				out = append(out, e)
			}
		}
	}
	switch x := st.(type) {
	case *ast.IfStmt:
		add(x.Cond)
	case *ast.ForStmt:
		add(x.Cond)
		if x.Post != nil {
			out = append(out, x.Post)
		}
	case *ast.RangeStmt:
		add(x.X)
	case *ast.SwitchStmt:
		add(x.Tag)
		for _, c := range x.Body.List {
			if cc, ok := c.(*ast.CaseClause); ok {
				add(cc.List...)
			}
		}
	case *ast.TypeSwitchStmt:
		out = append(out, x.Assign)
	case *ast.SelectStmt:
		for _, c := range x.Body.List {
			if cc, ok := c.(*ast.CommClause); ok && cc.Comm != nil {
				out = append(out, cc.Comm)
			}
		}
	case *ast.DeferStmt:
		if _, lit := x.Call.Fun.(*ast.FuncLit); !lit {
			add(x.Call.Args...) // the arguments are evaluated now, the call later
		}
	case *ast.GoStmt:
		add(x.Call.Args...)
		if _, lit := x.Call.Fun.(*ast.FuncLit); !lit {
			add(x.Call.Fun)
		}
	case *ast.AssignStmt, *ast.ExprStmt, *ast.ReturnStmt, *ast.IncDecStmt, *ast.SendStmt, *ast.DeclStmt:
		out = append(out, st)
	}
	return out
}

func TestGuardedFieldsAreUsedUnderTheirLock(t *testing.T) {
	s := newLockScan()
	s.load(t)
	found := fieldGuardScan(s, "Controller", controllerFieldGuard, fieldGuardHeldByCaller, fieldGuardStartOnly, fieldGuardNotFollowed)
	used := map[string]bool{}
	for _, m := range found {
		key := m[:strings.LastIndex(m, " (line")]
		if fieldGuardAllow[key] != "" {
			used[key] = true
			continue
		}
		t.Error(m)
	}
	for k := range fieldGuardAllow {
		if !used[k] {
			t.Errorf("fieldGuardAllow has %q, which the scan no longer finds: take the line out", k)
		}
	}
	for _, m := range []map[string]string{fieldGuardHeldByCaller, fieldGuardStartOnly, fieldGuardNotFollowed} {
		for k := range m {
			if !strings.Contains(k, ".") {
				k = "." + k
			}
			if s.funcs[k] == nil {
				t.Errorf("fieldguard_test.go names the function %q, which the package no longer has: take the line out", k)
			}
		}
	}
}

// TestGuardedFieldScanSeesMistakes holds what the scan must see, and what it must leave alone.
func TestGuardedFieldScanSeesMistakes(t *testing.T) {
	const types = `
type Controller struct { mu sync.Mutex; chatMu sync.Mutex; jobs map[string]int; chats map[string]int; settings Settings; dataDir string; line fairLine }
type Settings struct { Name string }
type fairLine struct{}
func (c *Controller) dropLocked(id string) { delete(c.jobs, id) }
func (c *Controller) peek(id string) int { return c.jobs[id] }
func (c *Controller) load() { c.jobs = map[string]int{} }
func (c *Controller) dropTwoLocked(id string) { c.dropLocked(id) }
func nameOf(c *Controller, id string) int { return c.jobs[id] }
`
	guard := map[string]string{"mu": gIsLock, "chatMu": gIsLock, "jobs": gMu, "settings": gMu, "chats": gChat, "dataDir": gStart, "line": gOwn}
	held := map[string]string{"Controller.peek": gMu, "nameOf": gMu}
	start := map[string]string{"Controller.load": "start-up"}
	for _, x := range []struct{ name, src, want string }{
		{"a read with no lock", `func (c *Controller) f(id string) int { return c.jobs[id] }`, "uses c.jobs without c.mu"},
		{"a write with no lock", `func (c *Controller) f(id string) { c.jobs[id] = 1 }`, "uses c.jobs without c.mu"},
		{"a read after the unlock", `func (c *Controller) f() string { c.mu.Lock(); c.mu.Unlock(); return c.settings.Name }`, "uses c.settings without c.mu"},
		{"in a condition", `func (c *Controller) f() { if len(c.jobs) > 0 { return } }`, "uses c.jobs without c.mu"},
		{"in a range", `func (c *Controller) f() { for range c.jobs { } }`, "uses c.jobs without c.mu"},
		{"under the wrong lock", `func (c *Controller) f() { c.mu.Lock(); defer c.mu.Unlock(); for range c.chats { } }`, "uses c.chats without c.chatMu"},
		{"on a goroutine", `func (c *Controller) f() { c.mu.Lock(); defer c.mu.Unlock(); go func() { c.jobs["a"] = 1 }() }`, "uses c.jobs without c.mu"},
		{"in a timer", `func (c *Controller) f() { c.mu.Lock(); defer c.mu.Unlock(); time.AfterFunc(time.Second, func() { delete(c.jobs, "a") }) }`, "uses c.jobs without c.mu"},
		{"an argument of a go call", `func (c *Controller) f() { go fmt.Println(c.settings.Name) }`, "uses c.settings without c.mu"},
		{"a Locked helper called with no lock", `func (c *Controller) f() { c.dropLocked("a") }`, "calls dropLocked() without c.mu"},
		{"a caller-held helper called with no lock", `func (c *Controller) f() int { return c.peek("a") }`, "calls peek() without c.mu"},
		{"a start-only function called later", `func (c *Controller) f() { c.load() }`, "calls load(), which is only for the start"},
		{"a helper that needs the lock through another helper", `func (c *Controller) f() { c.dropTwoLocked("a") }`, "calls dropTwoLocked() without c.mu"},
		{"a plain function that is called with the lock held", `func (c *Controller) f() int { return nameOf(c, "a") }`, "calls nameOf() without c.mu"},
		{"a helper started on a goroutine", `func (c *Controller) f() { c.mu.Lock(); defer c.mu.Unlock(); go c.dropLocked("a") }`, "calls dropLocked() without c.mu"},
		{"a caller-held function after it lets the lock go", `func (c *Controller) peek2() { c.mu.Unlock(); c.jobs["a"] = 1; c.mu.Lock() }`, "uses c.jobs without c.mu"},
		{"a goroutine in a caller-held function", `func (c *Controller) peek2() { go func() { c.jobs["a"] = 1 }() }`, "uses c.jobs without c.mu"},
		{"a select left by a break", `func (c *Controller) f(a, b chan int) {
	c.mu.Lock()
	if a != nil {
		c.mu.Unlock()
		select {
		case <-a:
			break
		case <-b:
			return
		}
	}
	c.jobs["a"] = 1
}`, "uses c.jobs without c.mu"},
		{"in a select case", `func (c *Controller) f(ch chan int) { select { case ch <- c.jobs["a"]: default: } }`, "uses c.jobs without c.mu"},
		{"under the lock", `func (c *Controller) f(id string) int { c.mu.Lock(); defer c.mu.Unlock(); c.dropLocked(id); return c.jobs[id] + c.peek(id) }`, ""},
		{"between lock and unlock", `func (c *Controller) f() string { c.mu.Lock(); n := c.settings.Name; c.mu.Unlock(); return n }`, ""},
		{"in a Locked helper", `func (c *Controller) fLocked() int { return len(c.jobs) }`, ""},
		{"a field with its own lock, and one set at the start", `func (c *Controller) f() (string, fairLine) { return c.dataDir, c.line }`, ""},
		{"a callback, which may run under the caller's lock", `func (c *Controller) f() { c.mu.Lock(); defer c.mu.Unlock(); sort.Slice(nil, func(i, j int) bool { return c.jobs["a"] < 1 }) }`, ""},
		{"a select whose cases all leave", `func (c *Controller) f(ctx context.Context, done chan int) int {
	for {
		c.mu.Lock()
		if done != nil {
			c.mu.Unlock()
			select {
			case <-done:
				continue
			case <-ctx.Done():
				return 0
			}
		}
		n := c.jobs["a"]
		c.mu.Unlock()
		return n
	}
}`, ""},
	} {
		s := newLockScan()
		if err := s.add("f.go", []byte("package main\n"+types+x.src)); err != nil {
			t.Fatal(err)
		}
		heldHere := maps.Clone(held)
		heldHere["Controller.peek2"] = gMu
		got := strings.Join(fieldGuardScan(s, "Controller", guard, heldHere, start, nil), "\n")
		if (x.want == "") != (got == "") || !strings.Contains(got, x.want) {
			t.Errorf("%s: the scan said %q, want %q", x.name, got, x.want)
		}
	}
}

// TestStopWorkOfReadsChatsUnderTheirLock replays the fault the scan found on its first run: stopWorkOf (a person
// taken off a shared project, an account switched off) went through the chat list under c.mu, while chats are made
// and deleted under c.chatMu. The race run fails on the old code, and a plain run can stop with "concurrent map
// iteration and map write".
func TestStopWorkOfReadsChatsUnderTheirLock(t *testing.T) {
	c := testController(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 2000; i++ {
			id := fmt.Sprintf("ch%d", i%7)
			c.chatMu.Lock()
			if c.chats == nil {
				c.chats = map[string]*Chat{}
			}
			if i%2 == 0 {
				c.chats[id] = &Chat{ID: id, Owner: "u1"}
			} else {
				delete(c.chats, id)
			}
			c.chatMu.Unlock()
		}
	}()
	for i := 0; i < 500; i++ {
		c.stopWorkOf("u1", "", "test")
	}
	<-done
}
