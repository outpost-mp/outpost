package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// devRemote is a bare repository whose default branch is main and which has a newer branch dev.
func devRemote(t *testing.T) (bare, seed string) {
	t.Helper()
	seed = t.TempDir()
	gitT(t, seed, "init", "-q", "-b", "main")
	writeAt(t, filepath.Join(seed, "README.md"), "hello\n")
	gitT(t, seed, "add", "-A")
	gitT(t, seed, "commit", "-q", "-m", "init")
	gitT(t, seed, "checkout", "-q", "-b", "dev")
	writeAt(t, filepath.Join(seed, "dev.txt"), "dev\n")
	gitT(t, seed, "add", "-A")
	gitT(t, seed, "commit", "-q", "-m", "dev work")
	gitT(t, seed, "checkout", "-q", "main")
	bare = filepath.Join(t.TempDir(), "remote.git")
	gitT(t, seed, "clone", "-q", "--bare", seed, bare)
	gitT(t, seed, "remote", "add", "origin", bare)
	return bare, seed
}

func TestProjectBaseBranch(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	allowLocalGit = true
	t.Cleanup(func() { allowLocalGit = false })
	bare, _ := devRemote(t)
	create := func(code int, more string) *Project {
		t.Helper()
		var out struct{ ID string }
		json.Unmarshal([]byte(g.want(t, code, "POST", "/api/projects", `{"name":"Shed","git_url":`+string(mustJSON(t, bare))+more+`}`, "sB")), &out)
		return c.getProject(out.ID)
	}
	at := func(p *Project) string { return gitT(t, p.repoDir(), "log", "-1", "--format=%s") }

	// No base chosen: the default branch, as before.
	p := create(200, "")
	if p.GitBase != "main" || p.GitBranch != defaultGitBranch || at(p) != "init" {
		t.Fatalf("base %q, branch %q at %q", p.GitBase, p.GitBranch, at(p))
	}
	// Chosen when the project is made: the working branch starts there.
	q := create(200, `,"git_base":" dev "`)
	if q.GitBase != "dev" || q.GitBranch != defaultGitBranch || at(q) != "dev work" || gitT(t, q.repoDir(), "branch", "--show-current") != defaultGitBranch {
		t.Fatalf("base %q, branch %q at %q", q.GitBase, q.GitBranch, at(q))
	}
	create(400, `,"git_base":"nope"`)
	create(400, `,"git_base":"a..b"`)

	set := func(code int, p *Project, body, who string) string {
		t.Helper()
		return g.want(t, code, "POST", "/api/projects/"+p.ID, body, who)
	}
	// A wrong name changes nothing, also not what came with it.
	for _, bad := range []string{"nope", "a..b", "--upload-pack=x", "de"} {
		set(400, p, `{"git_base":"`+bad+`","test_command":"x"}`, "sB")
	}
	if p.GitBase != "main" || p.TestCommand != "" {
		t.Fatalf("a refused change was kept: %q %q", p.GitBase, p.TestCommand)
	}
	// The working branch has nothing of its own yet: it moves.
	if got := set(200, p, `{"git_base":"dev"}`, "sB"); !strings.Contains(got, "starts from dev") || p.GitBase != "dev" || at(p) != "dev work" {
		t.Fatalf("%s: base %q at %q", got, p.GitBase, at(p))
	}
	// Empty: the remote's default branch.
	if got := set(200, p, `{"git_base":""}`, "sB"); p.GitBase != "main" {
		t.Fatalf("%s: base %q", got, p.GitBase)
	}

	// Work that could be lost keeps the branch where it is: uncommitted, committed, pushed, or a task at work.
	stays := func(why string) {
		t.Helper()
		was := gitT(t, p.repoDir(), "rev-parse", "HEAD")
		if got := set(200, p, `{"git_base":"dev"}`, "sB"); !strings.Contains(got, "stays as it is") || p.GitBase != "dev" || gitT(t, p.repoDir(), "rev-parse", "HEAD") != was {
			t.Fatalf("%s: %s, base %q", why, got, p.GitBase)
		}
		p.GitBase = "main"
	}
	gitT(t, p.repoDir(), "checkout", "-q", "-B", defaultGitBranch, "origin/main")
	p.slot <- struct{}{}
	stays("a task works")
	<-p.slot
	writeAt(t, filepath.Join(p.repoDir(), "new.txt"), "x")
	stays("uncommitted")
	if !fileExists(filepath.Join(p.repoDir(), "new.txt")) {
		t.Fatal("the uncommitted file is gone")
	}
	gitT(t, p.repoDir(), "add", "-A")
	gitT(t, p.repoDir(), "commit", "-q", "-m", "own")
	stays("committed")
	gitT(t, p.repoDir(), "reset", "-q", "--hard", "origin/main")
	gitT(t, p.repoDir(), "push", "-q", "origin", defaultGitBranch)
	stays("pushed")
}
