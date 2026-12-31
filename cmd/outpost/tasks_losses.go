package main

// A last look at what a finished request took away.
//
// Whatever went wrong on the way (a model that saw half a file, one that left out what it thought was not needed), a
// result that has lost most of an existing file, when nobody asked for that, is not committed or pushed by itself. The
// task says how much is gone and waits for its owner, who commits it all the same (handleCommitHeld), undoes the
// request, or asks for a change. Asked for is what the plan says under "delete", and
// under "rewrite" when the request itself says so (askedPlan). A file counts when most
// of its lines and most of its words are gone from it and did not go to another file of the same change, so moving code
// to a new file, indenting a file anew or renaming something all over it does not count.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// FileLoss is one file that lost most of what it had.
type FileLoss struct {
	Path   string `json:"path"`
	Lines  int    `json:"lines"`  // lines it had, without empty ones
	Gone   int    `json:"gone"`   // how many of them are gone
	Before int    `json:"before"` // bytes
	After  int    `json:"after"`
	Sum    string `json:"sum"` // of what it has now: what a person agrees to is this, not a later version
}

func (l FileLoss) String() string {
	if l.Lines < 2 { // one long line
		return fmt.Sprintf("%s went from %s to %s", l.Path, humanBytes(int64(l.Before)), humanBytes(int64(l.After)))
	}
	return fmt.Sprintf("%s lost %s of its %s lines", l.Path, commaInt(l.Gone), commaInt(l.Lines))
}

func contentSum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:16])
}

// changedFile is one file of a change. before is "" for a new one.
type changedFile struct {
	path, before, after string
	was                 int64 // its length before, when it was too long to compare (before is "" then)
}

// tally counts the items of a list.
func tally(items []string) map[string]int {
	n := map[string]int{}
	for _, s := range items {
		n[s]++
	}
	return n
}

func trimmedLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// goneFrom counts the items of was that neither has has, nor moved: what other files of the change gained.
func goneFrom(was []string, has, moved map[string]int) (gone int) {
	used := map[string]int{}
	for _, s := range was {
		if used[s]++; used[s] > has[s]+moved[s] {
			gone++
		}
	}
	return gone
}

// linesGone says how many of a text's lines, without the empty ones, are not in its new version.
func linesGone(before, after string) (gone, total int) {
	was := trimmedLines(before)
	return goneFrom(was, tally(trimmedLines(after)), nil), len(was)
}

// lossesIn finds the files that lost most of what they had.
func lossesIn(files []changedFile) (out []FileLoss) {
	gained := func(items func(string) []string, except int) map[string]int {
		n := map[string]int{}
		for i, f := range files {
			if i == except {
				continue
			}
			had := tally(items(f.before))
			for s, k := range tally(items(f.after)) {
				if k > had[s] {
					n[s] += k - had[s]
				}
			}
		}
		return n
	}
	for i, f := range files {
		if f.was > 2*int64(len(f.after)) {
			out = append(out, FileLoss{Path: f.path, Before: int(f.was), After: len(f.after), Sum: contentSum(f.after)})
			continue
		}
		if isSmall(f.before) {
			continue
		}
		loss := FileLoss{Path: f.path, Before: len(f.before), After: len(f.after), Sum: contentSum(f.after)}
		if bytesLookBinary([]byte(f.before)) {
			if bytesLookBinary([]byte(f.after)) {
				continue
			}
			out = append(out, loss) // a picture or a program with text written over it
			continue
		}
		loss.Gone, loss.Lines = linesGone(f.before, f.after)
		if loss.Gone*2 <= loss.Lines {
			continue
		}
		was := trimmedLines(f.before)
		if goneFrom(was, tally(trimmedLines(f.after)), gained(trimmedLines, i))*2 <= len(was) {
			continue // moved to other files
		}
		words := wordsIn(f.before)
		if goneFrom(words, tally(wordsIn(f.after)), gained(wordsIn, i))*2 <= len(words) {
			continue // worded or named anew
		}
		out = append(out, loss)
	}
	return out
}

// rewrites says whether the plan names the file as one the request asks to write anew.
func (p *Plan) rewrites(rel string) bool {
	return p != nil && slices.ContainsFunc(p.Rewrite, func(f string) bool { return shortRel(f) == shortRel(rel) })
}

