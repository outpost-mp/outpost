package main

// Sidebar groups: named, coloured folders that hold tasks and chats. A task or
// chat is in at most one group (its GroupID); the group list and its order live
// on the controller in data/groups.json so every browser and phone sees the
// same sidebar. Deleting a group keeps its tasks and chats and just ungroups them.

import (
	"encoding/json"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"time"
)

type Group struct {
	ID    string `json:"id"`
	Owner string `json:"owner,omitempty"` // user id; empty (saved before 1.0.0) is the admin (users.go)
	Name  string `json:"name"`
	Color string `json:"color"` // one of groupColors
}

const (
	maxGroups    = 100
	maxGroupName = 40
)

var groupColors = []string{"blue", "green", "purple", "amber", "red", "teal"}

func validGroupColor(s string) bool {
	for _, c := range groupColors {
		if c == s {
			return true
		}
	}
	return false
}

func (c *Controller) groupsFile() string { return filepath.Join(c.dataDir, "groups.json") }

// loadGroups reads groups.json (or its backup copy). Must run before the server starts.
func (c *Controller) loadGroups() {
	c.groupMu.Lock()
	defer c.groupMu.Unlock()
	c.groups = []Group{}
	if c.loadList("sidebar groups", c.groupsFile(), "", decodeInto(&c.groups)) != nil || c.groups == nil {
		c.groups = []Group{}
	}
}

// saveGroupsLocked writes the list; the caller holds groupMu.
func (c *Controller) saveGroupsLocked() error {
	b, _ := json.MarshalIndent(c.groups, "", "  ")
	err := writeFileAtomicBackup(c.groupsFile(), b, 0o600) // loadGroups goes back to the second copy when this one is damaged
	if err == nil {
		refreshCopy(c.groupsFile()) // a group that was deleted or renamed must not stay readable in the previous copy
	}
	return err
}

func (c *Controller) groupExists(uid, id string) bool {
	c.groupMu.Lock()
	defer c.groupMu.Unlock()
	for _, g := range c.groups {
		if g.ID == id && owns(uid, g.Owner) {
			return true
		}
	}
	return false
}

func cleanGroupName(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxGroupName {
		s = string(r[:maxGroupName])
	}
	return s
}

func (c *Controller) groupRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/groups", c.auth(c.handleListGroups))
	mux.HandleFunc("POST /api/groups", c.auth(c.handleCreateGroup))
	mux.HandleFunc("POST /api/groups/{id}", c.auth(c.handleUpdateGroup))
	mux.HandleFunc("DELETE /api/groups/{id}", c.auth(c.handleDeleteGroup))
	mux.HandleFunc("POST /api/chats/{id}/meta", c.auth(c.handleChatMeta))
}

func (c *Controller) handleListGroups(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, c.groupList(c.me(r).ID))
}

// groupList is a copy of the task groups (also pushed with the state).
func (c *Controller) groupList(uid string) []Group {
	c.groupMu.Lock()
	defer c.groupMu.Unlock()
	out := []Group{}
	for _, g := range c.groups {
		if owns(uid, g.Owner) {
			out = append(out, g)
		}
	}
	return out
}

