package main

// The Inbox: a built-in, virtual project that is the home of every task started without a project.
// Nothing is stored for it: tasks keep ProjectID "" on disk (and old binaries read them as before), and
// GET /api/projects shows them as project "inbox", scoped to the signed-in user. It has no repo, cannot be
// renamed, deleted, duplicated or given settings, and it is never a place a task is filed into by id:
// a request that names it means "no project" (normProjectID).

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const inboxID = "inbox"

// normProjectID turns the Inbox's id into "no project", which is what an unfiled task has on disk.
func normProjectID(id string) string {
	if strings.TrimSpace(id) == inboxID {
		return ""
	}
	return strings.TrimSpace(id)
}

// inboxView is the Inbox as GET /api/projects lists it; n is the number of the user's unfiled tasks.
func inboxView(n int) projectView {
	return projectView{ID: inboxID, Name: "Inbox", Virtual: true, Tasks: n}
}

// projectList is what GET /api/projects (and the state stream) sends: the Inbox first, then the user's projects.
func (c *Controller) projectList(uid string) []projectView {
	c.mu.Lock()
	n := 0
	for _, t := range c.tasks {
		if t.ProjectID == "" && owns(uid, t.Owner) {
			n++
		}
	}
	c.mu.Unlock()
	return append([]projectView{inboxView(n)}, c.projectViews(uid)...)
}

// refuseInbox answers 400 when a project route names the Inbox; it reports whether it did.
func refuseInbox(w http.ResponseWriter, id, what string) bool {
	if id != inboxID {
		return false
	}
	writeJSON(w, 400, map[string]string{"error": "The Inbox is built in and holds your tasks that are in no project; it cannot be " + what + "."})
	return true
}

// handleTaskStartProject makes a new project from a copy of an unfiled task's result files. The task stays
// where it is (still unfiled); nothing else moves.
func (c *Controller) handleTaskStartProject(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	me := c.me(r)
	if t == nil || !owns(me.ID, t.Owner) {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	t.mu.Lock()
	filed, title, prompt, src := t.ProjectID != "", t.Title, t.Prompt, t.repoDir()
	t.mu.Unlock()
	if filed {
		writeJSON(w, 400, map[string]string{"error": "this task is already in a project"})
		return
	}
	if taskActive(t) {
		writeJSON(w, 409, map[string]string{"error": "the task is still working; start a project from its files when it has finished"})
		return
	}
	files := listRepo(src)
	if len(files) == 0 {
		writeJSON(w, 400, map[string]string{"error": "this task has no files yet"})
		return
	}
	name := strings.TrimSpace(title)
	if name == "" {
		name = strings.TrimSpace(strings.SplitN(strings.TrimSpace(prompt), "\n", 2)[0])
	}
	if rs := []rune(name); len(rs) > 60 {
		name = string(rs[:60]) + "…"
	}
	if name == "" {
		name = "From a task"
	}
	p := &Project{Schema: projectSchema, Owner: me.ID, ID: newID("proj"), Name: name, Created: time.Now(), slot: make(chan struct{}, 1)}
	p.dir = filepath.Join(c.projectsDir(), p.ID)
	fail := func(code int, err error) {
		os.RemoveAll(p.dir)
		writeJSON(w, code, map[string]string{"error": err.Error()})
	}
	if err := os.MkdirAll(p.repoDir(), 0o755); err != nil {
		fail(500, err)
		return
	}
	if err := copyProjectFiles(src, p.repoDir()); err != nil {
		fail(500, err)
		return
	}
	if err := p.save(); err != nil {
		fail(500, err)
		return
	}
	c.mu.Lock()
	c.projects[p.ID] = p
	c.mu.Unlock()
	b, _ := json.Marshal(map[string]any{"id": p.ID, "name": p.Name, "files": len(files)})
	w.Header().Set("Content-Type", "application/json")
	w.Write(b)
}
