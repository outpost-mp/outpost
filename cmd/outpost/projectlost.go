package main

// A task or conversation made in a shared project stays its maker's own item, but it works in the project's
// folder and answers with the project's instructions and files. Access to the project used to be checked only
// when the item was made, so a person the owner had removed kept reading and writing the project through the
// tasks and conversations they already had. The rules here are applied by the gate (scopeGate) on every request
// and again where work starts in the background:
//
//   - no access any more ("lost"): the person may read the conversation, stop it and delete it, nothing else;
//     the task's files are the project's, so they are not listed or served;
//   - "Can use": everything a task does, but not writing a chosen file by hand (that is what "Can edit" adds)
//     and not making a public link to the task, which would publish the project's files (the owner's call).
//
// Admins are not held by the gate, as everywhere.

import (
	"net/http"
	"strings"
)

// lostAllowed are the routes left to the owner of a task or conversation whose project they can no longer open.
var lostAllowed = map[string]bool{
	"GET /api/tasks/{id}": true, "DELETE /api/tasks/{id}": true, "POST /api/tasks/{id}/cancel": true,
	"GET /api/chats/{id}": true, "DELETE /api/chats/{id}": true, "POST /api/chats/{id}/stop": true,
}

// itemRouteNeeds is the project access a task route takes beyond "use", for a task in a project.
var itemRouteNeeds = map[string]string{
	"POST /api/tasks/{id}/file":         shareEdit, // a hand edit writes chosen bytes to a chosen path of the shared files
	"POST /api/tasks/{id}/comments/fix": "owner",   // read with the project's git token, which is the owner's
	"POST /api/tasks/{id}/shares":       "owner",   // a public link serves the project's files to anyone who has it
}

const (
	msgProjectLost  = "you no longer have access to this project, so this can only be read, stopped or deleted; ask the project's owner to share it with you again"
	msgNeedEdit     = "you can use this project but not change its files by hand; ask its owner for edit access"
	msgNeedZipEdit  = "you can use this project but not unpack a zip over its files; ask its owner for edit access, or attach the files one by one"
	msgNeedOwnerPub = "only the project's owner can make a public link to a task in it"
)

// itemProject is the project a task or conversation sits in ("" for none, or for another kind of item).
func (c *Controller) itemProject(kind, id string) string {
	switch kind {
	case "task":
		if t := c.getTask(id); t != nil {
			t.mu.Lock()
			defer t.mu.Unlock()
			return t.ProjectID
		}
	case "chat":
		if ch := c.getChat(id); ch != nil {
			ch.mu.Lock()
			defer ch.mu.Unlock()
			return ch.ProjectID
		}
	}
	return ""
}

// projectLost reports whether the person can no longer open the project. A project that is gone is not lost:
// its tasks keep their conversation only, and nothing of anyone else's is left to reach.
func (c *Controller) projectLost(uid, projectID string) bool {
	p := c.getProject(projectID)
	if p == nil || c.projectAccess(uid, p) != "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.ownerIsAdminLocked(uid) // an admin opens every project, shared with them or not
}

// accountOff reports whether the owner's account is switched off or gone: nothing new starts in its name.
func (c *Controller) accountOff(owner string) bool {
	return c.currentUser(ownerID(owner)) == nil
}

// taskRoutes is where the routes of one task start.
const taskRoutes = "/api/tasks/{id}/"

// msgTaskLost is what an admin is told who tries to run a task whose owner lost its project.
const msgTaskLost = "this task's owner no longer has access to its project, so it can only be read, stopped or deleted; share the project with them again first"

// lostTaskForAdmin answers false (and writes the refusal) when an admin's request would start work on a task
// whose owner lost its project. startTask would not run it, but the handlers change things first (a re-run
// rewinds the project's files) and would still answer ok.
func (c *Controller) lostTaskForAdmin(w http.ResponseWriter, r *http.Request, pat string) bool {
	if !strings.HasPrefix(pat, http.MethodPost+" "+taskRoutes) || lostAllowed[pat] {
		return true
	}
	t := c.getTask(pathParam(pat, r.URL.EscapedPath(), "id"))
	if t == nil || !c.taskProjectLost(t) {
		return true
	}
	writeJSON(w, 409, map[string]string{"error": msgTaskLost})
	return false
}

