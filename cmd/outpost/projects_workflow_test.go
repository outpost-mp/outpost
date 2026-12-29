package main

import (
	"context"
	"encoding/json"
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
