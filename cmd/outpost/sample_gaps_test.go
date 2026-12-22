package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Tests added after breaking code picked at random from the whole program (docs/roadmap/mutation-testing.md). Of
// the breaks no other test noticed, these are the ones that would cost someone their data, their privacy or a
// wrong result.

// ---------- text from outside ----------

// A chat that has read text from outside asks before it acts, and opens only addresses the person or a search
// gave. That starts with each of these marking the answer.
func TestTextFromOutsideMarksTheAnswer(t *testing.T) {
	page := ddgPage
	useSearchStubs(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, page) }))
	c := &Controller{}
	told := 0
	mark := func() *webStats { return &webStats{onTaint: func() { told++ }} }
	st := mark()
	if out := c.runChatTool(t.Context(), toolCallOf("1", "web_search", `{"query":"go"}`), 1000, st); !strings.Contains(out, "go.dev") || !st.tainted() || told != 1 {
		t.Errorf("web_search: marked %v, told %d times: %s", st.tainted(), told, out)
	}
	// Now only an address from the results can be opened.
	if !c.pageBlocked(t.Context(), st, "https://example.org/other") || c.pageBlocked(t.Context(), st, "https://example.org/two") {
		t.Error("which pages may be opened after a search")
	}
	st = mark()
	if out := c.projectSearchOnce(t.Context(), "go release", st); !strings.Contains(out, "go.dev") || !st.tainted() || st.searches != 1 {
		t.Errorf("a project's search: marked %v: %s", st.tainted(), out)
	}
	st = &webStats{}
	if out := c.projectSearchOnce(t.Context(), "  ", st); out != "" || st.tainted() || st.searches != 0 {
		t.Errorf("nothing to search for: %q %+v", out, st)
	}
}

func TestInternalAddressRanges(t *testing.T) {
	for s, want := range map[string]bool{"100.64.0.1": true, "100.127.255.255": true, "100.63.0.1": false, "100.128.0.1": false, "101.64.0.1": false,
		"0.1.2.3": true, "240.0.0.1": true, "239.0.0.1": true, "223.255.255.1": false, "169.254.169.254": true, "::ffff:10.0.0.1": true} {
		if blockedIP(net.ParseIP(s)) != want {
			t.Errorf("%s: blocked %v", s, !want)
		}
	}
	// The scp form of an address starts with a name, so an option of git's could be put there.
	if validGitURL("-oX@example.local:r.git") {
		t.Error("an address that git would read as an option was accepted")
	}
}

func TestSavedAPIPathsStayBelowTheirAddress(t *testing.T) {
	for p, want := range map[string]bool{"/user": true, "/a?b=1": true, "/../admin": false, "/%2e%2e/admin": false, "//other.example": false} {
		u, err := apiURL("https://git.example.local/api/v1", p)
		if (err == nil) != want || err == nil && !strings.HasPrefix(u.String(), "https://git.example.local/api/v1/") {
			t.Errorf("%s: %v %v", p, u, err)
		}
	}
	c := &Controller{}
	if d := c.modelFileDir(&ModelRec{Name: "m", Share: "gone", ShareDir: "a"}); d != "" {
		t.Errorf("a network folder that is no longer set: %q", d)
	}
}

// ---------- whose is it ----------

func TestOthersStayOut(t *testing.T) {
	g := newAccountsRig(t)
	if a, b, n := g.call("GET", "/metrics", "", "sA").Code, g.call("GET", "/metrics", "", "sB").Code, g.call("GET", "/metrics", "", "").Code; a != 200 || b != 403 || n != 401 {
		t.Errorf("metrics: admin %d, plain user %d, signed out %d", a, b, n)
	}
	g.c.tasks = map[string]*Task{"t1": {ID: "t1", Owner: "uB", Title: "Beas task", Status: "done"}}
	for uid, want := range map[string]bool{"uB": true, "uC": false} {
		out, _ := g.c.taskStatusFor("t1", uid, false)
		if strings.Contains(out, "Beas task") != want {
			t.Errorf("task_status for %s: %s", uid, out)
		}
	}
	g.c.groups = []Group{{ID: "g1", Owner: "uB"}, {ID: "g2", Owner: "uC"}, {ID: "g3"}}
	for uid, want := range map[string]string{"uB": "g1", "uC": "g2", adminID: "g3"} {
		if l := g.c.groupList(uid); len(l) != 1 || l[0].ID != want {
			t.Errorf("groups of %s: %+v", uid, l)
		}
	}
	// Signing out ends this browser's session, also after a restart.
	if w := g.call("POST", "/api/logout", "", "sB"); w.Code != 200 {
		t.Errorf("sign out: HTTP %d", w.Code)
	}
	if live := g.live(); live != "sA sC" {
		t.Errorf("still signed in: %s", live)
	}
	g.c.flushState()
	c2 := &Controller{dataDir: g.c.dataDir, sessions: map[sessKey]time.Time{}, sessMeta: map[sessKey]sessionMeta{}}
	c2.users = g.c.users
	c2.loadSessions()
	if _, back := c2.sessions[sessionKey("sB")]; back || len(c2.sessions) != 2 {
		t.Errorf("after a restart: %d sessions, the ended one is back: %v", len(c2.sessions), back)
	}
}