// askedPlan is the plan with only those files under "rewrite" that the person's own request asks to write anew. What a
// planner puts there is a guess: a weak one listed a handbook in which one sentence was to change. A request that a model wrote
// (the project chat's, a chat's start_task, over MCP) asks for none.
func (t *Task) askedPlan() *Plan {
	t.mu.Lock()
	plan := t.Plan
	t.mu.Unlock()
	if plan == nil || len(plan.Rewrite) == 0 {
		return plan
	}
	t.mu.Lock()
	shared, known := t.shared, t.sharedOf == plan
	t.mu.Unlock()
	if !known {
		shared = t.sharedNames(plan)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.Plan == plan {
		t.shared, t.sharedOf = shared, plan
	}
	p := *plan
	p.Rewrite = t.askedRewritesLocked(plan.Rewrite, shared)
	return &p
}

// sharedNames are those files under the plan's "rewrite" that are in a folder while the project has another file of the
// same name: "rewrite README.md" does not say docs/README.md then. It is asked once for a plan (Task.shared). t.mu must not be held, as it walks the project.
func (t *Task) sharedNames(plan *Plan) map[string]bool {
	if !slices.ContainsFunc(plan.Rewrite, func(f string) bool { return strings.Contains(shortRel(f), "/") }) {
		return nil
	}
	all := append(slices.Clone(plan.Rewrite), plan.Delete...) // a file that this plan deleted or moved was there when it was asked
	for _, s := range plan.Subtasks {
		all = append(all, s.Files...)
	}
	for _, r := range plan.Rename {
		all = append(all, r.From)
	}
	dir := t.repoDir()
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return nil
		}
		if d.IsDir() {
			if n := d.Name(); n[0] == '.' || slices.Contains([]string{"node_modules", "vendor", "venv", "site-packages", "third_party"}, n) {
				return filepath.SkipDir // others' files: nobody means the README of a package
			}
		} else if rel, err := filepath.Rel(dir, p); err == nil {
			all = append(all, filepath.ToSlash(rel))
		}
		return nil
	})
	named := map[string]map[string]bool{} // name -> the files that have it
	for _, f := range all {
		f = strings.ToLower(shortRel(f))
		if named[path.Base(f)] == nil {
			named[path.Base(f)] = map[string]bool{}
		}
		named[path.Base(f)][f] = true
	}
	shared := map[string]bool{}
	for _, f := range plan.Rewrite {
		rel := strings.ToLower(shortRel(f))
		shared[f] = strings.Contains(rel, "/") && len(named[path.Base(rel)]) > 1
	}
	return shared
}

// askedRewritesLocked: shared is what sharedNames says of the plan these files are from. t.mu is held.
func (t *Task) askedRewritesLocked(files []string, shared map[string]bool) (out []string) {
	if t.MCPSteered || t.SelfStarted > 0 && t.SelfStarted == t.Round {
		return nil
	}
	request := t.ownWordsLocked()
	for _, f := range files {
		if asksRewrite(request, f, shared[f]) {
			out = append(out, f)
		}
	}
	return out
}

// ownWordsLocked is what the person wrote for the newest request: not a request that a model wrote, and not the questions of
// a planner. A plan that runs again is a round without a request, so the one before it counts.
func (t *Task) ownWordsLocked() string {
	var parts []string
	round, any := 0, false
	for _, m := range slices.Backward(t.Messages) {
		if m.Role != "user" || m.Superseded || m.Kind != "text" && m.Kind != "answers" && m.Kind != "steer" {
			continue
		}
		if any && m.Round != round {
			break
		}
		if m.Kind != "steer" {
			round, any = m.Round, true
		}
		parts = append(parts, m.ownWords())
	}
	if !any {
		return t.Prompt
	}
	slices.Reverse(parts)
	return strings.Join(parts, "\n\n")
}

// ownWords is the part of a message that the person wrote or chose.
func (m TaskMessage) ownWords() string {
	if m.LimitURLs || m.Mixed {
		return m.Own
	}
	return m.Text
}

