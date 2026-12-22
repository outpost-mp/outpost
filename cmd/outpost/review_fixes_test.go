package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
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

func TestGitEnvNoProjectGetsAccountIdentity(t *testing.T) {
	base := []string{"PATH=/usr/bin", "HOME=/home/admin", "SSH_AUTH_SOCK=/run/agent.sock", "GIT_ASKPASS=/usr/bin/helper", "https_proxy=http://192.0.2.9:3128", "SECRET_THING=x"}
	dir := t.TempDir()
	env := gitEnv(base, dir, "", "", "")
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
	for _, want := range []string{"ssh -F " + os.DevNull + " ", "IdentityFile=none", "IdentityAgent=none", "IdentitiesOnly=yes", "=core.hooksPath", "=credential.helper", "=core.fsmonitor", "=core.symlinks"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %s in the git environment", want)
		}
	}
	// With the project's own key: that key and nothing else.
	joined = strings.Join(gitEnv(base, dir, "", "", "/tmp/k"), "\n")
	if !strings.Contains(joined, "-i '/tmp/k'") || !strings.Contains(joined, "IdentityAgent=none") || strings.Contains(joined, "IdentityFile=none") {
		t.Errorf("key case wrong: %s", joined)
	}
	// A token becomes a header, and the config count matches the keys.
	env = gitEnv(base, dir, "", "tok", "")
	n := 0
	for _, kv := range env {
		if strings.HasPrefix(kv, "GIT_CONFIG_KEY_") {
			n++
		}
	}
	if !has(env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", n)) || n != 5 {
		t.Errorf("config count does not match %d keys", n)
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

func TestFreezeWatchdogRestartsAStuckController(t *testing.T) {
	oldEvery, oldLimit := watchdogEvery, watchdogLimit
	watchdogEvery, watchdogLimit = 10*time.Millisecond, 100*time.Millisecond
	defer func() { watchdogEvery, watchdogLimit = oldEvery, oldLimit }()

	// A healthy, busy lock is not a freeze.
	c := &Controller{dataDir: t.TempDir()}
	exited := make(chan int, 1)
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
				c.mu.Lock()
				time.Sleep(time.Millisecond)
				c.mu.Unlock()
			}
		}
	}()
	go c.freezeWatchdog(func(code int) { exited <- code })
	select {
	case <-exited:
		t.Fatal("the watchdog fired on a busy but healthy lock")
	case <-time.After(400 * time.Millisecond):
	}
	close(stop)

	// A lock that is never given back is.
	c.chatMu.Lock()
	select {
	case code := <-exited:
		if code == 0 {
			t.Fatal("exit code 0 would not make the service manager restart it")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the watchdog did not fire on a stuck lock")
	}
	files, _ := filepath.Glob(filepath.Join(c.dataDir, "freeze-*.txt"))
	if len(files) != 1 {
		t.Fatalf("want one freeze report, got %d", len(files))
	}
	b, _ := os.ReadFile(files[0])
	if !strings.Contains(string(b), "goroutine") || !strings.Contains(string(b), "chat list lock") {
		t.Fatalf("the report does not say what was stuck:\n%.300s", b)
	}
}

// PJ-5: the ssh line git runs through a shell keeps a path with a space (the macOS data folder) or a
// quote in one piece.
func TestGitEnvSSHCommandQuotesPaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir, key := "/tmp/Application Support/it's", "/tmp/k y/id"
	line := ""
	for _, kv := range gitEnv(nil, dir, "", "", key) {
		if v, ok := strings.CutPrefix(kv, "GIT_SSH_COMMAND="); ok {
			line = v
		}
	}
	if line == "" {
		t.Fatal("no GIT_SSH_COMMAND")
	}
	// As git does: the line, then the host, split by the shell. printf stands in for ssh.
	out, err := exec.Command(sh, "-c", `ssh() { printf '%s\n' "$@"; }; `+line+` git@example.local`).Output()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	want := []string{"-F", os.DevNull, "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=accept-new",
		"-o", `UserKnownHostsFile="` + dir + `/known_hosts"`, "-i", key, "-o", "IdentitiesOnly=yes", "-o", "IdentityAgent=none", "git@example.local"}
	if got := strings.Split(strings.TrimSpace(string(out)), "\n"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the shell split the line into\n%q\nwant\n%q", got, want)
	}
}
