//go:build !windows

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Tests added after breaking updates and rollbacks on purpose (docs/roadmap/mutation-testing.md, fifth round): the whole
// way from a release to the program that is started, up to the moment this process would be replaced.

// starts records the programs that would have replaced this process.
type starts struct {
	mu   sync.Mutex
	list [][]string
}

// catchStarts makes execProgram behave as a real exec does, as far as a test can: the caller never goes on.
// Code that reaches it must run through s.run or in a goroutine of its own.
func catchStarts(t *testing.T) *starts {
	t.Helper()
	s := &starts{}
	t.Setenv(replacedRunningEnv, "") // a restart in place sets it for the process it starts
	old := execProgram
	execProgram = func(path string, argv, _ []string) error {
		s.mu.Lock()
		s.list = append(s.list, append([]string{path}, argv[1:]...))
		s.mu.Unlock()
		runtime.Goexit()
		return nil
	}
	t.Cleanup(func() {
		execProgram = old
		noChatCopies.Store(false) // a rollback sets it for the rest of the process, which would have been replaced
		noTreeTidy.Store(false)
	})
	return s
}

func (s *starts) all() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.list)
}

// run calls f and says whether it returned (true) or ended in a started program (false).
func (s *starts) run(t *testing.T, f func()) (returned bool) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
		returned = true
	}()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("neither returned nor started a program")
	}
	return returned
}

// program is a stand-in for the Outpost program of a version: it answers "version" as the real one does.
func program(version string) []byte {
	return []byte("#!/bin/sh\necho \"Outpost " + version + " (test)\"\n")
}

// updNode is a node that is connected and can fetch release programs.
type updNode struct {
	*Node
	mu       sync.Mutex
	statuses []UpdateStatus
}

func newUpdNode(t *testing.T, release []byte) *updNode {
	t.Helper()
	u := &updNode{Node: testNode(t)}
	os.MkdirAll(u.agentDir(), 0o755) // start-up makes it (ensureSelfCopy)
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/releases/"+thisPlatform(), func(w http.ResponseWriter, r *http.Request) { w.Write(release) })
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		for {
			_, b, err := ws.Read(context.Background())
			if err != nil {
				return
			}
			var env Envelope
			var st UpdateStatus
			if json.Unmarshal(b, &env) == nil && env.Type == "node.update_status" && json.Unmarshal(env.Body, &st) == nil {
				u.mu.Lock()
				u.statuses = append(u.statuses, st)
				u.mu.Unlock()
			}
		}
	})
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	conn, _, err := websocket.Dial(context.Background(), "wss"+strings.TrimPrefix(srv.URL, "https")+"/ws", &websocket.DialOptions{HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	u.conn = conn
	u.cfg.Controller, u.cfg.NodeKey, u.cfg.Fingerprint = srv.URL, "key", certFingerprint(srv.Certificate().Raw)
	u.args = []string{"node", "--data", "/d", "--join", "TOKEN"}
	return u
}

// told waits until the controller has been told this state and returns that message.
func (u *updNode) told(t *testing.T, state string) UpdateStatus {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		u.mu.Lock()
		i := slices.IndexFunc(u.statuses, func(s UpdateStatus) bool { return s.State == state })
		if i >= 0 {
			defer u.mu.Unlock()
			return u.statuses[i]
		}
		u.mu.Unlock()
	}
	t.Fatalf("the controller was never told %q: %+v", state, u.statuses)
	return UpdateStatus{}
}

func (u *updNode) isUpdating() bool {
	u.Node.mu.Lock()
	defer u.Node.mu.Unlock()
	return u.updating
}

func versionsIn(dir string) (out []string) {
	for _, c := range installedCopies(dir) {
		out = append(out, c.version)
	}
	return out
}

// strayFiles are the files of an unfinished update that are left in an agent folder.
func strayFiles(dir string) []string {
	left, _ := filepath.Glob(filepath.Join(dir, ".*"))
	return left
}

