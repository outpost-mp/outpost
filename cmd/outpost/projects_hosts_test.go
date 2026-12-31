package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeForge is a git server's API as far as pull requests go: Gitea's or GitLab's, or neither.
type fakeForge struct {
	*httptest.Server
	mu         sync.Mutex
	kind       string
	under      string // the path it is installed under
	posts      []map[string]string
	bad        []string // requests that came without the right token, or that it does not know
	exists     bool     // answer that the pull request exists already
	merged     bool
	head, as   string
	commit     string // GitLab's commit_email
	public     string
	hideEmail  bool
	userSecret bool // the token may not read the account
}

func newFakeForge(t *testing.T, kind, under string) *fakeForge {
	f := &fakeForge{kind: kind, under: under, commit: "7-ann@users.noreply.example"}
	f.Server = httptest.NewServer(f)
	t.Cleanup(f.Close)
	was := allowLocalGit
	allowLocalGit = true // http, for the test server
	t.Cleanup(func() { allowLocalGit = was })
	return f
}

func (f *fakeForge) set(fn func()) { f.mu.Lock(); fn(); f.mu.Unlock() }

func (f *fakeForge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path, ok := strings.CutPrefix(r.URL.EscapedPath(), f.under)
	if !ok {
		w.WriteHeader(404)
		return
	}
	auth := r.Header.Get("Authorization")
	api, authWant := "/api/v1", "token tok-sekret"
	if f.kind == kindGitLab {
		api, authWant = "/api/v4", "Bearer tok-sekret"
	}
	if strings.HasSuffix(path, "/version") || strings.HasSuffix(path, "/meta") {
		if auth != "" {
			f.bad = append(f.bad, "a token with "+path)
		}
		switch {
		case f.kind == kindGitea && path == "/api/v1/version":
			io.WriteString(w, `{"version":"1.24.0"}`)
		case f.kind == kindGitLab && path == "/api/v4/version":
			w.WriteHeader(401)
			io.WriteString(w, `{"message":"401 Unauthorized"}`)
		default:
			w.WriteHeader(404)
		}
		return
	}
	if auth != authWant {
		f.bad = append(f.bad, r.Method+" "+path+" with "+auth)
		w.WriteHeader(401)
		return
	}
	pulls := api + "/repos/o/r/pulls"
	if f.kind == kindGitLab {
		pulls = api + "/projects/o%2Fsub%2Fr/merge_requests"
	}
	switch {
	case strings.Contains(path, "/commits/"):
		io.WriteString(w, map[string]string{kindGitLab: `[{"id":1,"name":"test","status":"running"}]`, kindGitea: `{"statuses":[{"context":"test","status":"pending"}]}`}[f.kind])
	case path == api+"/user" && f.userSecret:
		w.WriteHeader(403)
	case path == api+"/user" && f.kind == kindGitLab:
		fmt.Fprintf(w, `{"username":"ann","id":7,"email":"ann@private.example","public_email":%q,"commit_email":%q}`, f.public, f.commit)
	case path == api+"/user":
		io.WriteString(w, `{"login":"ann","id":7,"email":"ann@example.local"}`)
	case path == api+"/user/settings" && f.kind == kindGitea:
		fmt.Fprintf(w, `{"hide_email":%v}`, f.hideEmail)
	case r.Method == "POST" && path == pulls:
		var m map[string]string
		json.NewDecoder(r.Body).Decode(&m)
		f.posts = append(f.posts, m)
		if f.exists {
			w.WriteHeader(409)
			io.WriteString(w, `{"message":"another one is open"}`)
			return
		}
		w.WriteHeader(201)
		fmt.Fprintf(w, `{"number":%d,"iid":%[1]d,"id":900,"html_url":"javascript:alert(1)","web_url":"http://localhost:3000/x"}`, len(f.posts))
	case r.Method == "GET" && path == pulls && f.kind == kindGitLab:
		if r.URL.Query().Get("source_branch") == "work" && r.URL.Query().Get("state") == "opened" {
			io.WriteString(w, `[{"iid":41}]`)
			return
		}
		io.WriteString(w, `[]`)
	case r.Method == "GET" && path == pulls:
		io.WriteString(w, `[{"number":39,"head":{"ref":"work","repo":{"full_name":"else/r"}}},{"number":40,"head":{"ref":"other","repo":{"full_name":"o/r"}}},{"number":41,"head":{"ref":"work","repo":{"full_name":"O/r"}}}]`)
	case r.Method == "GET" && path == pulls+"/1" && f.kind == kindGitLab:
		fmt.Fprintf(w, `{"iid":1,"state":%q,"sha":%q,"merge_commit_sha":null,"squash_commit_sha":%q,"target_branch":"dev"}`, map[bool]string{true: "merged", false: "opened"}[f.merged], f.head, f.as)
	case r.Method == "GET" && path == pulls+"/1":
		fmt.Fprintf(w, `{"number":1,"merged":%v,"merge_commit_sha":%q,"head":{"sha":%q},"base":{"ref":"dev"}}`, f.merged, f.as, f.head)
	case r.Method == "GET" && path == pulls+"/2": // the watch asks whether it conflicts
		w.WriteHeader(404)
	default:
		f.bad = append(f.bad, r.Method+" "+path)
		w.WriteHeader(404)
	}
}

