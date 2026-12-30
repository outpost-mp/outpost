package main

// Code index for large projects (roadmap row 17). Everything here takes a repo
// directory, so the index is keyed per task repo and can move to projects later.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const (
	ignoreFileName  = ".outpostignore"
	maxDeclsPerFile = 60
	maxDeclLen      = 160
)

// ---- .outpostignore ----

type ignoreRule struct {
	pat      string
	parts    []string // of a pattern with "**": the whole pattern, cut at its slashes
	neg      bool
	dirOnly  bool
	anchored bool
}

type ignoreSet struct{ rules []ignoreRule }

// loadIgnore reads <repo>/.outpostignore on top of the built-in defaults. The
// syntax is a subset of .gitignore: comments, "!" negation, trailing "/" for
// directories, a "/" inside or at the start anchors the pattern, "*" "?" "[]"
// globs, "**/" in front or between for any number of folders, and a trailing "/**".
// A trailing "/**" hides the folder itself: "docs/**" is "docs", in any folder, where git would hide only what is in
// the top one. It stays so, because people's files count on what it hides.
func loadIgnore(repo string) *ignoreSet {
	s := &ignoreSet{}
	s.add(".git/")
	s.add("node_modules/")
	if data, err := os.ReadFile(filepath.Join(repo, ignoreFileName)); err == nil {
		// Some Windows editors put a byte order mark in front, which would spoil the first line.
		for _, line := range strings.Split(strings.TrimPrefix(string(data), "\ufeff"), "\n") {
			s.add(line)
		}
	}
	return s
}

func (s *ignoreSet) add(line string) {
	line = strings.TrimSpace(strings.TrimRight(line, "\r"))
	if line == "" || strings.HasPrefix(line, "#") {
		return
	}
	var r ignoreRule
	if strings.HasPrefix(line, "!") {
		r.neg = true
		line = line[1:]
	}
	if line == "/**" {
		line = "**" // everything
	}
	line, inside := strings.CutSuffix(line, "/**")
	if strings.HasSuffix(line, "/") {
		r.dirOnly = true
		line = strings.TrimSuffix(line, "/")
	}
	whole := strings.TrimPrefix(line, "/")
	line = strings.TrimPrefix(line, "**/")
	if strings.HasPrefix(line, "/") {
		r.anchored = true
		line = line[1:]
	} else if strings.Contains(line, "/") {
		r.anchored = true
	}
	if line == "" {
		return
	}
	r.pat = line
	if r.neg {
		whole = strings.ReplaceAll(whole, "[!", "[^") // see globMatch
	}
	stars := r.anchored && strings.Contains(whole, "**")
	switch {
	case inside && (stars || !r.neg): // what is in the folder; "a/**" goes on hiding it after "!a/", as in git
		r.parts = strings.Split(whole+"/**", "/")
	case stars:
		r.parts = strings.Split(whole, "/")
		if r.neg {
			r.pat = whole // nothing beyond parts
		}
	}
	s.rules = append(s.rules, r)
}

// ignored reports whether the slash-separated file path rel is hidden from
// prompts. A file inside an ignored directory is ignored.
func (s *ignoreSet) ignored(rel string) bool { return s.each()(rel) }

// each is ignored for going through many files, for one goroutine: every folder is looked at once, not again for each
// file in it, which took a tenth of a second for 20,000 files and a dozen rules.
func (s *ignoreSet) each() func(rel string) bool {
	folders := map[string]bool{}
	var look func(rel string, isDir bool) bool
	look = func(rel string, isDir bool) bool {
		if i := strings.LastIndexByte(rel, '/'); i >= 0 {
			hidden, known := folders[rel[:i]]
			if !known {
				hidden = look(rel[:i], true)
				folders[rel[:i]] = hidden
			}
			if hidden {
				return true
			}
		}
		return s.hit(rel, isDir)
	}
	return func(rel string) bool { return look(rel, false) }
}

// hit says whether the last rule that matches rel itself, whatever is said about the folders above it, hides it.
func (s *ignoreSet) hit(rel string, isDir bool) bool {
	name := rel[strings.LastIndexByte(rel, '/')+1:]
	var comps []string
	hit := false
	for _, r := range s.rules {
		if hit != r.neg || r.dirOnly && !isDir {
			continue // it would change nothing
		}
		target := name
		if r.anchored {
			target = rel
		}
		var ok bool
		if r.neg {
			ok, _ = path.Match(r.pat, target)
		} else {
			ok = globMatch(r.pat, target)
		}
		if !ok && len(r.parts) > 0 {
			if comps == nil {
				comps = strings.Split(rel, "/")
			}
			ok = matchParts(r.parts, comps)
		}
		if ok {
			hit = !r.neg
		}
	}
	return hit
}

