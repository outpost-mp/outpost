package main

import (
	"slices"
	"time"
)

// threadCounts is what a project's card says about its threads, in the groups of the Threads pane. A card that counted
// only tasks said "1 idle" about a project with a thread waiting on a question.
type threadCounts struct {
	Waiting  int       `json:"waiting"`
	Working  int       `json:"working"`
	Idle     int       `json:"idle"`
	Resolved int       `json:"resolved"`
	IDs      []string  `json:"ids"` // the page leaves these threads' tasks out of its own count, as the pane does
	Active   time.Time `json:"active"`
}

// countThreads fills in Threads for the projects of one person. A thread is every conversation of the project but the
// project chat itself; an archived one is not listed, so it is not counted.
func (c *Controller) countThreads(uid string, ps []*Project, views []projectView) {
	at := map[string]int{}
	for i, p := range ps {
		at[p.ID] = i
	}
	chats := make([][]*Chat, len(ps))
	for _, ch := range c.allChats() {
		ch.mu.Lock()
		if i, ok := at[ch.ProjectID]; ok && !ch.deleted && !ch.Archived && owns(uid, ch.Owner) {
			chats[i] = append(chats[i], ch)
		}
		ch.mu.Unlock()
	}
	for i, p := range ps {
		main := p.mainChatFor(uid)
		var works map[string]threadWork
		n := &threadCounts{IDs: []string{}}
		for _, ch := range chats[i] {
			ch.mu.Lock()
			id, busy, child, resolved, updated := ch.ID, ch.Busy != "", ch.ParentID != "", ch.Resolved, ch.Updated
			ch.mu.Unlock()
			if id == main {
				continue
			}
			state := ""
			if child && !busy {
				if works == nil {
					works = c.threadWorks(p, uid)
				}
				ch.mu.Lock()
				state, _ = threadLineLocked(ch, works[id], time.Now()) // as the pane's row says it
				ch.mu.Unlock()
			}
			switch {
			case busy || state == "working":
				n.Working++
			case resolved:
				n.Resolved++
			case state == "needs":
				n.Waiting++
			default:
				n.Idle++
			}
			n.IDs = append(n.IDs, id)
			if updated.After(n.Active) {
				n.Active = updated
			}
		}
		slices.Sort(n.IDs) // the list is sent to open pages only when it changed, and chats come in any order
		if len(n.IDs) > 0 {
			views[i].Threads = n
		}
	}
}
