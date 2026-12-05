package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInGitDirSpellings(t *testing.T) {
	for _, p := range []string{".git", ".git/config", "a/.GIT/hooks/pre-commit", ".git./config", ".git /x", "GIT~1/config", "sub/git~2/x", ".git::$INDEX_ALLOCATION/config", "a\\.git\\config"} {
		if !inGitDir(p) {
			t.Errorf("inGitDir(%q) = false, want true", p)
		}
	}
	for _, p := range []string{".gitignore", ".github/workflows/ci.yml", "git/x", "a.git/x", "git~x/y", "src/.gitattributes"} {
		if inGitDir(p) {
			t.Errorf("inGitDir(%q) = true, want false", p)
		}
	}
}

func TestPathParamUsesRouterSegments(t *testing.T) {
	if got := pathParam("GET /api/tasks/{id}/file", "/api/tasks/a%2Fb/file", "id"); got != "a/b" {
		t.Errorf("got %q, want a/b", got)
	}
	if got := pathParam("GET /api/tasks/{id}", "/api/tasks/t1", "id"); got != "t1" {
		t.Errorf("got %q", got)
	}
}

func TestGitEnvPlainUserGetsNoAccountIdentity(t *testing.T) {
	base := []string{"PATH=/usr/bin", "HOME=/home/admin", "SSH_AUTH_SOCK=/run/agent.sock", "GIT_ASKPASS=/usr/bin/helper", "https_proxy=http://192.0.2.9:3128", "SECRET_THING=x"}
	dir := t.TempDir()
	env := gitEnv(base, dir, "", "", "", false)
	has := func(env []string, want string) bool {
		for _, kv := range env {
			if kv == want || (strings.HasSuffix(want, "=*") && strings.HasPrefix(kv, strings.TrimSuffix(want, "*"))) {
				return true
			}
		}
		return false
	}
	for _, gone := range []string{"SSH_AUTH_SOCK=*", "SECRET_THING=*", "HOME=/home/admin", "GIT_ASKPASS=/usr/bin/helper"} {
		if has(env, gone) {
			t.Errorf("plain user's git sees %s", gone)
		}
	}
	for _, want := range []string{"PATH=/usr/bin", "https_proxy=http://192.0.2.9:3128", "HOME=" + filepath.Join(dir, ".githome"), "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0"} {
		if !has(env, want) {
			t.Errorf("missing %s", want)
		}
	}
	joined := strings.Join(env, "\n")
	for _, want := range []string{"IdentityFile=none", "IdentityAgent=none", "IdentitiesOnly=yes", "=core.hooksPath", "=credential.helper", "=core.fsmonitor"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %s in the git environment", want)
		}
	}
	// With the project's own key: that key and nothing else.
	joined = strings.Join(gitEnv(base, dir, "", "", "/tmp/k", false), "\n")
	if !strings.Contains(joined, "-i /tmp/k") || !strings.Contains(joined, "IdentityAgent=none") || strings.Contains(joined, "IdentityFile=none") {
		t.Errorf("key case wrong: %s", joined)
	}
	// A token becomes a header, and the config count matches the keys.
	env = gitEnv(base, dir, "", "tok", "", false)
	n := 0
	for _, kv := range env {
		if strings.HasPrefix(kv, "GIT_CONFIG_KEY_") {
			n++
		}
	}
	if !has(env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", n)) || n != 4 {
		t.Errorf("config count does not match %d keys", n)
	}
	// An admin's project keeps the account's environment but still runs no hooks.
	joined = strings.Join(gitEnv(base, dir, "", "", "", true), "\n")
	if !strings.Contains(joined, "SSH_AUTH_SOCK=/run/agent.sock") || !strings.Contains(joined, "=core.hooksPath") || strings.Contains(joined, "IdentityFile=none") {
		t.Errorf("admin case wrong: %s", joined)
	}
}

// A former address of the repository must never be fetched from: GitHub only
// redirects it while nobody else holds the old account name.
func TestFormerRepoAddressesBecomeTheDefault(t *testing.T) {
	for _, in := range []string{"markpruden/outpost", "https://github.com/64fedoras/outpost", "https://github.com/MarkPruden/outpost.git", "git@github.com:markpruden/outpost.git"} {
		s, err := parseUpdateSource(in, "")
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if s.Path != ghDefaultRepo || s.Host != "github.com" || s.stored() != "" {
			t.Errorf("%s parsed as %s (stored %q), want the default", in, s.URL(), s.stored())
		}
	}
	if s, _ := parseUpdateSource("https://gitea.example.local/markpruden/outpost", "gitea"); s.Host != "gitea.example.local" {
		t.Errorf("another server's repository of the same name was rewritten: %s", s.URL())
	}
	if compatRepo() != ghDefaultRepo || strings.Contains(sourceURL, "markpruden") {
		t.Error("llama.cpp builds or the source link still use a former address")
	}
}

func TestDisabledAccountSchedulesDoNotRun(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), tasks: map[string]*Task{}, projects: map[string]*Project{}}
	c.users = []*User{{ID: adminID, Name: "admin", Role: roleAdmin}, {ID: "u2", Name: "pat", Role: roleUser, Disabled: true}}
	past := time.Now().Add(-time.Minute)
	c.templates = []*Template{{ID: "tp1", Name: "nightly", Owner: "u2", Request: createReq{Prompt: "x", Planner: "auto"},
		Schedule: &Schedule{Every: "daily", At: "02:00"}, NextRun: &past}}
	c.runDue(time.Now())
	if len(c.tasks) != 0 {
		t.Fatalf("a disabled account's schedule started %d task(s)", len(c.tasks))
	}
	tp := c.templates[0]
	if tp.NextRun == nil || !tp.NextRun.After(time.Now()) {
		t.Fatal("the next run was not moved on")
	}
	if len(tp.Runs) == 0 || !strings.Contains(tp.Runs[len(tp.Runs)-1].Note, "disabled") {
		t.Fatalf("no run note about the disabled account: %+v", tp.Runs)
	}
}

// Every read of a request body must have a size cap: without one a single
// request (even from someone not signed in) can fill the controller's memory.
func TestRequestBodiesAreCapped(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if !strings.Contains(line, "r.Body") || strings.Contains(line, "MaxBytesReader") || strings.Contains(line, "LimitReader") ||
				strings.Contains(line, "r.Body.Close") || strings.Contains(line, "r.Body != nil") || strings.Contains(strings.TrimSpace(line), "//") && strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			// resp.Body, hr.Body and the like are answers from other servers, not requests.
			if idx := strings.Index(line, "r.Body"); idx > 0 && (line[idx-1] >= 'a' && line[idx-1] <= 'z' || line[idx-1] >= 'A' && line[idx-1] <= 'Z' || line[idx-1] == '_') {
				continue
			}
			t.Errorf("%s:%d reads r.Body without http.MaxBytesReader or io.LimitReader", f, i+1)
		}
	}
}
