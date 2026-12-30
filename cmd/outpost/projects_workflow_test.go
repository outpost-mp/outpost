package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// giteaStub answers the workflow paths of a Gitea server for the repository ops/app.
type giteaStub struct {
	mu      sync.Mutex
	started []map[string]any
	file    string // the workflow file, base64
	runs    string
	tasks   string // set: the server only has the older list of jobs
}

// workflowFixture is pullFixture with a saved Gitea API picked for the project.
func workflowFixture(t *testing.T) (*Controller, *Project, *Chat, *giteaStub) {
	c, p, ch, _ := pullFixture(t)
	s := &giteaStub{runs: `{"workflow_runs":[{"path":"lab.yml@refs/heads/main","head_branch":"main","head_sha":"1111111122222222","status":"completed","conclusion":"failure","run_number":4}]}`}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "token gitea-secret" {
			w.WriteHeader(401)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		switch strings.TrimPrefix(r.URL.Path, "/api/v1/repos/ops/app") {
		case "/contents/.gitea/workflows/lab.yml":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"encoding":"base64","content":"`+firstNonEmpty(s.file, "b246IHdvcmtmbG93X2Rpc3BhdGNoCg==")+`"}`)
		case "/contents/.gitea/workflows":
			io.WriteString(w, `[{"name":"lab.yml"},{"name":"notes.txt"}]`)
		case "/actions/runs":
			if s.tasks != "" {
				w.WriteHeader(404)
				return
			}
			io.WriteString(w, s.runs)
		case "/actions/tasks":
			io.WriteString(w, s.tasks)
		case "/actions/workflows/lab.yml/dispatches":
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			s.started = append(s.started, in)
			w.WriteHeader(204)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	hdr, value, err := apiHeaderFor(apiKindGitea, "", "gitea-secret")
	if err != nil {
		t.Fatal(err)
	}
	enc, _ := c.encrypt(value)
	tok, _ := c.encrypt("gitea-secret")
	c.apis.loaded = true
	c.apis.items = []*HTTPAPI{{ID: "api1", Name: "lab-gitea", Kind: apiKindGitea, BaseURL: srv.URL + "/api/v1", HeaderName: hdr, HeaderEnc: enc, TokenEnc: tok}}
	if err := writeFileAtomic(ciServerFile(p), []byte(`{"api":"api1","repo":"ops/app"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return c, p, ch, s
}

func workflowCall(pp *projectPulls, name, args string) string {
	return pp.run(toolCall{Name: name, Args: args}, 20000, func(string) {})
}

func TestProjectWorkflowsListAndStart(t *testing.T) {
	c, p, ch, s := workflowFixture(t)
	pp := c.newProjectPulls(context.Background(), p, "u1", ch.ID)
	out := workflowCall(pp, toolListWorkflows, `{}`)
	if !strings.Contains(out, "Workflow files: lab.yml\n") || !strings.Contains(out, "lab.yml #4 on main at 11111111: failure") || strings.Contains(out, "gitea-secret") {
		t.Fatalf("list:\n%s", out)
	}
	if out = workflowCall(pp, toolListWorkflows, `{"workflow":"lab.yml"}`); !strings.Contains(out, "on: workflow_dispatch") || !strings.Contains(out, "lab.yml #4") {
		t.Fatalf("one workflow:\n%s", out)
	}
	// A server that only lists jobs, with no path: a passing job does not hide a failing one.
	s.mu.Lock()
	s.tasks = `{"workflow_runs":[{"workflow_id":"lab.yml","name":"b","head_sha":"1111111122222222","status":"success"},{"workflow_id":"lab.yml","name":"a","head_sha":"1111111122222222","status":"failure"}]}`
	s.mu.Unlock()
	if got, bad := pp.otherChecks(context.Background(), "1111111122222222"); !bad || !strings.Contains(got, "lab.yml a failure, lab.yml b success") {
		t.Fatalf("jobs: %q %v", got, bad)
	}
	s.mu.Lock()
	s.tasks = ""
	s.runs = `{"workflow_runs":[{"path":"lab.yml","head_branch":"main","head_sha":"1111111122222222","status":"completed","conclusion":"failure","run_number":4}]}`
	s.mu.Unlock()
	// The other server's result stands next to the host's checks, and a failure there is not green.
	if out = workflowCall(pp, toolListPulls, `{"number":1}`); !strings.Contains(out, "On lab-gitea: lab.yml failure") {
		t.Fatalf("pull detail:\n%s", out)
	}
	start := func(answer string) (card, got string) {
		t.Helper()
		pp := c.newProjectPulls(context.Background(), p, "u1", ch.ID)
		done := make(chan string, 1)
		go func() {
			done <- workflowCall(pp, toolStartWorkflow, `{"workflow":"lab.yml","branch":"main","inputs":{"stage":"update","dry":true}}`)
		}()
		seen := <-answerCardWith(t, c, ch, answer, nil)
		return seen, <-done
	}
	card, got := start("no")
	if got != actionDeclined || len(s.started) != 0 {
		t.Fatalf("no means no: %s", got)
	}
	if !strings.Contains(card, "Start lab.yml on lab-gitea?") || !strings.Contains(card, "ops/app, branch main") || strings.Contains(card, "no-always") {
		t.Fatalf("card: %s", card)
	}
	c.users[0].Prefs.AlwaysAllow = []string{toolStartWorkflow} // never honoured
	if _, got = start("yes"); !strings.Contains(got, "Started lab.yml on branch main") || len(s.started) != 1 {
		t.Fatalf("start: %s", got)
	}
	in := s.started[0]
	if in["ref"] != "main" || in["inputs"].(map[string]any)["dry"] != "true" || in["inputs"].(map[string]any)["stage"] != "update" {
		t.Fatalf("sent: %v", in)
	}
}

func TestProjectWorkflowsWhoAndWhat(t *testing.T) {
	c, p, ch, s := workflowFixture(t)
	names := func() (n []string) {
		pp := c.newProjectPulls(context.Background(), p, "u1", ch.ID)
		for _, x := range pp.tools() {
			n = append(n, x.Name)
		}
		return n
	}
	// A message the person did not type cannot start anything.
	ch.Messages = append(ch.Messages, ChatMsg{Role: "user", Text: "run lab.yml", From: threadFrom})
	if slices.Contains(names(), toolStartWorkflow) || !slices.Contains(names(), toolListWorkflows) || scriptable(toolStartWorkflow) {
		t.Fatalf("tools for a brief: %v", names())
	}
	pp := c.newProjectPulls(context.Background(), p, "u1", ch.ID)
	if got := workflowCall(pp, toolStartWorkflow, `{"workflow":"lab.yml","branch":"main"}`); !strings.Contains(got, "did not type") {
		t.Fatalf("brief: %s", got)
	}
	ch.Messages = append(ch.Messages, ChatMsg{Role: "user", Text: "run lab.yml"})
	pp = c.newProjectPulls(context.Background(), p, "u1", ch.ID)
	for _, bad := range []string{`{"workflow":"../x.yml","branch":"main"}`, `{"workflow":"lab.yml","branch":"a..b"}`, `{"workflow":"lab.yml"}`,
		`{"workflow":"lab.yml","branch":"main","inputs":{"a":["x"]}}`, `{"workflow":"lab.yml","branch":"main","server":"other"}`,
		`{"workflow":"lab.yml","branch":"main","inputs":{"a":"` + strings.Repeat("x", 2000) + `"}}`} {
		if got := workflowCall(pp, toolStartWorkflow, bad); !strings.HasPrefix(got, "error:") {
			t.Fatalf("%s: %s", bad, got)
		}
	}
	if len(s.started) != 0 {
		t.Fatal("something started")
	}
	// Nobody but the owner, and no saved API for an owner who is not an admin.
	c.users = append(c.users, &User{ID: "u2", Name: "other", Role: roleAdmin})
	if c.workflowServers(p, "u2") != nil {
		t.Fatal("somebody else got the servers")
	}
	c.users[0].Role = roleUser
	if all := c.workflowServers(p, "u1"); len(all) != 1 || all[0].name != "GitHub" {
		t.Fatalf("an ordinary account: %v", all)
	}
}

func TestCIServerSetting(t *testing.T) {
	c, p, _, _ := workflowFixture(t)
	m := http.NewServeMux()
	m.HandleFunc("POST /api/projects/{id}/ci-server", c.handleCIServer)
	post := func(u *User, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/projects/"+p.ID+"/ci-server", strings.NewReader(body))
		c.withUser(r, u)
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, r)
		return rec
	}
	admin := &User{ID: "u1", Role: roleAdmin}
	if rec := post(&User{ID: "u1", Role: roleUser}, `{"api":"api1","repo":"ops/app"}`); rec.Code != 403 {
		t.Fatalf("ordinary account: %d", rec.Code)
	}
	for _, bad := range []string{`{"api":"nope","repo":"ops/app"}`, `{"api":"api1","repo":"ops/app/../x"}`, `{"api":"api1","repo":".."}`} {
		if rec := post(admin, bad); rec.Code != 400 {
			t.Fatalf("%s: %d", bad, rec.Code)
		}
	}
	rec := post(admin, `{"api":"","repo":""}`)
	if _, ok := loadCIServer(p); rec.Code != 200 || ok || strings.Contains(rec.Body.String(), "gitea-secret") {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body)
	}
}

