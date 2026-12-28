package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Tests for projects that mutation testing (testing/mutate) showed were missing: what is kept over a restart, what a
// change or a delete really does, what a shared project shows, and what is said about a push and a pull request.

// gapTask puts a finished task with its own folder in a project.
func gapTask(t *testing.T, c *Controller, p *Project, id, owner, status string) *Task {
	t.Helper()
	tk := &Task{ID: id, Title: "Title of " + id, Prompt: "Prompt of " + id, Owner: owner, ProjectID: p.ID, Status: status, Round: 1, Created: time.Now(), dir: filepath.Join(c.dataDir, "tasks", id)}
	if err := os.MkdirAll(tk.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.tasks[id] = tk
	c.mu.Unlock()
	return tk
}

func writeAt(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func textAt(path string) string {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "(no such file or directory)" // Windows has two texts of its own for it
	}
	if err != nil {
		return "(" + errors.Unwrap(err).Error() + ")"
	}
	return string(b)
}

func TestProjectsLoadAfterARestart(t *testing.T) {
	c := testController(t)
	for _, id := range []string{"proj_good", "proj_bak", "proj_bad", "proj_other"} {
		p := testProjectIn(t, c, id, "Name "+id)
		if err := p.save(); err != nil {
			t.Fatal(err)
		}
		p.TestCommand = "make test"
		if err := p.save(); err != nil { // the second save keeps the first as the previous copy
			t.Fatal(err)
		}
	}
	writeAt(t, filepath.Join(c.projectsDir(), "proj_bak", "project.json"), "{damaged")
	for _, f := range []string{"project.json", "project.json.bak"} {
		if _, err := os.Stat(filepath.Join(c.projectsDir(), "proj_bad", f)); err != nil {
			t.Fatal(err)
		}
		writeAt(t, filepath.Join(c.projectsDir(), "proj_bad", f), "{damaged")
	}
	writeAt(t, filepath.Join(c.projectsDir(), "proj_other", "project.json"), `{"id":"proj_good","name":"a copy by hand"}`) // a folder copied by hand
	os.Mkdir(filepath.Join(c.projectsDir(), "proj_empty"), 0o700)

	again := &Controller{dataDir: c.dataDir}
	again.loadProjects()
	if len(again.projects) != 3 || again.projects["proj_good"] == nil || again.projects["proj_bak"] == nil || again.projects["proj_bad"] == nil {
		t.Fatalf("loaded projects: %v", again.projects)
	}
	good, bak := again.projects["proj_good"], again.projects["proj_bak"]
	if bad := again.projects["proj_bad"]; bad.Name != "Recovered project _bad" || bad.Owner != "" || bad.dir == "" { // its files and chats stay within reach
		t.Errorf("a project with nothing left of its record came back as %+v", bad)
	}
	if b, _ := os.ReadFile(filepath.Join(c.projectsDir(), "proj_bad", "project.json.bad")); string(b) != "{damaged" {
		t.Errorf("the damaged record is not kept: %q", b)
	}
	if good.TestCommand != "make test" || good.Name != "Name proj_good" || good.dir == "" || cap(good.slot) != 1 {
		t.Errorf("a good project came back as %+v", good)
	}
	if bak.TestCommand != "" || bak.Name != "Name proj_bak" {
		t.Errorf("the previous copy came back as %q %q", bak.Name, bak.TestCommand)
	}
	notes := strings.Join(again.recoveredList(), "\n")
	if len(again.recoveredList()) != 2 || !strings.Contains(notes, "project Name proj_bak: project.json was damaged; loaded the previous copy, so the last change may be missing. The damaged file is kept as projects/proj_bak/project.json.damaged.") ||
		!strings.Contains(notes, "project proj_bad: project.json could not be read") {
		t.Errorf("the recovery notes say:\n%s", notes)
	}
	if again.getProject("") != nil {
		t.Error("no id found a project")
	}
}

// A link in a cloned repository is made a plain file at start, too (it may have come from an older version).
func TestProjectsLoadFlattensClonedLinks(t *testing.T) {
	c := testController(t)
	secret := filepath.Join(t.TempDir(), "secret.txt")
	writeAt(t, secret, "a file of the controller")
	for _, id := range []string{"proj_git", "proj_plain"} {
		p := testProjectIn(t, c, id, id)
		if id == "proj_git" {
			p.GitURL = "https://git.example.com/x.git"
		}
		p.save()
		if err := os.Symlink(secret, filepath.Join(p.repoDir(), "link.txt")); err != nil {
			t.Skip("no links here")
		}
		os.MkdirAll(filepath.Join(p.repoDir(), ".git"), 0o755)
		os.Symlink(secret, filepath.Join(p.repoDir(), ".git", "link.txt"))
	}
	c.loadProjects()
	if got := textAt(filepath.Join(c.projects["proj_git"].repoDir(), "link.txt")); got != secret {
		t.Errorf("the link in the cloned repository reads %q, want its target as text", got)
	}
	if st, err := os.Lstat(filepath.Join(c.projects["proj_git"].repoDir(), ".git", "link.txt")); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Error("git's own folder was changed")
	}
	if got := textAt(secret); got != "a file of the controller" {
		t.Errorf("the file behind the link was changed: %q", got)
	}
}

