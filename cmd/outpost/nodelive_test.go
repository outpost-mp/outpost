package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// restartsAsked counts the nodes a restart was asked of and has not come back yet.
func restartsAsked(c *Controller) int {
	n := 0
	for _, lv := range c.lives {
		if !lv.restarts.IsZero() {
			n++
		}
	}
	return n
}

// clearPoolStale forgets every "a pooled node or helper came back" mark, as the pool keeper does when it starts.
func clearPoolStale(c *Controller) {
	for _, lv := range c.lives {
		lv.poolStale = time.Time{}
	}
}

// clearOps forgets every node's last reported operation, as `c.nodeOps = map...{}` did. It takes no lock, like
// the assignment it replaces.
func clearOps(c *Controller) {
	for _, lv := range c.lives {
		lv.op = nil
	}
}

// setOps makes ops the only reported operations.
func setOps(c *Controller, ops map[string]*nodeOpView) {
	clearOps(c)
	for id, op := range ops {
		c.liveLocked(id).op = op
	}
}

// clearUpdates forgets every node's update status.
func clearUpdates(c *Controller) {
	for _, lv := range c.lives {
		lv.update = nil
	}
}

// updatesView is every node's update status by node id.
func updatesView(c *Controller) map[string]*UpdateStatus {
	out := map[string]*UpdateStatus{}
	for id, lv := range c.lives {
		if lv.update != nil {
			out[id] = lv.update
		}
	}
	return out
}

// histCount is how many nodes have charts.
func histCount(c *Controller) int {
	n := 0
	for _, lv := range c.lives {
		if lv.hist != nil {
			n++
		}
	}
	return n
}

// clearLastSeen forgets when every node was last heard from, as `c.lastSeen = map...{}` did.
func clearLastSeen(c *Controller) {
	for _, lv := range c.lives {
		lv.lastSeen = time.Time{}
	}
}

// setLastSeen makes seen the only last-heard times.
func setLastSeen(c *Controller, seen map[string]time.Time) {
	clearLastSeen(c)
	for id, at := range seen {
		c.liveLocked(id).lastSeen = at
	}
}

// clearReserved frees every node's slots, as `c.reserved = map...{}` did.
func clearReserved(c *Controller) {
	for _, lv := range c.lives {
		lv.reserved = 0
	}
}

// setReserved makes held the only slots taken.
func setReserved(c *Controller, held map[string]int) {
	clearReserved(c)
	for id, n := range held {
		c.liveLocked(id).reserved = n
	}
}

// reservedView is the slots taken by node id.
func reservedView(c *Controller) map[string]int {
	out := map[string]int{}
	for id, lv := range c.lives {
		if lv.reserved != 0 {
			out[id] = lv.reserved
		}
	}
	return out
}

// setPlacing makes loads the only automatic loads under way.
func setPlacing(c *Controller, loads map[string]*placing) {
	for _, lv := range c.lives {
		lv.placing = nil
	}
	for id, p := range loads {
		c.liveLocked(id).placing = p
	}
}

// placingCount is how many nodes have an automatic load under way.
func placingCount(c *Controller) int {
	n := 0
	for _, lv := range c.lives {
		if lv.placing != nil {
			n++
		}
	}
	return n
}

// setPeerCopies makes copies the only copies between nodes under way.
func setPeerCopies(c *Controller, copies map[string][]string) {
	for _, lv := range c.lives {
		lv.peerCopies = nil
	}
	for id, from := range copies {
		c.liveLocked(id).peerCopies = from
	}
}

// hbLives makes the records of nodes from their last heartbeats, for a Controller literal in a test.
func hbLives(hbs map[string]*Heartbeat) map[string]*nodeLive {
	out := map[string]*nodeLive{}
	for id, hb := range hbs {
		out[id] = &nodeLive{hb: hb}
	}
	return out
}

// setHB makes hbs the only heartbeats, as `c.lastHB = map...{...}` did.
func setHB(c *Controller, hbs map[string]*Heartbeat) {
	for _, lv := range c.lives {
		lv.hb = nil
	}
	for id, hb := range hbs {
		c.liveLocked(id).hb = hb
	}
}

