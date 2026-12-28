package main

// A check that nothing is saved to disk with the controller's main lock held, built on the scan of blockcheck_test.go.
//
// A save ends with a flush, which takes as long as the disk needs: half a minute was measured on a machine with a busy
// disk. With c.mu held, every page and every node waits that long. So state is handed to asyncFiles (asyncwrite.go).
// The same goes for a lock that is taken while c.mu is held: whoever saves with that one held makes the holder of c.mu
// wait for it.

import (
	"go/ast"
	"sort"
	"strings"
	"testing"
)

// saveCalls are the functions that write a file and return once it is on disk.
var saveCalls = map[string]bool{
	"keepFile": true, "writeFileAtomic": true, "writeFileAtomicBackup": true, "writeFileAtomicTwice": true, "refreshCopy": true,
	"renameSynced": true, "syncFile": true, "syncTree": true, "syncDir": true, "flushFile": true, "removeForGood": true, "probeSave": true,
	"store.WriteFileAtomic": true, "store.WriteFileKept": true, "store.RenameSynced": true, "store.Flush": true,
}

// saveWaits wait for a save that asyncFiles does.
var saveWaits = map[string]bool{"asyncFiles.settle": true, "asyncFiles.flush": true, "saveResult.wait": true}

// saveAllow lists findings that were looked at, as "file.go: Func: holds L", with the reason.
var saveAllow = map[string]string{
	"users.go: Controller.loadUsers: holds Controller.mu": "at the start, before anybody is served",
}

func (w *waitScan) nodeSave(vt map[string]string, n ast.Node) string {
	x, ok := n.(*ast.CallExpr)
	if !ok {
		return ""
	}
	switch f := x.Fun.(type) {
	case *ast.Ident:
		if saveCalls[f.Name] {
			return "saves a file"
		}
	case *ast.SelectorExpr:
		if id, ok := f.X.(*ast.Ident); ok && saveCalls[id.Name+"."+f.Sel.Name] {
			return "saves a file"
		}
	}
	c := w.s.callee(vt, x)
	if c == nil || c.recv+"."+c.name == "asyncFiles.start" { // hands over; only tests have it write on the spot
		return ""
	}
	if saveWaits[c.recv+"."+c.name] {
		return "waits for a save"
	}
	if why := w.waits[c]; why != "" {
		sel := x.Fun.(*ast.SelectorExpr)
		return "calls " + recvText(sel.X) + "." + c.name + "(), which " + strings.TrimPrefix(why, "calls ")
	}
	return ""
}

// saveScan returns what saves with c.mu, or a lock that c.mu waits for, held.
func saveScan(s *lockScan, allow map[string]string) (found []string, used map[string]bool) {
	(&waitScan{s: s, waits: map[*lockFunc]string{}, saves: true}).checkFor(func(string) bool { return false }, nil) // fills s.edges
	under := map[string]bool{"Controller.mu": true}
	for more := true; more; {
		more = false
		for e := range s.edges {
			if under[e[0]] && !under[e[1]] {
				under[e[1]], more = true, true
			}
		}
	}
	w := &waitScan{s: s, waits: map[*lockFunc]string{}, saves: true}
	used = map[string]bool{}
	for _, f := range w.checkFor(func(h string) bool { return under[h] }, nil) {
		key, _, _ := strings.Cut(f, " and ")
		if used[key] = true; allow[key] == "" {
			found = append(found, f)
		}
	}
	sort.Strings(found)
	return found, used
}

func TestNoSavingUnderMainLock(t *testing.T) {
	s := newLockScan()
	s.load(t)
	found, used := saveScan(s, saveAllow)
	for _, f := range found {
		t.Errorf("%s\n    Hand the contents to c.files.write and wait for them after the lock is given back (asyncwrite.go), or add it to saveAllow in saveguard_test.go with the reason.", f)
	}
	for k := range saveAllow {
		if !used[k] {
			t.Errorf("saveAllow has an entry that matches nothing any more: take it off the list\n    %s", k)
		}
	}
}

func TestNoSavingUnderMainLockSeesSaves(t *testing.T) {
	const types = `
type Controller struct { mu sync.Mutex; files asyncFiles; m *inner }
type inner struct { mu sync.Mutex }
type asyncFiles struct { mu sync.Mutex }
func (a *asyncFiles) settle(p string) {}
func (a *asyncFiles) start(p string) { keepFile(p) }
`
	for _, x := range []struct{ name, src, want string }{
		{"a save", `func (c *Controller) f() { c.mu.Lock(); writeFileAtomic("x", nil, 0); c.mu.Unlock() }`, "holds Controller.mu and saves a file"},
		{"a save in a helper", `func (c *Controller) f() { c.mu.Lock(); defer c.mu.Unlock(); c.g() }
func (c *Controller) g() { keepFile("x") }`, "calls c.g(), which saves a file"},
		{"waiting for one", `func (c *Controller) f() { c.mu.Lock(); c.files.settle("x"); c.mu.Unlock() }`, "waits for a save"},
		{"a save with a lock held that is taken under the main one", `func (c *Controller) f(m *inner) { c.mu.Lock(); m.mu.Lock(); m.mu.Unlock(); c.mu.Unlock() }
func (m *inner) g() { m.mu.Lock(); keepFile("x"); m.mu.Unlock() }`, "holds inner.mu and saves a file"},
		{"a save with another lock held", `func (m *inner) g() { m.mu.Lock(); keepFile("x"); m.mu.Unlock() }`, ""},
		{"handing it over", `func (c *Controller) f() { c.mu.Lock(); c.files.start("x"); c.mu.Unlock() }`, ""},
		{"after the lock", `func (c *Controller) f() { c.mu.Lock(); c.mu.Unlock(); keepFile("x") }`, ""},
	} {
		s := newLockScan()
		if err := s.add("f.go", []byte("package main\n"+types+x.src)); err != nil {
			t.Fatal(err)
		}
		found, _ := saveScan(s, nil)
		if got := strings.Join(found, "\n"); (x.want == "") != (got == "") || !strings.Contains(got, x.want) {
			t.Errorf("%s: found %q, want %q", x.name, got, x.want)
		}
	}
}