func TestProjectDefaultsForATask(t *testing.T) {
	yes, no := true, false
	p := &Project{Planner: "node:a", Review: &no, FixRounds: 2, TestMinutes: 7, NodeLabel: "fast"}
	got := p.applyDefaults(createReq{})
	if got.Planner != "node:a" || got.Review == nil || *got.Review || got.FixRounds != 2 || got.TestMinutes != 7 || got.NodeLabel != "fast" {
		t.Errorf("the project's defaults gave %+v", got)
	}
	got = p.applyDefaults(createReq{Planner: "claude", Review: &yes, FixRounds: 5, TestMinutes: 9, NodeLabel: "big"})
	if got.Planner != "claude" || !*got.Review || got.FixRounds != 5 || got.TestMinutes != 9 || got.NodeLabel != "big" {
		t.Errorf("the request's own choices became %+v", got)
	}
}

func TestProjectSettingsAreAllSaved(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	origin := filepath.Join(t.TempDir(), "x.git")
	id := func(body string) string {
		var out struct{ ID string }
		json.Unmarshal([]byte(g.want(t, 200, "POST", "/api/projects", body, "sB")), &out)
		return out.ID
	}(`{"name":"  Shed  "}`)
	p := c.getProject(id)
	if p == nil || p.Name != "Shed" || p.Owner != "uB" || p.Created.IsZero() {
		t.Fatalf("the new project is %+v", p)
	}
	p.GitURL, p.GitBranch = origin, "work"
	g.want(t, 200, "POST", "/api/projects/"+id, `{"planner":" node:n ","review":false,"test_command":" make test ","format_command":" gofmt -l . ","agent_commands":"ask_all",
		"fix_rounds":99,"test_minutes":500,"node_label":"Big GPU","instructions":"Use tabs.","git_branch":" next ","git_user":" bot ","git_token":" tok-1 ","git_ssh_key":"KEY",
		"git_push":true,"git_pr":true,"pinned":true}`, "sB")
	check := func(when string, p *Project) {
		t.Helper()
		if p.Planner != "node:n" || p.Review == nil || *p.Review || p.TestCommand != "make test" || p.FormatCommand != "gofmt -l ." || p.AgentCommands != "ask_all" ||
			p.FixRounds != 8 || p.TestMinutes != 120 || p.NodeLabel != "big-gpu" || p.Instructions != "Use tabs." || p.GitBranch != "next" || p.GitUser != "bot" || !p.GitPush || !p.GitPR || !p.Pinned {
			t.Errorf("%s the project is %+v", when, p)
		}
		if tok, err := c.decrypt(p.GitTokenEnc); err != nil || tok != "tok-1\n" {
			t.Errorf("%s the token is %q (%v)", when, tok, err)
		}
		if key, _ := c.decrypt(p.GitKeyEnc); key != "KEY\n" {
			t.Errorf("%s the key is %q", when, key)
		}
	}
	check("after the change", p)
	if b := textAt(filepath.Join(p.dir, "project.json")); strings.Contains(b, "tok-1") {
		t.Error("the token is readable in project.json")
	}
	again := &Controller{dataDir: c.dataDir}
	again.loadProjects()
	check("after a restart", again.projects[id])

	// Empty boxes keep the secrets; a dash removes them. An empty branch name keeps the branch.
	g.want(t, 200, "POST", "/api/projects/"+id, `{"git_token":"","git_ssh_key":"","git_branch":" ","name":"  "}`, "sB")
	check("after empty boxes", p)
	if p.Name != "Shed" {
		t.Errorf("an empty name renamed the project to %q", p.Name)
	}
	g.want(t, 200, "POST", "/api/projects/"+id, `{"git_token":"-"}`, "sB")
	if p.GitTokenEnc != "" || p.GitKeyEnc == "" {
		t.Error("a dash in the token box must remove the token and only that")
	}
	var says []string
	for _, e := range p.Events {
		says = append(says, e.Text)
	}
	if all := strings.Join(says, "|"); !strings.Contains(all, "Planner changed to node:n") || !strings.Contains(all, "Updated project instructions") {
		t.Errorf("the project's notices: %s", all)
	}
	g.want(t, 200, "POST", "/api/projects/"+id, `{"planner":""}`, "sB")
	if e := p.Events[len(p.Events)-1].Text; e != "Planner changed to the default" {
		t.Errorf("the last notice is %q", e)
	}

	// Refused changes leave everything as it was.
	for _, bad := range []string{`{"git_branch":"a..b","test_command":"x"}`, `{"git_branch":"-x","test_command":"x"}`, `{`} {
		g.want(t, 400, "POST", "/api/projects/"+id, bad, "sB")
	}
	if p.GitBranch != "next" || p.TestCommand != "make test" {
		t.Errorf("a refused change was kept: %q %q", p.GitBranch, p.TestCommand)
	}
	plain := testProjectIn(t, c, "proj_plain", "Plain")
	plain.Owner = "uB"
	for _, bad := range []string{`{"git_push":true}`, `{"git_pr":true}`} {
		if s := g.want(t, 400, "POST", "/api/projects/proj_plain", bad, "sB"); !strings.Contains(s, "pushing needs a git URL") {
			t.Errorf("push without a git URL says %s", s)
		}
	}
	for body, want := range map[string]string{`{"name":" "}`: "give the project a name", `{`: "give the project a name", `{"name":"x","git_push":true}`: "pushing needs a git URL", `{"name":"x","git_pr":true}`: "pushing needs a git URL"} {
		if s := g.want(t, 400, "POST", "/api/projects", body, "sB"); !strings.Contains(s, want) {
			t.Errorf("creating with %s says %s", body, s)
		}
	}
	if d, _ := os.ReadDir(c.projectsDir()); len(d) != 2 {
		t.Errorf("refused projects left folders behind: %d", len(d))
	}
	g.want(t, 404, "POST", "/api/projects/proj_nope", `{}`, "sB")
	for _, m := range []string{"POST /api/projects/inbox", "DELETE /api/projects/inbox", "POST /api/projects/inbox/duplicate"} {
		method, path, _ := strings.Cut(m, " ")
		if w := g.call(method, path, "{}", "sB"); w.Code < 400 {
			t.Errorf("%s: HTTP %d, the Inbox cannot be changed", m, w.Code)
		}
	}
}

