package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// In a container the copies in the data folder are never started or offered, whichever way the image went.
func TestInAContainerTheImageDecidesTheVersion(t *testing.T) {
	for _, pin := range []string{"", "0.0.1"} {
		dir := fakeCopies(t, "0.0.1", "99.0.0")
		if pin != "" {
			os.WriteFile(pinPath(dir), []byte(pin), 0o600)
			os.Remove(filepath.Join(dir, agentBinaryName("99.0.0")))
		}
		if _, ok := selectTarget(dir); !ok || previousVersion(dir) != "0.0.1" {
			t.Fatal("outside a container the copies count")
		}
		t.Setenv("OUTPOST_CONTAINER", "1")
		if got, ok := selectTarget(dir); ok || previousVersion(dir) != "" {
			t.Errorf("pin %q: would start %s", pin, got.version)
		}
		t.Setenv("OUTPOST_CONTAINER", "")
	}
}

func TestContainerControllerOffersNoUpdateOfItself(t *testing.T) {
	c := updateController(t)
	c.releases[thisPlatform()] = &Release{Platform: thisPlatform(), Version: "99.0.0"}
	view := func() (update, image any) {
		c.mu.Lock()
		defer c.mu.Unlock()
		st := c.stateViewLocked(nil, stateDisk{})
		return st["controller_update_to"], st["controller_image_to"]
	}
	if u, i := view(); u != "99.0.0" || i != "" {
		t.Fatalf("outside a container: update %v image %v", u, i)
	}
	t.Setenv("OUTPOST_CONTAINER", "1")
	if u, i := view(); u != "" || i != "99.0.0" {
		t.Errorf("in a container: update %v image %v", u, i)
	}
	c.releases[thisPlatform()].Version = "99.0.0-dev.3" // branch builds have no image
	if _, i := view(); i != "" {
		t.Errorf("a branch build is offered as an image: %v", i)
	}
	for name, h := range map[string]http.HandlerFunc{"update": c.handleUpdateController, "rollback": c.handleRollbackController} {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest("POST", "/", nil))
		if w.Code != 409 || !strings.Contains(w.Body.String(), "pull another image") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if _, _, _, err := c.startEverything(); err == nil {
		t.Error("Update everything started with nothing it can update")
	}
}

