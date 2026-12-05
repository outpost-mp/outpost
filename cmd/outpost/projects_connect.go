package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// handleConnectGit attaches a git repository to a project that was made as a plain folder.
// The repository is cloned beside the project, the project's current files are laid over the
// clone (so they show up as changes to commit on the working branch), and the folders are swapped.
// Nothing changes if any step fails.
func (c *Controller) handleConnectGit(w http.ResponseWriter, r *http.Request) {
	if refuseInbox(w, r.PathValue("id"), "connected to a git repository") {
		return
	}
	p := c.getProject(r.PathValue("id"))
	if p == nil {
		writeJSON(w, 404, map[string]string{"error": "no such project"})
		return
	}
	var req projectReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "bad request"})
		return
	}
	p.mu.Lock()
	already := p.GitURL != ""
	p.mu.Unlock()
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
	// A scratch project holds the git settings and does the clone next to the real folder.
	tmp := &Project{Name: p.Name, GitURL: strings.TrimSpace(req.GitURL), dir: filepath.Join(p.dir, ".connect")}
	req.Name = ""
	if err := c.applyProjectReq(tmp, projectReq{GitBranch: req.GitBranch, GitUser: req.GitUser, GitToken: req.GitToken, GitSSHKey: req.GitSSHKey}); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if (req.GitPush != nil && *req.GitPush) || (req.GitPR != nil && *req.GitPR) {
		tmp.GitPush = req.GitPush != nil && *req.GitPush
		tmp.GitPR = req.GitPR != nil && *req.GitPR
	}
	os.RemoveAll(tmp.dir)
	defer os.RemoveAll(tmp.dir)
	if err := os.MkdirAll(tmp.dir, 0o700); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if err := c.cloneProject(r.Context(), tmp); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if err := copyTree(p.repoDir(), tmp.repoDir()); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	old := filepath.Join(tmp.dir, "old")
	if err := os.Rename(p.repoDir(), old); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if err := os.Rename(tmp.repoDir(), p.repoDir()); err != nil {
		_ = os.Rename(old, p.repoDir()) // put the original back
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	p.mu.Lock()
	p.GitURL, p.GitBranch, p.GitBase = tmp.GitURL, tmp.GitBranch, tmp.GitBase
	p.GitUser, p.GitTokenEnc, p.GitKeyEnc = tmp.GitUser, tmp.GitTokenEnc, tmp.GitKeyEnc
	p.GitPush, p.GitPR = tmp.GitPush, tmp.GitPR
	p.mu.Unlock()
	if err := p.save(); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	c.projectEvent(p, "git", "Connected to a git repository")
	writeJSON(w, 200, map[string]bool{"ok": true})
}