// What a list shows to the owner, to people it is shared with, and in what order.
func TestProjectListForEachPerson(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	b := testProjectIn(t, c, "proj_b", "beta")
	a := testProjectIn(t, c, "proj_a", "Alpha")
	z := testProjectIn(t, c, "proj_c", "Zulu")
	b.Owner, a.Owner, z.Owner = "uB", "uB", "uC"
	a.Members = []ProjectMember{{UserID: "uC", Role: shareUse}}
	a.GitURL, a.GitUser, a.GitTokenEnc, a.GitKeyEnc, a.GitPush, a.GitPR = "https://git.example.com/x.git", "bot", "enc", "enc", true, true
	writeAt(t, filepath.Join(a.repoDir(), "one.txt"), "1")
	writeAt(t, filepath.Join(a.repoDir(), "two.txt"), "2")
	gapTask(t, c, a, "task_b1", "uB", "done")
	gapTask(t, c, a, "task_b2", "uB", "done")
	gapTask(t, c, a, "task_c1", "uC", "done")

	names := func(vs []projectView) (s string) {
		for _, v := range vs {
			s += v.Name + " "
		}
		return s
	}
	mine := c.projectViews("uB")
	if names(mine) != "Alpha beta " {
		t.Fatalf("Bea sees %q", names(mine))
	}
	if v := mine[0]; v.Role != "owner" || v.SharedBy != "" || !v.GitToken || !v.GitKey || v.GitUser != "bot" || !v.GitPush || !v.GitPR || v.SharedWith != 1 || v.Tasks != 2 || v.Files != 2 {
		t.Errorf("the owner sees %+v", v)
	}
	theirs := c.projectViews("uC")
	if names(theirs) != "Alpha Zulu " {
		t.Fatalf("Cal sees %q", names(theirs))
	}
	if v := theirs[0]; v.Role != "use" || v.SharedBy != "Bea" || v.GitToken || v.GitKey || v.GitUser != "" || v.GitPush || v.GitPR || v.SharedWith != 0 || v.Tasks != 1 {
		t.Errorf("a person it is shared with sees %+v", v)
	}
}

