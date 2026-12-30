package main

// What .outpostignore hides from an agent (agent.go): its tools neither show nor change those files, and say so, because a
// file that seemed to be missing would be written anew. The files stay in the project, and so in the copy that commands
// run on: what a program prints of them the agent does see.

import (
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// hiddenFile says why an agent must not have the project's file or folder rel, "" when it may.
func hiddenFile(repo, rel string) string { return hiddenBy(loadIgnore(repo), repo, rel) }

func hiddenBy(ig *ignoreSet, repo, rel string) string {
	full, err := safeJoin(repo, rel)
	if err != nil {
		return "" // the tools refuse it themselves
	}
	p := relSlash(repo, full) // what the tools open: "a/../b" and "../repo/b" are b
	st, statErr := os.Stat(full)
	hides := func(full, p string) bool {
		if p == "" {
			return false
		}
		if statErr == nil && st.IsDir() { // a rule such as "secrets/" or "!src/" is about what is in the folder
			if any, all := allHidden(ig, full, p); any {
				return all
			}
		}
		return ig.ignored(p)
	}
	real := behindLinks(repo, full)
	switch hit := hides(full, p) || hides(filepath.Join(repo, filepath.FromSlash(real)), real); {
	case !hit:
		return ""
	case leftOut.MatchString(p) || leftOut.MatchString(real):
		return fmt.Sprintf("error: %s is out of your reach: .git and node_modules are never shown to models or changed by them. They are not missing.", p)
	case statErr != nil:
		return fmt.Sprintf("error: what is at %s is hidden from you by %s, so you can neither read nor write there. Choose another path, or say in your answer that a person has to do it.", p, ignoreFileName)
	}
	return fmt.Sprintf("error: %s is hidden from you by %s, so its content is not shown and you cannot change it. It is not missing: builds and tests still use it. "+
		"Do not try to get at it another way. If you cannot go on without it, say so in your answer.", p, ignoreFileName)
}

// leftOut are the folders that loadIgnore hides in every project, with or without a list.
var leftOut = regexp.MustCompile(`(^|/)(\.git|node_modules)(/|$)`)

// pageHidden is hiddenFile for the address a browser ended at: a page can lead on to any file, by a link or by itself.
// The project's copy lies in a folder that only the node knows, so the longest end that is a file here is the one.
func pageHidden(repo, address string) string {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "file" {
		return ""
	}
	for p := strings.Trim(u.Path, "/"); p != ""; _, p, _ = strings.Cut(p, "/") {
		if full, err := safeJoin(repo, p); err == nil {
			if _, err := os.Lstat(full); err == nil {
				return hiddenFile(repo, p)
			}
		}
	}
	return ""
}

// relSlash is full as a path from repo with slashes, "" for repo itself.
func relSlash(repo, full string) string {
	r, err := filepath.Rel(repo, full)
	if err != nil || r == "." {
		return ""
	}
	return filepath.ToSlash(r)
}

// behindLinks is where full really is in the project: a link that is not hidden may lead to a place that is. Of a
// path that does not exist, the part that does is followed.
func behindLinks(repo, full string) string {
	root, err := filepath.EvalSymlinks(repo)
	if err != nil {
		return ""
	}
	rest := ""
	for cur := full; ; cur = filepath.Dir(cur) {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			return relSlash(root, filepath.Join(real, rest))
		}
		if cur == repo || cur == filepath.Dir(cur) {
			return ""
		}
		rest = filepath.Join(filepath.Base(cur), rest)
	}
}

// allHidden looks through the folder full, whose path in the project is p: does it have files, and are all hidden?
// It stops at the first that is not.
func allHidden(ig *ignoreSet, full, p string) (any, all bool) {
	all = true
	ignored := ig.each()
	_ = filepath.WalkDir(full, func(f string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		any = true
		if !ignored(path.Join(p, relSlash(full, f))) {
			all = false
			return fs.SkipAll
		}
		return nil
	})
	return any, all
}

// agentMayWrite is hiddenFile for a file an agent or a fix wants to write. The list of hidden files itself is out of
// reach too: without it everything it hides would be open.
func agentMayWrite(repo, rel string) string {
	if full, err := safeJoin(repo, rel); err == nil && (strings.EqualFold(filepath.Base(full), ignoreFileName) || strings.EqualFold(path.Base(behindLinks(repo, full)), ignoreFileName)) {
		return "error: " + ignoreFileName + " says which files are hidden from models, so only a person changes it"
	}
	return hiddenFile(repo, rel)
}

// visibleFiles is what an agent sees of the project: its files without the hidden ones, and how many those are.
func visibleFiles(repo string) (files []repoFile, hidden int) {
	ignored := loadIgnore(repo).each()
	for _, f := range listRepo(repo) {
		if ignored(f.Path) {
			if !strings.Contains("/"+f.Path, "/node_modules/") { // left out always, and often thousands
				hidden++
			}
			continue
		}
		files = append(files, f)
	}
	return files, hidden
}