// remote is the clone address of the repository on it, and page the address of its nth pull request.
func (f *fakeForge) remote() string { return strings.TrimSuffix(f.page(0), f.tail(0)) + ".git" }
func (f *fakeForge) tail(n int) string {
	if f.kind == kindGitLab {
		return fmt.Sprintf("/-/merge_requests/%d", n)
	}
	return fmt.Sprintf("/pulls/%d", n)
}
func (f *fakeForge) page(n int) string {
	repo := "/o/r"
	if f.kind == kindGitLab {
		repo = "/o/sub/r"
	}
	return f.URL + f.under + repo + f.tail(n)
}

// A task's work becomes a pull request on Gitea and GitLab as it does on GitHub, and once that is merged a follow-up
// goes on from the base branch with a new one.
func TestTaskPullRequestsOnOtherServers(t *testing.T) {
	for _, x := range []struct{ name, kind, under, head, base, body, author string }{
		{"Gitea", kindGitea, "", "head", "base", "body", "ann <ann@example.local>"},
		{"Gitea under a path", kindGitea, "/git", "head", "base", "body", "ann <ann@example.local>"},
		{"GitLab", kindGitLab, "", "source_branch", "target_branch", "description", "ann <7-ann@users.noreply.example>"},
		{"GitLab under a path", kindGitLab, "/lab", "source_branch", "target_branch", "description", "ann <7-ann@users.noreply.example>"},
	} {
		t.Run(x.name, func(t *testing.T) {
			c := testController(t)
			p, bare, seed := treeProject(t, c)
			f := newFakeForge(t, x.kind, x.under)
			p.GitTokenEnc, _ = c.encrypt("tok-sekret")
			p.GitPR, p.GitURL = true, f.remote() // git itself goes by the clone's own remote, the local one
			a := treeTask(t, c, p, "task_aaaaaa", "Paint it red")
			prepare(t, c, a)
			a.setStatus("done") // the checks are watched only then
			defer ciWatching.Delete(a.ID)
			writeAt(t, filepath.Join(a.repoDir(), "README.md"), "red\n")
			c.exportRound(a, p)
			// The watch on the checks has begun and asks nothing about the server again after this test.
			for end := time.Now().Add(testPatience); ; time.Sleep(5 * time.Millisecond) {
				if sha, _ := ciWatching.Load(a.ID); sha == gitT(t, bare, "rev-parse", a.GitBranch) {
					break
				}
				if time.Now().After(end) {
					t.Fatal("nobody watches the checks")
				}
			}
			if len(f.posts) != 1 || a.PR != f.page(1) || p.LastPR != a.PR {
				t.Fatalf("asked %v, task has %q, not %q; %v\n%s", f.posts, a.PR, f.page(1), f.bad, taskEvents(a))
			}
			if m := f.posts[0]; m[x.head] != a.GitBranch || m[x.base] != "dev" || m["title"] == "" || !strings.Contains(m[x.body], "Paint it red") {
				t.Errorf("asked for %v", m)
			}
			if got := gitT(t, bare, "log", "-1", "--format=%an <%ae>", a.GitBranch); got != x.author {
				t.Errorf("the commit is by %s", got)
			}
			// Squashed into dev, which goes on in the same lines.
			commitTo(t, seed, "dev", "README.md", "red\nand blue\n")
			f.set(func() {
				f.merged, f.head, f.as = true, gitT(t, bare, "rev-parse", a.GitBranch), gitT(t, bare, "rev-parse", "dev")
			})
			a.nextRound(2)
			prepare(t, c, a)
			if got := readAt(t, filepath.Join(a.repoDir(), "README.md")); got != "red\nand blue\n" || a.PR != "" {
				t.Fatalf("after the merge: %q, pull request %q\n%s", got, a.PR, taskEvents(a))
			}
			writeAt(t, filepath.Join(a.repoDir(), "green.txt"), "green")
			c.exportRound(a, p)
			// The watch on the checks has begun and asks nothing about the server again after this test.
			for end := time.Now().Add(testPatience); ; time.Sleep(5 * time.Millisecond) {
				if sha, _ := ciWatching.Load(a.ID); sha == gitT(t, bare, "rev-parse", a.GitBranch) {
					break
				}
				if time.Now().After(end) {
					t.Fatal("nobody watches the checks")
				}
			}
			if a.PR != f.page(2) {
				t.Errorf("the second pull request is %q", a.PR)
			}
			f.set(func() {
				if len(f.bad) > 0 {
					t.Errorf("unexpected requests: %v", f.bad)
				}
			})
		})
	}
}

