package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// cannedForge answers each "METHOD path" with the next of its answers (the last one stays), and 404 to anything else.
type cannedForge struct {
	mu   sync.Mutex
	say  map[string][]string // "200 {...}"
	sent map[string]string   // the last body per request
	auth map[string]bool
}

func cannedHost(t *testing.T, kind string, say map[string][]string) (forgeHost, *cannedForge) {
	f := &cannedForge{say: say, sent: map[string]string{}, auth: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		k := r.Method + " " + r.URL.EscapedPath()
		b, _ := io.ReadAll(r.Body)
		f.sent[k], f.auth[r.Header.Get("Authorization")] = string(b), true
		a := f.say[k]
		if len(a) == 0 {
			w.WriteHeader(404)
			return
		}
		if len(a) > 1 {
			f.say[k] = a[1:]
		}
		code, body, _ := strings.Cut(a[0], " ")
		n := 0
		fmt.Sscan(code, &n)
		w.WriteHeader(n)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	swapWas := forgeRecheck
	forgeRecheck = time.Millisecond
	t.Cleanup(func() { forgeRecheck = swapWas })
	return forgeHost{repoHost{updSource{Kind: kind, Scheme: "http", Host: strings.TrimPrefix(srv.URL, "http://"), Path: "o/r"}, "tok-sekret"}}, f
}

const (
	gtAPI = "/api/v1/repos/o/r"
	glAPI = "/api/v4/projects/o%2Fr"
)

func TestForgePulls(t *testing.T) {
	ctx := context.Background()
	gt := `{"number":7,"title":"Red","body":"b","state":"open","draft":false,"merged":false,"mergeable":%s,"html_url":"javascript:x","head":{"ref":"work","sha":"abc","repo":{"full_name":"O/r"}},"base":{"ref":"dev"}}`
	gl := `{"iid":7,"title":"Red","description":"b","state":"opened","draft":false,"has_conflicts":%s,"detailed_merge_status":%q,"web_url":"javascript:x","source_branch":"work","target_branch":"dev","sha":"abc","source_project_id":3,"target_project_id":3}`
	want := hostPull{Number: 7, Title: "Red", Body: "b", Branch: "work", SHA: "abc", Base: "dev", SameRepo: true, Open: true}
	for _, x := range []struct {
		name, kind, list, one, page string
		answers                     []string
		conflicts, blocked          bool
	}{
		{"Gitea", kindGitea, gtAPI + "/pulls", gtAPI + "/pulls/7", "/o/r/pulls/7", []string{fmt.Sprintf(gt, "true")}, false, false},
		{"Gitea still looking", kindGitea, gtAPI + "/pulls", gtAPI + "/pulls/7", "/o/r/pulls/7", []string{fmt.Sprintf(gt, "false"), fmt.Sprintf(gt, "true")}, false, false},
		{"Gitea conflict", kindGitea, gtAPI + "/pulls", gtAPI + "/pulls/7", "/o/r/pulls/7", []string{fmt.Sprintf(gt, "false")}, true, false},
		{"GitLab", kindGitLab, glAPI + "/merge_requests", glAPI + "/merge_requests/7", "/o/r/-/merge_requests/7", []string{fmt.Sprintf(gl, "false", "mergeable")}, false, false},
		{"GitLab checking", kindGitLab, glAPI + "/merge_requests", glAPI + "/merge_requests/7", "/o/r/-/merge_requests/7", []string{fmt.Sprintf(gl, "false", "checking")}, false, false},
		{"GitLab not approved", kindGitLab, glAPI + "/merge_requests", glAPI + "/merge_requests/7", "/o/r/-/merge_requests/7", []string{fmt.Sprintf(gl, "false", "not_approved")}, false, true},
		{"GitLab conflict", kindGitLab, glAPI + "/merge_requests", glAPI + "/merge_requests/7", "/o/r/-/merge_requests/7", []string{fmt.Sprintf(gl, "true", "conflict")}, true, false},
	} {
		var answers []string
		for _, a := range x.answers {
			answers = append(answers, "200 "+a)
		}
		h, f := cannedHost(t, x.kind, map[string][]string{"GET " + x.list: {"200 [" + x.answers[0] + "]"}, "GET " + x.one: answers, "GET " + strings.TrimSuffix(x.one, "7") + "8": {"403 {}"}})
		w := want
		w.URL, w.Conflicts, w.Blocked = h.src.origin()+x.page, x.conflicts, x.blocked
		w.MergeUnknown = x.name == "GitLab checking"
		if got, err := h.Pull(ctx, 7); err != nil || got != w {
			t.Errorf("%s: %+v, %v", x.name, got, err)
		}
		if l, all, err := h.OpenPulls(ctx); err != nil || !all || len(l) != 1 || l[0].Number != 7 || l[0].URL != w.URL || !l[0].SameRepo || !l[0].Open {
			t.Errorf("%s: list %+v, %v, %v", x.name, l, all, err)
		}
		if _, err := h.Pull(ctx, 9); !errors.Is(err, errNoPull) {
			t.Errorf("%s: a missing one: %v", x.name, err)
		}
		if _, err := h.Pull(ctx, 8); !errors.Is(err, errPullUnreadable) {
			t.Errorf("%s: a refused one: %v", x.name, err)
		}
		if len(f.auth) != 1 {
			t.Errorf("%s: signed in as %v", x.name, f.auth)
		}
	}
	// A branch of a fork is not the project's, whatever it is called.
	h, _ := cannedHost(t, kindGitLab, map[string][]string{"GET " + glAPI + "/merge_requests/7": {"200 " + strings.Replace(fmt.Sprintf(gl, "false", "mergeable"), `"source_project_id":3`, `"source_project_id":4`, 1)}})
	if got, err := h.Pull(ctx, 7); err != nil || got.SameRepo {
		t.Errorf("a fork: %+v, %v", got, err)
	}
}

func TestForgeChecks(t *testing.T) {
	ctx := context.Background()
	gtURL, glURL := "GET "+gtAPI+"/commits/abc/status", "GET "+glAPI+"/repository/commits/abc/statuses"
	for _, x := range []struct {
		name, kind string
		say        map[string][]string
		want       ciResult
	}{
		{"Gitea none", kindGitea, map[string][]string{gtURL: {`200 {"total_count":0,"statuses":null}`}}, ciResult{None: true}},
		{"Gitea passed", kindGitea, map[string][]string{gtURL: {`200 {"total_count":2,"statuses":[{"context":"a","status":"success"},{"context":"b","status":"skipped"}]}`}}, ciResult{}},
		{"Gitea running, more than one page", kindGitea, map[string][]string{gtURL: {`200 {"total_count":60,"statuses":[{"context":"a","status":"pending"}]}`}}, ciResult{Pending: true}},
		{"Gitea fails on the second page", kindGitea, map[string][]string{gtURL: {`200 {"total_count":1,"statuses":[{"context":"a","status":"success"}]}`, `200 {"total_count":1,"statuses":[{"context":"b","status":"failure","description":"no"}]}`, `200 {}`}}, ciResult{Failed: []ciFailure{{Name: "b", Text: "no"}}}},
		{"GitLab, a pipeline of the merged result", kindGitLab, map[string][]string{glURL: {`200 []`},
			"GET " + glAPI + "/repository/commits/abc/merge_requests": {`200 [{"iid":6,"state":"merged","sha":"abc"},{"iid":7,"state":"opened","sha":"abc"}]`},
			"GET " + glAPI + "/merge_requests/7":                      {`200 {"iid":7,"head_pipeline":{"id":31,"sha":"merged","status":"failed"}}`},
			"GET " + glAPI + "/pipelines/31/jobs":                     {`200 [{"id":9,"name":"test","status":"failed"}]`},
			"GET " + glAPI + "/jobs/9/trace":                          {"200 expected red"}},
			ciResult{Failed: []ciFailure{{Name: "test", Text: "expected red"}}}},
		{"Forgejo failed, no logs", kindGitea, map[string][]string{gtURL: {`200 {"total_count":1,"statuses":[{"context":"ci / test (push)","status":"failure","description":"Failing after 3s"}]}`}},
			ciResult{Failed: []ciFailure{{Name: "ci / test (push)", Text: "Failing after 3s"}}}},
		{"Gitea failed", kindGitea, map[string][]string{gtURL: {`200 {"total_count":1,"statuses":[{"context":"ci / test (push)","status":"failure","description":"Failing after 3s"}]}`},
			"GET " + gtAPI + "/actions/runs":         {`200 {"workflow_runs":[{"id":5}]}`},
			"GET " + gtAPI + "/actions/runs/5/jobs":  {`200 {"jobs":[{"id":8,"name":"lint","conclusion":"success"},{"id":9,"name":"test","conclusion":"failure"}]}`},
			"GET " + gtAPI + "/actions/jobs/9/logs":  {"200 expected red, tok-sekret"},
			"GET " + gtAPI + "/actions/jobs/8/logs ": {"200 no"}},
			ciResult{Failed: []ciFailure{{Name: "ci / test (push)", Text: "expected red, ***"}}}},
		{"GitLab failed", kindGitLab, map[string][]string{glURL: {`200 [{"id":9,"name":"test","status":"failed"},{"id":10,"name":"flaky","status":"failed","allow_failure":true},{"id":11,"name":"deploy","status":"manual"},{"id":12,"name":"docs","status":"canceled"}]`},
			"GET " + glAPI + "/jobs/9/trace": {"200 expected red"}},
			ciResult{Failed: []ciFailure{{Name: "test", Text: "expected red"}}, Ended: []string{"docs"}}},
		{"GitLab waiting", kindGitLab, map[string][]string{glURL: {`200 [{"id":9,"name":"test","status":"waiting_for_resource"}]`}}, ciResult{Pending: true}},
		{"GitLab only by hand", kindGitLab, map[string][]string{glURL: {`200 [{"id":9,"name":"deploy","status":"manual"}]`}, "GET " + glAPI + "/repository/commits/abc/merge_requests": {`200 []`}}, ciResult{None: true}},
		{"GitLab merged result fails beside a manual job and an allowed failure", kindGitLab, map[string][]string{
			glURL: {`200 [{"id":1,"name":"lint","status":"success"},{"id":2,"name":"deploy","status":"manual"},{"id":3,"name":"flaky","status":"failed","allow_failure":true}]`},
			"GET " + glAPI + "/repository/commits/abc/merge_requests": {`200 [{"iid":4,"state":"opened","sha":"abc"}]`},
			"GET " + glAPI + "/merge_requests/4":                      {`200 {"head_pipeline":{"id":31,"sha":"def"}}`},
			"GET " + glAPI + "/pipelines/31/jobs":                     {`200 [{"id":9,"name":"test","status":"failed"}]`},
			"GET " + glAPI + "/jobs/9/trace":                          {"200 expected red"}},
			ciResult{Failed: []ciFailure{{Name: "test", Text: "expected red"}}}},
		{"Gitea two workflows with a job of the same name", kindGitea, map[string][]string{
			gtURL:                                   {`200 {"statuses":[{"id":1,"context":"nightly / test (push)","status":"failure","description":"n","target_url":"/o/r/actions/runs/2/jobs/0"},{"id":2,"context":"ci / test (push)","status":"failure","description":"c","target_url":"/o/r/actions/runs/1/jobs/0"}]}`},
			"GET " + gtAPI + "/actions/runs":        {`200 {"workflow_runs":[{"id":5},{"id":6}]}`},
			"GET " + gtAPI + "/actions/runs/5/jobs": {`200 {"jobs":[{"id":8,"name":"test","conclusion":"failure","html_url":"https://git.example.local/o/r/actions/runs/1/jobs/0"}]}`},
			"GET " + gtAPI + "/actions/runs/6/jobs": {`200 {"jobs":[{"id":9,"name":"test","conclusion":"failure","html_url":"https://git.example.local/o/r/actions/runs/2/jobs/0"}]}`},
			"GET " + gtAPI + "/actions/jobs/8/logs": {"200 log of ci"},
			"GET " + gtAPI + "/actions/jobs/9/logs": {"200 log of nightly"}},
			ciResult{Failed: []ciFailure{{Name: "nightly / test (push)", Text: "log of nightly"}, {Name: "ci / test (push)", Text: "log of ci"}}}},
		{"Gitea two jobs of the same name and no pages to tell them apart", kindGitea, map[string][]string{
			gtURL:                                   {`200 {"statuses":[{"id":1,"context":"nightly / test (push)","status":"failure","description":"n"},{"id":2,"context":"ci / test (push)","status":"failure","description":"c"}]}`},
			"GET " + gtAPI + "/actions/runs":        {`200 {"workflow_runs":[{"id":5}]}`},
			"GET " + gtAPI + "/actions/runs/5/jobs": {`200 {"jobs":[{"id":8,"name":"test","conclusion":"failure"}]}`},
			"GET " + gtAPI + "/actions/jobs/8/logs": {"200 log of ci"}},
			ciResult{Failed: []ciFailure{{Name: "nightly / test (push)", Text: "n"}, {Name: "ci / test (push)", Text: "c"}}}},
		{"GitLab passed", kindGitLab, map[string][]string{glURL: {`200 [{"id":9,"name":"test","status":"success"}]`}, "GET " + glAPI + "/repository/commits/abc/merge_requests": {`200 []`}}, ciResult{}},
	} {
		h, _ := cannedHost(t, x.kind, x.say)
		got, err := h.Checks(ctx, "abc")
		if got.Passed = nil; err != nil || !reflect.DeepEqual(got, x.want) {
			t.Errorf("%s: %+v, %v", x.name, got, err)
		}
	}
	h, _ := cannedHost(t, kindGitLab, nil)
	if _, err := h.Checks(ctx, "abc"); !errors.Is(err, errCIUnreadable) || !strings.Contains(err.Error(), "the token needs the api scope") {
		t.Errorf("refused: %v", err)
	}
}

func TestForgeMerge(t *testing.T) {
	ctx := context.Background()
	for _, x := range []struct {
		name, kind, repo, method, key, answer string
		sent                                  map[string]any
		err                                   string
	}{
		{"Gitea", kindGitea, `{"allow_squash_merge":true,"allow_merge_commits":true}`, "squash", "POST " + gtAPI + "/pulls/7/merge", "200 ", map[string]any{"Do": "squash", "head_commit_id": "abc"}, ""},
		{"Gitea rebase only", kindGitea, `{"allow_rebase":true}`, "rebase", "POST " + gtAPI + "/pulls/7/merge", "409 {}", map[string]any{"Do": "rebase", "head_commit_id": "abc"}, "changed just now"},
		{"GitLab", kindGitLab, `{"squash_option":"default_off","merge_method":"merge"}`, "squash", "PUT " + glAPI + "/merge_requests/7/merge", "200 {}", map[string]any{"sha": "abc", "squash": true}, ""},
		{"GitLab, never squash", kindGitLab, `{"squash_option":"never","merge_method":"merge"}`, "merge", "PUT " + glAPI + "/merge_requests/7/merge", `405 {"message":"405 Method Not Allowed"}`, map[string]any{"sha": "abc", "squash": false}, "cannot be merged as it is"},
		{"GitLab, no right", kindGitLab, `{"squash_option":"never","merge_method":"ff"}`, "rebase", "PUT " + glAPI + "/merge_requests/7/merge", `401 {"message":"401 Unauthorized"}`, map[string]any{"sha": "abc", "squash": false}, "Developer role"},
	} {
		repo := gtAPI
		if x.kind == kindGitLab {
			repo = glAPI
		}
		h, f := cannedHost(t, x.kind, map[string][]string{"GET " + repo: {"200 " + x.repo}, x.key: {x.answer}})
		m := h.MergeMethod(ctx)
		if m != x.method {
			t.Errorf("%s: method %q", x.name, m)
		}
		err := h.Merge(ctx, 7, "abc", m)
		if (err == nil) != (x.err == "") || err != nil && !strings.Contains(err.Error(), x.err) {
			t.Errorf("%s: %v", x.name, err)
		}
		var sent map[string]any
		_ = json.Unmarshal([]byte(f.sent[x.key]), &sent)
		if !reflect.DeepEqual(sent, x.sent) {
			t.Errorf("%s: sent %v", x.name, sent)
		}
	}
}

// Which projects the chat's pull request tools and the watch on checks work for.
func TestHostForOtherServers(t *testing.T) {
	c := testController(t)
	ctx := context.Background()
	p := testProjectIn(t, c, "proj_a", "Shed")
	f := newFakeForge(t, kindGitea, "")
	p.GitURL = f.remote()
	if _, ok := c.hostFor(ctx, p); ok {
		t.Error("without a token")
	}
	p.GitTokenEnc, _ = c.encrypt("tok-sekret")
	h, ok := c.hostFor(ctx, p)
	if !ok || h.Label() != "Gitea" || h.Repo() != "o/r" {
		t.Fatalf("Gitea: %v %v", h, ok)
	}
	if again, _ := c.hostFor(ctx, p); again != h {
		t.Error("the same repository and token compare as different")
	}
	// A server that is down for a moment is asked again at once.
	up := false
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up {
			w.WriteHeader(502)
			return
		}
		io.WriteString(w, `{"version":"1.24.0"}`)
	}))
	defer down.Close()
	p.GitURL = down.URL + "/o/r.git"
	if _, err := c.host(ctx, p); err == nil || errors.Is(err, errNoHost) {
		t.Errorf("a server that is down: %v", err)
	}
	up = true
	if _, err := c.host(ctx, p); err != nil {
		t.Errorf("up again: %v", err)
	}
	plain := newFakeForge(t, "none", "")
	p.GitURL = plain.URL + "/o/r.git"
	for range 2 {
		if _, ok := c.hostFor(ctx, p); ok {
			t.Error("a plain git server")
		}
	}
	if _, ok := unknownHosts.Load(p.GitURL); !ok {
		t.Error("it is asked again at every message")
	}
}
