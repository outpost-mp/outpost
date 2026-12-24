package main

import (
	"maps"
	"os"
	"path/filepath"
)

// When a node drops out in the middle of an answer, answerChatNode asks another one from the start. The
// programs the first try already ran are not run again: as long as the new try asks for the same programs in
// the same order, it is given their saved results. From the first difference on, programs run for real.

// codeTries is what a codeRunner remembers over the tries of one answer (guarded by codeRunner.mu).
type codeTries struct {
	tried   []triedRun // this try's programs
	again   []triedRun // programs of the try before that this one may still ask for, in order
	dropped []CodeRun  // programs of earlier tries that this one did without
}

// triedRun is a finished program with what the model was told and the files in out/ after it.
type triedRun struct {
	run        CodeRun
	text       string
	carry      map[string][]byte
	carryBytes int
}

// ranLocked remembers a program that was run. r.mu is held.
func (r *codeRunner) ranLocked(run CodeRun, text string) {
	r.tried = append(r.tried, triedRun{run, text, maps.Clone(r.carry), r.carryBytes})
}

// newTry starts the answer over: its programs, their limit and out/ begin empty.
func (r *codeRunner) newTry() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.again = append(r.tried, r.again...)
	for i, t := range r.again {
		if t.run.Error != "" { // it did not finish (its node may be the one that is gone): run it for real
			r.dropAgainLocked(i)
			break
		}
	}
	r.tried, r.runs, r.carry, r.carryBytes = nil, nil, nil, 0
}

// dropAgainLocked gives up the saved programs from number i on.
func (r *codeRunner) dropAgainLocked(i int) {
	for _, t := range r.again[i:] {
		r.dropped = append(r.dropped, t.run)
	}
	r.again = r.again[:i]
}

// replay returns the saved result when the program is the next one the try before ran.
func (r *codeRunner) replay(lang, code string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.again) == 0 {
		return "", false
	}
	t := r.again[0]
	if t.run.Lang != lang || t.run.Code != code {
		r.dropAgainLocked(0)
		return "", false
	}
	r.again = r.again[1:]
	r.runs, r.tried = append(r.runs, t.run), append(r.tried, t)
	r.carry, r.carryBytes = maps.Clone(t.carry), t.carryBytes
	return t.text, true
}

// endTries settles the programs that only a dropped try ran. An answer does without them, and their files are
// deleted. When no try gave an answer they are shown with the error, since they did run.
func (r *codeRunner) endTries(msg *ChatMsg) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.dropAgainLocked(0)
	dropped := r.dropped
	r.dropped = nil
	r.mu.Unlock()
	if msg.Error != "" {
		msg.Runs = append(dropped, msg.Runs...)
		return
	}
	for _, run := range dropped {
		for _, f := range run.Files {
			os.Remove(filepath.Join(r.ch.runsDir(), f.File))
		}
	}
}
