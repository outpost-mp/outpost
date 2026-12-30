package main

// What the planner sees of a project that is too large to paste in, and how it asks for more.
//
// The index was every file in order of its name, cut off where the room ended: in a project of 3,500 files that was
// 67,000 tokens for every plan, and most of the folders were never in it. Now the files that have to do with the request
// come first, with what they declare, then every folder with as many of its file names as fit. The planner can ask for
// files, or for a folder's own index, a few times.
//
// What is asked for goes behind the prompt, which stays as it was: a paid model then reads the first part from its cache
// (llm.Request.CacheAt), and a model on a node need not read it again either.

import (
	"bytes"
	"cmp"
	"fmt"
	"maps"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

const (
	maxIndexBytes   = 48000 // the most an index takes, however much the planner can read: about 20,000 tokens
	maxPlannerReads = 3     // how often the planner may ask for files before it has to plan
	maxBriefDecls   = 10    // declarations shown of a file in the index of a large project
	maxWantedFiles  = 12    // files in one such request
)

// vendoredDirs hold code that others wrote. It is part of the project, but hardly ever what a request is about.
var vendoredDirs = map[string]bool{"vendor": true, "third_party": true, "third-party": true, "bower_components": true,
	"site-packages": true, ".venv": true, "venv": true, "Pods": true, "dist": true, "build": true}

func vendoredPath(rel string) bool {
	for _, p := range strings.Split(path.Dir(rel), "/") {
		if vendoredDirs[p] {
			return true
		}
	}
	return false
}

// testPath reports whether a file only tests others, going by its name. The planner is told about these last: they are
// often half of the files, and named for what they test.
func testPath(rel string) bool {
	base := strings.ToLower(path.Base(rel))
	stem := strings.TrimSuffix(base, path.Ext(base))
	return strings.HasSuffix(stem, "_test") || strings.HasSuffix(stem, ".test") || strings.HasSuffix(stem, ".spec") ||
		strings.HasPrefix(stem, "test_") || strings.HasSuffix(path.Base(rel), "Test.java") || strings.HasSuffix(path.Base(rel), "Tests.cs")
}

// indexTerms are the words of a text that can tell one file from another: names are also cut at their humps and
// underscores, and a plural counts as its singular.
func indexTerms(s string) []string {
	var out []string
	add := func(w string) {
		w = strings.ToLower(w)
		if len(w) > 4 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") {
			w = w[:len(w)-1]
		}
		if len(w) > 2 || len(w) == 2 && w[0] > unicode.MaxASCII {
			out = append(out, w)
		}
	}
	for _, w := range strings.FieldsFunc(s, func(r rune) bool { return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		add(w)
		start, rs := 0, []rune(w)
		cut := func(i int) {
			if i > start && (start > 0 || i < len(rs)) {
				add(string(rs[start:i]))
			}
		}
		for i, r := range rs {
			switch {
			case r == '_':
				cut(i)
				start = i + 1
			case i > start && unicode.IsUpper(r) && (!unicode.IsUpper(rs[i-1]) || i+1 < len(rs) && unicode.IsLower(rs[i+1])):
				cut(i)
				start = i
			}
		}
		cut(len(rs))
	}
	return out
}

// noteWords looks which of the wanted words are anywhere in the text of each file.
func noteWords(repo string, idx []indexEntry, want map[string]bool) {
	words := slices.Sorted(maps.Keys(want))
	for i := range idx {
		data, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(idx[i].Path)))
		if err != nil {
			continue
		}
		text := bytes.ToLower(data)
		idx[i].words = map[string]bool{}
		for _, w := range words {
			if bytes.Contains(text, []byte(w)) {
				idx[i].words[w] = true
			}
		}
	}
}

// rankIndex says for each file of the index how much it has to do with the request: the words they share, where a word
// that few files have counts most, and one in the file's own name more than one in what it declares.
func rankIndex(idx []indexEntry, want map[string]bool) []float64 {
	const inName, inDir, inSummary, inDecl, inText = 3.0, 1.0, 1.5, 1.0, 0.5
	hits := make([]map[string]float64, len(idx))
	files := map[string]int{} // word: how many files have it
	for i, e := range idx {
		h := map[string]float64{}
		note := func(text string, weight float64) {
			for _, w := range indexTerms(text) {
				if want[w] {
					h[w] = max(h[w], weight)
				}
			}
		}
		note(path.Base(e.Path), inName)
		note(path.Dir(e.Path), inDir)
		note(e.Summary, inSummary)
		for _, d := range e.Decls {
			note(d, inDecl)
		}
		for w := range e.words {
			if want[w] {
				h[w] = max(h[w], inText)
			}
		}
		for w := range h {
			files[w]++
		}
		hits[i] = h
	}
	score := make([]float64, len(idx))
	for i, h := range hits {
		for _, w := range slices.Sorted(maps.Keys(h)) { // in a fixed order: a sum of floats depends on it
			score[i] += h[w] * math.Log(1+float64(len(idx))/float64(files[w]))
		}
		if vendoredPath(idx[i].Path) {
			score[i] /= 4
		}
		if testPath(idx[i].Path) {
			score[i] /= 2
		}
	}
	return score
}