func TestContainerNodeIsLeftOutOfUpdates(t *testing.T) {
	c := updateController(t)
	n := c.nodes["n"]
	c.liveLocked("n").conn = &nodeConn{}
	n.Hello = &Hello{OS: "linux", Arch: "amd64", AgentVersion: "1.0.0"}
	c.releases["linux-amd64"] = &Release{Platform: "linux-amd64", Version: "99.0.0"}
	if c.updateCandidateLocked(n) == nil {
		t.Fatal("an ordinary node can update")
	}
	n.Hello.Container = true
	if c.updateCandidateLocked(n) != nil || c.newerReleaseLocked(n) == nil {
		t.Error("a node in a container is a candidate, or its newer image is not known")
	}
	if err := c.startNodeUpdate("n"); err == nil || !strings.Contains(err.Error(), "pull another image") {
		t.Errorf("update: %v", err)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	r.SetPathValue("id", "n")
	c.handleRollbackNode(w, r)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "pull another image") {
		t.Errorf("rollback: %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	c.handleUpdateSelected(w, httptest.NewRequest("POST", "/", strings.NewReader(`{"ids":["n"]}`)))
	if w.Code != 409 || !strings.Contains(w.Body.String(), "pull another image") {
		t.Errorf("update selected: %d %s", w.Code, w.Body)
	}
	// A pool with a node in a container does not wait for a version that node cannot get.
	c.nodes["n"].Pool = nil
	run := &rolloutRun{version: map[string]string{"linux-amd64": "99.0.0"}}
	if !c.poolCurrentLocked(run, "n") {
		t.Error("the pool counts as never up to date")
	}
}

func TestNewImageKeepsACopyOfTheState(t *testing.T) {
	c := updateController(t)
	os.WriteFile(filepath.Join(c.dataDir, "settings.json"), []byte(`{"kept":"yes"}`), 0o600)
	copyOf := filepath.Join(c.agentDir(), "state-before-"+Version, "settings.json")
	writeMark(t, c.dataDir, stateSchema, "0.9.0")
	c.noteNewImage()
	if fileExists(copyOf) {
		t.Fatal("a copy outside a container: the update makes it there")
	}
	t.Setenv("OUTPOST_CONTAINER", "1")
	writeMark(t, c.dataDir, stateSchema, "99.0.0") // an older image: nothing to keep
	c.noteNewImage()
	if fileExists(copyOf) {
		t.Fatal("a copy when going back")
	}
	writeMark(t, c.dataDir, stateSchema, "0.9.0")
	c.noteNewImage()
	if b, err := os.ReadFile(copyOf); err != nil || !strings.Contains(string(b), "kept") {
		t.Errorf("no copy of the settings: %v", err)
	}
	writeMark(t, c.dataDir, stateSchema+1, "99.0.0")
	if err := checkStateSchema(c.dataDir, c.agentDir()); err == nil || !strings.Contains(err.Error(), "run the image of Outpost 99.0.0 or newer again") {
		t.Errorf("newer data: %v", err)
	}
}

func TestContainerNeedsItsAddress(t *testing.T) {
	if err := needAdvertise(""); err != nil {
		t.Errorf("outside a container: %v", err)
	}
	t.Setenv("OUTPOST_CONTAINER", "1")
	if err := needAdvertise(""); err == nil || !strings.Contains(err.Error(), "--advertise") {
		t.Errorf("in a container: %v", err)
	}
	if err := needAdvertise("https://192.0.2.10:8443"); err != nil {
		t.Error(err)
	}
}

// Another container on the same data is not another machine; a container after an ordinary install is.
func TestReplacedContainerIsNotAnotherMachine(t *testing.T) {
	c := moveController(t)
	c.noteMoves()
	start := func() []string {
		next := moveController(t)
		next.dataDir = c.dataDir
		next.noteMoves()
		return next.moveNotes()
	}
	t.Setenv("OUTPOST_CONTAINER", "1")
	if n := start(); len(n) == 0 {
		t.Error("moving into a container says nothing about the install left behind")
	}
	b, _ := os.ReadFile(c.wherePath())
	if !strings.Contains(string(b), containerHost) {
		t.Errorf("where.json: %s", b)
	}
	os.WriteFile(c.wherePath(), []byte(`{"host":"a container","os":"`+runtime.GOOS+`","arch":"`+runtime.GOARCH+`","advertise":"https://192.0.2.10:8443","starts":["a"]}`), 0o600)
	if n := start(); len(n) != 0 {
		t.Errorf("a replaced container: %v", n)
	}
}

func TestSameJoinCodeAgain(t *testing.T) {
	code := encodeJoinToken("https://192.0.2.10:8443", "ab", "secret")
	was := &NodeConfig{NodeID: "nd_1", JoinCode: joinCodeHash(code)}
	if !joinedWith(was, code) || !joinedWith(was, " "+code+"\n") {
		t.Error("the code this node joined with is not known")
	}
	other := encodeJoinToken("https://192.0.2.10:8443", "ab", "another")
	if joinedWith(was, other) || joinedWith(nil, code) || joinedWith(&NodeConfig{NodeID: "nd_1"}, code) {
		t.Error("a code this node did not join with is taken for one")
	}
}

// Automatic install and the restart it leads to leave a controller in a container alone, before anything is stopped.
func TestAutoInstallLeavesAContainerAlone(t *testing.T) {
	c := holdRig(t)
	restarts := 0
	c.restartHook = func(*Release) error { restarts++; return nil }
	t.Setenv("OUTPOST_CONTAINER", "1")
	c.autoInstall()
	if err := c.restartIntoRelease(c.releases[thisPlatform()], "test"); err == nil || restarts != 0 {
		t.Fatalf("in a container: %d restarts, %v", restarts, err)
	}
	t.Setenv("OUTPOST_CONTAINER", "")
	c.autoInstall()
	if restarts != 1 {
		t.Fatalf("outside a container: %d restarts", restarts)
	}
}