var (
	quotedWords  = regexp.MustCompile("(?s)```.*?```|\"[^\"\\n]* [^\"\\n]*\"|`[^`\\n]* [^`\\n]*`|“[^”\\n]* [^”\\n]*”|‘[^’\\n]* [^’\\n]*’|(^|\\s)'[^'\\n]* [^'\\n]*'")
	rewriteVerbs = rewriteWords("rewrite re-write replace redo regenerate recreate shorten condense summarize summarise trim shrink translate")
	freshVerbs   = rewriteWords("write create make do") // with one of freshWords after the file
	freshWords   = rewriteWords("scratch anew afresh shorter")
	beforeVerb   = rewriteWords("please and then also just now completely fully let's lets let’s") // or the start of the sentence, or "can you", "want you to"
	betweenWords = rewriteWords("the this a an my our whole entire complete existing old current all of and both file document")
	// All that may follow the file in the sentence. Anything else can make it about a part of the file, or about another
	// thing: "replace guide.md with guide.txt in the links", "trim guide.md to 80 columns", "rewrite guide.md, section 2 only".
	afterFile = regexp.MustCompile(`^( file| document)?( and( the)? \S+\.\w+)*( completely| entirely| fully| anew| afresh| again| from scratch| much shorter| shorter| please| now)*` +
		`( to (about |at most )?(half its (length|size)|(\d+|a|one|two|three) (single |few )?(pages?|lines|words)|english|german|french|spanish|italian|dutch|portuguese|polish|chinese|japanese))?( please)?$`)
	notWords = rewriteWords("not never without instead avoid no cannot rather hardly barely hate nor neither unless if when")
	// A later sentence that takes an order back.
	takesBack   = regexp.MustCompile(`\b(actually|instead|after all|only|never ?mind|wait|stop|undo|rewrit\w*|scratch that)\b|\bi mean(t)?\b|^\W*(no|not|just|don['’]?t|do not)\b`)
	nothingElse = regexp.MustCompile(`(?i)\b(nothing else|only (change|fix|edit|correct)|(change|fix|edit|correct) only|just (change|fix|edit|correct)|(leave|keep) (the rest|everything else|all else|the other)|(rest|everything else|other lines?) (as (it|they) (is|are)|unchanged|untouched))`)
)

