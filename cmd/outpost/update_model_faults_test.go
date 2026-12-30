package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Faults from the whole-repo read of 2026-12-29 (docs/roadmap/update-and-model-faults.md).

// Somebody else's update of nodes can be at a point where no node needs an update any more: the last one is back and
// being checked. Update everything must not restart the controller then, which would end that check without a word.
func TestUpdateEverythingLeavesARunningRolloutAlone(t *testing.T) {
	c := holdRig(t) // the nodes are current: only the controller would update
	restarts := make(chan bool, 5)
	c.restartHook = func(*Release) error { restarts <- true; return nil }
	c.rollout = &rolloutState{State: "checking", Started: time.Now()}
	w := httptest.NewRecorder()
	c.handleUpdateEverything(w, httptest.NewRequest("POST", "/", nil))
	if w.Code != 409 || !strings.Contains(w.Body.String(), "nodes are being updated") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if c.everything != nil {
		waitEverything(t, c)
	}
	// The same when it began while Update everything waited for transfers.
	c.everything = &everythingState{State: "nodes", Started: time.Now()}
	c.mu.Lock()
	c.rollout = nil
	c.models["dl"] = &ModelRec{Name: "dl", Status: "downloading"}
	c.mu.Unlock()
	go c.runEverything(nil, nil, true)
	waitHold(t, c, "waiting")
	c.mu.Lock()
	c.rollout = &rolloutState{State: "canary", Started: time.Now()}
	c.models["dl"].Status = "ready"
	c.mu.Unlock()
	if e := waitEverything(t, c); e.State != "failed" || !strings.Contains(e.Text, "nodes are being updated") {
		t.Errorf("%s: %s", e.State, e.Text)
	}
	if h := holdState(c); h.State != "failed" || h.Ended == nil {
		t.Errorf("the restart is still held: %+v", h)
	}
	if len(restarts) != 0 {
		t.Errorf("%d restarts", len(restarts))
	}
}

// endFirstRollout lets the nodes of the running rollout come back, waits for its end and puts next in its place, as a
// person does who presses Update on other nodes right then.
func endFirstRollout(t *testing.T, c *Controller, next *rolloutState) {
	t.Helper()
	c.mu.Lock()
	for _, n := range c.nodes {
		n.Hello.AgentVersion = "9.9.9"
	}
	c.mu.Unlock()
	waitUntil(t, "the first rollout to end", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.rollout == nil || c.rollout.Ended == nil {
			return false
		}
		c.rollout = next
		return true
	})
}

func TestUpdateEverythingFollowsItsOwnRollout(t *testing.T) {
	c, restarts := everythingRig(t)
	everythingPoll = 500 * time.Millisecond // restored by everythingRig: the first one ends between two looks
	for _, n := range c.nodes {
		n.Hello.OS, n.Hello.Arch = "linux", "arm64"
	}
	c.releases = map[string]*Release{"linux-arm64": {Platform: "linux-arm64", Version: "9.9.9"}}
	if thisPlatform() == "linux-arm64" {
		t.Skip("the nodes must have another system than the controller")
	}
	if _, _, _, err := c.startEverything(); err != nil {
		t.Fatal(err)
	}
	endFirstRollout(t, c, &rolloutState{State: "rolling", Text: "somebody else's", Started: time.Now()})
	if e := waitEverything(t, c); e.State != "done" || *restarts != 0 {
		t.Errorf("%+v, %d restarts", e, *restarts)
	}
}

