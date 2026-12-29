package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// shareFixture: admin owns pA, uB can use it, uC can edit it, uD is a stranger. Sessions sessB, sessC, sessD, sessA (admin).
func shareFixture(t *testing.T) (*Controller, func(who, method, path, body string) (int, string)) {
	t.Helper()
	c := authTestController(t)
	retireTasksAtCleanup(t, c)
	pw := adminRecord{Algo: "pbkdf2-sha256", Iter: 1000, Salt: "s", Hash: "h"}
	for _, id := range []string{"uB", "uC", "uD"} {
		c.users = append(c.users, &User{ID: id, Name: "Name" + id, Role: roleUser, Created: c.users[0].Created, Pw: pw})
	}
	c.projects = map[string]*Project{"pA": {ID: "pA", Owner: "", Name: "Shared", dir: filepath.Join(c.projectsDir(), "pA"), slot: make(chan struct{}, 1),
		GitURL: "https://example.invalid/x.git", GitUser: "tok-user", GitTokenEnc: "enc", GitPush: true,
		Members: []ProjectMember{{UserID: "uB", Role: shareUse}, {UserID: "uC", Role: shareEdit}}}}
	os.MkdirAll(filepath.Join(c.projectsDir(), "pA", "repo"), 0o755)
	c.tasks = map[string]*Task{"tA": {ID: "tA", Owner: adminID, ProjectID: "pA", Prompt: "owner task"}, "tB": {ID: "tB", Owner: "uB", ProjectID: "pA", Prompt: "member task"}}
	for _, s := range []string{"sessB", "sessC", "sessD"} {
		c.sessions[sessionKey(s)] = savedSession{farFuture(), sessionMeta{User: "u" + strings.TrimPrefix(s, "sess")}}
	}
	c.sessions[sessionKey("sessA")] = savedSession{farFuture(), sessionMeta{User: adminID}}
	mux := c.controllerRoutes()
	h := c.scopeGate(mux)
	return c, func(who, method, path, body string) (int, string) {
		if body == "" {
			body = "{}"
		}
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.RemoteAddr = "192.0.2.5:1"
		r.AddCookie(&http.Cookie{Name: "outpost_session", Value: "sess" + who})
		w := newRec()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
}

func TestProjectAccessLevels(t *testing.T) {
	c, call := shareFixture(t)
	p := c.projects["pA"]
	for uid, want := range map[string]string{adminID: "owner", "": "owner", "uB": "use", "uC": "edit", "uD": ""} {
		if got := c.projectAccess(uid, p); got != want {
			t.Errorf("access of %q = %q, want %q", uid, got, want)
		}
	}
	// a stranger gets 404 for every project route; a "use" member cannot change; an "edit" member cannot go owner-only
	for _, pat := range []string{"/api/projects/pA/overview", "/api/projects/pA/file?path=x", "/api/projects/pA/download"} {
		if code, _ := call("D", "GET", pat, ""); code != 404 {
			t.Errorf("stranger GET %s: %d", pat, code)
		}
		if code, body := call("B", "GET", pat, ""); code == 403 || strings.Contains(body, `"not found"`) {
			t.Errorf("a member could not GET %s: %d %s", pat, code, body)
		}
	}
	for _, c2 := range []struct {
		who, method, path string
		want              int
	}{
		{"B", "POST", "/api/projects/pA", 403}, {"B", "POST", "/api/projects/pA/file", 403}, {"B", "POST", "/api/projects/pA/stash", 403},
		{"B", "DELETE", "/api/projects/pA", 403}, {"B", "POST", "/api/projects/pA/share", 403}, {"B", "GET", "/api/projects/pA/share", 403},
		{"B", "POST", "/api/projects/pA/duplicate", 403},
		{"C", "DELETE", "/api/projects/pA", 403}, {"C", "POST", "/api/projects/pA/share", 403}, {"C", "POST", "/api/projects/pA/duplicate", 403},
		{"D", "POST", "/api/projects/pA/share", 404}, {"D", "DELETE", "/api/projects/pA", 404},
	} {
		if code, _ := call(c2.who, c2.method, c2.path, `{"user_id":"uD","role":"use"}`); code != c2.want {
			t.Errorf("%s %s %s: %d, want %d", c2.who, c2.method, c2.path, code, c2.want)
		}
	}
	// an edit member changes instructions but not the name, git settings or pin
	if code, body := call("C", "POST", "/api/projects/pA", `{"instructions":"Use pytest."}`); code != 200 {
		t.Errorf("edit member instructions: %d %s", code, body)
	}
	for _, b := range []string{`{"name":"Renamed"}`, `{"git_push":false}`, `{"git_branch":"x"}`, `{"git_base":"x"}`, `{"git_token":"s3cret"}`, `{"pinned":true}`} {
		if code, _ := call("C", "POST", "/api/projects/pA", b); code != 403 {
			t.Errorf("edit member %s: %d, want 403", b, code)
		}
	}
	if p.Name != "Shared" || !p.GitPush || p.GitTokenEnc != "enc" || p.Pinned {
		t.Fatalf("an edit member changed owner-only settings: %+v", p)
	}
}

func TestShareAddChangeRemove(t *testing.T) {
	c, call := shareFixture(t)
	if code, body := call("A", "POST", "/api/projects/pA/share", `{"user_id":"uD","role":"edit"}`); code != 200 || !strings.Contains(body, "NameuD") {
		t.Fatalf("add: %d %s", code, body)
	}
	if got := c.projectAccess("uD", c.projects["pA"]); got != shareEdit {
		t.Fatalf("access after add: %q", got)
	}
	call("A", "POST", "/api/projects/pA/share", `{"user_id":"uD","role":"use"}`)
	if got := c.projectAccess("uD", c.projects["pA"]); got != shareUse || len(c.projects["pA"].Members) != 3 {
		t.Fatalf("role change: %q, %d members", got, len(c.projects["pA"].Members))
	}
	if code, _ := call("A", "POST", "/api/projects/pA/share", `{"user_id":"uD","role":"owner"}`); code != 400 {
		t.Errorf("sharing as owner: %d", code)
	}
	if code, _ := call("A", "POST", "/api/projects/pA/share", `{"user_id":"nobody","role":"use"}`); code != 404 {
		t.Errorf("sharing with nobody: %d", code)
	}
	if code, _ := call("A", "POST", "/api/projects/pA/share", `{"user_id":"admin","role":"use"}`); code != 400 {
		t.Errorf("sharing with the owner: %d", code)
	}
	if code, _ := call("A", "DELETE", "/api/projects/pA/share/uD", ""); code != 200 {
		t.Fatal(code)
	}
	if code, _ := call("D", "GET", "/api/projects/pA/overview", ""); code != 404 {
		t.Errorf("after unshare: %d, want 404", code)
	}
	// a disabled member has no access whatever the project says
	c.users[1].Disabled = true // uB
	if got := c.projectAccess("uB", c.projects["pA"]); got != "" {
		t.Errorf("disabled member has %q", got)
	}
}

func TestMembersSeeOnlyTheirOwnThings(t *testing.T) {
	c, call := shareFixture(t)
	p := c.projects["pA"]
	// the list: shared projects appear with the role, and nothing of the owner's git credentials
	code, body := call("B", "GET", "/api/projects", "")
	if code != 200 || !strings.Contains(body, `"role":"use"`) || !strings.Contains(body, `"shared_by":"admin"`) {
		t.Fatalf("project list for a member: %d %s", code, body)
	}
	if strings.Contains(body, "tok-user") || strings.Contains(body, `"git_token_set":true`) || strings.Contains(body, `"git_push":true`) {
		t.Fatalf("the owner's git settings reached a member: %s", body)
	}
	if code, body := call("D", "GET", "/api/projects", ""); code != 200 || strings.Contains(body, "pA") {
		t.Fatalf("a stranger sees the project: %s", body)
	}
	// the task counts are the viewer's own
	for who, want := range map[string]int{"A": 1, "B": 1} {
		var views []projectView
		uid := map[string]string{"A": adminID, "B": "uB"}[who]
		for _, v := range c.projectViews(uid) {
			if v.ID == "pA" {
				views = append(views, v)
				if v.Tasks != want {
					t.Errorf("%s sees %d tasks, want %d", who, v.Tasks, want)
				}
			}
		}
		if len(views) != 1 {
			t.Errorf("%s: %d views of the project", who, len(views))
		}
	}
	// own conversations
	own := c.projectConvChatFor(p, adminID, true)
	mem := c.projectConvChatFor(p, "uB", true)
	if own.ID == mem.ID || mem.Owner != "uB" || ownerID(own.Owner) != adminID {
		t.Fatalf("project chats: owner %q member %q (%q)", own.ID, mem.ID, mem.Owner)
	}
	if again := c.projectConvChatFor(p, "uB", true); again.ID != mem.ID {
		t.Fatal("the member's chat changed")
	}
	if p.ConvChatID != own.ID {
		t.Fatal("the member's chat became the project's chat")
	}
	if code, _ := call("B", "GET", "/api/chats/"+own.ID, ""); code != 404 {
		t.Errorf("a member read the owner's project chat: %d", code)
	}
	if code, _ := call("C", "GET", "/api/chats/"+mem.ID, ""); code != 404 {
		t.Errorf("another member read the member's project chat: %d", code)
	}
	for _, m := range c.chatSummariesFor(adminID, "all") { // the owner's chat list never holds a member's conversation
		if m["id"] == mem.ID {
			t.Errorf("the owner's chat list holds the member's project chat")
		}
	}
	// the state the project chat is told lists only the viewer's tasks
	if s := c.projectState(p, "uB"); !strings.Contains(s, "member task") || strings.Contains(s, "owner task") {
		t.Errorf("a member's project state shows the owner's task: %s", s)
	}
	if s := c.projectState(p, adminID); strings.Contains(s, "member task") {
		t.Errorf("the owner's project state shows the member's task")
	}
	// a stranger cannot start a task in it
	if _, code, err := c.createTask(createReq{Prompt: "x", Project: "pA"}, nil, createOpts{Owner: "uD"}); err == nil || code != 404 {
		t.Errorf("a stranger started a task: %d %v", code, err)
	}
}

func TestProjectRoutesAreGated(t *testing.T) {
	seen := map[string]bool{}
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "projectshare.go" {
			continue
		}
		b, _ := os.ReadFile(f)
		for _, m := range projectRoutePattern.FindAllStringSubmatch(string(b), -1) {
			seen[m[1]] = true
		}
	}
	if len(seen) < 10 {
		t.Fatalf("found %d project routes; the scan is broken", len(seen))
	}
	for p := range seen {
		if _, ok := projectRouteNeeds[p]; !ok {
			t.Errorf("%s has no entry in projectRouteNeeds: decide who may call it (use, edit or owner)", p)
		}
	}
	for p := range projectRouteNeeds {
		if !seen[p] && !strings.Contains(p, "/share") {
			t.Errorf("projectRouteNeeds lists %s, which is not a registered route", p)
		}
	}
}

