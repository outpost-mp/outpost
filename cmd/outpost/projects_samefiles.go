package main

// Two tasks of a project with a branch for each task (projects_trees.go) are kept off the same files. In every other
// project tasks take turns, so there is nothing to keep apart.
//
// A plan names the files it changes. Before a task writes anything, the controller compares them with the files of the
// project's other tasks. When another one has them, this one waits: until that work has ended and, for its first
// start, until its pull request is merged or closed, because only then does the newest base branch have that work. It
// then starts on the newest base branch. A follow-up, or a task tried again, has work on its branch already, so it waits
// only while the other one is at work; that also keeps two tasks from waiting for each other.
//
// Who has the files is decided under one lock (Controller.filesMu), so two plans that are ready at the same moment
// cannot both pass. The person can start a waiting task at any time ("Start now").
//
// Lock order: filesMu, then c.mu or one task's lock. It is never held while a server is asked.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"
)

// FileWait is why a task whose plan is ready has not started.
type FileWait struct {
	Task   string   `json:"task,omitempty"` // the one that has the files; empty for another person's
	Title  string   `json:"title,omitempty"`
	Files  []string `json:"files"`
	PR     string   `json:"pr,omitempty"`     // its work is done and waits in this pull request: the person merges it
	Other  bool     `json:"other,omitempty"`  // it is another person's task of a shared project
	Merge  bool     `json:"merge,omitempty"`  // its work is done and waits to be merged
	Needs  bool     `json:"needs,omitempty"`  // it stands still until the person does something there
	Unsure bool     `json:"unsure,omitempty"` // the server could not be asked about the pull request
	by, pr string   // as Task and PR, also for another person's
}

const fileWaitShown = 5 // files named to the person

var (
	fileWaitPoll = 5 * time.Second
	// pullAskMin and pullAskMax are how often a server is asked what became of a pull request, less and less often.
	pullAskMin = time.Minute
	pullAskMax = 10 * time.Minute
)

// waitFilesLocked are the files a task changes or has changed on its branch. t.mu is held.
func (t *Task) waitFilesLocked() []string {
	var out []string
	if p := t.Plan; p != nil {
		for _, s := range p.Subtasks {
			out = append(out, s.Files...)
		}
		out = append(out, p.Delete...)
		for _, r := range p.Rename {
			out = append(out, r.From, r.To)
		}
	}
	out = append(out, t.Touched...)
	for _, m := range t.Messages {
		if m.Kind == "result" && m.Round >= t.PRFrom { // before that it is merged
			out = append(out, m.Files...)
		}
	}
	for i, f := range out {
		out[i] = path.Clean(strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(f), "\\", "/"), "/"))
	}
	slices.Sort(out)
	out = slices.Compact(out)
	return slices.DeleteFunc(out, func(f string) bool { return f == "." || f == "" })
}

// sameFiles are the files of a that b has too; a folder has everything in it.
func sameFiles(a, b []string) (out []string) {
	in := func(f, dir string) bool { return f == dir || strings.HasPrefix(f, dir+"/") }
	for _, f := range a {
		for _, g := range b {
			if in(f, g) || in(g, f) {
				out = append(out, f)
				break
			}
		}
	}
	return out
}

// hasFilesLocked says whether a task keeps its files from others: it is past the check for this round and its work has
// not ended, or its work waits in pull request pr. t.mu is held.
func (t *Task) hasFilesLocked() (working bool, pr string) {
	if t.deleted {
		return false, ""
	}
	working = t.holdsProject || t.FilesRound == t.Round && !taskEnded(t.Status) || t.waitsHeldLocked()
	return working, t.PR
}

// freshLocked: nothing of the task's work is on its branch yet, so it can start from what others get merged. A task
// that is tried again has files there and goes on from them. t.mu is held.
func (t *Task) freshLocked() bool {
	return t.Round == 1 && t.PR == "" && len(t.Touched) == 0 && !slices.ContainsFunc(t.Messages, func(m TaskMessage) bool { return m.Kind == "result" })
}

