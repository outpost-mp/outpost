package main

import (
	"log"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
)

// Deleting an account. Disabling one ends the person's access and keeps what they made; deleting removes the account
// and everything it owns from the controller, the same way the person's own Delete buttons would have: chats, tasks,
// projects (with everything in them, also what other people did there), Artifacts, memories, saved tasks, skills,
// pictures, 3D models, sidebar groups, API tokens and sign-ins. What is not removed is written down in
// docs/operations.md ("What deleting removes"): the audit log's lines, and backups made before.

// userOwned is what an account owns, as the confirm dialog shows it and as deleteUserData works through it.
type userOwned struct {
	Chats     int `json:"chats"`
	Tasks     int `json:"tasks"`
	Projects  int `json:"projects"`
	Shared    int `json:"shared_projects"` // of Projects: shared with at least one other person
	Stashes   int `json:"artifacts"`
	Memories  int `json:"memories"`
	Templates int `json:"saved_tasks"`
	Skills    int `json:"skills"`
	SharedSk  int `json:"shared_skills"` // of Skills: shared with everyone
	Pictures  int `json:"pictures"`
	Models3D  int `json:"models_3d"`
	Groups    int `json:"groups"`
	Tokens    int `json:"tokens"`

	chats, stashes, skills, gens, cads []string
	tasks                              []*Task // their own tasks outside their own projects
	projects                           []*Project
	projTasks                          map[string][]*Task // every task in one of their projects, whoever made it
}

func (o *userOwned) empty() bool {
	return o.Chats+o.Tasks+o.Projects+o.Stashes+o.Memories+o.Templates+o.Skills+o.Pictures+o.Models3D+o.Groups+o.Tokens == 0
}

// ownedBy lists what uid owns. Each store is read under its own lock, one at a time.
func (c *Controller) ownedBy(uid string) *userOwned {
	o := &userOwned{projTasks: map[string][]*Task{}}
	c.mu.Lock()
	mine := map[string]bool{}
	for _, p := range c.projects {
		if owns(uid, p.Owner) {
			o.projects = append(o.projects, p)
			mine[p.ID] = true
		}
	}
	for _, t := range c.tasks {
		switch {
		case mine[t.ProjectID]:
			o.projTasks[t.ProjectID] = append(o.projTasks[t.ProjectID], t)
		case owns(uid, t.Owner):
			o.tasks = append(o.tasks, t)
		default:
			continue
		}
		if owns(uid, t.Owner) {
			o.Tasks++
		}
	}
	for _, t := range c.templates {
		if owns(uid, t.Owner) {
			o.Templates++
		}
	}
	for _, t := range c.apiTokens {
		if owns(uid, t.Owner) {
			o.Tokens++
		}
	}
	c.mu.Unlock()
	o.Projects = len(o.projects)
	for _, p := range o.projects {
		p.mu.Lock()
		if len(p.Members) > 0 {
			o.Shared++
		}
		p.mu.Unlock()
	}
	c.chatMu.Lock()
	for id, ch := range c.chats {
		// Only its own: what other people wrote in its projects goes with each project (removeProjectChats looks
		// again at that moment), so a conversation someone moved out of a project meanwhile is not taken along.
		if owns(uid, ch.Owner) {
			o.chats = append(o.chats, id)
		}
	}
	c.chatMu.Unlock()
	o.chats = append(o.chats, c.lostWhere(func(l lostChat) bool { return l.readable && owns(uid, l.owner) })...)
	o.Chats = len(o.chats)
	all := c.stashAll()
	c.stash.mu.Lock()
	for id, s := range all {
		if owns(uid, s.Owner) {
			o.stashes = append(o.stashes, id)
		}
	}
	c.stash.mu.Unlock()
	o.Stashes = len(o.stashes)
	for _, m := range c.mem().all() {
		if owns(uid, m.Owner) {
			o.Memories++
		}
	}
	sk := c.skillDB()
	sk.mu.Lock()
	for _, s := range sk.list {
		if !s.Builtin && owns(uid, s.Owner) {
			o.skills = append(o.skills, s.ID)
			if s.Shared {
				o.SharedSk++
			}
		}
	}
	sk.mu.Unlock()
	o.Skills = len(o.skills)
	if c.gens != nil {
		c.gens.mu.Lock()
		for id, g := range c.gens.recs {
			if owns(uid, g.Owner) {
				o.gens = append(o.gens, id)
			}
		}
		c.gens.mu.Unlock()
	}
	o.Pictures = len(o.gens)
	if c.cad != nil {
		c.cad.mu.Lock()
		for id, g := range c.cad.recs {
			if owns(uid, g.Owner) {
				o.cads = append(o.cads, id)
			}
		}
		c.cad.mu.Unlock()
	}
	o.Models3D = len(o.cads)
	c.groupMu.Lock()
	for _, g := range c.groups {
		if owns(uid, g.Owner) {
			o.Groups++
		}
	}
	c.groupMu.Unlock()
	return o
}

