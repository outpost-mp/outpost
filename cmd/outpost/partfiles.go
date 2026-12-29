package main

// Files that are too long for one model to read or to write out again.
//
// A worker answers with complete files. For a file that did not fit in its prompt that means it writes the part it saw
// and makes up the rest: a request to change one sentence of an 821 line document once left 71 lines. So a file is
// written whole only by a model that was shown all of it. A longer one is changed with edit blocks (internal/llm,
// EditFormatHelp): the worker sees the places that have to do with its task and names the lines to replace, and
// everything else stays as it is. The same rule holds for reviews, fixes, the visual review and agents (writeAnswer,
// agentRun.unread). What a result as a whole lost is looked at again at the end (tasks_losses.go).

import (
	"cmp"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// wholeFileMax is the longest file a model is asked to write out again for a change, in bytes: about 4,000 tokens, what a
// worker may answer with.
const wholeFileMax = 12000

const endMarker = "<<<END>>>"

// shownFile is a file that a prompt is about.
type shownFile struct {
	text string // all of it, as it was when the prompt was made
	part bool   // the prompt has only parts of it, so it is not written whole
	edit bool   // it is to be changed with edit blocks
}

type shownFiles map[string]shownFile

// showFiles puts the current content of files into a prompt, within room bytes: whole where that fits, the smallest first,
// else the parts that have to do with hint. A file of more than answer bytes, which the model could not write out again, is
// to be changed in place; not so one that plan says is to be written anew. ask is what the prompt says about the files shown whole.
func showFiles(repo string, files []string, room, answer int, plan *Plan, hint, ask string) (string, shownFiles) {
	room = max(room, 600)
	shown := shownFiles{}
	texts := map[string]string{} // what the prompt has of each
	var order, long []string
	for _, f := range files {
		p, err := safeJoin(repo, f)
		if err != nil {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		shown[f] = shownFile{text: string(data)}
		order = append(order, f)
	}
	bySize := slices.Clone(order)
	slices.SortStableFunc(bySize, func(a, b string) int { return cmp.Compare(len(shown[a].text), len(shown[b].text)) })
	left := room
	for _, f := range bySize {
		sf := shown[f]
		switch {
		case bytesLookBinary([]byte(sf.text)):
			sf.part, sf.edit = true, true
			texts[f] = "(not a text file, so it cannot be shown or changed)\n"
		case len(sf.text) > left:
			long = append(long, f)
			sf.part, sf.edit = true, true
		default:
			left -= len(sf.text)
			sf.edit = len(sf.text) > answer
			if strings.Contains(sf.text, endMarker) { // written as a block, the file would end at its own marker
				sf.part, sf.edit = true, true
			}
			texts[f] = fmt.Sprintf("<<<FILE %s>>>\n%s<<<END>>>\n", f, sf.text)
		}
		shown[f] = sf
	}
	for i, f := range long {
		share := left / (len(long) - i)
		texts[f] = fileParts(f, shown[f].text, hint, max(share, 300))
		left = max(0, left-len(texts[f]))
	}
	var whole, edit strings.Builder
	for _, f := range order {
		if sf := shown[f]; sf.edit && plan.rewrites(f) {
			sf.edit = false
			shown[f] = sf
			whole.WriteString("(" + f + " is to be written anew: output all of its new content, whatever is shown of the old one.)\n")
		}
		if shown[f].edit {
			edit.WriteString(texts[f])
		} else {
			whole.WriteString(texts[f])
		}
	}
	var b strings.Builder
	if whole.Len() > 0 {
		b.WriteString(ask + whole.String())
	}
	if edit.Len() > 0 {
		b.WriteString("\nCurrent content of files that are too long to write out again. Change them with edit blocks only, and never output them as a complete file: everything you do not name in an edit block stays as it is. Do so even where the instructions ask for the complete file: that would not fit in your answer. " +
			"Of a file shown as PART blocks you see only some of its lines, those that seem to matter here.\n" + editFormatHelp + "\n\n" + edit.String())
	}
	return b.String(), shown
}

// wordsIn are the words of a text, in lower case.
func wordsIn(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

var quotedText = regexp.MustCompile("\"([^\"\n]{4,400})\"|`([^`\n]{4,400})`|“([^”\n]{4,400})”|'([^'\n]{8,400})'")

const partMark = "<<<PART "

// minParts is the least room in which parts of a file say something about it.
const minParts = 1500

// fileParts shows the places of a long file that have to do with hint (what is to be changed, or a test's output), each
// with the lines around it, within about room bytes. Text that hint quotes counts most, then line numbers it names, then
// the words that are rare in the file.
func fileParts(name, text, hint string, room int) string {
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	score := make([]float64, len(lines))
	low := make([]string, len(lines))
	has := map[string][]int{} // word: the lines it is in
	for i, l := range lines {
		low[i] = strings.ToLower(l)
		for _, w := range wordsIn(l) {
			if at := has[w]; len(at) == 0 || at[len(at)-1] != i {
				has[w] = append(at, i)
			}
		}
	}
	seen := map[string]bool{}
	for _, w := range wordsIn(hint) {
		if seen[w] || len(w) < 3 {
			continue
		}
		seen[w] = true
		for _, i := range has[w] {
			score[i] += 1 / float64(len(has[w]))
		}
	}
	for _, m := range quotedText.FindAllStringSubmatch(hint, -1) {
		q := strings.ToLower(strings.TrimSpace(m[1] + m[2] + m[3] + m[4]))
		if len(q) < 4 {
			continue
		}
		var at []int
		for i, l := range low {
			if strings.Contains(l, q) {
				at = append(at, i)
			}
		}
		for _, i := range at {
			score[i] += float64(len(wordsIn(q))+1) * 10 / float64(len(at))
		}
	}
	if re, err := regexp.Compile(regexp.QuoteMeta(path.Base(name)) + `"?[:,( ]+(?:line )?(\d+)`); err == nil {
		for _, m := range re.FindAllStringSubmatch(hint, 50) {
			if n, _ := strconv.Atoi(m[1]); n > 0 && n <= len(lines) {
				score[n-1] += 20
			}
		}
	}
	byScore := make([]int, len(lines))
	for i := range byScore {
		byScore[i] = i
	}
	slices.SortStableFunc(byScore, func(a, b int) int { return cmp.Compare(score[b], score[a]) })

	show := make([]bool, len(lines))
	const perPart, around = 60, 6 // a PART's own two marker lines; lines before and after a place
	left := room - 200
	add := func(i int) bool {
		if i < 0 || i >= len(lines) || show[i] {
			return true
		}
		cost := len(lines[i]) + 1
		if (i == 0 || !show[i-1]) && (i == len(lines)-1 || !show[i+1]) {
			cost += perPart
		}
		if cost > left {
			return false
		}
		show[i], left = true, left-cost
		return true
	}
	first := -1 // a line too long to show: a minified file is one line
	for _, i := range byScore {
		if score[i] == 0 || left < perPart {
			break
		}
		if !add(i) {
			if first < 0 && !slices.Contains(show, true) {
				first = i
			}
			continue
		}
		for d := 1; d <= around; d++ {
			add(i - d)
			add(i + d)
		}
	}
	for i := 0; i < len(lines) && add(i); i++ { // what room is left shows how the file begins
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s has %s lines (%d KB). ", name, commaInt(len(lines)), len(text)/1024+1)
	if !slices.Contains(show, true) {
		l := lines[max(first, 0)]
		n := cutRune(l, max(0, min(len(l), left-perPart)))
		fmt.Fprintf(&b, "Shown is the start of one very long line:\n%s%s line %d, cut>>>\n%s\n<<<END PART>>>\n", partMark, name, max(first, 0)+1, l[:n])
		return b.String()
	}
	b.WriteString("Shown are these:\n")
	for i := 0; i < len(lines); i++ {
		if !show[i] {
			continue
		}
		j := i
		for j+1 < len(lines) && show[j+1] {
			j++
		}
		fmt.Fprintf(&b, "%s%s lines %d-%d>>>\n%s\n<<<END PART>>>\n", partMark, name, i+1, j+1, strings.Join(lines[i:j+1], "\n"))
		i = j
	}
	return b.String()
}

// applyEdits makes the changes of edit blocks in a text. The error is for the model: it says what is wrong with which
// block, and shows the lines that its text is most like.
func applyEdits(name, text string, edits []editBlock) (string, error) {
	for i, e := range edits {
		which := ""
		if len(edits) > 1 {
			which = fmt.Sprintf(" of edit block %d", i+1)
		}
		if e.Old == e.New && e.Old != "" && strings.Contains(text, e.Old) {
			continue // the file needs no change
		}
		old := e.Old
		if e.New == "" && (strings.HasPrefix(text, old+"\n") || strings.Contains(text, "\n"+old+"\n")) {
			old += "\n" // whole lines that go leave no empty line behind
		}
		next, err := applyEdit(text, old, e.New)
		if err == nil {
			text = next
			continue
		}
		plain := func(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }
		switch n := strings.Count(plain(text), plain(e.Old)); {
		case strings.TrimSpace(e.Old) == "":
			return "", fmt.Errorf("the text under <<<OLD>>>%s is empty: it must name lines that are in %s now", which, name)
		case n > 1:
			return "", fmt.Errorf("the text under <<<OLD>>>%s is in %s %d times: copy a line before or after it too, so that it is there once", which, name, n)
		}
		return "", fmt.Errorf("the text under <<<OLD>>>%s is not in %s: copy it exactly, with its spaces.\n%s", which, name, fileParts(name, text, "\""+firstLine(strings.TrimSpace(e.Old), 300)+"\" "+e.Old, 2500))
	}
	return text, nil
}

// take puts what an answer has for the asked files into got, as complete files, and returns for the others what was wrong
// with what it had. short remembers the files whose new version was sent back once for being much shorter.
func (s shownFiles) take(resp *llmResponse, asked []string, plan *Plan, short map[string]bool, got map[string]string) (wrong map[string]string) {
	wrong = map[string]string{}
	for _, b := range resp.FileBlocks() {
		f := strings.TrimPrefix(b.Path, "./")
		old, exists := s[f]
		switch {
		case !slices.Contains(asked, f):
		case exists && old.part && !plan.rewrites(f):
			wrong[f] = "you were not shown all of " + f + ", so a complete version of it cannot be used: the rest would be lost. Write edit blocks for the lines that change"
		case exists && !short[f] && !plan.rewrites(f) && shrinks(old.text, b.Content):
			short[f] = true
			wrong[f] = fmt.Sprintf("your version of %s has %d lines and the file has %d, so most of it would be lost. Write edit blocks for the lines that change. Only if the file really is to get that much shorter, output your complete version again", f, strings.Count(b.Content, "\n"), strings.Count(old.text, "\n"))
		default:
			got[f] = b.Content
		}
	}
	edits := map[string][]editBlock{}
	for _, e := range resp.EditBlocks() {
		f := strings.TrimPrefix(e.Path, "./")
		if _, whole := got[f]; whole || !slices.Contains(asked, f) {
			continue
		}
		edits[f] = append(edits[f], e)
	}
	broken := resp.BrokenEdits()
	for f := range broken {
		if _, whole := got[f]; !whole && edits[f] == nil && slices.Contains(asked, f) {
			edits[f] = []editBlock{}
		}
	}
	for f, es := range edits {
		old, exists := s[f]
		if !exists {
			wrong[f] = f + " does not exist yet: output it as a complete file"
			continue
		}
		if broken[f] {
			wrong[f] = "an edit block in your answer was not complete, or the answer broke off. Write all edit blocks for " + f + " again, and keep them short"
			continue
		}
		text, err := applyEdits(f, old.text, es)
		if err != nil {
			wrong[f] = err.Error()
			continue
		}
		got[f] = text
		delete(wrong, f)
	}
	for _, f := range asked {
		if _, ok := got[f]; !ok && wrong[f] == "" && s[f].edit && strings.Contains(resp.Text, "<<<FILE "+f+">>>") {
			wrong[f] = f + " is too long to write out again, and your answer broke off in it. Write edit blocks for the lines that change, and nothing else"
		}
	}
	return wrong
}

// skeleton ends a prompt with the blocks to fill in: one for each file, of the kind that fits it.
func (s shownFiles) skeleton(files []string) string {
	var whole, edit []string
	for _, f := range files {
		if s[f].edit {
			edit = append(edit, f)
		} else {
			whole = append(whole, f)
		}
	}
	if len(edit) == 0 {
		return answerSkeleton(files)
	}
	var b strings.Builder
	if len(whole) > 0 {
		b.WriteString(answerSkeleton(whole))
		b.WriteString("and then, with as many edit blocks as there are places to change:\n")
	} else {
		b.WriteString("\nAnswer with edit blocks like this and nothing else, one for each place you change:\n")
	}
	for _, f := range edit {
		fmt.Fprintf(&b, "<<<EDIT %s>>>\n<<<OLD>>>\n(lines that are in the file now)\n<<<NEW>>>\n(what takes their place)\n<<<END>>>\n", f)
	}
	return b.String()
}

// seenIn drops the limit on files that another part of the prompt shows whole after all.
func (s shownFiles) seenIn(prompt string) {
	for f, sf := range s {
		if sf.part && !strings.Contains(sf.text, endMarker) && !bytesLookBinary([]byte(sf.text)) &&
			strings.Contains(prompt, fmt.Sprintf("<<<FILE %s>>>\n%s<<<END>>>\n", f, sf.text)) {
			sf.part = false
			s[f] = sf
		}
	}
}

// shrinks says whether new has less than half of a file that is not small.
func shrinks(old, new string) bool { return shrinkRefusal(old, new) != "" }

// writeAnswer writes the files of an answer to a request about the whole project (a fix, a visual review) and returns
// all files the round changed. prompt is what the model was shown: a file that is not all in there is not replaced, only edited. changed are
// files this round wrote before.
func (t *Task) writeAnswer(resp *llmResponse, prompt, what string, plan *Plan, changed []string) []string {
	repo := t.repoDir()
	write := func(p, content string) {
		if err := t.writeFile(p, content); err != nil {
			t.logf("warn", "Ignored %s for %s: %v", what, p, err)
			return
		}
		if !slices.Contains(changed, p) {
			changed = append(changed, p)
		}
	}
	hidden := func(p string) bool {
		if agentMayWrite(repo, p) == "" {
			return false
		}
		t.logf("warn", "Ignored %s for %s: it is hidden from models by %s, or that file itself.", what, p, ignoreFileName)
		return true
	}
	now := func(p string) (string, bool) {
		full, err := safeJoin(repo, p)
		if err != nil {
			return "", false
		}
		b, err := os.ReadFile(full)
		return string(b), err == nil
	}
	whole := map[string]bool{} // written by this answer: it may have the file twice
	for _, b := range resp.FileBlocks() {
		p := strings.TrimPrefix(b.Path, "./")
		if hidden(p) {
			continue
		}
		// A file that was left out for size was never read: writing it whole would replace it with a guess.
		if !whole[p] && !shownWhole(repo, prompt, p) {
			t.logf("warn", "Ignored %s for %s: the model was not shown the file, so it would have replaced it unread.", what, p)
			continue
		}
		if old, ok := now(p); ok && !plan.rewrites(p) && (shrinks(old, b.Content) || strings.Contains(old, endMarker)) {
			t.logf("warn", "Ignored %s for %s: it would have removed most of the file.", what, p)
			continue
		}
		write(p, b.Content)
		whole[p] = true
	}
	edits := map[string][]editBlock{}
	var order []string
	for _, e := range resp.EditBlocks() {
		p := strings.TrimPrefix(e.Path, "./")
		if edits[p] == nil {
			order = append(order, p)
		}
		edits[p] = append(edits[p], e)
	}
	for _, p := range order {
		if hidden(p) {
			continue
		}
		old, ok := now(p)
		if !ok {
			t.logf("warn", "Ignored %s for %s: there is no such file to edit.", what, p)
			continue
		}
		if resp.BrokenEdits()[p] {
			t.logf("warn", "Ignored %s for %s: an edit was not complete, or the answer broke off.", what, p)
			continue
		}
		text, err := applyEdits(p, old, edits[p])
		if err != nil {
			t.logf("warn", "Ignored %s for %s: %s", what, p, firstLine(err.Error(), 300))
			continue
		}
		if text != old {
			write(p, text)
		}
	}
	return changed
}

// before is the file as it was when the task's current request began; ok is false when the request made it.
func (t *Task) before(rel string) (text string, ok bool) {
	t.mu.Lock()
	dir := t.roundDir(max(t.Round, 1))
	t.mu.Unlock()
	rel = shortRel(rel)
	snapMu.Lock()
	kind := readManifest(dir).Files[rel]
	snapMu.Unlock()
	if kind == "added" {
		return "", false
	}
	p := filepath.Join(dir, "orig", filepath.FromSlash(rel))
	if kind == "" { // not written yet
		var err error
		if p, err = safeJoin(t.repoDir(), rel); err != nil {
			return "", false
		}
	}
	b, err := os.ReadFile(p)
	return string(b), err == nil
}