// Automatic install judges the controller's build by the rollout it started, not by one that came after.
func TestAutoInstallJudgesItsOwnRollout(t *testing.T) {
	c, restarts := everythingRig(t)
	nodeUpdateWait = 10 * time.Second // restored by everythingRig
	c.releases[thisPlatform()].SHA256 = "tested"
	done := make(chan bool)
	go func() { c.autoInstall(); close(done) }()
	waitUntil(t, "the rollout to start", func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.rollout != nil && len(c.rollout.Canaries) > 0 })
	now := time.Now()
	endFirstRollout(t, c, &rolloutState{State: "done", Started: now, Ended: &now, tested: map[string]string{thisPlatform(): "another build"}})
	c.mu.Lock()
	for _, u := range updatesView(c) {
		u.State = "restarting"
	}
	c.mu.Unlock()
	select {
	case <-done:
	case <-time.After(testPatience):
		t.Fatal("automatic install did not return")
	}
	if *restarts != 1 {
		t.Errorf("%d restarts: it went by a rollout that was not its own", *restarts)
	}
}

// Root writes the menu bar item's files into a home folder that belongs to somebody: a link there must not lead it out.
func TestTrayAgentStaysInTheHomeFolder(t *testing.T) {
	skipNoSymlinks(t)
	uid, gid := os.Getuid(), os.Getgid()
	if uid == 0 {
		uid, gid = 12345, 12345
	} else {
		t.Log("not root: that no owner changes outside is not checked")
	}
	agent, logs := trayAgentPath(""), trayLogDir("")

	home := t.TempDir()
	if err := writeTrayAgent(home, "/data", uid, gid); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(home, agent)); err != nil || !strings.Contains(string(b), filepath.Join(home, logs, "tray.log")) {
		t.Errorf("%v: %s", err, b)
	}
	if st, err := os.Stat(filepath.Join(home, logs)); err != nil || !st.IsDir() {
		t.Error(err)
	}

	// The files themselves are links.
	home, outside := t.TempDir(), t.TempDir()
	victim := filepath.Join(outside, "victim")
	os.WriteFile(victim, []byte("keep"), 0o644)
	os.MkdirAll(filepath.Join(home, filepath.Dir(agent)), 0o755)
	os.MkdirAll(filepath.Join(home, filepath.Dir(logs)), 0o755)
	os.Symlink(victim, filepath.Join(home, agent))
	os.Symlink(outside, filepath.Join(home, logs))
	before, beforeDir := ownerOf(t, victim), ownerOf(t, outside)
	if err := writeTrayAgent(home, "/data", uid, gid); err != nil {
		t.Error(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" || ownerOf(t, victim) != before {
		t.Errorf("wrote through the link: %q, owner %s", b, ownerOf(t, victim))
	}
	if ownerOf(t, outside) != beforeDir {
		t.Error("gave away a folder outside the home folder")
	}
	if st, err := os.Lstat(filepath.Join(home, agent)); err != nil || !st.Mode().IsRegular() {
		t.Errorf("the item's own file was not written: %v %v", st, err)
	}

	// A folder on the way is one.
	home, outside = t.TempDir(), t.TempDir()
	os.Symlink(outside, filepath.Join(home, "Library"))
	if err := writeTrayAgent(home, "/data", uid, gid); err == nil {
		t.Error("no error")
	}
	if es, _ := os.ReadDir(outside); len(es) != 0 {
		t.Errorf("made %v outside", es)
	}
}

// The program is put into a folder that on a Mac with Homebrew belongs to a person.
func TestPlaceProgramDoesNotWriteThroughALink(t *testing.T) {
	skipNoSymlinks(t)
	dir, outside := t.TempDir(), t.TempDir()
	self, victim, dst := filepath.Join(outside, "self"), filepath.Join(outside, "victim"), filepath.Join(dir, "outpost")
	os.WriteFile(self, []byte("program"), 0o600)
	os.WriteFile(victim, []byte("keep"), 0o644)
	os.Symlink(victim, dst+".new")
	os.WriteFile(dst, []byte("old"), 0o755)
	if err := placeProgram(self, dst); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Errorf("wrote through the link: %q", b)
	}
	st, err := os.Lstat(dst)
	if b, _ := os.ReadFile(dst); err != nil || string(b) != "program" || st.Mode() != 0o755 {
		t.Errorf("%v %v: %q", err, st, b)
	}
	if es, _ := os.ReadDir(dir); len(es) != 2 {
		t.Errorf("left behind: %v", es)
	}
	os.Remove(self)
	if err := placeProgram(self, dst); err == nil {
		t.Error("no error for a program that is not there")
	}
	if es, _ := os.ReadDir(dir); len(es) != 2 {
		t.Errorf("left behind after a failure: %v", es)
	}
}