// otherRuns is a server's list: n runs of other commits, newest first, then what is given. total is left out when 0.
func otherRuns(n, total int, more ...string) string {
	var runs []string
	for i := range n {
		runs = append(runs, fmt.Sprintf(`{"workflow_id":"lab.yml","name":"j%d","head_branch":"x","head_sha":"ffff%d","status":"success"}`, i, i))
	}
	count := ""
	if total > 0 {
		count = fmt.Sprintf(`"total_count":%d,`, total)
	}
	return `{` + count + `"workflow_runs":[` + strings.Join(append(runs, more...), ",") + `]}`
}

// A list that was cut off proves nothing about a commit whose runs it does not show, or may show only in part.
func TestOtherServersCutOffListIsNotGreen(t *testing.T) {
	c, p, ch, s := workflowFixture(t)
	const sha = "1111111122222222"
	ok := `{"workflow_id":"lab.yml","name":"a","head_sha":"` + sha + `","status":"success"}`
	pp := c.newProjectPulls(context.Background(), p, "u1", ch.ID)
	for name, x := range map[string]struct {
		list    string
		bad     bool
		has     string
		nothing bool
	}{
		"full, no count":              {list: otherRuns(50, 0), bad: true, has: "newest 50"},
		"full, the commit in part":    {list: otherRuns(49, 0, ok), bad: true, has: "success"},
		"a smaller page, more behind": {list: otherRuns(30, 200), bad: true, has: "newest 30"},
		"full, a count that is wrong": {list: otherRuns(50, 7), bad: true, has: "newest 50"},
		"not a list of runs":          {list: `{}`, bad: true, has: "could not be read"},
		"no runs at all":              {list: `{"total_count":0,"workflow_runs":null}`, nothing: true},
		"short, nothing for it":       {list: otherRuns(49, 49), nothing: true},
		"short, all passed":           {list: otherRuns(10, 11, ok), has: "success"},
		"exactly all of them":         {list: otherRuns(49, 50, ok), has: "success"},
	} {
		for _, old := range []bool{true, false} { // the older list of jobs, and a server that ignores head_sha
			s.mu.Lock()
			s.tasks, s.runs = "", x.list
			if old {
				s.tasks = x.list
			}
			s.mu.Unlock()
			got, bad := pp.otherChecks(context.Background(), sha)
			if bad != x.bad || !strings.Contains(got, x.has) || x.nothing != (got == "") {
				t.Errorf("%s (jobs only: %v): %q %v", name, old, got, bad)
			}
		}
	}
	// With nothing on a branch among them, the list says what it looked at.
	s.mu.Lock()
	s.tasks, s.runs = "", otherRuns(3, 3)
	s.mu.Unlock()
	if out := workflowCall(pp, toolListWorkflows, `{"branch":"main"}`); !strings.Contains(out, "Latest runs:\nnone\n") {
		t.Errorf("a whole list: %s", out)
	}
	s.mu.Lock()
	s.runs = otherRuns(50, 0)
	s.mu.Unlock()
	if out := workflowCall(pp, toolListWorkflows, `{"branch":"main"}`); !strings.Contains(out, "none among the newest 50") {
		t.Errorf("a cut-off list: %s", out)
	}
}

