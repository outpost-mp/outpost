package main

// Looking into a .zip or .tar in a project's Artifacts for read_artifact: list it, read one file of it, or
// search it, without running code. Nothing is unpacked to disk and no name inside an archive is ever used as
// a path, so "../" names and links have nowhere to lead (links are left out, as everywhere archives are
// read). What one call may unpack is bounded like the reading of an attached archive (docextract_more.go).

import (
	"fmt"
	"os"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxArchiveHits  = 60  // lines one search returns
	maxArchiveNames = 500 // names one listing returns before it says to start further on

	// One search: an archive can hold thousands of tiny bombs, or entries that all fail after unpacking.
	maxArchiveDocs     = 20      // documents (PDF, Word, ...) opened
	maxArchiveSearched = 5000    // files opened
	maxArchiveUnknown  = 1 << 20 // read of a file whose name says nothing about what it holds
	maxArchivePattern  = 300     // bytes of a search pattern
)

// archiveSearchTime ends one search: a pattern's cost grows with its size times the text (a var for tests).
var archiveSearchTime = 20 * time.Second

// isListedArchive: an archive with more than one file in it.
func isListedArchive(name string) bool {
	switch docKind(name) {
	case "zip", "tar", "tgz", "tbz":
		return true
	}
	return false
}

// splitArchivePath turns "a.zip/inner/file" into "a.zip" and "inner/file" when a.zip is a file in the
// Artifacts folder; any other path comes back as it is.
func splitArchivePath(dir, rel string) (string, string) {
	parts := strings.Split(rel, "/")
	for i := 1; i < len(parts); i++ {
		head := strings.Join(parts[:i], "/")
		if !isListedArchive(head) {
			continue
		}
		if p, err := safeJoin(dir, head); err == nil {
			if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
				return head, strings.Join(parts[i:], "/")
			}
		}
	}
	return rel, ""
}

// walkArchive calls each for every file of the archive until each returns false. cut is set when the walk
// ended early because the archive is damaged or larger than Outpost walks.
func walkArchive(name string, data []byte, each archiveEach) (cut bool, err error) {
	kind := docKind(name)
	if kind == "zip" {
		zr, err := openZip(data, "zip")
		if err != nil {
			return false, err
		}
		readZipNames(zr)
		walkZip(zr, each)
		return false, nil
	}
	seen := 0
	entries, walkErr, err := walkTar(data, kind, func(n string, size int64, read func(int) ([]byte, bool, error)) bool {
		seen++
		return each(n, size, read)
	})
	if err != nil {
		return false, err
	}
	if walkErr != nil && seen == 0 && entries <= 1 {
		return false, fmt.Errorf("not a tar archive, or a damaged one")
	}
	return walkErr != nil, nil
}

// entryName is the form an entry's name is listed and asked for in: forward slashes, no leading "/" or "./".
func entryName(n string) string {
	n = strings.ReplaceAll(strings.TrimSpace(n), "\\", "/")
	for {
		t := strings.TrimPrefix(strings.TrimPrefix(n, "/"), "./")
		if t == n {
			return n
		}
		n = t
	}
}

// cleanName is an entry's name fit to print on one line: a name with a newline in it could pose as
// another file's line.
func cleanName(n string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '?'
		}
		return r
	}, n)
}

// entryText is the text of one file of an archive; whole is false when only its start was read. unpacked
// is what the read cost: a read that failed is charged all it was allowed, as it may have unpacked that much.
func entryText(name string, limit int, read func(int) ([]byte, bool, error)) (text string, unpacked int, whole bool, err error) {
	kind := docKind(name)
	if archiveKinds[kind] {
		return "", 0, false, fmt.Errorf("it is an archive inside the archive, which is not opened")
	}
	if kind == "" || kind == "text" || kind == "csv" {
		// go.mod, Dockerfile, .env and the like have no known extension: what they hold decides.
		most := maxZipTextFile
		if kind == "" && !isTextFile(name) {
			most = maxArchiveUnknown
		}
		most = max(0, min(most, limit))
		body, whole, err := read(most)
		if err != nil {
			return "", most, false, err
		}
		if !whole { // it can end in the middle of a character
			body = body[:len(body)-halfRune(body)]
		}
		text, _, ok := decodeText(body, "")
		if !ok {
			return "", len(body), false, fmt.Errorf("not a text file")
		}
		return text, len(body), whole, nil
	}
	most := max(0, min(maxDocBytes, limit))
	body, whole, err := read(most)
	if err != nil {
		return "", most, false, err
	}
	if !whole {
		return "", len(body), false, fmt.Errorf("too large to read")
	}
	text, info, err := extractDocument(name, body)
	return text, len(body), !info.Cut && info.Warning == "", err
}