// working is true while one of the tasks that would be deleted is still running.
func (o *userOwned) working() bool {
	if slices.ContainsFunc(o.tasks, taskActive) {
		return true
	}
	for _, ts := range o.projTasks {
		if slices.ContainsFunc(ts, taskActive) {
			return true
		}
	}
	return false
}

// deleteUserData removes everything in o and what else is kept under uid. It reports the first save that failed;
// what was already removed stays removed, and deleting again goes on from there.
func (c *Controller) deleteUserData(uid string, o *userOwned) error {
	var first error
	note := func(err error) {
		if err != nil && first == nil {
			first = err
		}
	}
	for _, p := range o.projects {
		c.deleteProjectNow(p, o.projTasks[p.ID], false)
	}
	for _, t := range o.tasks {
		c.deleteTaskNow(t)
	}
	c.lost.op.Lock() // not while one of them is being restored
	for _, id := range o.chats {
		c.removeChat(id)
	}
	c.lost.op.Unlock()
	for _, id := range o.stashes {
		c.stashDelete(id)
	}
	for _, id := range o.skills {
		if err := c.deleteSkill(uid, id); err != errSkillNotFound {
			note(err)
		}
	}
	for _, id := range o.gens {
		c.cancelGen(id) // a picture still being made: the node stops, and nothing is fetched into a deleted folder
		c.deleteGen(id)
	}
	for _, id := range o.cads {
		c.deleteCad(id)
	}
	for _, h := range c.sealed {
		note(h.forget(uid))
	}

	m := c.mem()
	m.mu.Lock()
	if was := m.list; slices.ContainsFunc(was, func(x Memory) bool { return owns(uid, x.Owner) }) {
		m.list = slices.DeleteFunc(slices.Clone(was), func(x Memory) bool { return owns(uid, x.Owner) })
		if err := m.saveLocked(); err != nil {
			m.list = was
			note(err)
		}
	}
	m.mu.Unlock()

	c.groupMu.Lock()
	if was := c.groups; slices.ContainsFunc(was, func(g Group) bool { return owns(uid, g.Owner) }) {
		c.groups = slices.DeleteFunc(slices.Clone(was), func(g Group) bool { return owns(uid, g.Owner) })
		if err := c.saveGroupsLocked(); err != nil {
			c.groups = was
			note(err)
		}
	}
	c.groupMu.Unlock()

	c.mu.Lock()
	n := len(c.templates)
	c.templates = slices.DeleteFunc(c.templates, func(t *Template) bool { return owns(uid, t.Owner) })
	if len(c.templates) != n {
		c.saveTemplatesLocked()
	}
	var shared []*Project // other people's projects this account was let into
	for _, p := range c.projects {
		shared = append(shared, p)
	}
	c.mu.Unlock()
	for _, p := range shared {
		p.mu.Lock()
		members, convs := p.Members, p.MemberChats
		i := slices.IndexFunc(members, func(m ProjectMember) bool { return m.UserID == uid })
		_, conv := convs[uid]
		if i >= 0 {
			p.Members = slices.Delete(slices.Clone(members), i, i+1)
		}
		if conv {
			p.MemberChats = maps.Clone(convs)
			delete(p.MemberChats, uid)
		}
		dir := p.dir
		p.mu.Unlock()
		if i < 0 && !conv {
			continue
		}
		if err := p.save(); err != nil {
			p.mu.Lock() // as it was, so that deleting again finds it and saves again
			p.Members, p.MemberChats = members, convs
			p.mu.Unlock()
			note(err)
			continue
		}
		refreshCopy(filepath.Join(dir, "project.json")) // the second copy would still name them
	}

	c.msgForgetUser(uid, "the account was deleted")
	c.nt.mu.Lock() // notifications still waiting for this person's browser
	c.nt.recent = slices.DeleteFunc(c.nt.recent, func(n Notification) bool { return n.Owner == uid })
	c.nt.mu.Unlock()
	return first
}