func TestProjectDuplicateKeepsEverySetting(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	no := false
	p := testProjectIn(t, c, "proj_a", "Shed")
	p.Owner, p.Review, p.Planner, p.TestCommand, p.FormatCommand, p.FixRounds, p.TestMinutes, p.NodeLabel, p.Instructions, p.AgentCommands = "uB", &no, "node:n", "t", "f", 3, 4, "fast", "Rules.", "ask_all"
	writeAt(t, filepath.Join(p.repoDir(), "a", "b.txt"), "text")
	var out struct{ ID, Name string }
	json.Unmarshal([]byte(g.want(t, 200, "POST", "/api/projects/proj_a/duplicate", "", "sB")), &out)
	cp := c.getProject(out.ID)
	if cp == nil || cp.Name != "Shed (copy)" || cp.Review == nil || *cp.Review || cp.Review == p.Review || cp.Planner != "node:n" || cp.TestCommand != "t" || cp.FormatCommand != "f" || cp.FixRounds != 3 ||
		cp.TestMinutes != 4 || cp.NodeLabel != "fast" || cp.Instructions != "Rules." || cp.AgentCommands != "ask_all" {
		t.Fatalf("the copy is %+v", cp)
	}
	if cp.dir != filepath.Join(c.projectsDir(), cp.ID) || textAt(filepath.Join(cp.repoDir(), "a", "b.txt")) != "text" {
		t.Errorf("the copy's files are not in its own folder %s", cp.dir)
	}
	g.want(t, 400, "POST", "/api/projects/proj_a/duplicate", "{", "sB")
	g.want(t, 404, "POST", "/api/projects/proj_x/duplicate", "{}", "sB")
	for in, want := range map[string]string{"a": "a (copy)", "a (copy)": "a (copy 2)", "a (copy 2)": "a (copy 3)", "a (copy 10)": "a (copy 11)", "a (copy 1)": "a (copy 1) (copy)", "a (copy x)": "a (copy x) (copy)", "a (copy 3": "a (copy 3 (copy)"} {
		if got := copyName(in); got != want {
			t.Errorf("copyName(%q) = %q, want %q", in, got, want)
		}
	}
	// A copy that cannot be written leaves nothing behind and says so.
	n := len(c.projects)
	os.Remove(filepath.Join(p.repoDir(), "a", "b.txt"))
	repair := breakDisk(t, c)
	g.want(t, 500, "POST", "/api/projects/proj_a/duplicate", "{}", "sB")
	if len(c.projects) != n {
		t.Error("a project that could not be saved is listed")
	}
	os.RemoveAll(c.dataDir)
	repair()
}