// readArchive is read_artifact for an archive. entry names one file inside or a folder; search finds lines.
// With neither, a small archive comes back whole (listing and text) and a large one as its listing.
func readArchive(rel string, data []byte, entry, search string, from, to, resCap int) (out string) {
	defer func() { // a parser that trips over a hostile file must not end the controller
		if r := recover(); r != nil {
			out = "error: the archive could not be read (it may be damaged)"
		}
	}()
	entry = strings.TrimSuffix(entryName(entry), "/")
	if len(search) > maxArchivePattern {
		return fmt.Sprintf("error: the search pattern is longer than %d characters", maxArchivePattern)
	}
	var re *regexp.Regexp
	if search != "" {
		var err error
		if re, err = regexp.Compile(search); err != nil {
			re = regexp.MustCompile(regexp.QuoteMeta(search))
		}
	}
	under := func(name string) bool { return entry == "" || name == entry || strings.HasPrefix(name, entry+"/") }

	// The listing keeps only the lines that were asked for, so start_line reaches every name.
	first := max(from, 1)
	last := first + maxArchiveNames - 1
	if to >= first {
		last = min(to, last)
	}
	docsLeft, opened, deadline := maxArchiveDocs, 0, time.Now().Add(archiveSearchTime)
	var list, hits strings.Builder
	var one, oneErr string
	found, total, listed, matched, unpacked, unread, files := false, 0, 0, 0, 0, 0, 0
	cut, err := walkArchive(rel, data, func(name string, size int64, read func(int) ([]byte, bool, error)) bool {
		total++
		name = entryName(name)
		if !under(name) {
			return true
		}
		files++
		if entry != "" && name == entry { // one file
			found = true
			text, _, whole, err := entryText(name, maxZipReadUnpacked, read)
			if re != nil && !whole {
				unread++
			}
			switch {
			case err != nil:
				oneErr = "error: " + cleanName(name) + " could not be read: " + err.Error()
			case re != nil:
				n, all := grepInto(&hits, re, cleanName(name), text, &listed, deadline)
				if matched += n; !all && whole {
					unread++
				}
			default:
				if !whole {
					text += "\n…(cut: the file is longer)"
				}
				one = text
			}
			return false
		}
		if re == nil {
			if files >= first && files <= last {
				fmt.Fprintf(&list, "%s (%s)\n", cleanName(name), humanBytes(size))
			}
			return true
		}
		if listed >= maxArchiveHits {
			return false
		}
		if zipSkippedDir(name) && !zipSkippedDir(entry+"/x") { // .git, node_modules: searched when asked for
			unread++
			return true
		}
		kind := docKind(name)
		isDoc := kind != "" && kind != "text" && kind != "csv" && !archiveKinds[kind]
		if unpacked >= maxZipReadUnpacked || opened >= maxArchiveSearched || isDoc && docsLeft <= 0 || time.Now().After(deadline) {
			unread++
			return true
		}
		if isDoc {
			docsLeft--
		}
		opened++
		text, got, whole, err := entryText(name, maxZipReadUnpacked-unpacked, read)
		unpacked += got
		n, all := grepInto(&hits, re, cleanName(name), text, &listed, deadline)
		matched += n
		if err != nil || !whole || !all {
			unread++
		}
		return true
	})
	if err != nil {
		return "error: " + err.Error()
	}
	note := ""
	if cut {
		note = "\n(The archive is damaged or larger than Outpost walks; it stops here.)"
	}
	switch {
	case !found && files == 0 && entry != "": // also when searching: "no matches" would say the folder is there
		return fmt.Sprintf("error: the archive has no file or folder %s (call read_artifact with only the path to see its %d files)", cleanName(entry), total) + note
	case found && oneErr != "":
		return oneErr
	case found && re == nil:
		return textLines(one, from, to, resCap)
	case re != nil:
		if unread > 0 {
			note += fmt.Sprintf("\n(%d files were not searched, or only in part: binary, too large, in .git or node_modules, or past the limits of one search. Search one folder with entry.)", unread)
		}
		if listed >= maxArchiveHits {
			note += "\n(More lines match; narrow the search or give a folder as entry.)"
		}
		if matched == 0 {
			return "no matches" + note
		}
		return clipText(hits.String(), max(0, resCap-len(note))) + note
	}
	if entry == "" && from == 0 && to == 0 && total <= maxArchiveNames && len(data) <= resCap {
		var text string
		var terr error
		if docKind(rel) == "zip" {
			text, _, terr = zipText(data)
		} else {
			text, _, terr = tarText(data, docKind(rel))
		}
		if terr == nil && len(text) <= resCap {
			return text
		}
	}
	if from > files {
		return fmt.Sprintf("error: the listing has %d files", files)
	}
	head := fmt.Sprintf("%d files. Read one with entry, or find lines with search.%s\n", files, note)
	// Only whole lines, so "start_line" below is the first name not shown.
	var body strings.Builder
	shown := 0
	for _, line := range strings.SplitAfter(list.String(), "\n") {
		if line == "" || len(head)+body.Len()+len(line)+60 > resCap {
			break
		}
		body.WriteString(line)
		shown++
	}
	if next := first + shown; next <= files && (to == 0 || next <= to) {
		fmt.Fprintf(&body, "…(more: start_line %d, or a folder as entry)\n", next)
	}
	return head + body.String()
}