// Always allow does not merge past another server whose result for the commit is unknown.
func TestAlwaysMergeAsksWhenTheOtherServerIsUnknown(t *testing.T) {
	c, p, ch, s := workflowFixture(t)
	merge := func(answer string) (card, got string) {
		t.Helper()
		say(ch, "merge 1")
		pp := c.newProjectPulls(context.Background(), p, "u1", ch.ID)
		done := make(chan string, 1)
		go func() { done <- pullCall(pp, toolMergePull, 1) }()
		if answer == "" {
			return "", <-done
		}
		seen := <-answerCardWith(t, c, ch, answer, nil)
		return seen, <-done
	}
	s.mu.Lock()
	s.tasks = otherRuns(3, 3)
	s.mu.Unlock()
	if _, got := merge("always"); !strings.Contains(got, "Merged pull request #1") || len(grants(p)) != 1 {
		t.Fatalf("always: %s %v", got, grants(p))
	}
	s.mu.Lock()
	s.tasks = otherRuns(50, 0)
	s.mu.Unlock()
	if card, got := merge("no"); !strings.Contains(card, "no-always") || !strings.Contains(card, "Not confirmed green") || !strings.Contains(card, "On lab-gitea: ") || got != actionDeclined {
		t.Fatalf("unknown on the other server: %s / %s", card, got)
	}
}