func TestProjectDownloadIsNamedAfterIt(t *testing.T) {
	g := newChatRig(t)
	p := testProjectIn(t, g.c, "proj_a", "Garden Shed")
	p.Owner = "uB"
	writeAt(t, filepath.Join(p.repoDir(), "plan.txt"), "four walls")
	for name, want := range map[string]string{"Garden Shed": "garden-shed.zip", "日本": "download.zip\"; filename*=UTF-8''%E6%97%A5%E6%9C%AC.zip"} {
		p.Name = name
		w := g.call("GET", "/api/projects/proj_a/download", "", "sB")
		zr, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
		if err != nil || len(zr.File) != 1 || zr.File[0].Name != "plan.txt" {
			t.Fatalf("the download is not the project's files: %v", err)
		}
		if got := w.Header().Get("Content-Disposition"); got != strings.TrimSuffix(`attachment; filename="`+want, `"`)+`"` && got != `attachment; filename="`+want {
			t.Errorf("%s is offered as %s", name, got)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(p.dir, "download-*")); len(left) != 0 {
		t.Errorf("downloads left behind: %v", left)
	}
}

func TestProjectDeleteTakesEverythingWithIt(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	p, other := testProjectIn(t, c, "proj_a", "Shed"), testProjectIn(t, c, "proj_b", "Other")
	p.Owner, other.Owner = "uB", "uB"
	tk, keep := gapTask(t, c, p, "task_1", "uB", "done"), gapTask(t, c, other, "task_2", "uB", "done")
	s, err := c.projectStash(p, true)
	if err != nil {
		t.Fatal(err)
	}
	ch := g.start(t, `{"text":"hello","project_id":"proj_a"}`, "sB")
	free := g.start(t, `{"text":"hello"}`, "sB")
	c.recordSpendFor("claude", "task_1", "Title", "Claude", &llmResponse{CostUSD: 1})
	c.recordSpendFor("claude", "projchat_proj_a", "Shed", "Claude", &llmResponse{CostUSD: 1})

	tk.Status = "running"
	g.want(t, 409, "DELETE", "/api/projects/proj_a", "", "sB")
	if c.getProject("proj_a") == nil || textAt(filepath.Join(tk.dir)) == "(no such file or directory)" {
		t.Fatal("a refused delete took something")
	}
	tk.Status = "done"
	var out struct {
		OK      bool
		Tasks   int
		Archive bool
	}
	json.Unmarshal([]byte(g.want(t, 200, "DELETE", "/api/projects/proj_a", "", "sB")), &out)
	if !out.OK || out.Tasks != 1 || out.Archive {
		t.Errorf("the delete answered %+v", out)
	}
	for _, dir := range []string{p.dir, tk.dir} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("%s is still there", dir)
		}
	}
	if c.getProject("proj_a") != nil || c.getTask("task_1") != nil || c.stashGet(s.ID) != nil || c.getChat(ch.ID) != nil {
		t.Error("something of the project is still listed")
	}
	if c.getProject("proj_b") == nil || c.getTask("task_2") != keep || c.getChat(free.ID) == nil {
		t.Error("something of another project was deleted")
	}
	tk.mu.Lock()
	gone := tk.deleted
	tk.mu.Unlock()
	if !gone {
		t.Error("the task was not retired, so a late save could bring its folder back")
	}
	l := c.spendLedger()
	l.mu.Lock()
	for _, m := range l.Months {
		for id, ts := range m.Tasks {
			if !ts.Deleted {
				t.Errorf("the Usage page still links to %s", id)
			}
		}
	}
	l.mu.Unlock()
	g.want(t, 404, "DELETE", "/api/projects/proj_a", "", "sB")
}

func TestProjectDeleteCanKeepTheFiles(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	p := testProjectIn(t, c, "proj_a", "Tom & Ann's: shed")
	p.Owner = "uB"
	t1, t2, t3 := gapTask(t, c, p, "task_1", "uB", "done"), gapTask(t, c, p, "task_2", "uB", "failed"), gapTask(t, c, p, "task_3", "uB", "done")
	writeAt(t, filepath.Join(p.artifactsDir(), "up.txt"), "uploaded")
	writeAt(t, filepath.Join(t1.artifactsDir(), "r.txt"), "result 1")
	writeAt(t, filepath.Join(t2.artifactsDir(), "r.txt"), "result 2")
	s, err := c.projectStash(p, true)
	if err != nil {
		t.Fatal(err)
	}
	arch := filepath.Join(c.dataDir, "archive", "projects", "Tom-Ann-s-shed-proj_a")

	// One task's files cannot be moved: nothing may be deleted. Before, the move's error was ignored and the files were lost.
	writeAt(t, filepath.Join(arch, "task-task_2"), "in the way")
	if msg := g.want(t, 500, "DELETE", "/api/projects/proj_a?artifacts=archive", "", "sB"); !strings.Contains(msg, "could not archive the files, so the project was not deleted") {
		t.Errorf("the failed archive says %s", msg)
	}
	if c.getProject("proj_a") == nil || c.getTask("task_1") == nil || c.getTask("task_2") == nil || textAt(filepath.Join(t2.artifactsDir(), "r.txt")) != "result 2" {
		t.Fatal("a failed archive deleted something")
	}
	// What was moved before the failure is back in its place, so the project still works and a retry finds it.
	if textAt(filepath.Join(p.artifactsDir(), "up.txt")) != "uploaded" || textAt(filepath.Join(t1.artifactsDir(), "r.txt")) != "result 1" {
		t.Error("a failed archive kept some of the files")
	}
	os.Remove(filepath.Join(arch, "task-task_2"))
	if msg := g.want(t, 200, "DELETE", "/api/projects/proj_a?artifacts=archive", "", "sB"); !strings.Contains(msg, `"archive":true`) || !strings.Contains(msg, `"tasks":3`) {
		t.Errorf("the delete answered %s", msg)
	}
	for f, want := range map[string]string{"uploads/up.txt": "uploaded", "task-task_1/r.txt": "result 1", "task-task_2/r.txt": "result 2", "task-task_3": "(no such file or directory)"} {
		if got := textAt(filepath.Join(arch, f)); got != want {
			t.Errorf("the archive's %s reads %q, want %q", f, got, want)
		}
	}
	if _, err := os.Stat(t3.dir); !os.IsNotExist(err) {
		t.Error("a task's folder is still there")
	}
	if s = c.stashGet(s.ID); s == nil || s.ProjectID != "" || s.Name != "Archived: Tom & Ann's: shed" {
		t.Errorf("the project's collection became %+v", s)
	}
	for in, want := range map[string]string{"": "p1", "日本": "p1", "a  b": "a-b-p1", "--A_z-09": "A_z-09-p1", strings.Repeat("x", 41): strings.Repeat("x", 40) + "-p1", "é!a!": "a-p1", "../../etc": "etc-p1"} {
		if got := archiveName(in, "p1"); got != want {
			t.Errorf("archiveName(%q) = %q, want %q", in, got, want)
		}
	}
}