// grepStep is how much text is searched between two looks at the clock. The time a pattern takes grows with its size
// times the text, and nothing can end it halfway, so a large one gets short steps. edges is set for a pattern that asks
// for the start or end of a line or word, which the border of a step would pass for.
func grepStep(re *regexp.Regexp) (step int, edges bool) {
	size := 1
	if p, err := syntax.Parse(re.String(), syntax.Perl); err == nil {
		if prog, err := syntax.Compile(p.Simplify()); err == nil {
			size = max(1, len(prog.Inst))
			edges = slices.ContainsFunc(prog.Inst, func(in syntax.Inst) bool { return in.Op == syntax.InstEmptyWidth })
		}
	}
	return max(4<<10, (64<<20)/size), edges
}

// grepInto writes the lines of text that match as "name:line: text" and returns how many there were. all is false when
// the time was up before the end of the text, or a match in a very long line can have been missed.
func grepInto(b *strings.Builder, re *regexp.Regexp, name, text string, listed *int, deadline time.Time) (n int, all bool) {
	step, edges := grepStep(re)
	since, unsure := 0, false
	over := step / 16 // each step of a long line starts a little before the end of the last, for a match on the border
	late := func(more int) bool {
		if since += more; since < step {
			return false
		}
		since = 0
		return time.Now().After(deadline)
	}
	for i, line := range strings.Split(text, "\n") {
		if *listed >= maxArchiveHits {
			break
		}
		var at []int
		// A long line (minified code, a document without line breaks) is searched in steps (grepStep).
		for from := 0; at == nil; from += step - over {
			if late(min(len(line)-from, step) + 1) {
				return n, false
			}
			end := min(from+step, len(line))
			if at = re.FindStringIndex(line[from:end]); at != nil {
				if edges && (at[0] == 0 && from > 0 || from+at[1] == end && end < len(line)) {
					at = nil // the border of a step, not of a line or word
				} else {
					at[0] += from
				}
			}
			if end == len(line) {
				break
			}
		}
		if at == nil {
			unsure = unsure || len(line) > step // one longer than what two steps share is not seen
			continue
		}
		if len(line) > 240 { // show the part that matched: minified code is one long line
			start := max(0, at[0]-80)
			for start > 0 && !utf8.RuneStart(line[start]) {
				start--
			}
			cut := line[start:]
			if len(cut) > 240 {
				cut = cut[:cutRune(cut, 240)] + "…"
			}
			if start > 0 {
				cut = "…" + cut
			}
			line = cut
		}
		fmt.Fprintf(b, "%s:%d: %s\n", name, i+1, strings.TrimSpace(line))
		n++
		*listed++
	}
	return n, !unsure
}
