package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Tests added after breaking updates, rollback, the scheduled backup and the tray's control server on purpose
// (docs/roadmap/mutation-testing.md): each one covers a break that no other test noticed.

// agentFolder makes an agent/ folder that holds these versions.
func agentFolder(t *testing.T, versions ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, v := range versions {
		if err := os.WriteFile(filepath.Join(dir, agentBinaryName(v)), []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func pinTo(t *testing.T, dir, version string) {
	t.Helper()
	if err := os.WriteFile(pinPath(dir), []byte(version+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Which installed copy a start switches to: this decides what runs after every update, rollback and reboot.
func TestSelectTarget(t *testing.T) {
	for _, tc := range []struct {
		name   string
		copies []string
		pin    string
		held   bool // a held/ folder is there, as after a rollback
		want   string
		pinned bool // the pin (and held/) must still be there afterwards
	}{
		{"nothing installed", nil, "", false, "", false},
		{"only this version", []string{Version}, "", false, "", false},
		{"only older ones", []string{"0.1.0", "0.2.0"}, "", false, "", false},
		{"a newer one", []string{"0.1.0", Version, "99.1.0"}, "", false, "99.1.0", false},
		{"the newest of several", []string{"99.1.9", "99.1.10", Version}, "", false, "99.1.10", false},
		{"rolled back, started on the old wrapper", []string{"0.1.0", Version}, Version, true, "", true},
		{"pinned to this version, an older one beside it", []string{"0.2.0", Version}, Version, true, "", true},
		{"pinned to an older one, this one still beside it", []string{"0.2.0", Version}, "0.2.0", true, "", false},
		{"pinned to an older one, this one held", []string{"0.1.0", "0.2.0"}, "0.2.0", true, "0.2.0", true},
		{"an update after the rollback", []string{"0.2.0", "99.1.0"}, "0.2.0", true, "99.1.0", false},
		{"pinned to one that is gone", []string{"0.1.0", Version}, "0.3.0", true, "", false},
	} {
		dir := agentFolder(t, tc.copies...)
		if tc.pin != "" {
			pinTo(t, dir, tc.pin)
		}
		if tc.held {
			os.Mkdir(heldDir(dir), 0o755)
		}
		got, ok := selectTarget(dir)
		if got.version != tc.want || ok != (tc.want != "") {
			t.Errorf("%s: %q %v, want %q", tc.name, got.version, ok, tc.want)
		}
		if ok && got.path != filepath.Join(dir, agentBinaryName(tc.want)) {
			t.Errorf("%s: starts %s", tc.name, got.path)
		}
		_, heldErr := os.Stat(heldDir(dir))
		if (readPin(dir) != "") != tc.pinned || tc.held && (heldErr == nil) != tc.pinned {
			t.Errorf("%s: pin %q, held folder there: %v; want kept = %v", tc.name, readPin(dir), heldErr == nil, tc.pinned)
		}
	}
}

// The Windows service never starts a program an ordinary account put there, and a planted copy must not
// undo a rollback either.
func TestUntrustedCopiesNeverMoveAPin(t *testing.T) {
	old := trustedCopy
	t.Cleanup(func() { trustedCopy = old })
	trust := func(versions ...string) {
		trustedCopy = func(p string) bool {
			return slices.ContainsFunc(versions, func(v string) bool { return filepath.Base(p) == agentBinaryName(v) })
		}
	}
	dir := agentFolder(t, "99.1.0", "99.2.0", Version)
	trust(Version, "99.1.0")
	if got, _ := selectTarget(dir); got.version != "99.1.0" {
		t.Errorf("without a pin: %q, want the newest trusted copy", got.version)
	}
	dir = agentFolder(t, "0.2.0", "99.2.0")
	pinTo(t, dir, "0.2.0")
	trust("0.2.0")
	if got, _ := selectTarget(dir); got.version != "0.2.0" || readPin(dir) != "0.2.0" {
		t.Errorf("a planted newer copy moved the pin: %q, pin %q", got.version, readPin(dir))
	}
	dir = agentFolder(t, "0.2.0", "99.2.0")
	pinTo(t, dir, "0.2.0")
	trust("99.2.0")
	if got, ok := selectTarget(dir); ok || readPin(dir) != "0.2.0" {
		t.Errorf("the pinned copy is not trusted: %q was picked, pin %q; want nothing done", got.version, readPin(dir))
	}
}

func TestPruneKeepsWhatIsNeeded(t *testing.T) {
	dir := agentFolder(t, "0.1.0", "0.2.0", "0.3.0", Version, "99.1.0", "99.2.0", "99.3.0")
	pinTo(t, dir, "0.2.0")
	pruneAgentDir(dir, 3)
	var left []string
	for _, c := range installedCopies(dir) {
		left = append(left, c.version)
	}
	if want := []string{"99.3.0", "99.2.0", "99.1.0", Version, "0.2.0"}; !slices.Equal(left, want) {
		t.Errorf("left %v, want %v: the newest three, the running one and the pinned one", left, want)
	}
}

func TestRollbackRefusals(t *testing.T) {
	dir := agentFolder(t, "0.1.0", Version, "99.1.0")
	for v, want := range map[string]string{"0.5.0": "not kept on this machine", Version: "not older", "99.1.0": "not older"} {
		if _, err := prepareRollback(dir, v); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("rollback to %s: %v, want %q", v, err, want)
		}
	}
	if readPin(dir) != "" || len(installedCopies(dir)) != 3 {
		t.Error("a refused rollback changed the folder")
	}
	// A copy that cannot be set aside stops the rollback before the pin: the old version would jump forward again.
	if err := os.WriteFile(heldDir(dir), []byte("a file is in the way"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareRollback(dir, "0.1.0"); err == nil || readPin(dir) != "" {
		t.Errorf("rollback went on without its held folder: %v, pin %q", err, readPin(dir))
	}
}

func TestStripJoin(t *testing.T) {
	for in, want := range map[string]string{
		"node --join TOKEN --data /d":     "node --data /d",
		"node -join TOKEN":                "node",
		"node --join=TOKEN --name n":      "node --name n",
		"--data /d -join=TOKEN":           "--data /d",
		"node --join":                     "node",
		"node --joined yes --name --join": "node --joined yes --name",
		"":                                "",
	} {
		if got := strings.Join(stripJoin(strings.Fields(in)), " "); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestVerifySumsRefusals(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	b64 := base64.StdEncoding.EncodeToString
	sums := []byte("abc  outpost\n")
	good, key := b64(ed25519.Sign(priv, sums)), b64(pub)
	if err := verifySums(sums, []byte(good+"\n"), key); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string][3]string{
		"key is not base64":       {string(sums), good, "*"},
		"key too short":           {string(sums), good, b64(pub[:31])},
		"no key":                  {string(sums), good, ""},
		"signature is not base64": {string(sums), "*" + good, key},
		"signature too short":     {string(sums), b64([]byte("short")), key},
		"empty signature":         {string(sums), "", key},
		"other sums":              {"abd  outpost\n", good, key},
		"trailing byte":           {string(sums) + " ", good, key},
	} {
		if err := verifySums([]byte(tc[0]), []byte(tc[1]), tc[2]); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestTrialFileNonsense(t *testing.T) {
	for _, s := range []string{"", "{", `{"to":"` + Version + `"}`, `{"from":"0.1.0"}`, `{"to":5,"from":"0.1.0"}`} {
		dir := agentFolder(t, "0.1.0", Version)
		os.WriteFile(trialPath(dir), []byte(s), 0o644)
		if _, ok := readTrial(dir); ok {
			t.Errorf("%q was read as a trial", s)
		}
		if _, ok := trialWatchStep(dir, 24*time.Hour); ok {
			t.Errorf("%q made the node roll back", s)
		}
	}
	// A trial with nothing to go back to ends instead of being tried again every 30 seconds.
	dir := agentFolder(t, Version)
	beginTrial(dir, "0.1.0", Version)
	if _, ok := trialWatchStep(dir, 24*time.Hour); ok {
		t.Error("rolled back to a version that is not there")
	}
	if _, ok := readTrial(dir); ok {
		t.Error("the trial goes on although it can never end")
	}
	if takeTrialFailed(dir) != "" {
		t.Error("a rollback was reported that did not happen")
	}
	// Nor does it crash-loop: past the limit it is given up, and the version keeps running.
	writeTrial(dir, updateTrial{From: "0.1.0", To: Version, Starts: trialMaxStarts})
	if _, ok := trialRollbackTarget(dir, Version); ok {
		t.Error("rolled back to a version that is not there")
	}
	// Another version's trial is not ended by this one connecting.
	beginTrial(dir, Version, "99.1.0")
	trialConnected(dir)
	if _, ok := readTrial(dir); !ok {
		t.Error("the trial of another version was ended")
	}
	beginTrial(dir, "", "99.2.0")
	if tr, _ := readTrial(dir); tr.To != "99.1.0" {
		t.Error("a trial without a version to go back to was started")
	}
}

// Update everything must say why it stopped, and must not touch the controller when it should not.
func TestUpdateEverythingEndings(t *testing.T) {
	for _, tc := range []struct {
		name       string
		set        func(c *Controller)
		controller bool
		state      string
		text       string
		restarts   int
	}{
		{"nodes only", func(c *Controller) {}, false, "done", "All nodes are updated.", 0},
		{"the release went away", func(c *Controller) { c.releases = map[string]*Release{} }, true, "done", "already current", 0},
		{"the restart fails", func(c *Controller) {
			c.restartHook = func(*Release) error { return errors.New("no space") }
		}, true, "failed", "the controller update failed: no space", 0},
		{"all goes well", func(c *Controller) {}, true, "done", "Everything is updated.", 1},
	} {
		c, restarts := everythingRig(t)
		tc.set(c)
		c.mu.Lock()
		c.everything = &everythingState{State: "nodes", Started: time.Now()}
		c.mu.Unlock()
		go c.runEverything(nil, nil, tc.controller)
		if e := waitEverything(t, c); e.State != tc.state || !strings.Contains(e.Text, tc.text) {
			t.Errorf("%s: %s %q, want %s with %q", tc.name, e.State, e.Text, tc.state, tc.text)
		}
		if *restarts != tc.restarts {
			t.Errorf("%s: %d restarts", tc.name, *restarts)
		}
		c.mu.Lock()
		held := c.restartHold.active()
		c.mu.Unlock()
		if held {
			t.Errorf("%s: the restart is still held, so the next update would be refused", tc.name)
		}
	}
	c, _ := everythingRig(t)
	c.mu.Lock()
	c.everything = &everythingState{State: "nodes", Started: time.Now()}
	c.mu.Unlock()
	if _, _, _, err := c.startEverything(); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Errorf("a second run beside the first: %v", err)
	}
}

func callNode(h http.HandlerFunc, id, body string) (int, string) {
	r := httptest.NewRequest("POST", "/api/nodes/"+id, strings.NewReader(body))
	r.SetPathValue("id", id)
	w := httptest.NewRecorder()
	h(w, r)
	return w.Code, w.Body.String()
}

// The buttons on a node: what the node is sent, and the refusals.
func TestNodeButtons(t *testing.T) {
	rig := func() (*Controller, func() []string) {
		c := updateController(t)
		c.nodes["n"].Hello = &Hello{OS: "linux", Arch: "amd64", AgentVersion: "1.2.0", RollbackTo: "1.1.0", Features: []string{"other", "node.pause"}}
		return c, recordingNode(t, c, "n")
	}
	type rigFn func(c *Controller)
	for _, tc := range []struct {
		name string
		h    func(c *Controller) http.HandlerFunc
		body string
		set  rigFn
		code int
		want string // in the answer, or the message sent when code is 200
	}{
		{"rollback", func(c *Controller) http.HandlerFunc { return c.handleRollbackNode }, "", nil, 200, "node.rollback"},
		{"rollback offline", func(c *Controller) http.HandlerFunc { return c.handleRollbackNode }, "", func(c *Controller) { c.liveLocked("n").conn = nil }, 409, "offline"},
		{"rollback with nothing older", func(c *Controller) http.HandlerFunc { return c.handleRollbackNode }, "", func(c *Controller) { c.nodes["n"].Hello.RollbackTo = "" }, 409, "no older version"},
		{"rollback while busy", func(c *Controller) http.HandlerFunc { return c.handleRollbackNode }, "", func(c *Controller) { c.jobs["j"] = &JobRec{NodeID: "n", Status: "running"} }, 409, "running jobs"},
		{"rollback before a hello", func(c *Controller) http.HandlerFunc { return c.handleRollbackNode }, "", func(c *Controller) { c.nodes["n"].Hello = nil }, 409, "no older version"},
		{"restart", func(c *Controller) http.HandlerFunc { return c.handleRestartNode }, "", nil, 200, "node.restart"},
		{"restart offline", func(c *Controller) http.HandlerFunc { return c.handleRestartNode }, "", func(c *Controller) { c.liveLocked("n").conn = nil }, 409, "offline"},
		{"pause", func(c *Controller) http.HandlerFunc { return c.handlePauseNode }, `{"mode":"drain","minutes":10080}`, nil, 200, "node.pause"},
		{"pause now", func(c *Controller) http.HandlerFunc { return c.handlePauseNode }, `{"mode":"now"}`, nil, 200, "node.pause"},
		{"resume", func(c *Controller) http.HandlerFunc { return c.handlePauseNode }, `{"mode":"resume"}`, nil, 200, "node.pause"},
		{"pause for over a week", func(c *Controller) http.HandlerFunc { return c.handlePauseNode }, `{"mode":"drain","minutes":10081}`, nil, 400, "a week"},
		{"pause for less than nothing", func(c *Controller) http.HandlerFunc { return c.handlePauseNode }, `{"mode":"drain","minutes":-1}`, nil, 400, "a week"},
		{"pause in another way", func(c *Controller) http.HandlerFunc { return c.handlePauseNode }, `{"mode":"stop"}`, nil, 400, "mode must be"},
		{"pause with nonsense", func(c *Controller) http.HandlerFunc { return c.handlePauseNode }, `{`, nil, 400, "could not read this request"},
		{"pause offline", func(c *Controller) http.HandlerFunc { return c.handlePauseNode }, `{"mode":"now"}`, func(c *Controller) { c.liveLocked("n").conn = nil }, 409, "offline"},
		{"pause an old node", func(c *Controller) http.HandlerFunc { return c.handlePauseNode }, `{"mode":"now"}`, func(c *Controller) { c.nodes["n"].Hello.Features = []string{"other"} }, 409, "update it first"},
	} {
		c, sent := rig()
		if tc.set != nil {
			tc.set(c)
		}
		code, body := callNode(tc.h(c), "n", tc.body)
		if code != tc.code {
			t.Errorf("%s: HTTP %d %s, want %d", tc.name, code, body, tc.code)
			continue
		}
		if code == 200 {
			waitFor(t, func() bool { return len(sent()) > 0 })
			if got := sent(); !slices.Equal(got, []string{tc.want}) {
				t.Errorf("%s: the node was sent %v", tc.name, got)
			}
			continue
		}
		if !strings.Contains(body, tc.want) {
			t.Errorf("%s: %s, want %q", tc.name, body, tc.want)
		}
		time.Sleep(20 * time.Millisecond)
		if len(sent()) != 0 || len(updatesView(c)) != 0 || restartsAsked(c) != 0 || c.settings.GitHubHoldVersion != "" {
			t.Errorf("%s: refused, but the node was sent %v and the state changed", tc.name, sent())
		}
	}

	// A rolled-back version is not installed again by the automatic updates.
	c, _ := rig()
	callNode(c.handleRollbackNode, "n", "")
	if u := c.peekLiveLocked("n").update; c.settings.GitHubHoldVersion != "1.2.0" || u == nil || u.Version != "1.1.0" || u.State != "sent" {
		t.Errorf("after a rollback: hold %q, status %+v", c.settings.GitHubHoldVersion, u)
	}
	// A restart that could not be sent is not waited for.
	c, _ = rig()
	c.peekLiveLocked("n").conn.conn.CloseNow()
	if code, _ := callNode(c.handleRestartNode, "n", ""); code != 502 || restartsAsked(c) != 0 {
		t.Errorf("restart over a dead connection: HTTP %d, waiting for %d", code, restartsAsked(c))
	}
	if code, _ := callNode(c.handlePauseNode, "n", `{"mode":"now"}`); code != 502 {
		t.Errorf("pause over a dead connection: HTTP %d", code)
	}
	if code, _ := callNode(c.handleRollbackNode, "n", ""); code != 502 {
		t.Errorf("rollback over a dead connection: HTTP %d", code)
	}
}

// A node gets the release file with its key; an upload that is too small a disk for is not sent.
func TestReleaseServedAndPreflight(t *testing.T) {
	c := updateController(t)
	c.nodes["n"].KeyHash = hashSecret("node", "key-n")
	p := thisPlatform()
	os.MkdirAll(filepath.Dir(c.releasePath(p)), 0o755)
	os.WriteFile(c.releasePath(p), []byte("the program"), 0o755)
	get := func(platform string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/v1/releases/"+platform, nil)
		r.SetPathValue("platform", platform)
		r.Header.Set("Authorization", "Bearer key-n")
		w := httptest.NewRecorder()
		c.handleServeRelease(w, r)
		return w
	}
	if w := get(p); w.Code != 404 {
		t.Errorf("a file with no release record: HTTP %d", w.Code)
	}
	c.releases[p] = &Release{Platform: p, Version: "99.1.0", Bytes: 100}
	if w := get(p); w.Code != 200 || w.Body.String() != "the program" {
		t.Errorf("HTTP %d %q", w.Code, w.Body)
	}
	if w := get("../" + p); w.Code != 404 {
		t.Errorf("a made-up platform: HTTP %d", w.Code)
	}

	sent := recordingNode(t, c, "n")
	c.nodes["n"].Hello = &Hello{OS: runtime.GOOS, Arch: runtime.GOARCH, AgentVersion: Version, WorkFreeBytes: 299}
	if err := c.startNodeUpdate("n"); err == nil || !strings.Contains(err.Error(), "free on the node") || len(updatesView(c)) != 0 {
		t.Errorf("299 bytes free for a 100 byte release: %v", err)
	}
	c.nodes["n"].Hello.WorkFreeBytes = 300
	if err := c.startNodeUpdate("n"); err != nil {
		t.Errorf("exactly enough room: %v", err)
	}
	waitFor(t, func() bool { return slices.Contains(sent(), "node.update") })
	c.nodes["n"].Local = true
	if c.updateCandidateLocked(c.nodes["n"]) != nil {
		t.Error("the built-in node runs the controller's program and must not be updated on its own")
	}
	if updatePreflight(nil, c.releases[p]) != nil || updatePreflight(&Hello{WorkFreeBytes: 1}, nil) != nil {
		t.Error("nothing known must not block an update")
	}
}

// ---------- scheduled backup ----------

func scheduleBackup(c *Controller, body string) (int, string) {
	w := httptest.NewRecorder()
	c.handleBackupSchedule(w, httptest.NewRequest("POST", "/api/backup/schedule", strings.NewReader(body)))
	return w.Code, w.Body.String()
}

func TestScheduledBackup(t *testing.T) {
	c := updateController(t)
	dir := filepath.Join(t.TempDir(), "copies")
	esc, _ := json.Marshal(dir)
	for body, want := range map[string]string{
		`{"enabled":true,"dir":""}`:                                         "full path",
		`{"enabled":true,"dir":"some/folder","passphrase":"long enough"}`:   "full path",
		`{"enabled":true,"dir":` + string(esc) + `}`:                        "set a passphrase",
		`{"enabled":true,"dir":` + string(esc) + `,"passphrase":"1234567"}`: "8 or more",
	} {
		if code, got := scheduleBackup(c, body); code != 400 || !strings.Contains(got, want) {
			t.Errorf("%s: HTTP %d %s, want %q", body, code, got, want)
		}
	}
	if c.settings.BackupEnabled || c.settings.BackupPassEnc != "" {
		t.Fatal("a refused schedule was saved")
	}
	if err := c.runScheduledBackup(); err != nil {
		t.Fatalf("with no schedule: %v", err)
	}

	os.WriteFile(filepath.Join(c.dataDir, "settings.json"), []byte("{}"), 0o600)
	if code, got := scheduleBackup(c, `{"enabled":true,"dir":`+string(esc)+`,"passphrase":"12345678"}`); code != 200 {
		t.Fatalf("HTTP %d %s", code, got)
	}
	files := func() []string {
		f, _ := filepath.Glob(filepath.Join(dir, "*"))
		return f
	}
	last := func() backupCheck {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.lastBackup == nil {
			return backupCheck{}
		}
		return *c.lastBackup
	}
	// Turning it on writes the first copy right away and reads it back.
	waitFor(t, func() bool { return last().Verified })
	if fs := files(); len(fs) != 1 || last().Files == 0 {
		t.Fatalf("copies %v, check %+v", fs, last())
	}
	if n, err := verifyBackup(files()[0], "12345678"); err != nil || n == 0 {
		t.Fatalf("the copy does not open with the passphrase: %v", err)
	}
	if strings.Contains(c.settings.BackupPassEnc, "12345678") {
		t.Fatal("the passphrase is kept in the clear")
	}

	// The newest copy is an hour old: no other one. After a restart it is checked once more.
	c.mu.Lock()
	c.lastBackup = nil
	c.mu.Unlock()
	c.scheduledBackup()
	if len(files()) != 1 || !last().Verified || last().File != filepath.Base(files()[0]) {
		t.Fatalf("copies %v, check %+v", files(), last())
	}
	// Over a day old: a new one, and only the newest backupKeep stay.
	first := files()[0]
	os.Remove(first)
	var olds []string
	for i := range backupKeep + 1 {
		p := filepath.Join(dir, "outpost-backup-2020010"+string(rune('1'+i%9))+"-00000"+string(rune('0'+i/9))+ownerMark(t, c))
		os.WriteFile(p, []byte("old"), 0o600)
		os.Chtimes(p, time.Now().Add(-48*time.Hour), time.Now().Add(-48*time.Hour))
		olds = append(olds, p)
	}
	c.scheduledBackup()
	fs := files()
	if len(fs) != backupKeep {
		t.Fatalf("%d copies kept, want %d", len(fs), backupKeep)
	}
	slices.Sort(olds)
	if slices.Contains(fs, olds[0]) || slices.Contains(fs, olds[1]) || !slices.Contains(fs, olds[len(olds)-1]) {
		t.Fatalf("the oldest copies must go first: %v", fs)
	}
	if !last().Verified {
		t.Fatalf("%+v", last())
	}

	// A folder that went away: a clear failure, and nothing half written.
	os.RemoveAll(dir)
	os.WriteFile(dir, []byte("a file"), 0o600)
	c.scheduledBackup()
	if last().Error == "" || last().Verified {
		t.Fatalf("a backup that could not be written shows as %+v", last())
	}
	// Turning it off needs no folder and keeps the passphrase for the next time.
	if code, got := scheduleBackup(c, `{"enabled":false}`); code != 200 || c.settings.BackupEnabled || c.settings.BackupPassEnc == "" {
		t.Fatalf("HTTP %d %s", code, got)
	}
}

// A failure is told once, not every hour; a different one is told again.
func TestBackupFailureIsToldOnce(t *testing.T) {
	c := updateController(t)
	var told atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { told.Add(1) }))
	defer srv.Close()
	c.settings.Notify = NotifySettings{WebhookURL: srv.URL}
	fail := func(msg string) { c.recordBackup(&backupCheck{At: time.Now(), Error: msg}) }
	fail("disk full")
	waitFor(t, func() bool { return told.Load() == 1 })
	fail("disk full")
	c.recordBackup(&backupCheck{File: "f", Verified: true})
	time.Sleep(100 * time.Millisecond)
	if n := told.Load(); n != 1 {
		t.Fatalf("told %d times", n)
	}
	fail("disk full") // after a good one it is news again
	waitFor(t, func() bool { return told.Load() == 2 })
	fail("folder gone")
	waitFor(t, func() bool { return told.Load() == 3 })
}

func TestRestoreRefusesAFolderInUse(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "admin.json"), []byte("{}"), 0o600)
	t.Setenv("OUTPOST_BACKUP_PASSPHRASE", "12345678")
	if err := runRestore(filepath.Join(dir, "nope.opb"), dir, false, true, false); err == nil || !strings.Contains(err.Error(), "already holds a controller") {
		t.Fatalf("restore over a controller without --force: %v", err)
	}
	c := updateController(t)
	os.WriteFile(filepath.Join(c.dataDir, "settings.json"), []byte("{}"), 0o600)
	b := filepath.Join(t.TempDir(), "b.opb")
	f, _ := os.Create(b)
	if err := writeBackup(f, c.dataDir, "12345678", false); err != nil {
		t.Fatal(err)
	}
	f.Close()
	fresh := filepath.Join(t.TempDir(), "new")
	if err := runRestore(b+".x", fresh, false, true, false); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("no such file: %v", err)
	}
	if err := runRestore(b, fresh, false, true, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(fresh, "settings.json")); string(got) != "{}" {
		t.Error("nothing was restored")
	}
	t.Setenv("OUTPOST_BACKUP_PASSPHRASE", "wrong one")
	if err := runRestore(b, filepath.Join(t.TempDir(), "x"), false, true, false); err == nil {
		t.Error("a wrong passphrase restored something")
	}
}

// ---------- the tray's control server ----------

func TestControlServerRoutes(t *testing.T) {
	n := newTestPeerNode(t)
	n.vllm = newVLLMMgr(n)
	mux := n.controlMux("secret")
	do := func(method, path, token, origin string) (int, controlStatus) {
		r := httptest.NewRequest(method, path, strings.NewReader("{}"))
		if token != "" {
			r.Header.Set("X-Outpost-Token", token)
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var st controlStatus
		json.Unmarshal(w.Body.Bytes(), &st)
		return w.Code, st
	}
	// Every route wants the token; a web page elsewhere is refused even with it.
	for _, rt := range [][2]string{{"GET", "/status"}, {"POST", "/pause"}, {"POST", "/pause-now"}, {"POST", "/resume"}, {"POST", "/unload"}, {"POST", "/quit"}, {"POST", "/join-link"}, {"POST", "/join"}} {
		for _, c := range [][2]string{{"", ""}, {"wrong", ""}, {"secret", "https://evil.example"}, {"secret", "http://127.0.0.1.evil.example"}} {
			if code, _ := do(rt[0], rt[1], c[0], c[1]); code != http.StatusForbidden {
				t.Errorf("%s with token %q from %q: HTTP %d", rt[1], c[0], c[1], code)
			}
		}
	}
	if n.isPaused() {
		t.Fatal("a refused request paused the node")
	}
	if code, st := do("GET", "/status", "secret", "http://127.0.0.1:1234"); code != 200 || st.Version != Version || st.Paused {
		t.Errorf("status: HTTP %d %+v", code, st)
	}
	if code, st := do("POST", "/pause", "secret", ""); code != 200 || !st.Paused || !n.isPaused() {
		t.Errorf("pause: HTTP %d %+v", code, st)
	}
	if code, st := do("POST", "/resume", "secret", ""); code != 200 || st.Paused || n.isPaused() {
		t.Errorf("resume: HTTP %d %+v", code, st)
	}
	stopped := false
	n.mu.Lock()
	n.jobs = map[string]context.CancelFunc{}
	n.jobs["j"] = func() { stopped = true }
	n.mu.Unlock()
	if code, _ := do("POST", "/unload", "secret", ""); code != 409 {
		t.Errorf("unload while a job runs: HTTP %d", code)
	}
	if code, _ := do("POST", "/pause-now", "secret", ""); code != 200 || !stopped || !n.isPaused() {
		t.Errorf("pause now: HTTP %d, job stopped %v", code, stopped)
	}
	// The job's end is reported as work for another node, once.
	res := &JobResult{JobID: "j", Status: "cancelled"}
	n.markStoppedByPause(res)
	if res.Status != "failed" || res.Error == nil || res.Error.Code != "busy" || !res.Error.Retryable {
		t.Errorf("a job stopped by the pause ends as %+v %+v", res, res.Error)
	}
	again := &JobResult{JobID: "j", Status: "cancelled"}
	n.markStoppedByPause(again)
	done := &JobResult{JobID: "j2", Status: "done"}
	n.pause.stopped["j2"] = true
	n.markStoppedByPause(done)
	if again.Status != "cancelled" || done.Status != "done" {
		t.Errorf("other ends were changed too: %s, %s", again.Status, done.Status)
	}
}

func TestPauseIsRemembered(t *testing.T) {
	n := newTestPeerNode(t)
	reload := func() (bool, string, *time.Time) {
		m := &Node{dataDir: n.dataDir}
		m.loadPaused()
		return m.pauseInfo()
	}
	n.applyPause(NodePause{Mode: "drain", Minutes: 5})
	if on, by, until := reload(); !on || by != "web" || until == nil || time.Until(*until) > 5*time.Minute || time.Until(*until) < 4*time.Minute {
		t.Errorf("a timed pause came back as %v %q %v", on, by, until)
	}
	n.applyPause(NodePause{Mode: "drain"})
	if on, by, until := reload(); !on || by != "web" || until != nil {
		t.Errorf("a pause without an end came back as %v %q %v", on, by, until)
	}
	n.applyPause(NodePause{Mode: "resume"})
	if on, by, _ := reload(); on || by != "" {
		t.Errorf("resumed, but came back as %v %q", on, by)
	}
	if on, by, until := n.pauseInfo(); on || by != "" || until != nil {
		t.Errorf("resumed, but shows %v %q %v", on, by, until)
	}
	for _, old := range []string{"paused from the tray", "{}", ""} { // what older nodes wrote
		os.WriteFile(pausedPath(n.dataDir), []byte(old), 0o600)
		if on, by, until := reload(); !on || by != "tray" || until != nil {
			t.Errorf("%q: %v %q %v", old, on, by, until)
		}
	}
}

func TestJoinLinksExpire(t *testing.T) {
	var j joinLinks
	code := j.newCode()
	j.codes[code] = time.Now().Add(-time.Second)
	if _, ok := j.redeem(code); ok {
		t.Error("a link older than a minute opened the page")
	}
	key, ok := j.redeem(j.newCode())
	if !ok || !j.pageOK(key) || j.pageOK("") || j.pageOK("other") {
		t.Error("only the page's own key may join")
	}
	j.pages[key] = time.Now().Add(-time.Second)
	if j.pageOK(key) {
		t.Error("the page's key works for ever")
	}
	stale := j.newCode()
	j.codes[stale] = time.Now().Add(-time.Second)
	if _, ok := j.redeem(j.newCode()); !ok || len(j.codes) != 0 || len(j.pages) != 1 {
		t.Errorf("spent and expired values are kept: %d codes, %d pages", len(j.codes), len(j.pages))
	}
}