// agentSees are those of the project's files paths that an agent may see.
func agentSees(repo string, paths []string) []string {
	return slices.DeleteFunc(slices.Clone(paths), loadIgnore(repo).each())
}

func hiddenNote(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("(Not listed, because %s hides them from you: %s.)\n", ignoreFileName, countOf(n, "file"))
}

// showsFiles are commands that do nothing but show what is in files. True: their first word is a pattern or a script.
var showsFiles = map[string]bool{"cat": false, "tac": false, "nl": false, "head": false, "tail": false, "less": false, "more": false, "cut": false, "sort": false,
	"strings": false, "od": false, "xxd": false, "hexdump": false, "base64": false, "type": false, "get-content": false, "gc": false,
	"grep": true, "egrep": true, "fgrep": true, "rg": true, "sed": true, "awk": true, "select-string": true, "findstr": true}

var (
	// takesValue are options of those with a pattern whose value is a word of its own.
	takesValue = regexp.MustCompile(`^(-[ABCfmgt]|-[a-zA-Z]*e|--(exclude|exclude-dir|include|regexp|max-count|expression|lines|bytes|glob|type))$`)
	givesPat   = regexp.MustCompile(`^(-[a-zA-Z]*e|--regexp|--expression)(=|$)`) // the pattern comes with an option
	printsNone = regexp.MustCompile(`^((e|f)?grep|rg) (.* )?(-[a-zA-Z]*[qlL]|--quiet)( |$)|^sed (.* )?(-[nrEsz]*i|--in-place)`)
	noQuotes   = strings.NewReplacer(`"`, "", "'", "", "`", "")
	quoted     = regexp.MustCompile("'[^']*'|\"[^\"]*\"")
	inQuotes   = regexp.MustCompile(`[;&|<>()\s]`)
	cmdStart   = regexp.MustCompile(`^(sudo|env|command|time|[A-Za-z_][A-Za-z0-9_]*=.*)$`)
	cmdRedir   = regexp.MustCompile(`[0-9&]?>.*$`) // what follows is written, not shown
)

// showsHidden returns the hidden file or folder that a command would print, "" when it names none. Commands may use
// hidden files (python3 vendor/run.py), and a program can still print one: this stops the agent's obvious next try only.
func showsHidden(repo, command string) string {
	ig := loadIgnore(repo)
	seen, cwd, lost := map[string]bool{}, "", false                                                                    // lost: a cd led where this cannot follow
	command = quoted.ReplaceAllStringFunc(command, func(q string) string { return inQuotes.ReplaceAllString(q, "_") }) // grep "a|b" file
	for _, part := range strings.FieldsFunc(command, func(r rune) bool { return strings.ContainsRune(";&|\n()", r) }) {
		words := strings.Fields(noQuotes.Replace(strings.ReplaceAll(cmdRedir.ReplaceAllString(part, ""), "<", " ")))
		for len(words) > 0 && cmdStart.MatchString(words[0]) {
			words = words[1:]
		}
		if len(words) == 0 {
			continue
		}
		if i := slices.IndexFunc(words, func(w string) bool { return strings.HasPrefix(w, "#") }); i >= 0 {
			words = words[:i] // a comment
		}
		if len(words) == 0 || printsNone.MatchString(strings.Join(words, " ")) {
			continue
		}
		pattern, shows := showsFiles[strings.ToLower(path.Base(words[0]))]
		if !shows {
			switch words[0] {
			case "cd", "pushd":
				switch {
				case len(words) == 2 && strings.HasPrefix(words[1], hiddenRoot):
					cwd, lost = path.Join(".", words[1][len(hiddenRoot):]), false
				case len(words) != 2 || strings.ContainsAny(words[1][:1], "/~$-"):
					lost = true // only paths from the project folder can still be told
				default:
					cwd = path.Join(cwd, words[1])
				}
				continue
			case "ls", "echo", "pwd", "set", "true":
				continue
			}
			return "" // it may have made the files that are shown after it, as a build does
		}
		searches := pattern
		pattern = searches && !slices.ContainsFunc(words, givesPat.MatchString)
		for i := 1; i < len(words); i++ {
			w := words[i]
			if strings.HasPrefix(w, "-") {
				if searches && takesValue.MatchString(w) {
					i++
				}
				continue
			}
			if pattern {
				pattern = false
				continue
			}
			if rest, ok := strings.CutPrefix(w, hiddenRoot); ok {
				w = path.Join(".", rest)
			} else if lost || strings.HasPrefix(w, "/") {
				continue
			} else {
				w = path.Join(cwd, w)
			}
			if seen[w] {
				continue
			}
			seen[w] = true
			if _, err := os.Lstat(filepath.Join(repo, filepath.FromSlash(w))); err == nil {
				if hiddenBy(ig, repo, w) != "" {
					return w
				}
				continue
			}
			found, _ := filepath.Glob(filepath.Join(repo, filepath.FromSlash(w)))
			if len(found) > 0 && !slices.ContainsFunc(found, func(f string) bool { return hiddenBy(ig, repo, relSlash(repo, f)) == "" }) {
				return relSlash(repo, found[0])
			}
		}
	}
	return ""
}