func rewriteWords(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

// asksRewrite says whether a request asks, in so many words, to write a whole file anew or to make it much shorter: "rewrite
// notes.md", "write the README from scratch", not "rewrite the intro of notes.md" or "shorten the notes.md intro". The verb
// has to be an order, with the file as all that it is about, and nothing later may take it back. It errs to no: then the file
// is changed in place, and a result that lost most of it waits for the person. shared: another file has the same name, so
// only the whole path names this one.
func asksRewrite(request, file string, shared bool) bool {
	request = quotedWords.ReplaceAllString(request, " _ ") // one word that fits nowhere
	if nothingElse.MatchString(request) {
		return false
	}
	file = strings.ToLower(shortRel(file))
	base := path.Base(file)
	stem := ""
	switch ext := path.Ext(base); ext {
	case ".md", ".txt", ".rst", ".adoc": // "the guide" is guide.md, but "main" is not always main.go
		if stem = strings.TrimSuffix(base, ext); len(stem) < 4 {
			stem = ""
		}
	}
	if shared {
		base, stem = file, ""
	}
	asked, here := false, false // here: the order stands in this paragraph
	for _, sentence := range sentences(paragraphs(strings.ToLower(request))) {
		if strings.TrimSpace(sentence) == "" {
			continue
		}
		if sentence == newParagraph {
			here = false
			continue
		}
		orders, about := false, false
		var words []string
		var ends []bool // a comma or the like follows
		for _, w := range strings.Fields(sentence) {
			bare := strings.TrimRight(strings.TrimPrefix(strings.TrimLeft(w, "`'\"“”‘’()[]*,:;!?"), "./"), "`'\"“”‘’()[]*,:;.!?")
			if bare == "" || bare == "-" || bare == "–" || bare == "—" || strings.Trim(bare, "0123456789") == "" && len(words) == 0 {
				if len(ends) > 0 {
					ends[len(ends)-1] = true
				}
				continue
			}
			words, ends = append(words, bare), append(ends, strings.ContainsAny(w[len(w)-1:], ",:;.!?)"))
		}
		whole := slices.ContainsFunc(words, func(w string) bool { return w == file || w == base })
		for at, w := range words {
			named := w == file || w == base || stem != "" && w == stem
			if !named && whole && (w == "file" || w == "document") && at > 0 { // "In notes.md, rewrite the whole file"
				named = words[at-1] == "whole" || words[at-1] == "entire" || words[at-1] == "complete"
			}
			if at+1 < len(words) && !ends[at] && (words[at+1] == "file" || words[at+1] == "document") {
				at++ // "the guide.md file"
			}
			rest := words[at+1:]
			about = about || named
			if !named || !afterFile.MatchString(strings.TrimRight(" "+strings.Join(rest, " "), " ")) {
				continue
			}
			i := at - 1
			for i >= 0 && !rewriteVerbs[words[i]] && !freshVerbs[words[i]] && (betweenWords[words[i]] || strings.Contains(words[i], ".")) {
				i--
			}
			if i < 0 || !rewriteVerbs[words[i]] && !(freshVerbs[words[i]] && slices.ContainsFunc(rest, func(w string) bool { return freshWords[w] })) {
				continue
			}
			if slices.ContainsFunc(words[:i], func(w string) bool {
				return notWords[w] || strings.HasSuffix(w, "n't") || strings.HasSuffix(w, "n’t")
			}) || !isOrder(words[:i], ends[:i]) {
				continue
			}
			orders = true
		}
		// What follows in the same paragraph can narrow the order ("Just the intro."), so it has to be the last thing there.
		asked = orders || asked && !here && !about && !takesBack.MatchString(sentence)
		here = here || orders
	}
	return asked
}

// isOrder says whether a verb after these words is something the person asks for: "Rewrite", "please rewrite", "I want you to
// rewrite", not "the script fails to rewrite".
func isOrder(before []string, ends []bool) bool {
	n := len(before)
	if n == 0 || ends[n-1] || beforeVerb[before[n-1]] {
		return true
	}
	last := before[n-1]
	if n < 2 {
		return false
	}
	switch prev := before[n-2]; last {
	case "you":
		return prev == "can" || prev == "could" || prev == "would" || prev == "will"
	case "to":
		return prev == "you" || prev == "want" || prev == "need" || prev == "like"
	}
	return false
}

func sentences(s string) []string { return orderEnd.Split(s, -1) }

const newParagraph = "\x00"

var (
	orderEnd  = regexp.MustCompile(`[.!?;…]+\s|\n`)
	paraBreak = regexp.MustCompile(`\n\s*(\n\s*)+|\n\s*(?:[-*•]|\d+[.)])\s`) // an empty line, or the next point of a list
)

// paragraphs puts each paragraph on one line, whatever its line breaks, with newParagraph on a line between them.
func paragraphs(s string) string {
	var out []string
	for _, p := range paraBreak.Split(strings.ReplaceAll(s, "\r", ""), -1) {
		out = append(out, strings.Join(strings.Fields(p), " "))
	}
	return strings.Join(out, "\n"+newParagraph+"\n")
}

// cleanRewrites keeps of the plan's rewrite list the files that its subtasks write.
func (p *Plan) cleanRewrites(owner map[string]string) {
	var out []string
	for _, f := range p.Rewrite {
		if f = cleanRel(f); owner[f] != "" && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	p.Rewrite = out
}

// renamedTo is where the plan moved a file, "" when it did not.
func (p *Plan) renamedTo(rel string) string {
	if p == nil {
		return ""
	}
	for _, r := range p.Rename {
		from := strings.TrimSuffix(shortRel(r.From), "/")
		if rel == from {
			return shortRel(r.To)
		}
		if rest, ok := strings.CutPrefix(rel, from+"/"); ok {
			return shortRel(r.To) + "/" + rest
		}
	}
	return ""
}

// maxLossRead is the longest file that is compared.
const maxLossRead = 8 << 20

func (t *Task) contentNow(rel string) (string, bool) {
	p, err := safeJoin(t.repoDir(), rel)
	if err != nil {
		return "", false
	}
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxLossRead {
		return "", false
	}
	b, err := os.ReadFile(p)
	return string(b), err == nil
}

// changedSince pairs a file's old text with what is there now. A file that is gone was deleted by the plan or a person,
// which is not a loss, unless an agent did it (Task.Dropped); one that the plan moved is compared at its new place.
func (t *Task) changedSince(plan *Plan, rel, before string) (changedFile, bool) {
	if after, ok := t.contentNow(rel); ok {
		return changedFile{path: rel, before: before, after: after}, true
	}
	if to := plan.renamedTo(rel); to != "" {
		if after, ok := t.contentNow(to); ok {
			return changedFile{path: to, before: before, after: after}, true
		}
	}
	t.mu.Lock()
	dropped := slices.Contains(t.Dropped, shortRel(rel))
	t.mu.Unlock()
	if p, err := safeJoinLexical(t.repoDir(), rel); dropped && err == nil {
		if _, err := os.Lstat(p); os.IsNotExist(err) {
			return changedFile{path: rel, before: before}, true
		}
	}
	return changedFile{}, false
}

// roundChanges are the files the current request changed, by the copies kept of them.
func (t *Task) roundChanges(plan *Plan) (out []changedFile) {
	t.mu.Lock()
	dir := t.roundDir(max(t.Round, 1))
	t.mu.Unlock()
	snapMu.Lock()
	m := readManifest(dir)
	snapMu.Unlock()
	for rel, kind := range m.Files {
		before := ""
		if kind != "added" {
			b, err := os.ReadFile(filepath.Join(dir, "orig", filepath.FromSlash(rel)))
			if err != nil {
				continue
			}
			before = string(b)
		}
		if f, ok := t.changedSince(plan, rel, before); ok {
			out = append(out, f)
		}
	}
	return out
}

// uncommitted are the files that the next commit would change.
func (c *Controller) uncommitted(ctx context.Context, p *Project, t *Task, plan *Plan) (out []changedFile, err error) {
	run := func(args ...string) (string, error) { return c.taskGit(ctx, p, t, args...) }
	if _, err := run("rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err != nil {
		return nil, nil // the first commit takes nothing away
	}
	list, err := run("diff", "--name-status", "--no-renames", "--no-ext-diff", "-z", "HEAD")
	if err != nil {
		return nil, err
	}
	fields := strings.Split(list, "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		status, rel := fields[i][strings.LastIndexByte(fields[i], '\n')+1:], fields[i+1] // a warning of git's may stand before the first
		if status == "A" {
			if f, ok := t.changedSince(plan, rel, ""); ok {
				out = append(out, f)
			}
			continue
		}
		size, err := run("cat-file", "-s", "HEAD:"+rel)
		if err != nil {
			continue // a submodule: not a file
		}
		var n int64
		if fmt.Sscan(size, &n); n > maxLossRead {
			if f, ok := t.changedSince(plan, rel, ""); ok {
				f.was = n
				out = append(out, f)
			}
			continue
		}
		before, err := run("cat-file", "blob", "HEAD:"+rel)
		if err != nil {
			return nil, err
		}
		if f, ok := t.changedSince(plan, rel, before); ok {
			out = append(out, f)
		}
	}
	list, err = run("ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	for _, rel := range strings.Split(list, "\x00") {
		if rel == "" {
			continue
		}
		if f, ok := t.changedSince(plan, rel, ""); ok {
			out = append(out, f)
		}
	}
	return out, nil
}

// findLosses looks at what the task is about to hand over: against the last commit in a project that is linked to git
// (which has what an earlier request held back too), else against the files as the request found them.
func (c *Controller) findLosses(ctx context.Context, t *Task) ([]FileLoss, error) {
	losses, _, err := c.sortLosses(ctx, t)
	return losses, err
}

// sortLosses also returns the files that lost most of what they had because the request asks for it.
func (c *Controller) sortLosses(ctx context.Context, t *Task) (losses, asked []FileLoss, err error) {
	plan := t.askedPlan()
	t.mu.Lock()
	okd, wanted := maps.Clone(t.LossOK), maps.Clone(t.Wanted)
	t.mu.Unlock()
	var files []changedFile
	if p := c.getProject(t.ProjectID); p != nil && p.GitURL != "" {
		if files, err = c.uncommitted(ctx, p, t, plan); err != nil {
			return nil, nil, err
		}
		// What a person wanted as it was (an edit by hand, an undo) and is not committed yet: the result is measured
		// against that, not against the longer file in the last commit.
		var kept []keptRound
		for i, f := range files {
			if sum := wanted[f.path]; sum != "" && sum != contentSum(f.after) {
				if kept == nil {
					kept = keptRounds(t)
				}
				if text, ok := wantedText(kept, f.path, sum); ok {
					files[i].before, files[i].was = text, 0
				}
			}
		}
	} else {
		files = t.roundChanges(plan)
	}
	for _, l := range lossesIn(files) {
		switch {
		case okd[l.Path] == l.Sum:
		case plan.rewrites(l.Path):
			asked = append(asked, l)
		default:
			losses = append(losses, l)
		}
	}
	byPath := func(a, b FileLoss) int { return strings.Compare(a.Path, b.Path) }
	slices.SortFunc(losses, byPath)
	slices.SortFunc(asked, byPath)
	return losses, asked, nil
}

// lossText says what is gone.
func lossText(losses []FileLoss) string {
	var out []string
	for i, l := range losses {
		if i == 5 {
			out = append(out, countOf(len(losses)-i, "more file"))
			break
		}
		out = append(out, l.String())
	}
	return strings.Join(out, ", ")
}

// noteLosses keeps what the finished request lost with the task, for its result text and the page.
func (c *Controller) noteLosses(t *Task) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	losses, asked, err := c.sortLosses(ctx, t)
	if err != nil {
		t.logf("warn", "Could not look at what the change removes: %v", err) // the commit looks again, and does not go on without
	}
	p := c.getProject(t.ProjectID)
	t.mu.Lock()
	t.Losses, t.Cuts, t.Held = losses, asked, len(losses) > 0 && p != nil && p.GitURL != ""
	t.mu.Unlock()
	if len(losses) > 0 {
		t.logf("warn", "Most of a file is gone: %s.", lossText(losses))
	}
	if len(asked) > 0 {
		t.logf("info", "Written anew, as the request asks: %s.", lossText(asked))
	}
}

// holdLosses is asked before a commit. It says whether the commit has to wait for a person, and says so on the task.
func (c *Controller) holdLosses(ctx context.Context, t *Task) (held bool, err error) {
	losses, err := c.findLosses(ctx, t)
	if err != nil {
		return false, err
	}
	t.mu.Lock()
	t.Losses, t.Held = losses, len(losses) > 0
	t.saveLocked()
	t.mu.Unlock()
	return len(losses) > 0, nil
}

// wantedNow is what a commit that starts now will hold of the versions a person wanted.
func (t *Task) wantedNow() map[string]string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return maps.Clone(t.Wanted)
}