func (c *Controller) handleCreateGroup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name  string `json:"name"`
		Color string `json:"color"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	name := cleanGroupName(req.Name)
	if name == "" {
		writeJSON(w, 400, map[string]string{"error": "the group needs a name"})
		return
	}
	c.groupMu.Lock()
	defer c.groupMu.Unlock()
	me := c.me(r).ID
	mine := 0
	for _, g := range c.groups {
		if owns(me, g.Owner) {
			mine++
		}
	}
	if mine >= maxGroups {
		writeJSON(w, 400, map[string]string{"error": "too many groups; delete some first"})
		return
	}
	for _, g := range c.groups {
		if owns(me, g.Owner) && strings.EqualFold(g.Name, name) {
			writeJSON(w, 400, map[string]string{"error": "a group with that name already exists"})
			return
		}
	}
	color := req.Color
	if !validGroupColor(color) {
		color = groupColors[len(c.groups)%len(groupColors)]
	}
	g := Group{ID: newID("grp"), Owner: me, Name: name, Color: color}
	c.groups = append(c.groups, g)
	if err := c.saveGroupsLocked(); err != nil {
		c.groups = c.groups[:len(c.groups)-1]
		writeJSON(w, 500, map[string]string{"error": "could not save: " + err.Error()})
		return
	}
	writeJSON(w, 200, g)
}

// handleUpdateGroup renames a group, recolours it, or moves it (position is the
// new 0-based index in the list). Any field may be left out.
func (c *Controller) handleUpdateGroup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name     *string `json:"name"`
		Color    *string `json:"color"`
		Position *int    `json:"position"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	c.groupMu.Lock()
	defer c.groupMu.Unlock()
	idx := -1
	for i, g := range c.groups {
		if g.ID == r.PathValue("id") {
			idx = i
		}
	}
	if idx < 0 {
		writeJSON(w, 404, map[string]string{"error": gone("group")})
		return
	}
	old := append([]Group{}, c.groups...)
	g := c.groups[idx]
	if req.Name != nil {
		name := cleanGroupName(*req.Name)
		if name == "" {
			writeJSON(w, 400, map[string]string{"error": "the group needs a name"})
			return
		}
		for i, o := range c.groups {
			if i != idx && owns(ownerID(g.Owner), o.Owner) && strings.EqualFold(o.Name, name) {
				writeJSON(w, 400, map[string]string{"error": "a group with that name already exists"})
				return
			}
		}
		g.Name = name
	}
	if req.Color != nil {
		if !validGroupColor(*req.Color) {
			writeJSON(w, 400, map[string]string{"error": "that is not one of the group colors: pick one from the list"})
			return
		}
		g.Color = *req.Color
	}
	c.groups[idx] = g
	if req.Position != nil {
		// The position counts among this person's groups only; other people's keep their places.
		p := *req.Position
		if p < 0 {
			p = 0
		}
		rest := append(append([]Group{}, c.groups[:idx]...), c.groups[idx+1:]...)
		var own []int
		for i, o := range rest {
			if ownerID(o.Owner) == ownerID(g.Owner) {
				own = append(own, i)
			}
		}
		at := len(rest)
		if p < len(own) {
			at = own[p]
		} else if len(own) > 0 {
			at = own[len(own)-1] + 1
		}
		c.groups = append(rest[:at], append([]Group{g}, rest[at:]...)...)
	}
	if err := c.saveGroupsLocked(); err != nil {
		c.groups = old
		writeJSON(w, 500, map[string]string{"error": "could not save: " + err.Error()})
		return
	}
	writeJSON(w, 200, g)
}