// gitProject is a project cloned from a bare repository with one commit on main.
func gitProject(t *testing.T, c *Controller, id, branch string) (*Project, string) {
	t.Helper()
	seed := t.TempDir()
	gitT(t, seed, "init", "-q", "-b", "main")
	writeAt(t, filepath.Join(seed, "README.md"), "hello\n")
	gitT(t, seed, "add", "-A")
	gitT(t, seed, "commit", "-q", "-m", "init")
	bare := filepath.Join(t.TempDir(), "remote.git")
	gitT(t, seed, "clone", "-q", "--bare", seed, bare)
	p := testProjectIn(t, c, id, id)
	os.Remove(p.repoDir())
	p.GitURL, p.GitBranch = bare, branch
	if err := c.cloneProject(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	return p, bare
}

func taskEvents(tk *Task) string {
	tk.mu.Lock()
	defer tk.mu.Unlock()
	var out []string
	for _, m := range tk.Messages {
		if m.Kind == "event" {
			out = append(out, m.Text)
		}
	}
	return strings.Join(out, "\n")
}

func TestGitRoundSaysWhatHappened(t *testing.T) {
	c := testController(t)
	p, bare := gitProject(t, c, "proj_a", "")
	if p.GitBranch != defaultGitBranch || p.GitBase != "main" {
		t.Fatalf("branch %q, base %q", p.GitBranch, p.GitBase)
	}
	if cur := gitT(t, p.repoDir(), "branch", "--show-current"); cur != defaultGitBranch {
		t.Fatalf("the clone is on branch %q", cur)
	}
	round := func(tk *Task, file string) string {
		t.Helper()
		before := len(taskEvents(tk))
		if file != "" {
			writeAt(t, filepath.Join(p.repoDir(), file), file)
		}
		c.exportRound(tk, p)
		return strings.TrimSpace(taskEvents(tk)[before:])
	}
	remote := func() string { return gitT(t, bare, "branch", "--list", defaultGitBranch) }
	tk := gapTask(t, c, p, "task_1", "", "done")
	tk.Prompt = strings.Repeat("ä", 60) + "\nsecond line " + strings.Repeat("ü", 3000)
	if got := round(tk, ""); got != "Git export: nothing changed this round, so no commit." {
		t.Errorf("an empty round says %q", got)
	}
	if got := round(tk, "a.txt"); !strings.HasPrefix(got, "Committed ") || !strings.HasSuffix(got, " to branch "+defaultGitBranch+" (push is off for this project).") {
		t.Errorf("a round without push says %q", got)
	}
	if remote() != "" {
		t.Error("it was pushed with push off")
	}
	msg := gitT(t, p.repoDir(), "log", "-1", "--format=%B")
	if title, body, _ := strings.Cut(msg, "\n\n"); title != strings.Repeat("ä", 36)+"…" || !strings.HasPrefix(body, strings.Repeat("ä", 60)+"\nsecond line ü") || !strings.HasSuffix(body, "ü…\n\nOutpost task task_1, round 1") {
		t.Errorf("the commit message is %q", msg)
	}
	if author := gitT(t, p.repoDir(), "log", "-1", "--format=%an"); author != "Outpost" {
		t.Errorf("the commit is by %q", author)
	}

	// The next round's request names its commit.
	tk.Round = 2
	tk.Messages = append(tk.Messages, TaskMessage{Role: "user", Kind: "text", Round: 1, Text: "old"}, TaskMessage{Role: "user", Kind: "text", Round: 2, Text: "edited away", Superseded: true},
		TaskMessage{Role: "user", Kind: "answer", Round: 2, Text: "an answer"}, TaskMessage{Role: "assistant", Kind: "text", Round: 2, Text: "a reply"},
		TaskMessage{Role: "user", Kind: "text", Round: 2, Text: "Paint it"}, TaskMessage{Role: "user", Kind: "text", Round: 2, Text: "and also"})
	p.GitPush = true
	if got := round(tk, "b.txt"); !strings.HasSuffix(got, " and pushed it to branch "+defaultGitBranch+".") {
		t.Errorf("a pushed round says %q", got)
	}
	if msg := gitT(t, p.repoDir(), "log", "-1", "--format=%B"); msg != "Paint it\n\nOutpost task task_1, round 2" {
		t.Errorf("the second commit message is %q", msg)
	}
	if remote() == "" || p.LastPush == "" || !strings.Contains(textAt(filepath.Join(p.dir, "project.json")), p.LastPush) {
		t.Error("the push is not there, or not remembered")
	}

	// The owner's git sign-in is never used for another person's task.
	p.Owner = "uB"
	pushed := gitT(t, bare, "rev-parse", defaultGitBranch)
	other := gapTask(t, c, p, "task_2", "uC", "done")
	for _, pr := range []bool{false, true} {
		p.GitPush, p.GitPR = !pr, pr
		if got := round(other, fmt.Sprintf("c%v.txt", pr)); !strings.HasSuffix(got, "Not pushed: only the project owner's tasks push to git.") {
			t.Errorf("another person's round says %q", got)
		}
	}
	if gitT(t, bare, "rev-parse", defaultGitBranch) != pushed {
		t.Error("another person's task was pushed")
	}
	p.GitPush, p.GitPR = true, false
	os.Rename(bare, bare+".gone")
	mine := gapTask(t, c, p, "task_3", "uB", "done")
	if got := round(mine, "d.txt"); !strings.Contains(got, "but the push failed: git push failed: ") {
		t.Errorf("a failed push says %q", got)
	}
}

func TestGitClonePicksUpAnExistingBranch(t *testing.T) {
	c := testController(t)
	p, bare := gitProject(t, c, "proj_a", "work")
	tk := gapTask(t, c, p, "task_1", "", "done")
	p.GitPush = true
	writeAt(t, filepath.Join(p.repoDir(), "new.txt"), "earlier work")
	c.exportRound(tk, p)
	q := testProjectIn(t, c, "proj_b", "again")
	os.Remove(q.repoDir())
	q.GitURL, q.GitBranch = bare, "work"
	if err := c.cloneProject(context.Background(), q); err != nil {
		t.Fatal(err)
	}
	if textAt(filepath.Join(q.repoDir(), "new.txt")) != "earlier work" || gitT(t, q.repoDir(), "branch", "--show-current") != "work" {
		t.Error("the branch that was already on the remote was not checked out")
	}
	r := testProjectIn(t, c, "proj_c", "bad")
	for _, bad := range []struct{ url, branch, want string }{{bare, "a b", "branch name is not valid"}, {bare + ".none", "ok", "git clone failed"}, {"-uhoh", "ok", "must start with https://"}} {
		r.GitURL, r.GitBranch = bad.url, bad.branch
		if err := c.cloneProject(context.Background(), r); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("cloning %q on %q: %v, want %q", bad.url, bad.branch, err, bad.want)
		}
	}
}