// A node takes an update: fetched, checked, installed, on trial, and started with its own arguments.
func TestNodeInstallsAnUpdateAndStartsIt(t *testing.T) {
	s := catchStarts(t)
	prog := program("99.1.0")
	u := newUpdNode(t, prog)
	pinTo(t, u.agentDir(), "0.1.0") // an earlier rollback, which a fresh update ends
	os.MkdirAll(heldDir(u.agentDir()), 0o755)
	if s.run(t, func() {
		u.applyUpdate(NodeUpdate{Version: "99.1.0", Platform: thisPlatform(), SHA256: sumHex(prog), Bytes: int64(len(prog))})
	}) {
		t.Fatalf("the update did not start the new version: %+v", u.statuses)
	}
	want := filepath.Join(u.agentDir(), agentBinaryName("99.1.0"))
	if got := s.all(); len(got) != 1 || !slices.Equal(got[0], []string{want, "node", "--data", "/d"}) {
		t.Errorf("started %q, want %s with the node's arguments and without its used join code", got, want)
	}
	for _, state := range []string{"downloading", "installing", "restarting"} {
		if st := u.told(t, state); st.Version != "99.1.0" || st.BytesTotal != int64(len(prog)) {
			t.Errorf("%s: %+v", state, st)
		}
	}
	if tr, ok := readTrial(u.agentDir()); !ok || tr.From != Version || tr.To != "99.1.0" {
		t.Errorf("the new version is not on trial: %+v", tr)
	}
	if readPin(u.agentDir()) != "" || fileExists(heldDir(u.agentDir())) {
		t.Error("the earlier rollback still counts, so the old version would start next time")
	}
	if left := strayFiles(u.agentDir()); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	if !u.isUpdating() {
		t.Error("jobs were let in while the node was restarting")
	}
}

// Whatever is wrong with an update, the node goes on with the version it has, says why, and takes the next one.
func TestNodeRefusesABadUpdate(t *testing.T) {
	good := program("99.1.0")
	for _, tc := range []struct {
		name    string
		prog    []byte
		sum     string
		version string
		why     string
	}{
		{"another program than announced", good, sumHex([]byte("x")), "99.1.0", ""},
		{"another version than announced", good, sumHex(good), "99.2.0", "self-check"},
		{"a program that does not run", []byte("#!/bin/sh\necho 'Outpost 99.1.0'\nexit 1\n"), "", "99.1.0", "self-check"},
	} {
		s := catchStarts(t)
		u := newUpdNode(t, tc.prog)
		if tc.sum == "" {
			tc.sum = sumHex(tc.prog)
		}
		if !s.run(t, func() {
			u.applyUpdate(NodeUpdate{Version: tc.version, Platform: thisPlatform(), SHA256: tc.sum, Bytes: int64(len(tc.prog))})
		}) {
			t.Errorf("%s: it was started: %v", tc.name, s.all())
		}
		if st := u.told(t, "failed"); st.Error == "" || !strings.Contains(st.Error, tc.why) {
			t.Errorf("%s: the reason is %q", tc.name, st.Error)
		}
		if u.isUpdating() {
			t.Errorf("%s: the node is stuck in 'updating' and takes no more jobs", tc.name)
		}
		if v := versionsIn(u.agentDir()); len(v) != 0 {
			t.Errorf("%s: installed %v", tc.name, v)
		}
		if _, ok := readTrial(u.agentDir()); ok {
			t.Errorf("%s: a trial was begun", tc.name)
		}
		if left := strayFiles(u.agentDir()); len(left) != 0 {
			t.Errorf("%s: left behind %v", tc.name, left)
		}
	}
}