func (c *Controller) handleUserData(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	u := c.userByIDLocked(r.PathValue("id"))
	c.mu.Unlock()
	if u == nil {
		writeJSON(w, 404, map[string]string{"error": gone("user")})
		return
	}
	writeJSON(w, 200, c.ownedBy(u.ID))
}

// handleDeleteUser removes an account and all it owns. Never your own account and never the first admin (what was
// saved before there were accounts belongs to it). The account is switched off and signed out first, so nothing new
// is made while its data goes, and the account itself goes last: a controller that stops in the middle leaves a
// disabled account that can be deleted again.
func (c *Controller) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	me := c.me(r)
	c.mu.Lock()
	u := c.userByIDLocked(id)
	switch {
	case u == nil:
		c.mu.Unlock()
		writeJSON(w, 404, map[string]string{"error": gone("user")})
		return
	case me != nil && me.ID == u.ID:
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "you cannot delete your own account: another admin can"})
		return
	case u.ID == adminID:
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "the first admin account cannot be deleted: everything saved before there were accounts belongs to it. Disable it instead"})
		return
	}
	name := u.Name
	c.mu.Unlock()

	if c.ownedBy(id).working() {
		writeJSON(w, 409, map[string]string{"error": "a task of " + name + ", or in one of their projects, is still working: stop it first, then delete the account"})
		return
	}
	c.mu.Lock()
	if u = c.userByIDLocked(id); u == nil {
		c.mu.Unlock()
		writeJSON(w, 404, map[string]string{"error": gone("user")})
		return
	}
	if c.userByIDLocked(me.ID) != nil && !c.activeUserLocked(me.ID).isAdmin() {
		// Two admins deleting each other at the same moment: the one who got here second is already switched off.
		c.mu.Unlock()
		writeJSON(w, 403, map[string]string{"error": "your account was disabled just now"})
		return
	}
	u.Disabled, u.InviteHash = true, "" // no sign-in, no token, no invite link from here on
	c.revokeUserLocked(id)
	c.saveUsersLocked()
	c.mu.Unlock()
	c.usersSavedNow() // before anything is deleted: a crash halfway must not leave the account working

	// Twice or more: a request of theirs that was already under way can still have saved something.
	var o *userOwned
	for try := 0; try < 5; try++ {
		if o = c.ownedBy(id); o.working() {
			writeJSON(w, 409, map[string]string{"error": "a task of " + name + " started just now: the account is disabled, stop the task, then delete the account"})
			return
		}
		if err := c.deleteUserData(id, o); err != nil {
			writeJSON(w, 500, map[string]string{"error": "not everything of " + name + " could be deleted, so the account stays, disabled: " + explainErr(err) + ". Delete it again when the disk is in order"})
			return
		}
		if c.ownedBy(id).empty() {
			break
		}
	}
	if left := c.ownedBy(id); !left.empty() {
		writeJSON(w, 500, map[string]any{"error": "something of " + name + " is still being written, so the account stays, disabled: delete it again in a moment", "left": left})
		return
	}

	c.mu.Lock()
	c.users = slices.DeleteFunc(c.users, func(x *User) bool { return x.ID == id })
	c.revokeUserLocked(id)
	c.saveUsersLocked()
	c.mu.Unlock()
	// Once more: a request of theirs that was let in before the account was switched off can have saved something since.
	if late := c.ownedBy(id); !late.empty() {
		if err := c.deleteUserData(id, late); err != nil {
			log.Printf("delete account %s: something saved late could not be removed: %v", id, err)
		}
	}
	c.localUsage().forgetTokenOwner(id)
	c.usersSavedNow()
	c.templatesSavedNow()
	c.signInsSavedNow() // "deleted" is only answered once the sign-ins, tokens and share links are gone from the disk too
	c.sharesSavedNow()
	c.audit(r, "user.delete", name)
	writeJSON(w, 200, map[string]bool{"ok": true})
}