// clearRestartsAndUpdates forgets every asked restart and every update status, and nothing else.
func clearRestartsAndUpdates(c *Controller) {
	for _, lv := range c.lives {
		lv.restarts, lv.update = time.Time{}, nil
	}
}

// withConns adds connections to the records of a Controller literal in a test (lives may be nil).
func withConns(lives map[string]*nodeLive, conns map[string]*nodeConn) map[string]*nodeLive {
	if lives == nil {
		lives = map[string]*nodeLive{}
	}
	for id, nc := range conns {
		if lives[id] == nil {
			lives[id] = &nodeLive{}
		}
		lives[id].conn = nc
	}
	return lives
}

// setConns makes conns the only connections, as `c.conns = map...{...}` did.
func setConns(c *Controller, conns map[string]*nodeConn) {
	for _, lv := range c.lives {
		lv.conn = nil
	}
	for id, nc := range conns {
		c.liveLocked(id).conn = nc
	}
}

// clearCooldowns ends every node's rest after a failed job, as tests do between cases.
func clearCooldowns(c *Controller) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, lv := range c.lives {
		lv.cooldown = time.Time{}
	}
}

// peekLiveLocked hands out an empty record for a node that has none, and nothing keeps it. So the only thing to
// write through it is "clear this fact"; anything else would be lost without a word.
func TestNothingIsSetThroughPeek(t *testing.T) {
	set := regexp.MustCompile(`peekLiveLocked\((?:[^()]|\([^()]*\))*\)\.\w+(?:\[[^\]]*\])? (=|\+=|-=) (.*)`)
	tuple := regexp.MustCompile(`^[^=]*peekLiveLocked\((?:[^()]|\([^()]*\))*\)\.\w+,[^=]* = |^(?:[^=()]|\([^()]*\))*,(?:[^=()]|\([^()]*\))*peekLiveLocked\((?:[^()]|\([^()]*\))*\)\.\w+(?:,[^=]*)? = `) // one of several names on the left of a =
	kept := regexp.MustCompile(`peekLiveLocked\((?:[^()]|\([^()]*\))*\)(\.setSkew\(|\.finals\(|\.\w+(?:\+\+|--)|\s*$)`)                                                                                 // set through a method, or kept in a variable to set later
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) < 400 {
		t.Fatalf("read %d files (%v); the test is not reading the package", len(files), err)
	}
	for _, f := range files {
		if f == "nodelive_test.go" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if m := set.FindStringSubmatch(line); m != nil && !strings.HasPrefix(m[2], "time.Time{}") && !(m[2] == "nil" || strings.HasPrefix(m[2], "nil ")) && !(m[1] == "=" && (m[2] == "0" || strings.HasPrefix(m[2], "0 "))) {
				t.Errorf("%s:%d sets a fact through peekLiveLocked, which may be an empty record nothing keeps: use liveLocked", f, i+1)
			}
			if tuple.MatchString(line) {
				t.Errorf("%s:%d sets a fact through peekLiveLocked among several at once: use liveLocked", f, i+1)
			}
			if kept.MatchString(line) && !strings.HasPrefix(strings.TrimSpace(line), "//") {
				t.Errorf("%s:%d keeps or sets the record from peekLiveLocked: read one fact from it in place, or use liveLocked", f, i+1)
			}
		}
	}
}

func TestLiveRecords(t *testing.T) {
	c := &Controller{}
	if !c.peekLiveLocked("n").cooldown.IsZero() || len(c.lives) != 0 {
		t.Fatalf("a look at a node made a record: %v", c.lives)
	}
	c.peekLiveLocked("n").cooldown = time.Time{} // clearing what is not there keeps nothing either
	if len(c.lives) != 0 {
		t.Fatalf("clearing a fact made a record: %v", c.lives)
	}
	until := time.Now().Add(time.Minute)
	c.liveLocked("n").cooldown = until
	c.liveLocked("n").setSkew(0)
	if got := c.peekLiveLocked("n").cooldown; !got.Equal(until) {
		t.Errorf("cooldown read back as %v", got)
	}
	if s, ok := c.peekLiveLocked("n").skew(); s != 0 || !ok {
		t.Errorf("a clock that is exactly right must still count as known: %v, %v", s, ok)
	}
	if _, ok := c.peekLiveLocked("other").skew(); ok {
		t.Error("a node that never reported has no known clock")
	}
}