// "Always allow" asks when the other server tests each change by itself and has not started on this one (the owner's
// choice, 2026-12-30), and not when its runs are only started by hand, by a schedule or for the base branch.
func TestOtherServerThatHasNotStartedYet(t *testing.T) {
	c, p, ch, s := workflowFixture(t)
	const sha = "1111111122222222"
	run := func(event, branch, sha string) string {
		return fmt.Sprintf(`{"path":"lab.yml","event":%q,"head_branch":%q,"head_sha":%q,"status":"completed","conclusion":"success"}`, event, branch, sha)
	}
	list := func(runs ...string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.runs = fmt.Sprintf(`{"total_count":%d,"workflow_runs":[%s]}`, len(runs), strings.Join(runs, ","))
	}
	pp := c.newProjectPulls(context.Background(), p, "u1", ch.ID)
	for name, x := range map[string]struct {
		runs []string
		bad  bool
	}{
		"a push to a task's branch ran":       {[]string{run("push", "outpost/fix", "aaaa")}, true},
		"a push to the project's branch ran":  {[]string{run("push", "outpost", "aaaa")}, true},
		"a pull request opened on the mirror": {[]string{run("pull_request", "#7", "aaaa")}, false},
		"a deleted task's branch ran":         {[]string{run("push", "outpost-old-work-1a2b3c", "aaaa")}, true},
		"pull requests run":                   {[]string{run("pull_request", "outpost/fix", "aaaa")}, true},
		"only a run by hand for this commit":  {[]string{run("workflow_dispatch", "main", sha), run("push", "outpost-x-1a2b3c", "aaaa")}, true},
		"this commit ran":                     {[]string{run("push", "outpost/fix", sha), run("push", "outpost/fix", "aaaa")}, false},
		"by hand and by schedule only":        {[]string{run("workflow_dispatch", "outpost/fix", "aaaa"), run("schedule", "main", "bbbb")}, false},
		"pushes to the base branch only":      {[]string{run("push", "main", "aaaa")}, false},
		"pushes to a branch that is not ours": {[]string{run("push", "release", "aaaa")}, false},
		"nothing ever ran":                    {nil, false},
	} {
		list(x.runs...)
		if got, bad := pp.otherChecks(context.Background(), sha); bad != x.bad || x.bad != strings.Contains(got, "has not started") {
			t.Errorf("%s: %q %v", name, got, bad)
		}
	}
	// Where the project's work goes straight to its base branch, those pushes say nothing about pull requests.
	list(run("push", "main", "aaaa"))
	p.GitBranch = "main"
	if got, bad := pp.otherChecks(context.Background(), sha); bad {
		t.Errorf("base branch: %q", got)
	}
	p.GitBranch = "outpost"
	// The server that has the project's pull requests: any of them shows the habit.
	list(run("pull_request", "#7", "aaaa"))
	was := p.GitURL
	p.GitURL = "https://127.0.0.1/ops/app.git"
	if got, bad := pp.otherChecks(context.Background(), sha); !bad {
		t.Errorf("the project's own server: %q", got)
	}
	p.GitURL = was
	// In the merge itself: the grant is there, and the card comes all the same.
	merge := func(answer string) (card, got string) {
		t.Helper()
		say(ch, "merge 1")
		pp := c.newProjectPulls(context.Background(), p, "u1", ch.ID)
		done := make(chan string, 1)
		go func() { done <- pullCall(pp, toolMergePull, 1) }()
		if answer == "" {
			return "", <-done
		}
		seen := <-answerCardWith(t, c, ch, answer, nil)
		return seen, <-done
	}
	list(run("schedule", "main", "bbbb"))
	if _, got := merge("always"); !strings.Contains(got, "Merged pull request #1") || len(grants(p)) != 1 {
		t.Fatalf("always: %s %v", got, grants(p))
	}
	if _, got := merge(""); !strings.Contains(got, "without asking (Always allow)") {
		t.Fatalf("no card expected: %s", got)
	}
	list(run("push", "outpost/fix", "aaaa"))
	if card, got := merge("no"); !strings.Contains(card, "no-always") || !strings.Contains(card, "has not started") || got != actionDeclined {
		t.Fatalf("not started yet: %s / %s", card, got)
	}
	if card, got := merge("yes"); card == "no card" || !strings.Contains(got, "Merged pull request #1") {
		t.Fatalf("a yes on that card merges: %s / %s", card, got)
	}
	// The server starts while the card waits: the yes still counts, unless something failed.
	for state, merges := range map[string]bool{"running": true, "success": true, "failure": false} {
		list(run("push", "outpost/fix", "aaaa"))
		say(ch, "merge 1")
		pp := c.newProjectPulls(context.Background(), p, "u1", ch.ID)
		done := make(chan string, 1)
		go func() { done <- pullCall(pp, toolMergePull, 1) }()
		<-answerCardWith(t, c, ch, "yes", func() {
			// the fixture's pull request is at this commit
			list(strings.Replace(run("push", "outpost/fix", "1111111122222222"), `"success"`, `"`+state+`"`, 1))
		})
		if got := <-done; strings.Contains(got, "Merged pull request #1") != merges {
			t.Errorf("%s meanwhile: %s", state, got)
		}
	}
}

// A yes covers what the card showed of one server, not another one picked meanwhile.
func TestYesIsForTheServerOnTheCard(t *testing.T) {
	card := otherResult{same: "a", line: "not started", bad: true}
	if !card.betterNow(otherResult{same: "a", line: "passed"}) || card.betterNow(otherResult{same: "b", line: "passed"}) {
		t.Fatal("the server is not told apart")
	}
}

// A saved API named github does not stand in for the project's own repository on GitHub.
func TestPickServerTellsTwoGitHubsApart(t *testing.T) {
	two := []workflowServer{{name: "github", repo: "a/b"}, {name: "GitHub", repo: "c/d"}}
	for name, want := range map[string]string{"": "a/b", "github": "a/b", "GitHub": "c/d", " GitHub ": "c/d", "GITHUB": ""} {
		s, err := pickServer(two, name)
		if s.repo != want || (err != nil) != (want == "") {
			t.Errorf("%q: %q %v", name, s.repo, err)
		}
	}
	if s, err := pickServer(two[1:], "github"); err != nil || s.repo != "c/d" {
		t.Errorf("one server, other letter case: %q %v", s.repo, err)
	}
}