// handleDeleteGroup removes a group; its tasks and chats stay and become ungrouped.
func (c *Controller) handleDeleteGroup(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	c.groupMu.Lock()
	idx := -1
	for i, g := range c.groups {
		if g.ID == id {
			idx = i
		}
	}
	if idx < 0 {
		c.groupMu.Unlock()
		writeJSON(w, 404, map[string]string{"error": gone("group")})
		return
	}
	old := append([]Group{}, c.groups...)
	c.groups = append(c.groups[:idx], c.groups[idx+1:]...)
	if err := c.saveGroupsLocked(); err != nil {
		c.groups = old
		c.groupMu.Unlock()
		writeJSON(w, 500, map[string]string{"error": "could not save: " + err.Error()})
		return
	}
	c.groupMu.Unlock()
	c.mu.Lock()
	tasks := make([]*Task, 0, len(c.tasks))
	for _, t := range c.tasks {
		tasks = append(tasks, t)
	}
	c.mu.Unlock()
	for _, t := range tasks {
		t.mu.Lock()
		if t.GroupID == id {
			t.GroupID = ""
			t.saveLocked()
		}
		t.mu.Unlock()
	}
	c.chatMu.Lock()
	chats := make([]*Chat, 0, len(c.chats))
	for _, ch := range c.chats {
		chats = append(chats, ch)
	}
	c.chatMu.Unlock()
	for _, ch := range chats {
		ch.mu.Lock()
		if ch.GroupID == id {
			ch.GroupID = ""
			ch.saveLocked()
		}
		ch.mu.Unlock()
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleChatMeta renames a chat or moves it into a group ("" = no group).
func (c *Controller) handleChatMeta(w http.ResponseWriter, r *http.Request) {
	ch := c.getChat(r.PathValue("id"))
	if ch == nil {
		writeJSON(w, 404, map[string]string{"error": gone("chat")})
		return
	}
	var req struct {
		Title *string `json:"title"`
		Group *string `json:"group"`
		// Project moves the chat into a project ("" takes it out; chat_project.go).
		Project *string `json:"project_id"`
		// Archived hides the chat from the sidebar (a chat in a project cannot be archived).
		Archived *bool `json:"archived"`
		// Resolved moves a project thread to the Resolved group of the Threads pane, and back.
		Resolved *bool `json:"resolved"`
		// Pinned keeps a project thread at the top of the Threads pane; resolving it unpins it.
		Pinned *bool `json:"pinned"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	if req.Project != nil {
		v := normProjectID(*req.Project) // the Inbox is "no project"
		req.Project = &v
	}
	if req.Project != nil && *req.Project != "" && !c.canUseProject(c.me(r), *req.Project) {
		writeJSON(w, 404, map[string]string{"error": gone("project")})
		return
	}
	if req.Group != nil && *req.Group != "" && !c.groupExists(c.me(r).ID, *req.Group) {
		writeJSON(w, 400, map[string]string{"error": gone("group")})
		return
	}
	title := ""
	if req.Title != nil {
		title = cleanGroupName(*req.Title)
		if title == "" {
			writeJSON(w, 400, map[string]string{"error": "the name cannot be empty: type one"})
			return
		}
	}
	// A thread reports to its project chat, and a project chat is where its threads report, so neither
	// can change project: the links (ParentID) would point into another project.
	if req.Project != nil {
		ch.mu.Lock()
		moving, parent := ch.ProjectID != *req.Project, ch.ParentID
		ch.mu.Unlock()
		// A thread whose project chat was deleted reports to nothing, so it can move.
		if moving && parent != "" && c.getChat(parent) != nil {
			writeJSON(w, 400, map[string]string{"error": "a thread stays with its project chat"})
			return
		}
		if moving && c.chatHasThreads(ch.ID) {
			writeJSON(w, 400, map[string]string{"error": "this chat has threads, so it stays with its project"})
			return
		}
	}
	movedFrom := ""
	ch.mu.Lock()
	if req.Resolved != nil && *req.Resolved && ch.ParentID == "" {
		ch.mu.Unlock()
		writeJSON(w, 400, map[string]string{"error": "only a thread can be resolved"})
		return
	}
	if req.Pinned != nil && *req.Pinned && ch.ParentID == "" {
		ch.mu.Unlock()
		writeJSON(w, 400, map[string]string{"error": "only a thread can be pinned"})
		return
	}
	if req.Archived != nil && *req.Archived {
		toProject := ch.ProjectID != ""
		if req.Project != nil {
			toProject = *req.Project != ""
		}
		if toProject {
			ch.mu.Unlock()
			writeJSON(w, 400, map[string]string{"error": "a chat in a project cannot be archived; the project keeps its conversations"})
			return
		}
	}
	if req.Title != nil {
		ch.Title = title
		ch.AutoTitle = false
	}
	if req.Archived != nil {
		ch.Archived = *req.Archived
	}
	if req.Resolved != nil {
		ch.Resolved = *req.Resolved
		ch.Pinned = ch.Pinned && !ch.Resolved
	}
	if req.Pinned != nil {
		ch.Pinned = *req.Pinned
		ch.Resolved = ch.Resolved && !ch.Pinned // a pinned thread is not put away
	}
	if req.Group != nil {
		ch.GroupID = *req.Group
	}
	if req.Project != nil && ch.ProjectID != *req.Project {
		movedFrom = ch.ProjectID
		ch.ProjectID = *req.Project
		if ch.ParentID != "" { // only a thread whose project chat is gone gets here with one
			c.chatMu.Lock() // chatRoomLocked reads it under this one
			ch.ParentID, ch.Resolved, ch.Pinned = "", false, false
			c.chatMu.Unlock()
		}
		if ch.ProjectID != "" {
			ch.Archived = false // a project conversation is never archived
		}
		if ch.ProjectID == "" && projectOnlyNode(ch.Node) {
			ch.Node = "auto" // the project's planner answers project conversations only
		}
	}
	ch.saveLocked()
	out := map[string]any{"id": ch.ID, "title": ch.Title, "group": ch.GroupID, "project_id": ch.ProjectID, "archived": ch.Archived}
	ch.mu.Unlock()
	if movedFrom != "" {
		c.unlinkProjectChat(movedFrom, ch.ID)
	}
	taskLive.changed("chat_" + ch.ID) // the other tabs and devices that have it open show the new name
	writeJSON(w, 200, out)
}

// chatHasThreads reports whether any chat is a thread of chatID.
func (c *Controller) chatHasThreads(chatID string) bool {
	for _, ch := range c.allChats() {
		if ch.parentID() == chatID {
			return true
		}
	}
	return false
}

// movedProjectChat stands in p.ConvChatID for a project chat that was moved out of the project. It names
// no chat, so the project is in the same state as after its chat was deleted: the next message starts a
// new project chat (or the oldest conversation left is claimed), and the old log is not copied again.
const movedProjectChat = "moved"

// unlinkProjectChat makes the project forget chatID as its project chat (the owner's or a member's)
// after the chat was moved out of it. Without this the project's page kept posting into a chat that
// now belongs to another project, or to none.
func (c *Controller) unlinkProjectChat(projectID, chatID string) {
	p := c.getProject(projectID)
	if p == nil {
		return
	}
	convCreateMu.Lock()
	defer convCreateMu.Unlock()
	changed := false
	p.mu.Lock()
	if p.ConvChatID == chatID {
		p.ConvChatID, changed = movedProjectChat, true
	}
	for uid, id := range p.MemberChats {
		if id == chatID {
			delete(p.MemberChats, uid)
			changed = true
		}
	}
	p.mu.Unlock()
	if !changed {
		return
	}
	if err := p.save(); err != nil {
		log.Printf("project %s: could not save after its chat was moved out: %v", projectID, explainErr(err))
	}
}

// handleArchiveOlder archives the caller's chats outside any project that have had no new message for
// the given number of days and are not answering. It is a button, never automatic.
func (c *Controller) handleArchiveOlder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Days int `json:"days"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil || req.Days < 1 || req.Days > 3650 {
		writeJSON(w, 400, map[string]string{"error": "give a number of days from 1 to 3650"})
		return
	}
	uid := c.me(r).ID
	cut := time.Now().Add(-time.Duration(req.Days) * 24 * time.Hour)
	c.chatMu.Lock()
	var list []*Chat
	for _, ch := range c.chats {
		list = append(list, ch)
	}
	c.chatMu.Unlock()
	n := 0
	for _, ch := range list {
		ch.mu.Lock()
		if owns(uid, ch.Owner) && !ch.Archived && ch.Busy == "" && c.chatInFilter(ch, "none") && ch.Updated.Before(cut) {
			ch.Archived = true
			ch.saveLocked()
			n++
		}
		ch.mu.Unlock()
	}
	writeJSON(w, 200, map[string]int{"archived": n})
}