// One person's Spending page has no figures of the whole cluster.
func TestSpendingOfOnePersonShowsNoDays(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), tasks: map[string]*Task{}}
	c.settings = defaultSettings()
	now := time.Now()
	l := c.spendLedger()
	l.mu.Lock()
	l.addLocked(now, "claude", "a", "Mine", "Claude Sonnet 5.5", 1, 10, 10, 2, "u1")
	l.addLocked(now, "openrouter", "b", "Theirs", "Some model", 1, 10, 10, 4, "u2")
	l.mu.Unlock()
	sum := func(v spendView) (s float64) {
		for _, d := range v.Days {
			s += d.Claude + d.OpenRouter
		}
		return s
	}
	if v := c.spendViewFor("", now, "u1"); sum(v) != 0 || v.Calls != 1 || v.Claude != 2 || v.OpenRouter != 0 || len(v.Top) != 1 {
		t.Errorf("u1 sees %v per day, %d calls, %v and %v", sum(v), v.Calls, v.Claude, v.OpenRouter)
	}
	if v := c.spendViewFor("", now); sum(v) != 6 || v.Calls != 2 {
		t.Errorf("the admin sees %v per day, %d calls", sum(v), v.Calls)
	}
}

func TestChatImageIsServedAsAnImageOnly(t *testing.T) {
	c := chatController(t)
	ch := &Chat{ID: "c1", Owner: adminID, dir: t.TempDir()}
	c.chats = map[string]*Chat{"c1": ch}
	os.MkdirAll(ch.imagesDir(), 0o755)
	png, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(tinyPNG(t), "data:image/png;base64,"))
	os.WriteFile(filepath.Join(ch.imagesDir(), "a.png"), png, 0o644)
	os.WriteFile(filepath.Join(ch.imagesDir(), "b.png"), []byte("<html><script>1</script>"), 0o644)
	os.WriteFile(filepath.Join(ch.dir, "secret.png"), png, 0o644)
	m := http.NewServeMux()
	m.HandleFunc("GET /api/chats/{id}/image", c.handleChatImage)
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		m.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w
	}
	if w := get("/api/chats/c1/image?name=a.png"); w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("an image: HTTP %d %v", w.Code, w.Header())
	}
	for _, p := range []string{"/api/chats/c1/image?name=b.png", "/api/chats/c1/image?name=../secret.png", "/api/chats/c1/image?name=", "/api/chats/c2/image?name=a.png"} {
		if w := get(p); w.Code != 404 {
			t.Errorf("%s: HTTP %d", p, w.Code)
		}
	}
}

// ---------- kept over a restart ----------

func TestChangesSurviveARestart(t *testing.T) {
	g := newAccountsRig(t)
	c := g.c
	c.nodes = map[string]*NodeRec{"n1": {ID: "n1", Name: "n1"}}
	c.templates = []*Template{{ID: "keep"}, {ID: "gone"}}
	c.mu.Lock()
	c.saveTemplatesLocked()
	c.mu.Unlock()

	var inv struct{ Invite string }
	json.Unmarshal(g.call("POST", "/api/users/uB/invite", "", "sA").Body.Bytes(), &inv)
	if w := g.call("POST", "/api/nodes/n1/settings", `{"exec_enabled":true,"sleep_after":"10m"}`, "sA"); w.Code != 200 {
		t.Fatalf("node settings: HTTP %d %s", w.Code, w.Body)
	}
	if w := g.call("DELETE", "/api/templates/gone", "", "sA"); w.Code != 200 {
		t.Fatalf("delete a saved task: HTTP %d", w.Code)
	}
	c.setSkillOff("uB", "sk1", true)
	c.setSkillOff("uB", "sk1", true)
	c.setSkillOff("uB", "sk2", true)
	c.setSkillOff("uB", "sk2", false)
	c.flushState()

	c2 := &Controller{dataDir: c.dataDir, nodes: map[string]*NodeRec{}}
	if err := c2.loadAdmin(false); err != nil {
		t.Fatal(err)
	}
	c2.loadNodes()
	c2.loadTemplates()
	u := c2.userByIDLocked("uB")
	if tok := strings.TrimPrefix(inv.Invite, "/#/invite/"); u == nil || tok == "" || u.InviteHash == "" || u.InviteHash != c.userByIDLocked("uB").InviteHash || time.Until(u.InviteExp) < time.Hour {
		t.Errorf("the invite link: %+v", u)
	}
	if off := c2.skillsOff("uB"); !slices.Equal(off, []string{"sk1"}) {
		t.Errorf("skills that are off: %v", off)
	}
	if n := c2.nodes["n1"]; n == nil || n.SleepAfter != "10m" {
		t.Errorf("node settings: %+v", n)
	}
	if len(c2.templates) != 1 || c2.templates[0].ID != "keep" {
		t.Errorf("%d saved tasks", len(c2.templates))
	}
}

