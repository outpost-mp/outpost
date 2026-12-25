package main

// What .outpostignore hides from an agent (agent.go): its tools neither show nor change those files, and say so, because a
// file that seemed to be missing would be written anew. The files stay in the project, and so in the copy that commands
// run on: what a program prints of them the agent does see.

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// hiddenFile says why an agent must not have the project's file or folder rel, "" when it may.
func hiddenFile(repo, rel string) string {
	p := readRel(rel)
	if p == "" {
		return ""
	}
	full, err := safeJoin(repo, p)
	if err != nil {
		return "" // the tools refuse it themselves
	}
	st, statErr := os.Stat(full)
	ig := loadIgnore(repo)
	hides := func(p string) bool {
		if statErr == nil && st.IsDir() { // a rule such as "secrets/" or "!src/" is about what is in the folder
			if files := listRepo(full); len(files) > 0 {
				return !slices.ContainsFunc(files, func(f repoFile) bool { return !ig.ignored(p + "/" + f.Path) })
			}
		}
		return ig.ignored(p)
	}
	hit := hides(p)
	if !hit && statErr == nil {
		// A link that is not hidden may lead to a file that is.
		real, err1 := filepath.EvalSymlinks(full)
		root, err2 := filepath.EvalSymlinks(repo)
		if err1 == nil && err2 == nil {
			if r, err := filepath.Rel(root, real); err == nil && r != "." && filepath.ToSlash(r) != p {
				hit = hides(filepath.ToSlash(r))
			}
		}
	}
	switch {
	case !hit:
		return ""
	case statErr != nil:
		return fmt.Sprintf("error: what is at %s is hidden from you by %s, so you can neither read nor write there. Choose another path, or say in your answer that a person has to do it.", p, ignoreFileName)
	}
	return fmt.Sprintf("error: %s is hidden from you by %s, so its content is not shown and you cannot change it. It is not missing: builds and tests still use it. "+
		"Do not try to get at it another way. If you cannot go on without it, say so in your answer.", p, ignoreFileName)
}

// agentMayWrite is hiddenFile for a file an agent or a fix wants to write. The list of hidden files itself is out of
// reach too: without it everything it hides would be open.
func agentMayWrite(repo, rel string) string {
	if strings.EqualFold(path.Base(readRel(rel)), ignoreFileName) {
		return "error: " + ignoreFileName + " says which files are hidden from models, so only a person changes it"
	}
	return hiddenFile(repo, rel)
}

// visibleFiles is what an agent sees of the project: its files without the hidden ones, and how many those are.
func visibleFiles(repo string) (files []repoFile, hidden int) {
	ig := loadIgnore(repo)
	for _, f := range listRepo(repo) {
		if ig.ignored(f.Path) {
			if !strings.Contains("/"+f.Path, "/node_modules/") { // left out always, and often thousands
				hidden++
			}
			continue
		}
		files = append(files, f)
	}
	return files, hidden
}

func hiddenNote(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("(Not listed, because %s hides them from you: %s.)\n", ignoreFileName, countOf(n, "file"))
}

// showsFiles are commands that do nothing but show what is in a file.
var showsFiles = []string{"cat", "tac", "nl", "head", "tail", "less", "more", "grep", "egrep", "fgrep", "rg", "sed", "awk", "cut", "sort", "strings", "od", "xxd",
	"hexdump", "base64", "diff", "type", "get-content", "gc", "select-string", "findstr"}

var noQuotes = strings.NewReplacer(`"`, "", "'", "", "`", "")

// showsHidden returns the hidden file or folder that a command would print, "" when it names none. Commands may use
// hidden files (python3 vendor/run.py), and a program can still print one: this stops the agent's obvious next try only.
func showsHidden(repo, command string) string {
	for _, part := range strings.FieldsFunc(command, func(r rune) bool { return strings.ContainsRune(";&|\n()", r) }) {
		words := strings.Fields(part)
		for i, w := range words {
			words[i] = strings.TrimLeft(noQuotes.Replace(w), "<")
		}
		at := slices.IndexFunc(words, func(w string) bool { return slices.Contains(showsFiles, strings.ToLower(path.Base(w))) })
		if at < 0 {
			continue
		}
		for _, w := range words[at+1:] {
			if w == "" || strings.HasPrefix(w, "-") || hiddenFile(repo, w) == "" {
				continue
			}
			// Only what the project has: "npm ci && cat node_modules/x/package.json" is about files the command made.
			if found, _ := filepath.Glob(filepath.Join(repo, filepath.FromSlash(readRel(w)))); len(found) > 0 {
				return w
			}
			if _, err := os.Lstat(filepath.Join(repo, filepath.FromSlash(readRel(w)))); err == nil { // a name with "[" in it
				return w
			}
		}
	}
	return ""
}