// takeFiles gives t its files, or says which task has them. skip are pull requests that nothing can be learned about.
func (c *Controller) takeFiles(t *Task, skip map[string]bool) *FileWait {
	c.filesMu.Lock()
	defer c.filesMu.Unlock()
	t.mu.Lock()
	mine, round, now, fresh := t.waitFilesLocked(), t.Round, t.FilesNow == t.Round, t.freshLocked()
	base, pid, owner, created := t.GitBase, t.ProjectID, t.Owner, t.Created
	t.mu.Unlock()
	var found *FileWait
	older := false // the copy was made before another task's work on these files came into the base branch
	if len(mine) > 0 {
		c.mu.Lock()
		var others []*Task
		for _, o := range c.tasks {
			if o != t && o.ProjectID == pid && o.GitBranch != "" && o.GitBase == base {
				others = append(others, o)
			}
		}
		c.mu.Unlock()
		sortTasksByCreated(others)
		for _, o := range others {
			o.mu.Lock()
			working, pr := o.hasFilesLocked()
			done := pr != "" && pr == o.PRDone
			var same []string
			if working || fresh && pr != "" && !skip[pr] && (!done || o.PRDoneAt.After(created)) {
				same = sameFiles(mine, o.waitFilesLocked())
			}
			w := &FileWait{Files: same, by: o.ID, Merge: !working}
			if w.Merge {
				w.pr = pr
			}
			if w.Other = !owns(owner, o.Owner); !w.Other {
				w.Task, w.Title, w.PR = o.ID, o.Title, w.pr
				w.Needs = working && o.summaryLocked().NeedsYou
			}
			o.mu.Unlock()
			switch {
			case len(same) == 0:
			case !working && done:
				older = true
			case found == nil || found.Merge && !w.Merge: // one at work first: its pull request comes later
				found = w
			}
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if found != nil && !now {
		t.FilesRound = 0 // a task that waits has no files: else two could wait for each other
		return found
	}
	if older {
		t.FilesWaited = round
	}
	t.FilesRound, t.FileWait = round, nil
	t.saveLocked()
	return nil
}

// waitedForFiles: the task's copy may be older than the work it waited for.
func (t *Task) waitedForFiles() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.FilesWaited == t.Round
}

// statusUnlessStopped sets the status of a task whose run is not over. A stop ends ctx first and sets its own after.
func (t *Task) statusUnlessStopped(ctx context.Context, s string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if ctx.Err() != nil {
		return false
	}
	t.Status = s
	t.saveLocked()
	return true
}

// pullAsk is when a pull request was looked up last, and how long until it is again.
type pullAsk struct {
	at     time.Time
	wait   time.Duration
	unsure bool
}

// waitForFiles lets a task with a plan go on once no other task has its files. It is false when the task was stopped.
func (c *Controller) waitForFiles(ctx context.Context, p *Project, t *Task) bool {
	skip, asks, shown := map[string]bool{}, map[string]*pullAsk{}, false
	defer func() {
		if p := recover(); p != nil {
			defer crashAfterCleanup("waitForFiles", p)()
		}
		t.mu.Lock()
		t.FileWait = nil
		t.mu.Unlock()
	}()
	for {
		if ctx.Err() != nil {
			return false
		}
		w := c.takeFiles(t, skip)
		if w == nil {
			if shown {
				if !t.statusUnlessStopped(ctx, "running") {
					return false
				}
				t.mu.Lock()
				byHand := t.FilesNow == t.Round // said already
				t.mu.Unlock()
				if !byHand {
					t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: "The files are free: starting now."})
				}
			}
			return ctx.Err() == nil
		}
		if w.pr != "" {
			a := asks[w.pr]
			if a == nil {
				a = &pullAsk{wait: pullAskMin}
				asks[w.pr] = a
			} else if time.Since(a.at) >= a.wait {
				a.wait, a.at = min(a.wait*2, pullAskMax), time.Time{}
			}
			if a.at.IsZero() {
				over, known, passes := c.pullOver(ctx, p, w)
				if ctx.Err() != nil {
					return false
				}
				a.at, a.unsure = time.Now(), !known
				if over {
					continue
				}
				if !known && !passes { // nobody can say when this wait would end
					skip[w.pr] = true
					t.logf("info", "Git: not waiting for %s: the server does not say what became of it.", w.pr)
					continue
				}
			}
			w.Unsure = a.unsure
		}
		if !c.showFileWait(ctx, t, w) {
			return false
		}
		shown = true
		select {
		case <-ctx.Done():
		case <-time.After(fileWaitPoll):
		}
	}
}

