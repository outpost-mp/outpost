package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConnectGitToExistingProject(t *testing.T) {
	c := testController(t)
	seed := t.TempDir()
	gitT(t, seed, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(seed, "README.md"), []byte("hello\n"), 0o644)
	gitT(t, seed, "add", "-A")
	gitT(t, seed, "commit", "-q", "-m", "init")
	bare := filepath.Join(t.TempDir(), "remote.git")
	gitT(t, seed, "clone", "-q", "--bare", seed, bare)

	w := httptest.NewRecorder()
	c.handleCreateProject(w, httptest.NewRequest("POST", "/api/projects", strings.NewReader(`{"name":"plain"}`)))
	var o map[string]string
	json.Unmarshal(w.Body.Bytes(), &o)
	p := c.getProject(o["id"])
	if p == nil {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	os.WriteFile(filepath.Join(p.repoDir(), "mine.txt"), []byte("mine\n"), 0o644)

	call := func(body string) int {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/projects/"+p.ID+"/git", strings.NewReader(body))
		r.SetPathValue("id", p.ID)
		c.handleConnectGit(w, r)
		return w.Code
	}
	told := func(want string) {
		t.Helper()
		if s := projectGuidance(p, true); !strings.Contains(s, want) {
			t.Errorf("the chat was not told %q:\n%s", want, s)
		}
	}
	told("none is connected to this project")
	if code := call(`{"git_url":""}`); code != 400 {
		t.Fatalf("empty url: %d", code)
	}
	if code := call(`{"git_url":"file:///nonexistent"}`); code == 200 {
		t.Fatal("bad url accepted")
	}
	if _, err := os.Stat(filepath.Join(p.repoDir(), "mine.txt")); err != nil || p.GitURL != "" {
		t.Fatalf("failed connect changed the project: %v %q", err, p.GitURL)
	}
	// the failure stays on the project for the settings window and the chat, without the server's words in the prompt
	if v := c.projectViews("")[0]; v.GitConnectErr == "" || v.GitConnecting {
		t.Errorf("after a failed connect: %q %v", v.GitConnectErr, v.GitConnecting)
	}
	told("last try to connect one failed")
	p.connecting = true
	told("being connected to this project right now")
	if code := call(jsonBody(t, map[string]any{"git_url": bare})); code != 409 {
		t.Fatalf("connect while cloning: %d", code)
	}
	p.connecting = false
	if code := call(jsonBody(t, map[string]any{"git_url": bare, "git_branch": "feature/x", "git_push": true})); code != 200 {
		t.Fatalf("connect: %d", code)
	}
	for _, f := range []string{"mine.txt", "README.md", ".git/HEAD"} {
		if _, err := os.Stat(filepath.Join(p.repoDir(), f)); err != nil {
			t.Errorf("%s missing: %v", f, err)
		}
	}
	if p.GitURL != bare || p.GitBranch != "feature/x" || p.GitBase != "main" || !p.GitPush {
		t.Fatalf("settings not saved: %+v", p)
	}
	told("connected to " + bare)
	if v := c.projectViews("")[0]; v.GitConnectErr != "" || v.GitConnecting || v.Files != 2 {
		t.Errorf("after connecting: %q %v %d files", v.GitConnectErr, v.GitConnecting, v.Files)
	}
	if _, err := os.Stat(filepath.Join(p.dir, ".connect")); err == nil {
		t.Error("scratch folder left behind")
	}
	if code := call(jsonBody(t, map[string]any{"git_url": bare})); code != 409 {
		t.Fatalf("second connect: %d", code)
	}
}

// A .git folder among a plain project's files does not replace the clone's own: git runs commands its settings name.
func TestConnectGitKeepsTheClonesOwnSettings(t *testing.T) {
	c := testController(t)
	bare, _ := devRemote(t)
	p := testProjectIn(t, c, "proj_c", "Shed")
	for _, f := range []string{"mine.txt", ".git/config", ".git/info/attributes", "sub/keep.txt", "sub/.git/config"} {
		writeAt(t, filepath.Join(p.repoDir(), f), "planted")
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/projects/"+p.ID+"/git", strings.NewReader(jsonBody(t, map[string]any{"git_url": bare})))
	r.SetPathValue("id", p.ID)
	c.handleConnectGit(w, r)
	if w.Code != 200 {
		t.Fatalf("connect: %d %s", w.Code, w.Body)
	}
	if got := readAt(t, filepath.Join(p.repoDir(), ".git", "config")); !strings.Contains(got, "origin") || strings.Contains(got, "planted") {
		t.Errorf("the clone's settings: %q", got)
	}
	if got := readAt(t, filepath.Join(p.repoDir(), ".git", "info", "attributes")); got != "missing" {
		t.Errorf("attributes: %q", got)
	}
	if got := readAt(t, filepath.Join(p.repoDir(), "sub", ".git", "config")); got != "missing" {
		t.Errorf("a repository in a subfolder: %q", got)
	}
	if readAt(t, filepath.Join(p.repoDir(), "mine.txt")) != "planted" || readAt(t, filepath.Join(p.repoDir(), "sub", "keep.txt")) != "planted" {
		t.Error("the project's own files did not come along")
	}
}

// jsonBody encodes a request body; a Windows path holds backslashes, which a hand-built JSON string would break.
func jsonBody(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