// Room on a node is never made with the model that goes back on it, nor with one of the load that is under way.
func TestRoomIsNotMadeWithTheNodesOwnModels(t *testing.T) {
	c, _ := loadFixture(t)
	n := c.nodes["a"]
	n.Hello.Models = nil
	for _, name := range []string{"task", "task-draft", "own", "own-draft", "old"} {
		c.models[name] = &ModelRec{Name: name, Files: []ModelFile{{Path: "x", Bytes: 10}}, Storage: "controller", Status: "ready"}
		n.Hello.Models = append(n.Hello.Models, ModelInfo{Name: name, Bytes: 10})
	}
	n.LoadPrefs = &ModelLoad{Name: "task", Draft: "task-draft", Loan: &TaskLoan{Prev: &ModelLoad{Name: "own", Draft: "own-draft"}}}
	if r := c.reclaimFor("a", "next"); !slices.Equal(r.Names, []string{"old"}) {
		t.Errorf("may be removed: %v", r.Names)
	}
	n.LoadPrefs = &ModelLoad{Name: "task"} // a person's load: nothing goes back
	if r := c.reclaimFor("a", "next"); len(r.Names) != 4 {
		t.Errorf("without a loan: %v", r.Names)
	}
}

// After a restart of the controller nothing here says that a node is being set up but the node itself.
func TestUndoWaitsForALoadFromBeforeTheRestart(t *testing.T) {
	c := lineupCtl(t, "n")
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nodes["n"].LoadPrefs = &ModelLoad{Name: model7b}
	ev := &PlaceEvent{Node: "n", Action: "load", Model: model7b}
	if err := c.undoRefusedLocked(ev); err != nil {
		t.Fatal(err)
	}
	c.liveLocked("n").loading = model7b
	if err := c.undoRefusedLocked(ev); err != errNodeSettingUp {
		t.Errorf("while the node loads: %v", err)
	}
}

// Turning pooling off takes the pools apart. A copy to a pool's main node has nothing to do with them.
func TestPoolingOffLeavesACopyRunning(t *testing.T) {
	c := gapPool(t)
	got := recordPoolNode(t, c, "a")
	cancelled := false
	p := newPipeline(func() { cancelled = true })
	p.release = true
	c.pipelines["a"] = p
	c.disablePooling()
	if cancelled || c.pipelines["a"] != p {
		t.Error("the copy was cancelled")
	}
	waitFor(t, func() bool { return slices.Contains(got(), "model.unload") && slices.Contains(got(), "rpc.stop") })
	if len(c.nodes["a"].Pool) != 0 {
		t.Error("the pool is still there")
	}
}

// Two Add requests for one found model, or an Add and a download of that name: the second does not take the record's place.
func TestFoundModelIsAddedOnce(t *testing.T) {
	c := chatController(t)
	root := c.modelsStoreDir()
	os.MkdirAll(filepath.Join(root, "handmade"), 0o755)
	os.WriteFile(filepath.Join(root, "handmade", "h.gguf"), ggufBytes(400, 'h'), 0o644)
	os.WriteFile(filepath.Join(root, "Loose-Q8.gguf"), ggufBytes(300, 'l'), 0o644)
	found := map[string]foundModel{}
	for _, f := range c.foundModels() {
		found[f.Name] = f
	}
	f, loose := found["handmade"], found["loose-q8"]
	if msg := c.adoptOnController(&f); msg != "" {
		t.Fatal(msg)
	}
	c.mu.Lock()
	first := c.models["handmade"]
	theirs := &ModelRec{Name: "loose-q8", Status: "downloading"}
	c.models["loose-q8"] = theirs
	c.mu.Unlock()
	if msg := c.adoptOnController(&f); !strings.Contains(msg, "already in the library") {
		t.Errorf("a second time: %q", msg)
	}
	if msg := c.adoptOnController(&loose); !strings.Contains(msg, "already in the library") {
		t.Errorf("a name that is taken: %q", msg)
	}
	c.mu.Lock()
	if c.models["handmade"] != first || c.models["loose-q8"] != theirs {
		t.Error("the record was replaced")
	}
	delete(c.models, "loose-q8")
	c.models["LOOSE-q8"] = theirs
	c.mu.Unlock()
	if msg := c.adoptOnController(&loose); !strings.Contains(msg, "differ only in capitals") {
		t.Errorf("a name that differs in capitals: %q", msg)
	}
	if _, err := os.Stat(filepath.Join(root, "Loose-Q8.gguf")); err != nil {
		t.Errorf("the file was not moved back: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "loose-q8")); err == nil {
		t.Error("the folder stayed")
	}
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.models["handmade"].Status == "ready" })
}