// wantedDone forgets those versions once they are committed: from then on the last commit is what a result is measured
// against. A file that a person changed again meanwhile stays.
func (t *Task) wantedDone(done map[string]string) {
	if len(done) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	maps.DeleteFunc(t.Wanted, func(rel, sum string) bool { return done[rel] == sum })
	t.saveLocked()
}

// acceptedLocked notes that a person wants the file as it is. t.mu is held.
func (t *Task) acceptedLocked(rel, sum string) {
	if t.LossOK == nil {
		t.LossOK = map[string]string{}
	}
	t.LossOK[shortRel(rel)] = sum
}

// wantedLocked is acceptedLocked for a version that a person made or went back to: the next request works on it, so its
// result is measured against that until it is committed. t.mu is held.
func (t *Task) wantedLocked(rel, sum string) {
	t.acceptedLocked(rel, sum)
	if t.Wanted == nil {
		t.Wanted = map[string]string{}
	}
	t.Wanted[shortRel(rel)] = sum
}

// waitsHeldLocked says whether the result waits for a person before it is committed. t.mu is held.
func (t *Task) waitsHeldLocked() bool { return t.Status == "done" && t.Held }

// handleCommitHeld: POST /api/tasks/{id}/commit {"seen": ["<sum>", …]} commits a result that waits because most of a file
// is gone. seen are the versions on the person's screen; without it, the ones the task waits with.
func (c *Controller) handleCommitHeld(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	if c.heldPlanBlocked(r) { // the yes is a person's, as for a held plan
		writeJSON(w, 403, map[string]string{"error": "most of a file is gone, so a person looks first: open the task in Outpost and commit it there"})
		return
	}
	var req struct {
		Seen []string `json:"seen"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil && err != io.EOF {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	p := c.getProject(t.ProjectID)
	t.mu.Lock()
	waits := t.Status == "done" && t.Held && p != nil
	losses := t.Losses
	t.mu.Unlock()
	if !waits {
		writeJSON(w, 409, map[string]string{"error": "nothing of this task waits to be committed"})
		return
	}
	for _, l := range losses {
		if req.Seen != nil && !slices.Contains(req.Seen, l.Sum) {
			writeJSON(w, 409, map[string]string{"error": "the files have changed since you opened this: look at the changes again"})
			return
		}
	}
	release, err := c.holdProject(t)
	if err != nil {
		writeFilesErr(w, err)
		return
	}
	t.mu.Lock()
	for _, l := range losses {
		t.acceptedLocked(l.Path, l.Sum)
	}
	t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: "You chose to commit it: " + lossText(losses) + "."})
	t.saveLocked()
	t.mu.Unlock()
	go func() {
		defer release()
		c.exportRound(t, p)
	}()
	writeJSON(w, 200, map[string]bool{"ok": true})
}