func TestPullRequestAlreadyOpen(t *testing.T) {
	for _, kind := range []string{kindGitea, kindGitLab} {
		c := testController(t)
		f := newFakeForge(t, kind, "")
		f.exists = true
		p := testProjectIn(t, c, "proj_a", "Shed")
		p.GitURL = f.remote()
		p.GitTokenEnc, _ = c.encrypt("tok-sekret")
		if u, err := c.openPullRequest(context.Background(), p, pullRequest{"work", "dev", "x", "y"}); err != nil || u != f.page(41) {
			t.Errorf("%s: %q, %v", kind, u, err)
		}
		if u, err := c.openPullRequest(context.Background(), p, pullRequest{"unknown", "dev", "x", "y"}); err != nil || u != "" {
			t.Errorf("%s, not found: %q, %v", kind, u, err)
		}
		p.GitTokenEnc, _ = c.encrypt("wrong")
		if _, err := c.openPullRequest(context.Background(), p, pullRequest{"work", "dev", "x", "y"}); err == nil || !strings.Contains(err.Error(), "the token needs") {
			t.Errorf("%s, wrong token: %v", kind, err)
		}
	}
}

// An address that its owner hides on the server does not get into commits.
func TestTokenAccount(t *testing.T) {
	f := newFakeForge(t, kindGitea, "")
	src, err := findRepoHost(context.Background(), f.remote())
	if err != nil {
		t.Fatal(err)
	}
	h := repoHost{src, "tok-sekret"}
	if got := h.account(context.Background()); got != "ann <ann@example.local>" {
		t.Errorf("shown address: %q", got)
	}
	f.hideEmail = true
	if got := h.account(context.Background()); got != "" {
		t.Errorf("hidden address: %q", got)
	}
	g := newFakeForge(t, kindGitLab, "")
	if src, err = findRepoHost(context.Background(), g.remote()); err != nil {
		t.Fatal(err)
	}
	for _, x := range [][3]string{{"7-ann@users.noreply.example", "", "ann <7-ann@users.noreply.example>"}, {"ann@private.example", "", ""}, {"ann@example.local", "ann@example.local", "ann <ann@example.local>"}} {
		g.commit, g.public = x[0], x[1]
		if got := (repoHost{src, "tok-sekret"}).account(context.Background()); got != x[2] {
			t.Errorf("GitLab with %v: %q", x, got)
		}
	}
	f.userSecret = true
	if got := h.account(context.Background()); got != "" {
		t.Errorf("no right to read the account: %q", got)
	}
	if _, err := h.pullFacts(context.Background(), "https://else.example/o/r/pulls/1"); err == nil {
		t.Error("another repository's pull request was looked up")
	}
}

