package main

// Putting files back in a project (Undo, Rewind, an edited request, running a plan again). The files belong to every
// task of the project, while the kept copies (tasks_rounds.go) belong to one task: without a look at the other tasks,
// an undo wrote over what a later one did, also while that one was working.

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"sort"
	"time"
)

// filesHeld says why a task's files cannot be changed now. Nothing was changed.
type filesHeld struct{ why string }

func (e filesHeld) Error() string { return e.why }

// writeFilesErr answers a request whose file changes failed.
func writeFilesErr(w http.ResponseWriter, err error) {
	code := 500
	if errors.As(err, new(filesHeld)) {
		code = 409
	}
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

// holdProject takes the project of an idle task for a change to its files, so that no task finds them changed under
// it. release must be called, before the task is started again: its run takes the project itself.
func (c *Controller) holdProject(t *Task) (release func(), err error) {
	p, slot := c.getProject(t.ProjectID), c.taskSlot(t)
	if p == nil || slot == nil {
		t.waitStopped() // a run stopped a moment ago may still put its best try back (tasks_tries.go)
		return func() {}, nil
	}
	if t.GitBranch != "" {
		t.mu.Lock()
		ready := t.GitRound > 0
		t.mu.Unlock()
		if !ready { // what is there now is thrown away when they are made again
			return nil, filesHeld{"nothing was changed, because this task did not get its copy of the repository's files yet: press Try again, or send the request again"}
		}
	}
	for again := false; ; again = true {
		select {
		case slot <- struct{}{}:
			if t.GitBranch == "" {
				if err := c.unpark(context.Background(), p); err != nil {
					<-slot
					return nil, filesHeld{"nothing was changed: " + err.Error()}
				}
			}
			return func() { <-slot }, nil
		default:
		}
		if again {
			break
		}
		t.waitStopped() // a task stopped a moment ago holds the project until its last call has ended
	}
	if t.running() || t.GitBranch != "" {
		return nil, filesHeld{"this task is still finishing (stopping its last step, or pushing its result): try again in a moment"}
	}
	return nil, filesHeld{"nothing was changed, because another task of this project is not finished: it is working, or it waits for a person. Try again when it has finished, or stop it"}
}

// putBack undoes every kept round of the task after round n and returns how many files were put back. It refuses,
// before anything changes, when that would take another task's work with it.
func (c *Controller) putBack(t *Task, n int) (int, error) {
	release, err := c.holdForPutBack(t, n)
	if err != nil {
		return 0, err
	}
	defer release()
	undo := keptAfter(t, n)
	restored, err := t.rewindTo(n)
	if restored > 0 {
		c.acceptPutBack(t, undo)
	}
	return restored, err
}

// keptAfter lists the task's kept rounds after round n that changed a file, ascending.
func keptAfter(t *Task, n int) (out []keptRound) {
	for _, k := range keptRounds(t) {
		if k.n > n && len(k.m.Files) > 0 {
			out = append(out, k)
		}
	}
	return out
}

// holdForPutBack is holdProject, plus the look for later work of other tasks. With nothing to put back it holds nothing.
func (c *Controller) holdForPutBack(t *Task, n int) (release func(), err error) {
	undo := keptAfter(t, n)
	if len(undo) == 0 {
		return func() {}, nil
	}
	if release, err = c.holdProject(t); err != nil {
		return nil, err
	}
	if path, by := laterWork(undo, c.matesRounds(t), false); by.t != nil {
		release()
		return nil, laterWorkErr(t, by, path, "put back")
	}
	if err := c.othersChanged(t, undo, false, "put back"); err != nil {
		release()
		return nil, err
	}
	if err := c.handSavedErr(t, undo, false, "put back"); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// holdForPick is holdProject for writing another version of a subtask's files, written in round n, over what is there.
// It refuses when another task changed one of them since.
func (c *Controller) holdForPick(t *Task, n int, files []string) (release func(), err error) {
	if release, err = c.holdProject(t); err != nil {
		return nil, err
	}
	var own []keptRound
	for _, k := range keptRounds(t) {
		if k.n < n {
			continue
		}
		mine := map[string]string{}
		for _, f := range files {
			if how, ok := k.m.Files[shortRel(f)]; ok {
				mine[shortRel(f)] = how
			}
		}
		k.m.Files = mine
		own = append(own, k)
	}
	if path, by := laterWork(own, c.matesRounds(t), true); by.t != nil {
		release()
		return nil, laterWorkErr(t, by, path, "changed")
	}
	if err := c.othersChanged(t, own, true, "changed"); err != nil {
		release()
		return nil, err
	}
	if err := c.handSavedErr(t, own, true, "changed"); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// handWarnedFor is how long a warning about a hand-saved file counts as read.
const handWarnedFor = 10 * time.Minute

type handWarning struct{ saved, at time.Time }

func saveHandNotes(p *Project) {
	if err := p.save(); err != nil {
		log.Printf("project %s: could not save: %v", p.ID, explainErr(err))
	}
}

// noteGoneWork notes in the project which files a task that is being deleted wrote, before its kept copies go: they were
// all that showed another task's undo that somebody worked on those files later. Only paths and times stay, and only
// where another task has an older kept copy.
func (c *Controller) noteGoneWork(t *Task) {
	p := c.getProject(t.ProjectID)
	if p == nil || t.GitBranch != "" {
		return
	}
	wrote := map[string]time.Time{}
	for _, k := range keptRounds(t) {
		for path := range k.m.Files {
			for _, at := range []time.Time{k.m.Times[path], k.m.Last[path]} {
				if at.After(wrote[path]) {
					wrote[path] = at
				}
			}
		}
	}
	mates := c.matesRounds(t)
	p.mu.Lock()
	had := len(p.GoneWork)
	if p.GoneWork == nil {
		p.GoneWork = map[string]time.Time{}
	}
	for path, at := range wrote {
		if at.After(p.GoneWork[path]) {
			p.GoneWork[path] = at
		}
	}
	for path, at := range p.GoneWork {
		if !slices.ContainsFunc(mates, func(k keptRound) bool { w := k.m.Times[path]; return !w.IsZero() && w.Before(at) }) {
			delete(p.GoneWork, path) // nothing left to put back over it
		}
	}
	changed := had > 0 || len(p.GoneWork) > 0
	p.mu.Unlock()
	if changed {
		saveHandNotes(p)
	}
}

// handSavedErr refuses once when the rounds in undo (ascending, all of one task) would write over a file that a person
// saved from the preview panel after them, or that a task deleted since wrote after them: no kept copy holds that text,
// so it would be gone. The same action on the same task within handWarnedFor goes on, so that nobody is stuck with a file
// they do not want to keep. pick is as in laterWork.
func (c *Controller) handSavedErr(t *Task, undo []keptRound, pick bool, done string) error {
	p := c.getProject(t.ProjectID)
	if p == nil || t.GitBranch != "" { // files of its own: a hand save goes to the project's, which no undo of it writes
		return nil
	}
	t.mu.Lock()
	warned := t.handWarned
	t.mu.Unlock()
	p.mu.Lock()
	var lost []string
	seen, now, warn, agreed := map[string]bool{}, time.Now(), map[string]handWarning{}, []string{}
	for _, k := range undo {
		for path := range k.m.Files {
			if seen[path] {
				continue
			}
			seen[path] = true // the first round that changed it holds what an undo ends with
			saved, at := p.HandSaved[path], k.m.Times[path]
			if g := p.GoneWork[path]; g.After(saved) {
				saved = g
			}
			// Not when that same round wrote the file again after the save: the text is gone already.
			if saved.IsZero() || at.IsZero() || !saved.After(at) || k.m.Last[path].After(saved) || !pick && k.before(path) == t.fileNow(path) {
				continue
			}
			if w, ok := warned[path]; ok && w.saved.Equal(saved) && now.Sub(w.at) < handWarnedFor {
				agreed = append(agreed, path)
				continue
			}
			lost = append(lost, path)
			warn[path] = handWarning{saved, now}
		}
	}
	if len(lost) == 0 {
		for _, path := range agreed {
			delete(p.HandSaved, path) // it goes now
			delete(p.GoneWork, path)
		}
	} else {
		for _, path := range agreed {
			warn[path] = warned[path]
		}
	}
	sort.Strings(lost)
	byHand := len(lost) > 0 && !p.GoneWork[lost[0]].After(p.HandSaved[lost[0]])
	p.mu.Unlock()
	if len(lost) == 0 {
		if len(agreed) > 0 {
			saveHandNotes(p)
		}
		return nil
	}
	t.mu.Lock()
	t.handWarned = warn // never changed in place, so it may be read without the lock
	t.mu.Unlock()
	more := ""
	if len(lost) > 1 {
		more = " (and " + countOf(len(lost)-1, "other file") + ")"
	}
	who := "you saved " + lost[0] + more + " from the preview panel after this task changed it"
	if !byHand {
		who = "a task that has been deleted since changed " + lost[0] + more + " after this one"
	}
	return filesHeld{"nothing was " + done + " yet, because " + who + ", and that would be lost. Download it first if you want to keep it. Doing the same again goes ahead"}
}

// laterWorkErr says that nothing was done, because the round by of another task changed path after t did.
func laterWorkErr(t *Task, by keptRound, path, done string) error {
	t.mu.Lock()
	owner := t.Owner
	t.mu.Unlock()
	by.t.mu.Lock()
	who, title := by.t.Owner, by.t.Title
	by.t.mu.Unlock()
	name := "a later task of this project"
	if title != "" && owns(ownerID(owner), who) { // another person's task keeps its title to itself
		name += " (" + title + ")"
	}
	if by.n == 0 { // no Undo takes the starting files of a task back
		return filesHeld{"nothing was " + done + ", because the files attached to " + name + " replaced " + path + " after this one, and they would be lost. Send a new request that says what to change"}
	}
	return filesHeld{"nothing was " + done + ", because " + name + " changed " + path + " after this one, and that work would be lost. Undo it there first, or send a new request that says what to change"}
}

// keptRound is one round of a task that has a kept copy.
type keptRound struct {
	t *Task
	n int
	m roundManifest
}

// keptRounds lists a task's kept rounds, ascending. The files of an attached zip count as round 0.
func keptRounds(t *Task) []keptRound {
	var out []keptRound
	if m := readManifest(t.roundDir(0)); len(m.Files) > 0 {
		out = append(out, keptRound{t, 0, m})
	}
	for _, n := range t.roundNumbers() {
		out = append(out, keptRound{t, n, readManifest(t.roundDir(n))})
	}
	return out
}

// matesRounds lists the kept rounds of the other tasks in the task's project.
func (c *Controller) matesRounds(t *Task) []keptRound {
	if c.getProject(t.ProjectID) == nil || t.GitBranch != "" { // files of its own: no other task writes them
		return nil
	}
	c.mu.Lock()
	var mates []*Task
	for _, o := range c.tasks {
		if o != t && o.ProjectID == t.ProjectID && o.GitBranch == "" {
			mates = append(mates, o)
		}
	}
	c.mu.Unlock()
	var out []keptRound
	for _, o := range mates {
		out = append(out, keptRounds(o)...)
	}
	return out
}

// changedAfter lists the rounds that changed path after at, oldest first. Rounds kept by older versions have no times:
// they are left out, and a zero at finds nothing.
func changedAfter(rounds []keptRound, path string, at time.Time) []keptRound {
	var out []keptRound
	if at.IsZero() {
		return nil
	}
	for _, k := range rounds {
		if _, ok := k.m.Files[path]; ok && k.m.Times[path].After(at) {
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].m.Times[path].Before(out[j].m.Times[path]) })
	return out
}

// laterWork finds a file that another task changed after the rounds in undo (ascending, all of one task) did, where
// putting it back would lose that change. by.t is nil when there is none. pick: another version is written, not the kept
// copies, so a file that is as it was before the rounds counts too: the other task may have put it back or deleted it.
func laterWork(undo, mates []keptRound, pick bool) (path string, by keptRound) {
	if len(mates) == 0 {
		return "", by
	}
	first := map[string]keptRound{} // the copy that an undo ends with
	var paths []string
	for _, k := range undo {
		for p := range k.m.Files {
			if _, ok := first[p]; !ok {
				first[p] = k
				paths = append(paths, p)
			}
		}
	}
	sort.Strings(paths)
	all := append(append([]keptRound(nil), undo...), mates...)
	for _, p := range paths {
		k := first[p]
		now := k.t.fileNow(p)
		if !pick && k.before(p) == now {
			continue // it is like that already
		}
		if at := k.m.Times[p]; !at.IsZero() {
			for _, o := range mates {
				// A round that wrote the file before and again after this one: what it had in between is not kept, so
				// nothing shows that its last write changed nothing.
				if o.m.Last[p].After(at) && !o.m.Times[p].After(at) {
					return p, o
				}
			}
		}
		later := changedAfter(all, p, k.m.Times[p])
		for i := 0; i < len(later); {
			j := i + 1
			for j < len(later) && later[j].t == later[i].t {
				j++
			}
			after := now
			if j < len(later) {
				after = later[j].before(p)
			}
			if later[i].t != k.t && later[i].before(p) != after { // else it left the file as it found it
				return p, later[i]
			}
			i = j
		}
	}
	return "", by
}