// ---------- deleted means deleted ----------

func TestDeletingTakesTheFilesAway(t *testing.T) {
	gone := func(what, path string) {
		t.Helper()
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s: %s is still there (%v)", what, filepath.Base(path), err)
		}
	}
	c := &Controller{dataDir: t.TempDir(), tasks: map[string]*Task{}, projects: map[string]*Project{}}
	w := httptest.NewRecorder()
	c.handleCreateProject(w, httptest.NewRequest("POST", "/api/projects", strings.NewReader(`{"name":"p"}`)))
	views := c.projectViews(adminID)
	if len(views) != 1 {
		t.Fatalf("create: HTTP %d %s", w.Code, w.Body)
	}
	p := c.getProject(views[0].ID)
	os.MkdirAll(p.artifactsDir(), 0o755)
	os.WriteFile(filepath.Join(p.artifactsDir(), "private.txt"), []byte("x"), 0o644)
	m := http.NewServeMux()
	m.HandleFunc("DELETE /api/projects/{id}", c.handleDeleteProject)
	w = httptest.NewRecorder()
	m.ServeHTTP(w, httptest.NewRequest("DELETE", "/api/projects/"+p.ID, nil))
	if w.Code != 200 {
		t.Fatalf("delete: HTTP %d %s", w.Code, w.Body)
	}
	gone("a deleted project", p.dir)

	s := &Stash{ID: "s", dir: t.TempDir(), Resources: []*Resource{{ID: "a", File: "a.txt"}, {ID: "b", File: "b.txt"}}}
	os.MkdirAll(filepath.Join(s.dir, "files"), 0o755)
	for _, r := range s.Resources {
		os.WriteFile(filepath.Join(s.dir, "files", r.File), []byte("x"), 0o644)
	}
	if !c.stashRemoveResource(s, "a") || c.stashRemoveResource(s, "nope") {
		t.Error("removing a document")
	}
	gone("a removed document", filepath.Join(s.dir, "files", "a.txt"))
	if _, err := os.Stat(filepath.Join(s.dir, "files", "b.txt")); err != nil || len(s.Resources) != 1 || s.Resources[0].ID != "b" {
		t.Errorf("the other document: %v", err)
	}

	// A node that leaves the cluster keeps nothing of its jobs.
	n := testNode(t)
	dirs := []string{n.cacheRoot(), n.pkgStoreDir(), n.sandboxCacheDir(), n.kvDir()}
	for _, d := range dirs {
		os.MkdirAll(filepath.Join(d, "x"), 0o755)
		os.WriteFile(filepath.Join(d, "x", "f"), []byte("x"), 0o444)
	}
	n.wipeCaches()
	for _, d := range dirs {
		gone("a removed node", d)
	}
}

// ---------- how a command ended ----------

// What a command returned is what tests are judged by: a failed one must never come back as a pass.
func TestCommandResultsReachTheController(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	got := make(chan Envelope, 100)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			_, b, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var env Envelope
			json.Unmarshal(b, &env)
			got <- env
		}
	}))
	defer srv.Close()
	conn, _, err := websocket.Dial(t.Context(), srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	n := newTestPeerNode(t)
	n.jobs, n.wsLastUsed = map[string]context.CancelFunc{}, map[string]time.Time{}
	n.execEnabled, n.sandbox = true, sandboxOff
	n.conn = conn
	run := func(timeoutS int, argv ...string) (JobResult, ExecOutput) {
		spec, _ := json.Marshal(ExecSpec{Argv: argv, Env: map[string]string{"GREETING": "hello"}})
		n.runJob(JobDispatch{JobID: "j", Kind: "exec", TimeoutS: timeoutS, Spec: spec})
		for {
			select {
			case env := <-got:
				if env.Type != "job.result" {
					continue
				}
				var res JobResult
				var out ExecOutput
				json.Unmarshal(env.Body, &res)
				json.Unmarshal(res.Output, &out)
				return res, out
			case <-time.After(20 * time.Second):
				t.Fatal("no result")
			}
		}
	}
	if res, out := run(30, "sh", "-c", "echo $GREETING; echo oops >&2"); res.Status != "succeeded" || out.ExitCode != 0 || out.StdoutTail != "hello\n" || out.StderrTail != "oops\n" {
		t.Errorf("a command that works: %+v %+v", res, out)
	}
	if res, out := run(30, "sh", "-c", "exit 3"); res.Status != "succeeded" || out.ExitCode != 3 {
		t.Errorf("a command that fails: %+v %+v", res, out)
	}
	if res, out := run(30, "no-such-command-here"); res.Status != "failed" || res.Error == nil || out.ExitCode != 0 && out.ExitCode != -1 {
		t.Errorf("a command that is not there: %+v %+v", res, out)
	}
	if res, out := run(1, "sh", "-c", "sleep 20"); res.Status != "timed_out" || out.ExitCode == 0 {
		t.Errorf("a command that takes too long: %+v %+v", res, out)
	}
	if len(n.jobs) != 0 {
		t.Errorf("%d jobs still listed as running", len(n.jobs))
	}
}