// pullOver asks the server whether the pull request in w is merged or closed, and keeps that on its task, so that it is
// not asked again for later tasks. passes: it does not say now, but may later.
func (c *Controller) pullOver(ctx context.Context, p *Project, w *FileWait) (over, known, passes bool) {
	p.mu.Lock()
	token := p.GitTokenEnc != ""
	p.mu.Unlock()
	o := c.getTask(w.by)
	if !token || o == nil {
		return false, false, false
	}
	st, err := c.askPull(ctx, p, w.pr)
	if err != nil {
		var no hostRefused
		return false, false, !errors.Is(err, errNotItsPull) && (!errors.As(err, &no) || no.passes())
	}
	if !st.Merged && !st.Closed {
		return false, true, false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.PRDone, o.PRDoneAt = w.pr, time.Now()
	o.saveLocked()
	return true, true, false
}

// showFileWait says on the page, and once in the thread, what a task waits for. It is false when the task was stopped.
func (c *Controller) showFileWait(ctx context.Context, t *Task, w *FileWait) bool {
	t.mu.Lock()
	if ctx.Err() != nil {
		t.mu.Unlock()
		return false
	}
	t.FileWait, t.FilesWaited = w, t.Round
	key := fmt.Sprintf("%d %s %s", t.Round, w.by, w.pr)
	told := slices.Contains(t.FileTold, key)
	if !told {
		t.FileTold = append(t.FileTold, key)
	}
	if t.Status != "queued" || !told {
		t.Status = "queued"
		t.saveLocked()
	}
	id, owner, title := t.ID, t.Owner, t.Title
	t.mu.Unlock()
	if told {
		return true
	}
	text := w.text()
	t.logf("info", "%s", text)
	t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: text})
	if w.PR != "" { // only the person can end this wait
		go c.threadTaskNeeds(t)
		go c.deliverNotificationAt(owner, "question", title, text, "", "tasks/"+id)
	}
	return true
}

func (w *FileWait) text() string {
	files := strings.Join(w.Files[:min(len(w.Files), fileWaitShown)], ", ")
	if n := len(w.Files) - fileWaitShown; n > 0 {
		files += fmt.Sprintf(" and %d more", n)
	}
	switch {
	case w.Other && w.Merge:
		return fmt.Sprintf("Waiting until another person's work on the same files (%s) is merged.", files)
	case w.Other:
		return fmt.Sprintf("Waiting for another person's task: it changes the same files (%s).", files)
	case w.PR != "":
		s := fmt.Sprintf("Waiting for you to merge or close %s of the task “%s”: it changes the same files (%s). This task then starts from the newest files.", w.PR, w.Title, files)
		if w.Unsure {
			s += " The server could not be asked yet whether that is done."
		}
		return s
	case w.Needs:
		return fmt.Sprintf("Waiting for the task “%s”, which needs you first: it changes the same files (%s).", w.Title, files)
	}
	return fmt.Sprintf("Waiting for the task “%s”: it changes the same files (%s).", w.Title, files)
}

// handleStartNow POST /api/tasks/{id}/start-now: the person lets a task start though another one has its files.
func (c *Controller) handleStartNow(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	t.mu.Lock()
	waits := t.FileWait != nil && t.Status == "queued"
	if waits {
		t.FilesNow = t.Round
		t.saveLocked()
	}
	t.mu.Unlock()
	if !waits {
		writeJSON(w, 409, map[string]string{"error": "this task is not waiting for another one's files"})
		return
	}
	t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: "You started it without waiting for the other task. The two pull requests may need a merge by hand."})
	writeJSON(w, 200, map[string]bool{"ok": true})
}