// A task of someone the project is shared with is committed in the project's repo but never pushed with the owner's token.
func TestMemberTaskNeverPushes(t *testing.T) {
	c := testController(t)
	seed := t.TempDir()
	gitT(t, seed, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(seed, "README.md"), []byte("hello\n"), 0o644)
	gitT(t, seed, "add", "-A")
	gitT(t, seed, "commit", "-q", "-m", "init")
	bare := filepath.Join(t.TempDir(), "remote.git")
	gitT(t, seed, "clone", "-q", "--bare", seed, bare)
	p := &Project{Schema: 1, ID: "proj_s", Name: "demo", GitURL: bare, GitBranch: "feature/x", GitPush: true, slot: make(chan struct{}, 1),
		Members: []ProjectMember{{UserID: "uB", Role: shareUse}}}
	p.dir = filepath.Join(c.projectsDir(), p.ID)
	os.MkdirAll(p.dir, 0o700)
	if err := c.cloneProject(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	c.projects[p.ID] = p
	task := &Task{ID: "task_m", Owner: "uB", ProjectID: p.ID, Prompt: "member work", Round: 1, dir: t.TempDir(), repo: p.repoDir()}
	writeRepoFile(task.repoDir(), "m.py", "print('m')\n")
	c.exportRound(task, p)
	if out, err := exec.Command("git", "-C", bare, "log", "-1", "--format=%s", "feature/x").CombinedOutput(); err == nil {
		t.Fatalf("a member's task was pushed: %s", out)
	}
	if got := gitT(t, p.repoDir(), "log", "-1", "--format=%s"); got != "member work" {
		t.Fatalf("not committed locally: %q", got)
	}
	// the owner's own task still pushes
	owner := &Task{ID: "task_o", ProjectID: p.ID, Prompt: "owner work", Round: 1, dir: t.TempDir(), repo: p.repoDir()}
	writeRepoFile(owner.repoDir(), "o.py", "print('o')\n")
	c.exportRound(owner, p)
	if got := gitT(t, bare, "log", "-1", "--format=%s", "feature/x"); got != "owner work" {
		t.Fatalf("the owner's task did not push: %q", got)
	}
}

// A task started by a [start task] block in a member's own project chat is the member's task, not the owner's
// (the owner's tasks may push with the owner's git token), and the chat's prompt holds the member's tasks only.
func TestMemberChatBlocksStartMemberTasks(t *testing.T) {
	c, _ := shareFixture(t)
	p := c.projects["pA"]
	c.nodes = map[string]*NodeRec{"n1": {ID: "n1", Name: "n1"}}
	p.Planner = "node:n1"
	ch := &Chat{ID: "chat_b", Owner: "uB", ProjectID: "pA", Messages: []ChatMsg{}, dir: c.chatsDir()}
	c.chats = map[string]*Chat{ch.ID: ch}
	msg := c.projectBlocks(p, ch.ID, "On it.\n[start task]\nadd a readme\n[/start task]", offerScope{project: p}, false)
	if len(msg.Threads) != 1 {
		t.Fatalf("task not started: %+v", msg)
	}
	tid := threadTask(t, c, msg.Threads[0]).ID
	c.mu.Lock()
	started := c.tasks[tid]
	owner := started.Owner
	c.mu.Unlock()
	if !owns("uB", owner) {
		t.Fatalf("the member's task belongs to %q, not the member", owner)
	}
	if s := c.projectChatSystemFor(p, "uB"); strings.Contains(s, "owner task") || !strings.Contains(s, "member task") {
		t.Fatalf("the member's prompt shows the wrong tasks:\n%s", s)
	}
}

// Only the owner changes the Agent commands policy (it limits what the owner's project may run); a member who
// can edit keeps the setting as it is, and a pending invite can be picked in the share dialog.
func TestAgentCommandsOwnerOnlyAndPendingInvites(t *testing.T) {
	c, call := shareFixture(t)
	c.users = append(c.users, &User{ID: "uE", Name: "Pending", Role: roleUser, InviteHash: "x"})
	if code, _ := call("C", "POST", "/api/projects/pA", `{"agent_commands":"ask_all"}`); code != 403 {
		t.Fatalf("a member changed the policy: %d", code)
	}
	if code, _ := call("C", "POST", "/api/projects/pA", `{"agent_commands":""}`); code != 200 {
		t.Fatalf("leaving the policy as it is should save: %d", code)
	}
	// PJ-8: the commands every task runs on the owner's nodes are the owner's too; sending them back unchanged
	// (the settings dialog sends every field) is fine.
	if code, _ := call("A", "POST", "/api/projects/pA", `{"test_command":"make test","format_command":"make lint"}`); code != 200 {
		t.Fatal("the owner sets the commands")
	}
	for _, body := range []string{`{"test_command":"make other"}`, `{"format_command":"make other"}`, `{"format_command":""}`} {
		if code, _ := call("C", "POST", "/api/projects/pA", body); code != 403 {
			t.Fatalf("an editor changed a command with %s: %d", body, code)
		}
	}
	if code, _ := call("C", "POST", "/api/projects/pA", `{"test_command":"make test ","format_command":"make lint","instructions":"Be brief."}`); code != 200 {
		t.Fatal("an editor saves the other settings")
	}
	if code, _ := call("A", "POST", "/api/projects/pA", `{"agent_commands":"ask_all"}`); code != 200 {
		t.Fatalf("the owner could not set it: %d", code)
	}
	if code, _ := call("C", "POST", "/api/projects/pA", `{"agent_commands":""}`); code != 403 {
		t.Fatalf("a member relaxed the policy: %d", code)
	}
	if _, body := call("B", "GET", "/api/users/names", ""); !strings.Contains(body, "Pending") {
		t.Fatalf("pending invite missing from the share dialog: %s", body)
	}
}

// The searchable files are the owner's to manage. A member's answers name their passages, so those open.
func TestMemberOpensOnlyAPassageOfTheSearchableFiles(t *testing.T) {
	c, call := shareFixture(t)
	if code, body := call("C", "POST", "/api/projects/pA/stash", ""); code != 403 {
		t.Errorf("a member made the folder: %d %s", code, body)
	}
	s, err := c.projectStash(c.projects["pA"], true)
	if err != nil {
		t.Fatal(err)
	}
	s.Resources = []*Resource{{ID: "r", Name: "a.txt"}}
	s.idx = &stashIndex{ps: []Passage{{Res: "r", N: 1, Text: "Before it."}, {Res: "r", N: 2, Text: "The pump is blue."}, {Res: "r", N: 3, Text: "After it."}}}
	path := fmt.Sprintf("/api/stash/%s/passages/%d", s.ID, passageRef("a.txt", "The pump is blue.", 0))
	for who, want := range map[string]int{"B": 200, "C": 200, "D": 404} {
		if code, body := call(who, "GET", path, ""); code != want {
			t.Errorf("%s: %d %s", who, code, body)
		}
	}
	if _, body := call("C", "GET", path, ""); !strings.Contains(body, "pump") || strings.Contains(body, "Before it") || strings.Contains(body, "After it") {
		t.Errorf("a member is shown more than the passage: %s", body)
	}
	if _, body := call("A", "GET", path, ""); !strings.Contains(body, "Before it") || !strings.Contains(body, "After it") {
		t.Errorf("the owner misses the text around it: %s", body)
	}
	for _, n := range []string{"0", "1", "2", "-1", "x", "%31"} { // places in the list would read out the whole folder
		if code, body := call("C", "GET", "/api/stash/"+s.ID+"/passages/"+n, ""); code != 404 || strings.Contains(body, "pump") {
			t.Errorf("a member opened place %s: %d %s", n, code, body)
		}
	}
	if code, body := call("A", "GET", "/api/stash/"+s.ID+"/passages/1", ""); code != 200 {
		t.Errorf("the owner's search opens passages by place: %d %s", code, body)
	}
	for _, x := range [][2]string{{"GET", ""}, {"POST", "/resources?name=a.txt"}, {"POST", "/search"}, {"DELETE", ""}} {
		if code, body := call("C", x[0], "/api/stash/"+s.ID+x[1], ""); code != 404 {
			t.Errorf("%s %s: %d %s", x[0], x[1], code, body)
		}
	}
	own, _ := c.stashCreate("", "Private", "", "") // an ordinary folder of the owner's
	if code, _ := call("C", "GET", "/api/stash/"+own.ID+"/passages/0", ""); code != 404 {
		t.Errorf("a passage of a folder that is not the project's: %d", code)
	}
}
