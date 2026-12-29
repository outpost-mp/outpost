package main

// The files of a chat over several answers. What a program wrote to out/ in an earlier answer is in out/ again, so
// "now add a row for water" goes on from the newest version and not from the file the person once attached. And a new
// version of a document is compared with the one it was made from (officelost.go).

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// runSource is a document a program may have made a new version of: an attached file or one from an earlier answer.
type runSource struct {
	name string // as in out/
	made bool   // from an earlier answer
	load func() []byte

	read bool // content and ok are set
	docContent
	ok bool
}

// chatFiles is what a codeRunner knows of the chat's earlier files. It is filled when the runner is made; made and before
// are guarded by codeRunner.mu.
type chatFiles struct {
	sources []*runSource      // oldest first
	made    map[string][]byte // files of earlier answers, the newest version of each; nil until a program runs
	room    int               // bytes they may take in all
	before  map[string][]byte // versions a run of this answer lost something of, under before/ for the next runs
	prior   []CodeRun         // the runs of earlier answers (chat_run_again.go)
}

// addAttached notes a document as it was uploaded.
func (f *chatFiles) addAttached(ch *Chat, d DocInfo, name string) {
	f.sources = append(f.sources, &runSource{name: runFileName(name), load: func() []byte { return ch.docOrig(d) }})
}

// addMade notes the files of an earlier answer's run.
func (f *chatFiles) addMade(ch *Chat, run CodeRun) {
	for _, rf := range run.Files {
		if rf.File == "" || strings.ContainsAny(rf.File, `/\`) {
			continue
		}
		at := filepath.Join(ch.runsDir(), rf.File)
		f.sources = append(f.sources, &runSource{name: runFileName(rf.Name), made: true, load: func() []byte {
			b, _ := os.ReadFile(at)
			return b
		}})
	}
}

// loadMade reads the newest version of each file from earlier answers, newest first, the first time it is called.
func (f *chatFiles) loadMade() {
	if f.made != nil {
		return
	}
	f.made = map[string][]byte{}
	room := f.room
	seen := map[string]bool{}
	for _, s := range slices.Backward(f.sources) {
		if !s.made || seen[s.name] || strings.HasPrefix(s.name, ".") || len(f.made) >= maxRunFiles {
			continue
		}
		seen[s.name] = true
		if b := s.load(); b != nil && len(b) <= room {
			f.made[s.name] = b
			room -= len(b)
		}
	}
}

// untouched reports whether a file a run returned is only the one from an earlier answer that lay in out/, and the
// program does not speak of it: then it is not this answer's file. r.mu is held.
func (r *codeRunner) untouched(run *CodeRun, name string, data []byte) bool {
	r.loadMade()
	old, ok := r.made[name]
	_, written := r.carry[name] // nil there: rewritten, and too large to carry on
	return ok && !written && bytes.Equal(old, data) && !strings.Contains(run.Code, name)
}

func (s *runSource) content() (docContent, bool) {
	if !s.read {
		s.read = true
		if b := s.load(); b != nil {
			s.docContent, s.ok = readDocContent(s.name, b)
		}
	}
	return s.docContent, s.ok
}

// sourceOf finds the document a file in out/ was made from: the newest one with its name, or else one that most of its
// text is from ("report-2.docx" from "report.docx"). nil when it is a new document.
func (f *chatFiles) sourceOf(name string, now docContent) *runSource {
	for _, s := range slices.Backward(f.sources) {
		if strings.EqualFold(s.name, name) {
			return s
		}
	}
	var best *runSource
	most := 0.5
	tried := 0
	for _, s := range slices.Backward(f.sources) {
		if docKind(s.name) != now.kind {
			continue
		}
		if tried++; tried > 6 {
			break
		}
		if was, ok := s.content(); ok && len(was.lines) >= 3 {
			lost, _ := lostLines(was.lines, now.lines)
			if share := 1 - float64(len(lost))/float64(len(was.lines)); share > most {
				best, most = s, share
			}
		}
	}
	return best
}

// checkEdit compares a file a run wrote with the document it was made from. lost and totals go on the file, tell to the model.
func (r *codeRunner) checkEdit(name string, data []byte) (lost, totals, tell []string) {
	if len(r.sources) == 0 || !lostKinds[docKind(name)] {
		return nil, nil, nil
	}
	now, ok := readDocContent(name, data)
	if !ok {
		return nil, nil, nil
	}
	src := r.sourceOf(name, now)
	if src == nil {
		return nil, nil, nil
	}
	was, ok := src.content()
	if !ok {
		return nil, nil, nil
	}
	if totals = staleTotals(was, now); len(totals) > 0 {
		tell = append(tell, fmt.Sprintf("in out/%s %s. Fix the program now and write the file again; a formula such as =SUM(B2:B9) cannot go wrong like this.", name, strings.Join(totals, "; ")))
	}
	if lost = docLost(was, now); len(lost) == 0 {
		return nil, totals, tell
	}
	at := "files/" + src.name
	if src.made { // out/ holds the new version now
		at = "before/" + src.name
		if b := src.load(); b != nil {
			r.mu.Lock()
			if r.before == nil {
				r.before = map[string][]byte{}
			}
			r.before[src.name] = b
			r.mu.Unlock()
		}
	}
	return lost, totals, append(tell, fmt.Sprintf("out/%s no longer has everything that %s has. Missing: %s. Unless the user asked to remove that, fix the program now and write the file again, starting from %s.",
		name, at, strings.Join(lost, "; "), at))
}

// earlierFiles are out/ and before/ as earlier answers and runs left them; r.mu is held.
func (r *codeRunner) earlierFiles() []FileEntry {
	r.loadMade()
	var in []FileEntry
	for _, name := range slices.Sorted(maps.Keys(r.made)) {
		if _, newer := r.carry[name]; !newer {
			in = append(in, inlineEntry(path.Join("out", name), r.made[name]))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(r.before)) {
		in = append(in, inlineEntry(path.Join("before", name), r.before[name]))
	}
	return in
}

// onlyNewest leaves the faults noted on the last version of each file only: an earlier one was replaced.
func onlyNewest(runs []CodeRun) []CodeRun {
	seen := map[string]bool{}
	for i := len(runs) - 1; i >= 0; i-- {
		files := slices.Clone(runs[i].Files)
		for k := range files {
			if seen[files[k].Name] {
				files[k].Lost, files[k].Totals, files[k].Broken = nil, nil, false
			}
			seen[files[k].Name] = true
		}
		runs[i].Files = files
	}
	return runs
}
