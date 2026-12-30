package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, c := range files {
		if err := writeRepoFile(dir, rel, c); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestIgnoreSet(t *testing.T) {
	s := &ignoreSet{}
	for _, l := range []string{"# c", "vendor/", "*.log", "/dist", "docs/*.md", "!keep.log", "**/gen/"} {
		s.add(l)
	}
	for rel, want := range map[string]bool{
		"vendor/x/y.go": true, "a/vendor/y.go": true, "a.log": true, "keep.log": false,
		"dist/app": true, "sub/dist/app": false, "docs/a.md": true, "docs/x/a.md": false,
		"a/gen/z.go": true, "main.go": false, "vendorx.go": false,
	} {
		if got := s.ignored(rel); got != want {
			t.Errorf("ignored(%q) = %v, want %v", rel, got, want)
		}
	}
}

func TestDeclarations(t *testing.T) {
	g := declarations("a.go", []byte("package a\n\n// Doc\nfunc (s *S) Run(x int) (string, error) {\n\treturn \"\", nil\n}\ntype S struct{ A int }\ntype I interface{ M() }\nvar Exported = 1\nvar hidden = 2\n"))
	joined := strings.Join(g, "|")
	for _, want := range []string{"func (s *S) Run(x int) (string, error)", "type S struct", "type I interface", "var Exported"} {
		if !strings.Contains(joined, want) {
			t.Errorf("go decls %q missing %q", joined, want)
		}
	}
	if strings.Contains(joined, "hidden") || strings.Contains(joined, "return") {
		t.Errorf("go decls leak bodies or unexported vars: %q", joined)
	}
	js := strings.Join(declarations("a.js", []byte("export async function load(a, b) {\n}\nclass Foo extends Bar {\n}\nconst f = (x) => x\n  const inner = () => 1\n")), "|")
	if !strings.Contains(js, "function load(a, b)") || !strings.Contains(js, "class Foo extends Bar") || !strings.Contains(js, "const f = (x) =>") || strings.Contains(js, "inner") {
		t.Errorf("js decls: %q", js)
	}
	py := strings.Join(declarations("a.py", []byte("def f(a):\n    pass\nclass K(Base):\n    def m(self): pass\n")), "|")
	if !strings.Contains(py, "def f(a)") || !strings.Contains(py, "class K(Base)") || strings.Contains(py, "def m") {
		t.Errorf("py decls: %q", py)
	}
	css := strings.Join(declarations("a.css", []byte(".a, .b {\n  color: red;\n}\n@media (x) {\n}\n")), "|")
	if css != ".a, .b" {
		t.Errorf("css decls: %q", css)
	}
	if got := declarations("broken.go", []byte("package a\nfunc (")); len(got) != 0 {
		t.Errorf("broken go: %v", got)
	}
}

func TestIndexIgnoreAndRender(t *testing.T) {
	dir := writeTree(t, map[string]string{
		".outpostignore": "vendor/\n",
		"main.go":        "// Entry point.\npackage main\nfunc main() {}\n",
		"vendor/dep.go":  "package dep\nfunc Dep() {}\n",
		"bin.dat":        "a\x00b",
	})
	idx := buildIndex(dir)
	var paths []string
	for _, e := range idx {
		paths = append(paths, e.Path)
	}
	if got := strings.Join(paths, ","); got != ".outpostignore,main.go" {
		t.Fatalf("index paths = %s", got)
	}
	out := renderIndex(idx, 10000)
	if !strings.Contains(out, "main.go") || !strings.Contains(out, "Entry point.") || !strings.Contains(out, "func main()") || strings.Contains(out, "vendor") {
		t.Errorf("render:\n%s", out)
	}
	// vendor files still exist for builds
	if _, err := os.Stat(filepath.Join(dir, "vendor", "dep.go")); err != nil {
		t.Fatal(err)
	}
	if small := renderIndex(idx, 40); !strings.Contains(small, "more files not listed") {
		t.Errorf("small render: %q", small)
	}
}

func TestPlannerPromptUsesIndexForLargeRepo(t *testing.T) {
	big := strings.Repeat("x := 1\n", 3000)
	dir := writeTree(t, map[string]string{
		"a.go": "package a\nfunc A() {}\n" + big,
		"b.go": "package b\nfunc B() {}\n",
	})
	task := &Task{Round: 2, dir: filepath.Dir(dir)}
	// repoDir is <dir>/repo, so build the tree there instead
	repo := task.repoDir()
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a.go", "b.go"} {
		data, _ := os.ReadFile(filepath.Join(dir, n))
		_ = os.WriteFile(filepath.Join(repo, n), data, 0o644)
	}
	c := &Controller{}
	small := c.plannerPrompt(task, 100000)
	if strings.Contains(small, "Project index") || !strings.Contains(small, "<<<FILE a.go>>>") {
		t.Errorf("small budget should paste files whole:\n%.300s", small)
	}
	large := c.plannerPrompt(task, 20000)
	more, _ := moreFiles(repo, large, "", []string{"b.go", "../x", "missing.go"}, 5000, 5000, 1)
	large += more
	if !strings.Contains(large, "Project index") || !strings.Contains(large, "func A()") {
		t.Errorf("index missing:\n%.400s", large)
	}
	if strings.Contains(large, "x := 1") || !strings.Contains(large, "<<<FILE b.go>>>") {
		t.Errorf("only asked-for files should be pasted")
	}
	if !strings.Contains(large, "Not in the project: ../x, missing.go.") {
		t.Error("nothing is said about paths that do not exist")
	}
}