// globMatch is path.Match that also knows git's way to write "none of these": "[!a]" for "[^a]". It goes on
// matching what path.Match takes that for ("!" or "a"), which is right for hiding, but would show too much for a "!" line.
func globMatch(pat, name string) bool {
	ok, _ := path.Match(pat, name)
	if !ok && strings.Contains(pat, "[!") {
		ok, _ = path.Match(strings.ReplaceAll(pat, "[!", "[^"), name)
	}
	return ok
}

// matchParts matches a path with a pattern, both cut at their slashes. "**" stands for any number of folders, none too,
// but at the end for at least one name: "a/**" is what is in a, not a itself.
func matchParts(pat, comps []string) bool {
	if len(pat) == 0 {
		return false
	}
	at := make([]bool, len(comps)+1) // at[j]: the pattern so far matches the first j names
	at[0] = true
	for i, p := range pat {
		next := make([]bool, len(comps)+1)
		if p == "**" {
			next[0] = at[0] && i < len(pat)-1
			for j := range comps {
				next[j+1] = next[j] || at[j] || at[j+1] && i < len(pat)-1
			}
		} else {
			for j, name := range comps {
				if at[j] {
					next[j+1] = globMatch(p, name)
				}
			}
		}
		at = next
	}
	return at[len(comps)]
}

// ---- index ----

type indexEntry struct {
	Path    string
	Bytes   int64
	Summary string
	Decls   []string
	words   map[string]bool // the wanted words that are in the file, only for ranking (noteWords)
}

// textFile reports whether data looks like source text.
func textFile(data []byte) bool {
	n := min(len(data), 512)
	return !strings.Contains(string(data[:n]), "\x00")
}

// promptFiles lists the repo files that may appear in prompts: not ignored and
// not too large. Builds and tests still see every file.
func promptFiles(repo string) []repoFile {
	ignored := loadIgnore(repo).each()
	var out []repoFile
	for _, f := range listRepo(repo) {
		if f.Bytes <= maxRepoFileSize && !ignored(f.Path) {
			out = append(out, f)
		}
	}
	return out
}

// repoNeedsIndex reports whether the prompt-visible files are too big to paste
// whole into half the budget.
func repoNeedsIndex(repo string, budget int) bool {
	var total int64
	for _, f := range promptFiles(repo) {
		total += f.Bytes
	}
	return total > int64(budget/2)
}

// buildIndex indexes every prompt-visible text file in repo.
func buildIndex(repo string) []indexEntry {
	var out []indexEntry
	for _, f := range promptFiles(repo) {
		data, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(f.Path)))
		if err != nil || !textFile(data) {
			continue
		}
		out = append(out, indexEntry{Path: f.Path, Bytes: f.Bytes, Summary: leadSummary(string(data)), Decls: declarations(f.Path, data)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// renderIndex formats the index to fit budget bytes: with declarations when
// they fit, else paths only, else cut off with a count of what was left out.
func renderIndex(idx []indexEntry, budget int) string {
	for _, withDecls := range []bool{true, false} {
		var b strings.Builder
		for i, e := range idx {
			start := b.Len()
			fmt.Fprintf(&b, "%s (%d bytes)", e.Path, e.Bytes)
			if e.Summary != "" {
				b.WriteString(": " + e.Summary)
			}
			b.WriteString("\n")
			if withDecls {
				for _, d := range e.Decls {
					b.WriteString("    " + d + "\n")
				}
			}
			if b.Len() > budget {
				if !withDecls {
					s := b.String()[:start]
					return s + fmt.Sprintf("…%d more files not listed\n", len(idx)-i)
				}
				break
			}
			if i == len(idx)-1 {
				return b.String()
			}
		}
	}
	return ""
}

// declsText is the declarations of one file for a worker prompt; files with no
// parser get a short head instead.
func declsText(repo, rel string) string {
	data, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(rel)))
	if err != nil || !textFile(data) {
		return ""
	}
	d := declarations(rel, data)
	if len(d) == 0 {
		s := string(data)
		if len(s) > 1500 {
			s = s[:cutRune(s, 1500)] + "\n…(truncated)\n"
		}
		return s
	}
	return strings.Join(d, "\n") + "\n"
}

// leadSummary is the first comment line of a file, a cheap one-line summary.
func leadSummary(src string) string {
	for i, line := range strings.Split(src, "\n") {
		if i > 12 {
			break
		}
		t := strings.TrimSpace(line)
		for _, p := range []string{"//", "/*", "*", "#", `"""`, "--"} {
			if strings.HasPrefix(t, p) {
				t = strings.TrimSpace(strings.TrimPrefix(t, p))
				if t == "" || strings.HasPrefix(t, "go:") || strings.HasPrefix(t, "+build") || strings.HasPrefix(t, "!") {
					t = ""
				}
				if t != "" {
					return firstLine(t, 120)
				}
				break
			}
		}
	}
	return ""
}