// A model that is removed and added again: what the new download has put into its folder is not deleted with the old files.
func TestRemovedShareDownloadLeavesANewOne(t *testing.T) {
	c, root, _ := shareController(t)
	dir := filepath.Join(root, "dl")
	fill := func(with string) {
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, shareDownloadMark), nil, 0o644)
		os.WriteFile(filepath.Join(dir, "dl.gguf.part"), []byte(with), 0o644)
	}
	m := &ModelRec{Name: "dl", Storage: "controller", Share: "s1", ShareDir: "dl", HFFiles: []string{"dl.gguf"}}
	remove := func(during func()) {
		t.Helper()
		ended := make(chan bool)
		shareDropHook = func() { during(); close(ended) }
		c.removeShareDownload(m, nil)
		<-ended
	}
	t.Cleanup(func() { shareDropHook = nil })
	leftovers := func() (n int) {
		es, _ := os.ReadDir(root)
		for _, e := range es {
			if strings.Contains(e.Name(), modelTrashMark) {
				n++
			}
		}
		return n
	}

	fill("old")
	remove(func() {
		c.mu.Lock()
		c.models["dl"] = &ModelRec{Name: "dl"}
		c.mu.Unlock()
		fill("new")
	})
	time.Sleep(300 * time.Millisecond)
	if b, err := os.ReadFile(filepath.Join(dir, "dl.gguf.part")); err != nil || string(b) != "new" {
		t.Errorf("the new download: %q %v", b, err)
	}
	waitFor(t, func() bool { return leftovers() == 0 })

	// What could not be deleted there is no find.
	left := filepath.Join(root, "x"+modelTrashMark+"ab")
	os.MkdirAll(left, 0o755)
	os.WriteFile(filepath.Join(left, "x.gguf"), ggufBytes(10, 'x'), 0o644)
	c.scanAllShares()
	for _, f := range c.foundModels() {
		if strings.Contains(f.Dir, modelTrashMark) {
			t.Errorf("offered as found: %+v", f)
		}
	}
	os.RemoveAll(left)

	// Added again before the new download made its folder: it goes on from the files that are there.
	c.mu.Lock()
	delete(c.models, "dl")
	c.mu.Unlock()
	remove(func() {
		c.mu.Lock()
		c.models["dl"] = &ModelRec{Name: "dl"}
		c.mu.Unlock()
	})
	waitFor(t, func() bool {
		b, _ := os.ReadFile(filepath.Join(dir, "dl.gguf.part"))
		return string(b) == "new" && leftovers() == 0
	})

	// Files that are not Outpost's stay, under the name they had.
	c.mu.Lock()
	delete(c.models, "dl")
	c.mu.Unlock()
	os.WriteFile(filepath.Join(dir, "notes.txt"), nil, 0o644)
	remove(func() {})
	waitFor(t, func() bool {
		_, err := os.Stat(filepath.Join(dir, "notes.txt"))
		es, _ := os.ReadDir(dir)
		return err == nil && len(es) == 1 && leftovers() == 0
	})
}