// taskProjectLost is projectLost for the task's owner. t.mu must not be held.
func (c *Controller) taskProjectLost(t *Task) bool {
	t.mu.Lock()
	owner, pid := t.Owner, t.ProjectID
	t.mu.Unlock()
	return pid != "" && c.projectLost(owner, pid)
}

// lostProjectGate answers false (and writes the refusal) when the route asks more of the item's project than
// the person has. The item is the person's own: the gate has checked that.
func (c *Controller) lostProjectGate(w http.ResponseWriter, u *User, pat, kind, id string) bool {
	if kind != "task" && kind != "chat" {
		return true
	}
	p := c.getProject(c.itemProject(kind, id))
	if p == nil {
		return true
	}
	have := c.projectAccess(u.ID, p)
	if have == "" {
		if lostAllowed[pat] {
			return true
		}
		writeJSON(w, 403, map[string]string{"error": msgProjectLost})
		return false
	}
	if need := itemRouteNeeds[pat]; accessRank[have] < accessRank[need] {
		msg := msgNeedEdit
		if need == "owner" {
			msg = msgNeedOwnerPub
			if strings.HasSuffix(pat, "/comments/fix") {
				msg = "only the project's owner can do this: the comments are read with the project's own token"
			}
		}
		writeJSON(w, 403, map[string]string{"error": msg})
		return false
	}
	return true
}

// stopWorkOf stops what the person has running: every active task and busy conversation of theirs, or with a
// project id only those in that project. It is called when an account is switched off and when a person loses
// a project, so that nothing keeps writing files, running commands or pushing in their name. The tasks keep
// what they wrote and say why they stopped.
func (c *Controller) stopWorkOf(uid, projectID, why string) {
	uid = ownerID(uid)
	for _, t := range c.allTasks() {
		t.mu.Lock()
		mine := owns(uid, t.Owner) && (projectID == "" || t.ProjectID == projectID)
		active := t.Status != "done" && t.Status != "failed" && t.Status != "cancelled"
		cancel := t.cancel
		if mine && active {
			t.AutoResume = false
		}
		t.mu.Unlock()
		if !mine || !active {
			continue
		}
		if cancel != nil {
			cancel()
		}
		t.setStatus("cancelled")
		t.logf("warn", "Stopped: %s.", why)
		t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: "Stopped: " + why + ". Files written so far are kept."})
	}
	c.chatMu.Lock() // the chat list has its own lock: read under c.mu, a chat made or deleted in this moment stopped the controller
	chats := make([]*Chat, 0, len(c.chats))
	for _, ch := range c.chats {
		chats = append(chats, ch)
	}
	c.chatMu.Unlock()
	for _, ch := range chats {
		ch.mu.Lock()
		if owns(uid, ch.Owner) && (projectID == "" || ch.ProjectID == projectID) {
			if ch.cancel != nil {
				ch.cancel()
			}
			ch.stopOpinionsLocked()
		}
		ch.mu.Unlock()
	}
}

// streamStillOK reports whether the caller who opened a live stream may still have it: the session or token it
// came with still stands and its account is on, and for a task or conversation (kind, id) the item is still
// theirs to read. A request with no sign-in at all never came through the router (a call inside the
// controller), so there is nothing to look up again.
func (c *Controller) streamStillOK(r *http.Request, kind, id string) bool {
	if tok, _ := sessionToken(r); tok == "" && r.Header.Get("Authorization") == "" && r.Header.Get("X-Api-Key") == "" {
		return true
	}
	u := c.identify(r)
	if u == nil {
		return false
	}
	if kind == "" || u.isAdmin() {
		return true
	}
	owner, ok := c.ownerOfItem(kind, id)
	return ok && owns(u.ID, owner) && !c.projectLost(u.ID, c.itemProject(kind, id))
}