var (
	jsDecl = []*regexp.Regexp{
		regexp.MustCompile(`^(?:export\s+)?(?:default\s+)?(?:async\s+)?function\s*\*?\s*\w+\s*\([^)]*\)?`),
		regexp.MustCompile(`^(?:export\s+)?(?:default\s+)?class\s+\w+[^{]*`),
		regexp.MustCompile(`^(?:export\s+)?(?:const|let|var)\s+\w+\s*=\s*(?:async\s*)?(?:function\b[^{]*|\([^)]*\)\s*=>|\w+\s*=>)`),
	}
	pyDecl  = regexp.MustCompile(`^(?:async\s+def|def|class)\s+\w+[^:]*`)
	cssDecl = regexp.MustCompile(`^([^\s@}/][^{]*)\{`)
)

func clipDecl(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > maxDeclLen {
		s = clipBytes(s, maxDeclLen) + "…"
	}
	return s
}

// declarations lists the top-level functions, types and classes of a file.
// Go uses the real parser; JS, Python and CSS use line patterns.
func declarations(rel string, data []byte) []string {
	var out []string
	switch strings.ToLower(path.Ext(rel)) {
	case ".go":
		out = goDecls(rel, data)
	case ".js", ".mjs", ".jsx", ".ts", ".tsx":
		for _, line := range strings.Split(string(data), "\n") {
			for _, re := range jsDecl {
				if m := re.FindString(line); m != "" {
					out = append(out, clipDecl(m))
					break
				}
			}
		}
	case ".py":
		for _, line := range strings.Split(string(data), "\n") {
			if m := pyDecl.FindString(line); m != "" {
				out = append(out, clipDecl(m))
			}
		}
	case ".css":
		for _, line := range strings.Split(string(data), "\n") {
			if m := cssDecl.FindStringSubmatch(line); m != nil {
				out = append(out, clipDecl(m[1]))
			}
		}
	}
	if len(out) > maxDeclsPerFile {
		n := len(out) - maxDeclsPerFile
		out = append(out[:maxDeclsPerFile], fmt.Sprintf("…%d more", n))
	}
	return out
}

func goDecls(rel string, src []byte) []string {
	fset := token.NewFileSet()
	f, _ := parser.ParseFile(fset, rel, src, parser.SkipObjectResolution)
	if f == nil {
		return nil
	}
	text := func(a, b token.Pos) string {
		i, j := fset.Position(a).Offset, fset.Position(b).Offset
		if i < 0 || j > len(src) || i > j {
			return "" // damaged source: positions can run past the end
		}
		return string(src[i:j])
	}
	var out []string
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			end := d.Type.End()
			if t := clipDecl(text(d.Pos(), end)); t != "" {
				out = append(out, t)
			}
		case *ast.GenDecl:
			for _, sp := range d.Specs {
				switch sp := sp.(type) {
				case *ast.TypeSpec:
					kind := ""
					switch sp.Type.(type) {
					case *ast.StructType:
						kind = " struct"
					case *ast.InterfaceType:
						kind = " interface"
					default:
						kind = " " + clipDecl(text(sp.Type.Pos(), sp.Type.End()))
					}
					out = append(out, clipDecl("type "+sp.Name.Name+kind))
				case *ast.ValueSpec:
					for _, n := range sp.Names {
						if n.IsExported() {
							out = append(out, d.Tok.String()+" "+n.Name)
						}
					}
				}
			}
		}
	}
	return out
}

// wantedFiles returns the named prompt-visible files in the file format, up to
// budget bytes. Of one that does not fit it shows the places that have to do with hint. Unknown, ignored or unsafe paths are skipped.
func wantedFiles(repo string, want []string, budget int, hint string) string {
	ig := loadIgnore(repo)
	var b strings.Builder
	for i, rel := range want {
		if i >= maxWantedFiles {
			break
		}
		rel = strings.TrimPrefix(path.Clean(filepath.ToSlash(rel)), "./")
		p, err := safeJoin(repo, rel)
		if err != nil || ig.ignored(rel) {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil || !textFile(data) || len(data) > maxRepoFileSize {
			continue
		}
		s := string(data)
		if b.Len()+len(s) > budget {
			room := budget - b.Len()
			if i < min(len(want), maxWantedFiles)-1 {
				room /= 2 // the others want some too
			}
			if room >= minParts {
				b.WriteString(fileParts(rel, s, hint, room))
				continue
			}
			fmt.Fprintf(&b, "<<<FILE %s>>>\n(omitted: too large for this prompt)\n<<<END>>>\n", rel)
			continue
		}
		fmt.Fprintf(&b, "<<<FILE %s>>>\n%s<<<END>>>\n", rel, s)
	}
	return b.String()
}