func TestDeclsTextFallback(t *testing.T) {
	dir := writeTree(t, map[string]string{"notes.txt": "hello", "a.go": "package a\nfunc A() {}\n"})
	if got := declsText(dir, "notes.txt"); got != "hello" {
		t.Errorf("fallback = %q", got)
	}
	if got := declsText(dir, "a.go"); !strings.Contains(got, "func A()") || strings.Contains(got, "package") {
		t.Errorf("go = %q", got)
	}
}

// The same lines in .gitignore and in .outpostignore. git says what is right; "over" are the files hidden here and not by git,
// which stay hidden because people count on it.
func TestIgnoreFileHidesWhatGitDoes(t *testing.T) {
	files := []string{"b.txt", "ax", "bx", "a/b.txt", "a/x/b.txt", "a/x/y/b.txt", "c/a/b.txt", "secrets/x.env", "secrets/deep/x.env",
		"deploy/secrets/prod.env", "deploy/eu/secrets/prod.env", "docs/a.md", "src/docs/a.md", "src/docs/in/a.md"}
	dir := t.TempDir()
	for _, f := range files {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o755)
		_ = os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o644)
	}
	git, noGit := exec.LookPath("git")
	if noGit == nil {
		if out, err := exec.Command(git, "-C", dir, "init", "-q").CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	for _, x := range []struct{ lines, want, over string }{
		{lines: "**/secrets/*.env", want: "secrets/x.env deploy/secrets/prod.env deploy/eu/secrets/prod.env"},
		{lines: "/**/secrets/*.env", want: "secrets/x.env deploy/secrets/prod.env deploy/eu/secrets/prod.env"},
		{lines: "**/secrets/deep/", want: "secrets/deep/x.env"},
		{lines: "**/docs/in/**", want: "src/docs/in/a.md"},
		{lines: "a/**/b.txt", want: "a/b.txt a/x/b.txt a/x/y/b.txt"},
		{lines: "**/a/**/b.txt", want: "a/b.txt a/x/b.txt a/x/y/b.txt c/a/b.txt"},
		{lines: "a/**/", want: "a/x/b.txt a/x/y/b.txt"},
		{lines: "a/**/**", want: "a/b.txt a/x/b.txt a/x/y/b.txt"},
		{lines: "deploy/**/prod.env", want: "deploy/secrets/prod.env deploy/eu/secrets/prod.env"},
		{lines: "**/secrets/*.env\n!deploy/secrets/prod.env", want: "secrets/x.env deploy/eu/secrets/prod.env"},
		{lines: "*.txt\n!**/x/b.txt/**", want: "b.txt a/b.txt a/x/b.txt a/x/y/b.txt c/a/b.txt"},
		{lines: "*\n![!a]", want: strings.Join(files, " ")},
		{lines: "a/**\n!a/", want: "a/b.txt a/x/b.txt a/x/y/b.txt"},
		{lines: "/**", want: strings.Join(files, " ")},
		{lines: "[!b]x", want: "ax", over: "bx"},
		{lines: "\ufeffsecrets/", want: "secrets/x.env secrets/deep/x.env deploy/secrets/prod.env deploy/eu/secrets/prod.env"},
		{lines: "docs/**", want: "docs/a.md", over: "src/docs/a.md src/docs/in/a.md"},
	} {
		hidden := func(in func(string) bool) string {
			var out []string
			for _, f := range files {
				if in(f) {
					out = append(out, f)
				}
			}
			return strings.Join(out, " ")
		}
		if err := os.WriteFile(filepath.Join(dir, ignoreFileName), []byte(x.lines+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got, want := hidden(loadIgnore(dir).ignored), strings.TrimSpace(x.want+" "+x.over); got != want {
			t.Errorf("%q hides %s\nwant %s", x.lines, got, want)
		} else if again := hidden(loadIgnore(dir).each()); again != want { // what is remembered of the folders
			t.Errorf("%q hides %s when it goes through the list\nwant %s", x.lines, again, want)
		}
		if noGit != nil {
			continue
		}
		_ = os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(x.lines+"\n"), 0o644)
		cmd := exec.Command(git, "-C", dir, "check-ignore", "--no-index", "--stdin")
		cmd.Stdin = strings.NewReader(strings.Join(files, "\n"))
		out, _ := cmd.Output() // exit code 1: none
		byGit := strings.Fields(string(out))
		if got := hidden(func(f string) bool { return slices.Contains(byGit, f) }); got != x.want {
			t.Errorf("%q: git hides %s\nnot %s", x.lines, got, x.want)
		}
	}
}

// Many "**" in one line of a project's file must not take for ever.
func TestIgnorePatternWithManyStars(t *testing.T) {
	s := &ignoreSet{}
	s.add(strings.Repeat("**/a/", 200) + "b")
	if s.ignored(strings.Repeat("a/", 199) + "b") {
		t.Error("matched with a folder too few")
	}
	if !s.ignored(strings.Repeat("a/", 200) + "b") {
		t.Error("not matched")
	}
}