// Rolling a node back: the older version is started and pinned, the newer one set aside.
func TestNodeRollsBackAndStartsTheOldVersion(t *testing.T) {
	s := catchStarts(t)
	u := newUpdNode(t, nil)
	for _, v := range []string{"0.1.0", Version} {
		os.WriteFile(filepath.Join(u.agentDir(), agentBinaryName(v)), program(v), 0o755)
	}
	if s.run(t, func() { u.applyRollback("0.1.0") }) {
		t.Fatalf("the rollback started nothing: %+v", u.statuses)
	}
	want := filepath.Join(u.agentDir(), agentBinaryName("0.1.0"))
	if got := s.all(); len(got) != 1 || !slices.Equal(got[0], []string{want, "node", "--data", "/d"}) {
		t.Errorf("started %q, want %s", got, want)
	}
	if st := u.told(t, "restarting"); st.Version != "0.1.0" {
		t.Errorf("told %+v", st)
	}
	if v := versionsIn(u.agentDir()); !slices.Equal(v, []string{"0.1.0"}) || readPin(u.agentDir()) != "0.1.0" {
		t.Errorf("versions %v, pin %q: the newer version would start again", v, readPin(u.agentDir()))
	}
	// A version that is not there: refused with the reason, and the node goes on working.
	u = newUpdNode(t, nil)
	if !s.run(t, func() { u.applyRollback("0.1.0") }) {
		t.Error("something was started for a version that is not kept")
	}
	if st := u.told(t, "failed"); !strings.Contains(st.Error, "not kept on this machine") || u.isUpdating() {
		t.Errorf("told %+v, stuck %v", st, u.isUpdating())
	}
	// While an update is being installed nothing else may start.
	u = newUpdNode(t, nil)
	u.updating = true
	os.WriteFile(filepath.Join(u.agentDir(), agentBinaryName("0.1.0")), program("0.1.0"), 0o755)
	if !s.run(t, func() { u.applyRollback("0.1.0"); u.restartSelf() }) || !u.isUpdating() || readPin(u.agentDir()) != "" {
		t.Error("a rollback or restart cut into a running update")
	}
	u.told(t, "failed")
}

// Restarting a node from the web UI: its jobs end, and the same program starts with the same arguments.
func TestNodeRestartsItself(t *testing.T) {
	s := catchStarts(t)
	u := newUpdNode(t, nil)
	ended := make(chan struct{})
	u.jobs["j"] = func() { close(ended) }
	if s.run(t, u.restartSelf) {
		t.Fatal("nothing was started")
	}
	self, _ := os.Executable()
	if got := s.all(); len(got) != 1 || !slices.Equal(got[0], []string{self, "node", "--data", "/d"}) {
		t.Errorf("started %q, want %s", got, self)
	}
	select {
	case <-ended:
	default:
		t.Error("the running job was not cancelled")
	}
}

// At start-up the newest copy takes over; where none does, this version keeps a copy of itself to come back to.
func TestStartSwitchesToTheRightCopy(t *testing.T) {
	s := catchStarts(t)
	dir := agentFolder(t, "0.1.0", "99.1.0")
	if s.run(t, func() { launchNewest(dir, []string{"controller", "--join=x", "--data", "/d"}) }) {
		t.Error("the newer copy was not started")
	}
	if got := s.all(); len(got) != 1 || !slices.Equal(got[0], []string{filepath.Join(dir, agentBinaryName("99.1.0")), "controller", "--data", "/d"}) {
		t.Errorf("started %q", got)
	}
	dir = agentFolder(t)
	if !s.run(t, func() { launchNewest(dir, nil) }) || len(s.all()) != 1 {
		t.Errorf("started %q with nothing newer there", s.all())
	}
	self, _ := os.Executable()
	mine := filepath.Join(dir, agentBinaryName(Version))
	a, _, err1 := fileSHA256(self)
	b, _, err2 := fileSHA256(mine)
	if err1 != nil || err2 != nil || a != b {
		t.Fatalf("this version kept no good copy of itself, so no later update could be rolled back to it: %v %v", err1, err2)
	}
	os.WriteFile(mine, []byte("kept"), 0o755)
	ensureSelfCopy(dir)
	if b, _ := os.ReadFile(mine); string(b) != "kept" {
		t.Error("the copy is written again at every start")
	}
}

