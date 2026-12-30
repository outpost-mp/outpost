package main

// Chats whose file is missing while its second copy (.bak) is still there. That is what a version before 1.5.16
// leaves when it deletes a chat, and also what a file removed by hand or by the disk leaves, and nothing tells the two
// apart. So nothing is done by itself: the chat's owner restores or deletes it in the web UI.

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

type lostChat struct {
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	Updated  time.Time `json:"updated"`
	Messages int       `json:"messages"`
	Restore  bool      `json:"restore"` // false: it can only be deleted (set for each viewer)
	owner    string
	project  string
	readable bool
}

type lostChats struct {
	mu sync.Mutex // taken after c.mu, so nothing that takes c.mu is called while it is held
	m  map[string]lostChat
	op sync.Mutex // restoring and deleting take turns
}

func (c *Controller) lostCopyPath(id string) string {
	return filepath.Join(c.chatsDir(), id+".json.bak")
}

// noteLostChat records the second copy of a chat that has no file of its own (loadChats).
func (c *Controller) noteLostChat(id string) {
	l := lostChat{ID: id, owner: adminID}
	var ch Chat
	b, err := os.ReadFile(c.lostCopyPath(id))
	if err != nil {
		// Not offered for deletion: the copy may be whole, and only out of reach for now.
		c.noteRecovered(fmt.Sprintf("chats/%s.json is missing and its second copy could not be read (%s). Fix that and restart the controller.", id, explainErr(err)))
		return
	}
	if json.Unmarshal(b, &ch) == nil && ch.ID == id {
		l.Title, l.Updated, l.Messages = ch.Title, ch.Updated, len(ch.Messages)
		l.owner, l.project, l.readable = ownerID(ch.Owner), ch.ProjectID, true
	}
	log.Printf("chats/%s.json is missing and its second copy is still there: its owner can restore or delete it in the web UI", id)
	c.lost.mu.Lock()
	defer c.lost.mu.Unlock()
	if c.lost.m == nil {
		c.lost.m = map[string]lostChat{}
	}
	c.lost.m[id] = l
}

// lostChatsLocked is what u is asked about, newest first, with c.mu held. A person sees their own. An admin also sees
// the ones nobody else can be asked about (the account is gone, or the copy cannot be read), which can only be deleted.
func (c *Controller) lostChatsLocked(u *User) []lostChat {
	c.lost.mu.Lock()
	defer c.lost.mu.Unlock()
	out := []lostChat{}
	for _, l := range c.lost.m {
		switch {
		case l.readable && owns(u.ID, l.owner):
			l.Restore = true
		case u.isAdmin() && (!l.readable || (len(c.users) > 0 && c.userByIDLocked(l.owner) == nil)):
			if l.readable {
				l.Title = "" // somebody else's
			}
		default:
			continue
		}
		out = append(out, l)
	}
	slices.SortFunc(out, func(a, b lostChat) int {
		if n := b.Updated.Compare(a.Updated); n != 0 {
			return n
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// lostWhere lists the missing chats that match.
func (c *Controller) lostWhere(match func(lostChat) bool) []string {
	c.lost.mu.Lock()
	defer c.lost.mu.Unlock()
	var ids []string
	for id, l := range c.lost.m {
		if match(l) {
			ids = append(ids, id)
		}
	}
	return ids
}

func (c *Controller) takeLost(id string) bool {
	c.lost.mu.Lock()
	defer c.lost.mu.Unlock()
	_, ok := c.lost.m[id]
	delete(c.lost.m, id)
	return ok
}

// restoreLostChat makes the second copy the chat again. The copy stays.
func (c *Controller) restoreLostChat(id string) error {
	main := filepath.Join(c.chatsDir(), id+".json")
	// A chat of this id that exists again (a project's conversation is made anew under its old id) is not written over.
	if c.getChat(id) != nil {
		c.takeLost(id)
		return nil
	}
	if _, err := os.Lstat(main); !errors.Is(err, os.ErrNotExist) {
		return errors.New("its file is there again: restart the controller to load it")
	}
	b, err := os.ReadFile(c.lostCopyPath(id))
	if err != nil {
		return err
	}
	ch := &Chat{}
	if err := json.Unmarshal(b, ch); err != nil {
		return err
	}
	if ch.ID != id {
		return errors.New("the copy holds another chat")
	}
	c.readyLoadedChat(ch)
	// The project can have been deleted since: the chat comes back as a plain one, not as a part of nothing.
	moved := ch.ProjectID != "" && c.getProject(ch.ProjectID) == nil
	if moved {
		ch.ProjectID, ch.ParentID = "", ""
		if projectOnlyNode(ch.Node) {
			ch.Node = "auto" // the project's planner answers project conversations only
		}
	}
	if err := writeFileAtomic(main, b, 0o600); err != nil {
		return err
	}
	c.chatMu.Lock()
	c.chats[id] = ch
	c.chatMu.Unlock()
	if moved {
		ch.mu.Lock()
		ch.saveLocked()
		ch.mu.Unlock()
	}
	c.takeLost(id)
	c.takeUpWaiting(ch)
	taskLive.changed("chat_" + id)
	return nil
}

// handleLostChats restores or deletes the missing chats named. Only the ones the person is asked about count.
func (c *Controller) handleLostChats(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action string   `json:"action"` // restore or delete
		IDs    []string `json:"ids"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": explainErr(err)})
		return
	}
	if req.Action != "restore" && req.Action != "delete" {
		writeJSON(w, 400, map[string]string{"error": "action is restore or delete"})
		return
	}
	u := c.me(r)
	c.lost.op.Lock()
	defer c.lost.op.Unlock()
	c.mu.Lock()
	mine := c.lostChatsLocked(u)
	c.mu.Unlock()
	done, failed := 0, 0
	var why error
	for _, l := range mine {
		if !slices.Contains(req.IDs, l.ID) || (req.Action == "restore" && !l.Restore) {
			continue
		}
		if req.Action == "delete" {
			// A chat that exists again under this id is not the one the person was asked about.
			if _, err := os.Lstat(filepath.Join(c.chatsDir(), l.ID+".json")); !errors.Is(err, os.ErrNotExist) || c.getChat(l.ID) != nil {
				c.takeLost(l.ID)
				continue
			}
			c.removeChat(l.ID)
		} else if err := c.restoreLostChat(l.ID); err != nil {
			log.Printf("chat %s could not be restored: %v", l.ID, explainErr(err))
			failed, why = failed+1, err
			continue
		}
		done++
	}
	if failed > 0 {
		writeJSON(w, 500, map[string]string{"error": countOf(failed, "chat") + " could not be restored: " + explainErr(why)})
		return
	}
	writeJSON(w, 200, map[string]int{"done": done})
}
