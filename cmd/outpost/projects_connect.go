package main

import (
	"context"
	"encoding/json"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"outpost/internal/store"
)

// handleConnectGit attaches a git repository to a project that was made as a plain folder.
// The repository is cloned beside the project, the project's current files are laid over the
// clone (so they show up as changes to commit on the working branch), and the folders are swapped.
// A step that fails before the swap changes nothing.
func (c *Controller) handleConnectGit(w http.ResponseWriter, r *http.Request) {
	if refuseInbox(w, r.PathValue("id"), "connected to a git repository") {
		return
	}
	p := c.getProject(r.PathValue("id"))
	if p == nil {
		writeJSON(w, 404, map[string]string{"error": gone("project")})
		return
	}
	var req projectReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	p.mu.Lock()
	already, connecting := p.GitURL != "", p.connecting
	p.mu.Unlock()
	if connecting {
		writeJSON(w, 409, map[string]string{"error": "the repository is still being cloned; give it a few minutes"})
		return
	}
	if already {
		writeJSON(w, 409, map[string]string{"error": "this project is already connected to a repository"})
		return
	}
	if strings.TrimSpace(req.GitURL) == "" {
		writeJSON(w, 400, map[string]string{"error": "give the repository's git URL"})
		return
	}
	select {
	case p.slot <- struct{}{}:
		defer func() { <-p.slot }()
	default:
		writeJSON(w, 409, map[string]string{"error": "a task is working in this project; connect the repository when it finishes"})
		return
	}
	// From here every refusal is kept on the project, not only answered: the window that asked may be gone by then.
	p.mu.Lock()
	p.connecting, p.connectErr = true, ""
	p.mu.Unlock()
	defer func() {
		if r := recover(); r != nil {
			defer crashAfterCleanup("connecting a repository", r)()
		}
		p.mu.Lock()
		p.connecting = false
		p.mu.Unlock()
	}()
	fail := func(code int, err error) {
		p.mu.Lock()
		p.connectErr = err.Error()
		p.mu.Unlock()
		writeJSON(w, code, map[string]string{"error": err.Error()})
	}
	// Not the request's context: a reloaded or closed page ended the clone, and the project then said it had timed out.
	// cloneProject has a time limit of its own.
	ctx := context.WithoutCancel(r.Context())
	// A scratch project holds the git settings and does the clone next to the real folder.
	tmp := &Project{Name: p.Name, GitURL: strings.TrimSpace(req.GitURL), dir: filepath.Join(p.dir, ".connect")}
	req.Name = ""
	if err := c.applyProjectReq(tmp, projectReq{GitBranch: req.GitBranch, GitBase: req.GitBase, GitUser: req.GitUser, GitToken: req.GitToken, GitSSHKey: req.GitSSHKey}); err != nil {
		fail(500, err)
		return
	}
	if (req.GitPush != nil && *req.GitPush) || (req.GitPR != nil && *req.GitPR) {
		tmp.GitPush = req.GitPush != nil && *req.GitPush
		tmp.GitPR = req.GitPR != nil && *req.GitPR
	}
	tmp.GitTasks = req.GitTasks != nil && *req.GitTasks
	if err := checkGitTasks(tmp.GitTasks, tmp.GitPush, tmp.GitURL); err != nil {
		fail(400, err)
		return
	}
	if tmp.GitPR {
		if err := checkPulls(ctx, tmp.GitURL, tmp.GitTokenEnc != ""); err != nil {
			fail(400, err)
			return
		}
	}
	os.RemoveAll(tmp.dir)
	defer os.RemoveAll(tmp.dir)
	if err := os.MkdirAll(tmp.dir, 0o700); err != nil {
		fail(500, err)
		return
	}
	if err := c.cloneProject(ctx, tmp); err != nil {
		fail(400, err)
		return
	}
	if err := copyFilesBeside(p.repoDir(), tmp.repoDir()); err != nil {
		fail(500, err)
		return
	}
	if err := store.SwapDir(tmp.repoDir(), p.repoDir()); err != nil {
		fail(500, err)
		return
	}
	forgetRepoCount(p.repoDir()) // the settings window would say for some seconds that no files came
	// The server's host key was learned by the clone: keep it, so the first push checks it instead of
	// accepting whatever it is shown.
	if err := os.Rename(filepath.Join(tmp.dir, "known_hosts"), filepath.Join(p.dir, "known_hosts")); err != nil && !os.IsNotExist(err) {
		log.Printf("project %s: the git server's host key was not kept; the first push will learn it again: %v", p.ID, explainErr(err))
	}
	p.mu.Lock()
	p.GitURL, p.GitBranch, p.GitBase = tmp.GitURL, tmp.GitBranch, tmp.GitBase
	p.GitUser, p.GitTokenEnc, p.GitKeyEnc = tmp.GitUser, tmp.GitTokenEnc, tmp.GitKeyEnc
	p.GitPush, p.GitPR, p.GitTasks, p.GitParked = tmp.GitPush, tmp.GitPR, tmp.GitTasks, ""
	p.mu.Unlock()
	if err := p.save(); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	c.projectEvent(p, "git", "Connected to a git repository")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// copyProjectFiles copies every regular file of a project's folder from src to dst with its permission bits
// (symlinks are left out, as everywhere in projects). Any file or folder it cannot copy is an error: the
// caller may remove src afterwards.
func copyProjectFiles(src, dst string) error { return copyFilesIn(src, dst, false) }

// copyFilesBeside is copyProjectFiles into a fresh clone: whatever git would take for a .git folder stays behind, at any
// depth, because the clone's own must not be replaced (its settings name commands and the address the token goes to).
func copyFilesBeside(src, clone string) error { return copyFilesIn(src, clone, true) }

func copyFilesIn(src, dst string, noGit bool) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if noGit && p != src && inGitDir(d.Name()) {
			log.Printf("connecting to git: %s is git's own and was left out", p)
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		if err := copyFileAtomic(p, to); err != nil {
			return err
		}
		if st, err := d.Info(); err == nil {
			return os.Chmod(to, st.Mode().Perm())
		}
		return nil
	})
}