// A new version that keeps crashing at the start is left for the one before it.
func TestCrashingUpdateGoesBackByItself(t *testing.T) {
	s := catchStarts(t)
	dir := agentFolder(t, "0.1.0", Version)
	beginTrial(dir, "0.1.0", Version)
	for i := 1; i <= trialMaxStarts; i++ {
		if !s.run(t, func() { checkTrial(dir, []string{"node"}) }) {
			t.Fatalf("rolled back at start %d of %d", i, trialMaxStarts)
		}
	}
	if s.run(t, func() { checkTrial(dir, []string{"node"}) }) {
		t.Fatal("still on trial after too many starts")
	}
	if got := s.all(); len(got) != 1 || !slices.Equal(got[0], []string{filepath.Join(dir, agentBinaryName("0.1.0")), "node"}) {
		t.Errorf("started %q", got)
	}
	if _, ok := readTrial(dir); ok {
		t.Error("the trial goes on after the rollback")
	}
}

// updCtl is a controller that has a newer release of its own program.
func updCtl(t *testing.T, version string, prog []byte) (*Controller, *Release) {
	t.Helper()
	t.Cleanup(func() { controllerClosing.Store(false) })
	c := updateController(t)
	c.tasks = map[string]*Task{}
	rel := &Release{Platform: thisPlatform(), Version: version, SHA256: sumHex(prog), Bytes: int64(len(prog))}
	c.releases[rel.Platform] = rel
	os.MkdirAll(filepath.Dir(c.releasePath(rel.Platform)), 0o700)
	if err := os.WriteFile(c.releasePath(rel.Platform), prog, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(c.dataDir, "settings.json"), []byte(`{"kept":"yes"}`), 0o600)
	return c, rel
}

// The controller's own update: its settings are copied first, then the new version is installed and started.
func TestControllerInstallsAnUpdateAndStartsIt(t *testing.T) {
	s := catchStarts(t)
	c, rel := updCtl(t, "99.1.0", program("99.1.0"))
	c.models["dl"] = &ModelRec{Name: "dl", Status: "downloading"}
	var err error
	if s.run(t, func() { err = c.restartIntoRelease(rel, "test") }) {
		t.Fatalf("the new version was not started: %v", err)
	}
	if got := s.all(); len(got) != 1 || got[0][0] != filepath.Join(c.agentDir(), agentBinaryName("99.1.0")) {
		t.Errorf("started %q", got)
	}
	if tr, ok := readTrial(c.agentDir()); !ok || tr.To != "99.1.0" {
		t.Error("the new version is not on trial")
	}
	if saved, err := os.ReadFile(filepath.Join(c.agentDir(), "state-before-99.1.0", "settings.json")); err != nil || !strings.Contains(string(saved), "kept") {
		t.Errorf("no copy of the settings from before the update: %v", err)
	}
	if !c.models["dl"].ResumeOnStart {
		t.Error("the download that the restart cuts off does not go on afterwards")
	}
}

// A controller update that cannot go through changes nothing, and the controller goes on as before.
func TestControllerUpdateThatFails(t *testing.T) {
	prog := program("99.1.0")
	for _, tc := range []struct {
		name string
		set  func(c *Controller, rel *Release)
		exec bool // the start itself is what fails
		why  string
	}{
		{"the settings cannot be copied", func(c *Controller, rel *Release) {
			os.WriteFile(c.agentDir(), []byte("a file is in the way"), 0o600)
		}, false, "was not started"},
		{"the stored program was damaged", func(c *Controller, rel *Release) {
			os.WriteFile(c.releasePath(rel.Platform), program("99.1.1"), 0o755)
		}, false, "damaged"},
		{"the system refuses to start it", func(*Controller, *Release) {}, true, "still running v" + Version},
	} {
		s := catchStarts(t)
		if tc.exec {
			execProgram = func(string, []string, []string) error { return os.ErrPermission }
		}
		c, rel := updCtl(t, "99.1.0", prog)
		c.models["dl"] = &ModelRec{Name: "dl", Status: "downloading"}
		tc.set(c, rel)
		var err error
		if !s.run(t, func() { err = c.restartIntoRelease(rel, "test") }) {
			t.Errorf("%s: started %v", tc.name, s.all())
		}
		if err == nil || !strings.Contains(err.Error(), tc.why) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.why)
		}
		if controllerClosing.Load() {
			t.Errorf("%s: the controller goes on as if it were closing", tc.name)
		}
		if c.models["dl"].ResumeOnStart {
			t.Errorf("%s: a download that was never cut off is marked to be started again", tc.name)
		}
	}
}