// A nodehist.json in the shape the last stable version (1.5.16) writes is read into the nodes' records, and what
// is written back has the same shape, so an older data folder loads and a rollback reads what this version saved.
// The record a node's charts live in is not part of the file.
func TestNodeHistFileKeepsItsShape(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().Unix()
	point := func(cpu int) string {
		return fmt.Sprintf(`[{"t":%d,"cpu":%d,"ram":0,"gpu":-1,"vram":-1,"temp":-1,"tps":-1,"ft":-1,"pp":-1,"n":[1,1,0,0,0,0,0]}]`, now, cpu)
	}
	old := `{"daily":{"a":` + point(11) + `,"b":` + point(66) + `},"nodes":{"a":` + point(33) + `,"b":` + point(44) + `}}`
	if err := os.WriteFile(filepath.Join(dir, "nodehist.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &Controller{dataDir: dir, nodes: map[string]*NodeRec{"a": {ID: "a"}, "b": {ID: "b"}}}
	c.loadHist()
	c.mu.Lock()
	a, b := c.peekLiveLocked("a").hist, c.peekLiveLocked("b").hist
	c.mu.Unlock()
	if a == nil || b == nil || len(a.coarse) != 1 || a.coarse[0].CPU != 33 || len(a.daily) != 1 || a.daily[0].CPU != 11 ||
		len(b.coarse) != 1 || b.coarse[0].CPU != 44 || len(b.daily) != 1 || b.daily[0].CPU != 66 {
		t.Fatalf("loaded a %+v, b %+v", a, b)
	}
	c.saveHist()
	got, err := os.ReadFile(filepath.Join(dir, "nodehist.json"))
	if err != nil || string(got) != old {
		t.Fatalf("written back in another shape (%v):\n got %s\nwant %s", err, got, old)
	}
}

// What each of the Controller's maps with a string key is keyed by. A map keyed by node id is a fact about a node
// and belongs in nodeLive, where removing the node clears it; the ones still listed as "node" here are the node
// list itself and those not moved yet, and no new one may join them.
var controllerMapKeys = map[string]string{
	"nodes": "node", "lives": "node",
	"pipelines": "node", // a model setup under way: cancelled and waited for through its own helpers
	"repinAcks": "node", // belongs to one certificate swap, made and dropped with it (controller_tls.go)

	"catShapes": "catalog model", "tokens": "join code", "usedTok": "join code", "loginFails": "sign-in key", "loginBusy": "sign-in key",
	"jobs": "job", "forgotten": "deleted item", "releases": "platform", "waiters": "job", "models": "model", "runtimes": "llama.cpp variant",
	"jobBlobs": "job", "tasks": "task", "modelServes": "model", "releasing": "model", "projects": "project", "chats": "chat",
	"apiLoads": "model", "apiFails": "model", "kvRecs": "chat",
}

var controllerNodeMapsAllowed = []string{"nodes", "lives", "pipelines", "repinAcks"}

func TestNoNewMapByNodeOnTheController(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "controller.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok || ts.Name.Name != "Controller" {
			return true
		}
		for _, fld := range ts.Type.(*ast.StructType).Fields.List {
			m, ok := fld.Type.(*ast.MapType)
			if !ok {
				continue
			}
			if k, ok := m.Key.(*ast.Ident); !ok || k.Name != "string" {
				continue
			}
			for _, name := range fld.Names {
				seen[name.Name] = true
				switch key, listed := controllerMapKeys[name.Name]; {
				case !listed:
					t.Errorf("Controller.%s is a new map with a string key: if the key is a node id, make it a field of nodeLive (nodelive.go) instead; if not, say what the key is in controllerMapKeys", name.Name)
				case key == "node" && !slices.Contains(controllerNodeMapsAllowed, name.Name):
					t.Errorf("Controller.%s is keyed by node id: make it a field of nodeLive (nodelive.go), so that removing a node clears it", name.Name)
				}
			}
		}
		return false
	})
	if len(seen) < 10 {
		t.Fatalf("found %d maps on the Controller; the test is not reading the struct", len(seen))
	}
	for name := range controllerMapKeys {
		if !seen[name] {
			t.Errorf("controllerMapKeys lists %s, which is no longer a map with a string key on the Controller: remove the line", name)
		}
	}
}