func (e indexEntry) text(decls bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s (%d bytes)", e.Path, e.Bytes)
	if e.Summary != "" {
		b.WriteString(": " + e.Summary)
	}
	b.WriteString("\n")
	if decls {
		for _, d := range e.Decls {
			b.WriteString("    " + d + "\n")
		}
	}
	return b.String()
}

// brief is a file with the declarations that share a word with the request, and else its first ones.
func (e indexEntry) brief(want map[string]bool) string {
	if len(e.Decls) > maxBriefDecls {
		var hit, rest []int
		for i, d := range e.Decls {
			if slices.ContainsFunc(indexTerms(d), func(w string) bool { return want[w] }) {
				hit = append(hit, i)
			} else {
				rest = append(rest, i)
			}
		}
		keep := append(hit, rest...)[:maxBriefDecls]
		slices.Sort(keep)
		short := make([]string, 0, maxBriefDecls+1)
		for _, i := range keep {
			short = append(short, e.Decls[i])
		}
		e.Decls = append(short, fmt.Sprintf("…%d more", len(e.Decls)-maxBriefDecls))
	}
	return e.text(true)
}

// plannerIndex is the index of a project, or of one folder of it (of says which), for one request, within room bytes:
// all of it when that fits, else the files that seem to matter with what they declare, and the folders.
func plannerIndex(repo, of, request string, idx []indexEntry, room int) string {
	room = min(room, maxIndexBytes)
	total := 0
	for _, e := range idx {
		if total += len(e.text(true)); total > room {
			break
		}
	}
	if total <= room {
		return of + " index (path, size, summary, top-level declarations):\n" + renderIndex(idx, room)
	}
	want := map[string]bool{}
	for _, w := range indexTerms(request) {
		want[w] = true
	}
	noteWords(repo, idx, want)
	score := rankIndex(idx, want)
	order := make([]int, len(idx))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(score[b], score[a]) })
	var top strings.Builder
	left := room * 45 / 100
	for _, i := range order {
		if score[i] == 0 {
			break
		}
		s := idx[i].brief(want)
		if len(s) > left {
			s = idx[i].text(false) // a long one still gets its line
		}
		if len(s) > left {
			break
		}
		top.WriteString(s)
		left -= len(s)
	}
	out := ""
	if top.Len() > 0 {
		out = of + " index: the files that seem to have to do with the request, best match first (path, size, summary, top-level declarations):\n" + top.String() + "\n"
	}
	if out == "" {
		out = of + " index, too long to show whole. "
	}
	return out + "All folders (number of files, then names):\n" + folderList(idx, score, room-top.Len())
}