func TestSplitRemote(t *testing.T) {
	for in, want := range map[string]string{
		"https://github.com/o/r.git":                  "https github.com o/r",
		"https://www.GitHub.com/o/r/":                 "https github.com o/r",
		"git@gitlab.example.com:o/sub/r.git":          "https gitlab.example.com o/sub/r",
		"ssh://git@gitea.example.com:2222/o/r.git":    "https gitea.example.com o/r",
		"https://git.example.com:8443/under/o/r.git":  "https git.example.com:8443 under/o/r",
		"https://www.example.com/o/r":                 "https www.example.com o/r",
		"https://git.example.com/r.git":               "",
		"https://git.example.com/o/../r":              "",
		"https://git.example.com/o/r%2F..%2Fx":        "",
		"/srv/git/r.git":                              "",
		"file:///srv/git/o/r":                         "",
		"http://git.example.com/o/r":                  "",
		"https://git.example.com:8443@else.example/o": "",
	} {
		scheme, host, path, ok := splitRemote(in)
		got := ""
		if ok {
			got = scheme + " " + host + " " + strings.Join(path, "/")
		}
		if got != want {
			t.Errorf("%s: %q, not %q", in, got, want)
		}
	}
}

// Pull requests are refused when they are turned on, not after the first task's work.
func TestPullRequestsWhereThereAreNone(t *testing.T) {
	c := testController(t)
	f := newFakeForge(t, "none", "")
	p := testProjectIn(t, c, "proj_a", "Shed")
	p.GitURL, p.GitBranch, p.GitBase = f.URL+"/o/r.git", "work", "main"
	turnOn := func(body string) (int, string) {
		code, out := tabsPost(c.handleUpdateProject, p.ID, body)
		return code, fmt.Sprint(out)
	}
	if code, b := turnOn(`{"git_push":true,"git_pr":true}`); code != 400 || !strings.Contains(b, "HTTPS token") || p.GitPR || p.GitPush {
		t.Errorf("without a token: %d %s", code, b)
	}
	if code, b := turnOn(`{"git_push":true,"git_pr":true,"git_token":"tok-sekret"}`); code != 400 || !strings.Contains(b, "does not look like GitHub") || p.GitPR || p.GitTokenEnc != "" {
		t.Errorf("a plain git server: %d %s", code, b)
	}
	if code, b := turnOn(`{"git_push":true,"git_tasks":true}`); code != 200 || !p.GitTasks {
		t.Errorf("a branch per task there: %d %s", code, b)
	}
	g := newFakeForge(t, kindGitea, "")
	p.GitURL = g.remote()
	if code, b := turnOn(`{"git_pr":true,"git_token":"tok-sekret"}`); code != 200 || !p.GitPR {
		t.Errorf("Gitea: %d %s", code, b)
	}
	if code, b := turnOn(`{"git_pr":true,"git_token":"-"}`); code != 200 { // on already: saving the form again is not the time to refuse
		t.Errorf("saved again: %d %s", code, b)
	}
}