func TestGitBranchNames(t *testing.T) {
	for _, ok := range []string{"main", "feature/x", "v1.2", strings.Repeat("a", 200)} {
		if !validBranch(ok) {
			t.Errorf("%q was refused", ok)
		}
	}
	for _, bad := range []string{"", strings.Repeat("a", 201), "a b", "-x", "/x", "x/", "x.", "x.lock", "a..b", "a//b", "a~1", "a:b", "a\nb"} {
		if validBranch(bad) {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// What git says never carries the token, and a missing sign-in is explained.
func TestGitMessagesHideTheToken(t *testing.T) {
	c := testController(t)
	p, _ := gitProject(t, c, "proj_a", "work")
	enc, err := c.encrypt("tok-sekret\n")
	if err != nil {
		t.Fatal(err)
	}
	p.GitTokenEnc = enc
	out, err := c.git(context.Background(), p, p.repoDir(), "rev-parse", "--verify", "tok-sekret")
	if err == nil || strings.Contains(out+err.Error(), "tok-sekret") {
		t.Errorf("git said %q, %v", out, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 0)
	defer cancel()
	if _, err := c.git(ctx, p, p.repoDir(), "status"); err == nil || err.Error() != "git status timed out" {
		t.Errorf("a cut-off git command says %v", err)
	}
	if got := lastGitLines("a\nb\nc\nd\n", 3); got != "b | c | d" {
		t.Errorf("the last lines are %q", got)
	}
	if got := lastGitLines("a\nb\nc", 3); got != "a | b | c" {
		t.Errorf("three lines are %q", got)
	}
	// The key is given to ssh from a private file that is gone afterwards.
	kenc, _ := c.encrypt("PRIVATE KEY\n")
	p.GitTokenEnc, p.GitKeyEnc = "", kenc
	t.Setenv("TMPDIR", t.TempDir())
	if err := os.WriteFile(filepath.Join(p.dir, "env.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := c.git(context.Background(), p, p.repoDir(), "status"); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(os.Getenv("TMPDIR"), "outpost-key-*")); len(left) != 0 {
		t.Errorf("the ssh key was left on disk: %v", left)
	}
	env := strings.Join(gitEnv(nil, t.TempDir(), "", "tok", ""), "\n")
	if !strings.Contains(env, "Authorization: Basic eC1hY2Nlc3MtdG9rZW46dG9r") { // x-access-token:tok
		t.Error("a token without a user name must go out as x-access-token")
	}
	allowLocalGit = false
	if env := strings.Join(gitEnv(nil, t.TempDir(), "", "", ""), "\n"); !strings.Contains(env, "GIT_ALLOW_PROTOCOL=https:ssh\n") || strings.Contains(env, "Authorization") {
		t.Errorf("without a token the environment is\n%s", env)
	}
}

func TestPullRequestAfterAPush(t *testing.T) {
	c := testController(t)
	var mu sync.Mutex
	var got []string
	status, answer := 201, `{"html_url":"https://github.com/o/r/pull/7"}`
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		if r.Method == "POST" {
			got = append(got, r.URL.Path+" "+r.Header.Get("Authorization")+" "+r.Header.Get("User-Agent")+" "+r.Header.Get("Accept")+" "+string(b))
		}
		w.WriteHeader(status)
		io.WriteString(w, answer)
	}))
	defer gh.Close()
	t.Setenv("OUTPOST_GITHUB_API", gh.URL)
	enc, _ := c.encrypt(" tok-sekret \n")
	p := testProjectIn(t, c, "proj_a", "Shed")
	p.GitURL, p.GitBranch, p.GitBase, p.GitTokenEnc = "git@github.com:o/r.git", "work", "main", enc
	open := func() (string, error) {
		return c.openPullRequest(context.Background(), p, "Paint it\nred", "task_1")
	}
	u, err := open()
	if err != nil || u != "https://github.com/o/r/pull/7" {
		t.Fatalf("opened %q, %v", u, err)
	}
	if len(got) != 1 || got[0] != "/repos/o/r/pulls Bearer tok-sekret outpost/"+Version+` application/vnd.github+json {"base":"main","body":"Opened by Outpost for task task_1.\n\nPaint it\nred","head":"work","title":"Paint it"}` {
		t.Errorf("GitHub was asked %v", got)
	}
	status, answer = 422, `{"message":"A pull request already exists for o:work."}`
	if u, err := open(); u != "" || err != nil {
		t.Errorf("an open pull request gave %q, %v", u, err)
	}
	status, answer = 422, `{"message":"no commits for tok-sekret"}`
	if _, err := open(); err == nil || !strings.Contains(err.Error(), "no commits for ***") {
		t.Errorf("a refusal says %v", err)
	}
	status, answer = 404, `{"message":"already exists"}`
	if _, err := open(); err == nil {
		t.Error("a 404 was taken for success")
	}
	for _, bad := range []struct {
		url, base, tok, want string
	}{{"https://git.example.com/o/r", "main", enc, "only github.com remotes"}, {"https://github.com/o/r", "main", "", "needs an HTTPS token"}, {"https://github.com/o/r", "work", enc, "default branch"}} {
		p.GitURL, p.GitBase, p.GitTokenEnc = bad.url, bad.base, bad.tok
		if _, err := open(); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	for in, want := range map[string]string{"https://github.com/o/r.git": "o/r", "https://www.github.com/o/r/": "o/r", " git@github.com:o/r.git ": "o/r", "https://github.com/o": "", "https://github.com/o/": "", "https://github.com//r": "",
		"https://github.com/o/r/x": "", "https://github.com.example.com/o/r": "", "git@example.com:o/r.git": ""} {
		if g, ok := githubRepoOf(in); g != want || ok != (want != "") {
			t.Errorf("githubRepoOf(%q) = %q, %v", in, g, ok)
		}
	}
}