// The Roll back button of the controller.
func TestControllerRollsBack(t *testing.T) {
	press := func(c *Controller) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c.handleRollbackController(w, httptest.NewRequest("POST", "/", nil))
		return w
	}
	s := catchStarts(t)
	c, _ := updCtl(t, "99.1.0", program("99.1.0"))
	if w := press(c); w.Code != 409 || !strings.Contains(w.Body.String(), "nothing to go back to") {
		t.Errorf("without an older version: %d %s", w.Code, w.Body)
	}
	os.MkdirAll(c.agentDir(), 0o755)
	for _, v := range []string{"0.1.0", "0.2.0", Version} {
		os.WriteFile(filepath.Join(c.agentDir(), agentBinaryName(v)), program(v), 0o755)
	}
	os.MkdirAll(c.chatsDir(), 0o700)
	chat := filepath.Join(c.chatsDir(), "a.json")
	os.WriteFile(chat, []byte(`{"id":"a"}`), 0o600)
	os.WriteFile(chat+".bak", []byte(`{"id":"a"}`), 0o600)
	if w := press(c); w.Code != 200 || !strings.Contains(w.Body.String(), "0.2.0") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	for i := 0; len(s.all()) == 0; i++ {
		if i > 2000 {
			t.Fatal("the older version was never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := s.all()[0][0]; got != filepath.Join(c.agentDir(), agentBinaryName("0.2.0")) {
		t.Errorf("started %s", got)
	}
	if _, err := os.Stat(chat + ".bak"); !os.IsNotExist(err) {
		t.Errorf("0.2.0 does not know the second copy of a chat, and it is still there: %v", err)
	}
	c.mu.Lock()
	hold := c.settings.GitHubHoldVersion
	c.mu.Unlock()
	if hold != Version || readPin(c.agentDir()) != "0.2.0" {
		t.Errorf("hold %q, pin %q: automatic install would bring the bad version back", hold, readPin(c.agentDir()))
	}
}

// A rollback that breaks off half way leaves every version where it was.
func TestRollbackThatFailsPutsTheCopiesBack(t *testing.T) {
	for _, tc := range []struct {
		name  string
		block func(dir string) error
	}{
		{"nothing can be set aside", func(dir string) error { return os.WriteFile(heldDir(dir), nil, 0o600) }},
		{"the pin cannot be written", func(dir string) error { return os.MkdirAll(filepath.Join(pinPath(dir), "x"), 0o755) }},
	} {
		dir := agentFolder(t, "0.1.0", Version, "99.1.0")
		beginTrial(dir, "0.1.0", Version)
		if err := tc.block(dir); err != nil {
			t.Fatal(err)
		}
		if _, err := prepareRollback(dir, "0.1.0"); err == nil {
			t.Errorf("%s: no error", tc.name)
		}
		if v := versionsIn(dir); !slices.Equal(v, []string{"99.1.0", Version, "0.1.0"}) {
			t.Errorf("%s: left with %v, so the next start would run an older version", tc.name, v)
		}
		if _, ok := readTrial(dir); !ok {
			t.Errorf("%s: the trial was ended although nothing was rolled back", tc.name)
		}
		// The same when a version that keeps crashing is rolled back by itself: the next start must try again.
		writeTrial(dir, updateTrial{From: "0.1.0", To: Version, Starts: trialMaxStarts})
		if _, ok := trialRollbackTarget(dir, Version); ok {
			t.Errorf("%s: a failed rollback was reported as done", tc.name)
		}
		if tr, ok := readTrial(dir); !ok || tr.Starts != trialMaxStarts {
			t.Errorf("%s: the next start will not try again: %+v %v", tc.name, tr, ok)
		}
	}
}

func TestInstallKeepsThreeVersions(t *testing.T) {
	src := t.TempDir()
	dir := agentFolder(t, "0.1.0", "0.2.0", "0.3.0", Version)
	for i := range 3 {
		v := fmt.Sprintf("99.%d.0", i)
		p := filepath.Join(src, v)
		os.WriteFile(p, program(v), 0o755)
		if got, err := installRelease(p, dir, v, ""); err != nil || got != filepath.Join(dir, agentBinaryName(v)) {
			t.Fatalf("%q %v", got, err)
		}
	}
	if v := versionsIn(dir); !slices.Equal(v, []string{"99.2.0", "99.1.0", "99.0.0", Version}) {
		t.Errorf("kept %v, want the newest three and the running one", v)
	}
	if _, err := installRelease(filepath.Join(src, "gone"), dir, "99.9.0", ""); err == nil || len(strayFiles(dir)) != 0 {
		t.Errorf("a program that is not there: %v, left %v", err, strayFiles(dir))
	}
}

// When the older version cannot be started either, the new one goes on, and must not report itself as given up.
func TestCrashingUpdateThatCannotGoBackLeavesNoNote(t *testing.T) {
	s := catchStarts(t)
	execProgram = func(string, []string, []string) error { return os.ErrPermission }
	dir := agentFolder(t, "0.1.0", Version)
	writeTrial(dir, updateTrial{From: "0.1.0", To: Version, Starts: trialMaxStarts})
	if !s.run(t, func() { checkTrial(dir, []string{"node"}) }) {
		t.Fatal("started a program")
	}
	if readPin(dir) != "0.1.0" {
		t.Fatal("no rollback was tried")
	}
	if n := takeTrialFailed(dir); n != "" {
		t.Errorf("left %q", n)
	}
}

// The built-in node is stopped before the controller restarts. When the restart does not happen, it runs again.
func TestBuiltInNodeIsBackWhenTheRestartFails(t *testing.T) {
	supervised := func(c *Controller) bool {
		c.mu.Lock()
		m := c.localNode
		c.mu.Unlock()
		if m == nil {
			return false
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.cancel != nil
	}
	rig := func() (*Controller, *Release) {
		c, rel := updCtl(t, "99.1.0", program("99.1.0"))
		c.settings.LocalNode = true
		os.WriteFile(c.localNodeDir(), nil, 0o600) // in the way, so that no real node is started
		c.startLocalNode()
		t.Cleanup(c.stopLocalNode)
		return c, rel
	}
	s := catchStarts(t)
	execProgram = func(string, []string, []string) error { return os.ErrPermission }
	c, rel := rig()
	if !s.run(t, func() { _ = c.restartIntoRelease(rel, "test") }) || !supervised(c) {
		t.Error("after an update that did not start, the built-in node stays off")
	}

	c, _ = rig()
	os.MkdirAll(c.agentDir(), 0o755)
	for _, v := range []string{"0.1.0", Version} {
		os.WriteFile(filepath.Join(c.agentDir(), agentBinaryName(v)), program(v), 0o755)
	}
	c.mu.Lock()
	first := c.localNode
	c.mu.Unlock()
	first.mu.Lock()
	run := first.done
	first.mu.Unlock()
	c.handleRollbackController(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil))
	waitFor(t, func() bool { // stopped, and supervised anew
		first.mu.Lock()
		defer first.mu.Unlock()
		return first.cancel != nil && first.done != run
	})
}