// folderList names every folder with as many of its files as fit into room bytes. Every folder gets the same room at
// most, what one leaves goes to the others, and the names that match best come first.
func folderList(idx []indexEntry, score []float64, room int) string {
	type folder struct {
		name  string
		files []int
		n     int // files in it, also those in the folders it stands for
		size  int
	}
	by := map[string]*folder{}
	for i, e := range idx {
		name := path.Dir(e.Path)
		third := vendoredPath(e.Path)
		if third { // one line for all of it
			parts := strings.Split(name, "/")
			name = strings.Join(parts[:slices.IndexFunc(parts, func(p string) bool { return vendoredDirs[p] })+1], "/")
		}
		f := by[name]
		if f == nil {
			f = &folder{name: name}
			by[name] = f
		}
		f.n++
		if !third {
			f.files = append(f.files, i)
			f.size += len(path.Base(e.Path)) + 2
		}
	}
	const perLine = 45 // a folder's count, and what is said of the files left out
	folders := slices.SortedFunc(maps.Values(by), func(a, b *folder) int { return cmp.Compare(a.name, b.name) })
	names := 0
	for n, f := range folders {
		if names += len(f.name) + perLine; names > room {
			folders = folders[:n]
			break
		}
	}
	left := room - names
	share := map[*folder]int{}
	bySize := slices.Clone(folders)
	slices.SortStableFunc(bySize, func(a, b *folder) int { return cmp.Compare(a.size, b.size) })
	for i, f := range bySize {
		share[f] = min(f.size, max(0, left)/(len(bySize)-i))
		left -= share[f]
	}
	var b strings.Builder
	for _, f := range folders {
		fmt.Fprintf(&b, "%s/ (%d)", f.name, f.n)
		best := slices.Clone(f.files)
		slices.SortStableFunc(best, func(a, b int) int { return cmp.Compare(score[b], score[a]) })
		var show []string
		used := 0
		for _, i := range best {
			base := path.Base(idx[i].Path)
			if used += len(base) + 2; used > share[f] {
				break
			}
			show = append(show, base)
		}
		slices.Sort(show)
		if len(show) > 0 {
			b.WriteString(": " + strings.Join(show, ", "))
		}
		if more := f.n - len(show); more > 0 {
			fmt.Fprintf(&b, " … %d not named", more)
		}
		b.WriteString("\n")
	}
	if n := len(by) - len(folders); n > 0 {
		fmt.Fprintf(&b, "…%s not listed\n", countOf(n, "more folder"))
	}
	return b.String()
}

// cleanWanted is what the planner asked for, as paths to look up: a model that rambles must not fill the prompt with them.
func cleanWanted(want []string) []string {
	var out []string
	for _, rel := range want[:min(len(want), maxWantedFiles)] {
		if rel = strings.TrimLeft(filepath.ToSlash(strings.TrimSpace(rel)), "/"); rel != "" {
			out = appendUnique(out, clip(strings.ReplaceAll(path.Clean(rel), "\n", " "), 300))
		}
	}
	return out
}

// moreFiles answers the planner's request for files or folders (cleanWanted): what it asked for, within most bytes, to go
// behind the prompt so far, which it does not repeat. room is what the prompt can still take, and left how often it may
// ask again; again says whether it still may.
func moreFiles(repo, sofar, request string, want []string, most, room, left int) (text string, again bool) {
	var b strings.Builder
	fmt.Fprintf(&b, "\n\n---\nYou asked for more of the project (%s).\n", strings.Join(want, ", "))
	var files, unknown, shown, noRoom, notText []string
	var idx []indexEntry
	known := map[string]bool{}
	for _, f := range promptFiles(repo) {
		known[f.Path] = true
	}
	full := room
	room = min(room, most)
	for _, rel := range want {
		if known[rel] {
			data, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(rel)))
			switch {
			case err != nil:
				unknown = append(unknown, rel)
			case !textFile(data):
				notText = append(notText, rel)
			case strings.Contains(sofar, "<<<FILE "+rel+">>>\n"+string(data)+"<<<END>>>"):
				shown = append(shown, rel)
			default:
				files = append(files, rel)
			}
			continue
		}
		if idx == nil {
			idx = buildIndex(repo)
		}
		var in []indexEntry
		for _, e := range idx {
			if strings.HasPrefix(e.Path, rel+"/") {
				in = append(in, e)
			}
		}
		if len(in) == 0 {
			unknown = append(unknown, rel)
			continue
		}
		part := min(room/2, maxIndexBytes/2)
		if part < minParts {
			noRoom = append(noRoom, rel+"/")
			continue
		}
		index := plannerIndex(repo, rel+"/", request, in, part)
		b.WriteString(index + "\n")
		room -= len(index)
	}
	if len(files) > 0 {
		if room >= minParts {
			b.WriteString("Files you asked for:\n" + wantedFiles(repo, files, room, request))
		} else {
			noRoom = append(noRoom, files...)
		}
	}
	for _, x := range []struct {
		what string
		list []string
	}{{"There is no room to show", noRoom}, {"Already shown above", shown}, {"Not a text file", notText}, {"Not in the project", unknown}} {
		if len(x.list) > 0 {
			b.WriteString(x.what + ": " + strings.Join(x.list, ", ") + ".\n")
		}
	}
	b.WriteString("\nNow answer the request above with only the JSON object. ")
	again = left > 0 && full-b.Len() >= minParts
	if again {
		fmt.Fprintf(&b, "Plan if you can; only if you cannot do without other files, ask for them with need_files (at most %s more).", countOf(left, "time"))
	} else {
		b.WriteString("You cannot ask for more files: plan with what you have seen. A worker is given the files its subtask changes.")
	}
	return b.String(), again
}
