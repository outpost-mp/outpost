package main

import (
	"slices"
	"strings"
	"testing"
)

func TestNoTestsToRun(t *testing.T) {
	src := []repoFile{{Path: "main.py"}, {Path: "util/helpers.py"}}
	withTests := append(append([]repoFile{}, src...), repoFile{Path: "tests/test_main.py"})
	for _, tc := range []struct {
		files []repoFile
		cmd   string
		want  bool
	}{
		{src, "python3 -m unittest discover -s tests", true},
		{src, "pip install pytest && pytest", true},
		{withTests, "python3 -m unittest discover -s tests", false},
		{src, "make test", false}, // may hold its own checks
		{src, "python3 main.py --selftest", false},
		{[]repoFile{{Path: "a.go"}}, "go test ./...", true},
		{[]repoFile{{Path: "a.go"}, {Path: "a_test.go"}}, "go test ./...", false},
		{[]repoFile{{Path: "src/app.test.ts"}}, "npm test", false},
		{[]repoFile{{Path: "src/app.ts"}}, "npm test", true},
		{[]repoFile{{Path: "src/lib.rs"}}, "cargo test", false}, // unit tests are in the source
	} {
		if got := noTestsToRun(tc.files, tc.cmd); got != tc.want {
			t.Errorf("noTestsToRun(%v, %q) = %v, want %v", tc.files, tc.cmd, got, tc.want)
		}
	}
}

func TestNoTestsOutput(t *testing.T) {
	for out, want := range map[string]bool{
		"NO TESTS RAN":                             true,
		"Ran 0 tests in 0.000s":                    true,
		"collected 0 items":                        true,
		"ok  \tx\t[no test files]":                 true,
		"Ran 3 tests in 0.1s\nFAILED (failures=1)": false,
	} {
		if got := noTestsOutput(out); got != want {
			t.Errorf("noTestsOutput(%q) = %v", out, got)
		}
	}
}

func TestOutsideWorkspace(t *testing.T) {
	bad := []string{
		`find / -name "*.py"`, `find / -type d -name tests`, `ls -la /`, `cd /tmp && ls -la`,
		`cat ../secret`, `ls ..`, `cd ~ && ls`, `cat /etc/passwd`, `ls C:\Users`, `HOME=/root make`,
	}
	for _, c := range bad {
		if outsideWorkspace(c) == "" {
			t.Errorf("%q should be refused", c)
		}
	}
	ok := []string{
		`python3 -m unittest discover -s tests`, `go test ./... 2>/dev/null`, `/usr/bin/env python3 main.py`,
		`curl http://127.0.0.1:8080/api/v1`, `grep -rn "/api/users" src`, `ls -la`, `pytest tests/ -x && echo done`,
		`python3 -c "print(1/2)"`,
	}
	for _, c := range ok {
		if w := outsideWorkspace(c); w != "" {
			t.Errorf("%q wrongly refused because of %q", c, w)
		}
	}
}

// A plan the controller made itself after the planner failed has no test command; its work is still tested.
func TestFallbackPlanGetsTheUsualTestCommand(t *testing.T) {
	unit, pyt := "import unittest\n", "def test_a():\n    assert True\n"
	for _, tc := range []struct {
		files map[string]string
		want  string
	}{
		{map[string]string{"go.mod": "module x\n", "main.go": "package main\n"}, "go vet ./..."},
		{map[string]string{"go.mod": "module x\n", "a_test.go": "package main\n"}, "go vet ./... && go test ./..."},
		{map[string]string{"app.py": "", "tests/test_app.py": unit}, "python3 -m unittest discover -s tests"},
		{map[string]string{"app.py": "", "test_app.py": unit}, "python3 -m unittest discover"},
		{map[string]string{"app.py": "", "test_app.py": pyt}, ""},
		{map[string]string{"Cargo.toml": "", "src/main.rs": ""}, "cargo test"},
		{map[string]string{"notes.md": "hi"}, ""},
	} {
		c := &Controller{dataDir: t.TempDir()}
		tk := agentTask(t, tc.files)
		if got, _ := c.effectiveTestCommand(tk, &Plan{Fallback: true}); got != tc.want {
			t.Errorf("%v: %q, want %q", tc.files, got, tc.want)
		}
		if got, _ := c.effectiveTestCommand(tk, &Plan{}); got != "" {
			t.Errorf("a planner's plan without tests got %q", got)
		}
	}
}

// Inline code divides and splits texts at "/": that is no path. What names a path, or can start a program that gets one,
// is refused as before.
func TestOutsideWorkspaceInlineCode(t *testing.T) {
	for _, c := range []string{
		`node -e 'console.log(6 / 2)'`,
		`node -e "const {sum} = require('./stats'); console.log(sum([1, 2]) / 2 / 1)"`,
		"cd app && node --input-type=module -e '\nimport {a} from \"./a.mjs\";\nconsole.log(a / 2)\n' && npm test",
		`node -pe "'a/b'.split('/').length"`, `node -e 'console.log("a/b".split("/"))'`, `node -e 'html("<br />")'`,
		"node -e 'console.log(`${a / b}`)'", `node -e "x = ` + "${a / b}" + `"`,
		`python3 -c "print(1 / 2)"`, `/usr/bin/python3.12 -uc 'print(7 / 2)'`, `X=1 timeout 5 node -e 'f(1 / 2)' # it's fine`,
		`node -e 'f(1 / 2)' 2>&1 | head -20 || echo no`,
	} {
		if w := outsideWorkspace(c); w != "" {
			t.Errorf("%q wrongly refused because of %q", c, w)
		}
	}
	for c, want := range map[string]string{
		`node -e 'fs.readdirSync("/")'`: "/", `node -e "fs.readdirSync('/')"`: "/", `python3 -c "import os; print(os.listdir('/'))"`: "/",
		`node -e 'fs.readFileSync("/etc/passwd"); 1 / 2'`:               "/etc/passwd",
		`node -e 'open("../x"); 1 / 2'`:                                 "../x",
		`node -e 'require("child_process").execSync("find / -name x")'`: "/",
		`python3 -c 'import os; os.system("ls / ")'`:                    "/",
		`python3 -c 'import subprocess as s; s.run("ls / ", 1)'`:        "/",
		`node -e "$(ls / )"`:                                            "/",
		"node -e \"`ls / `\"":                                           "/",
		`node -e 'f(1 / 2)' && ls /`:                                    "/",
		`node -e 'f(1 / 2)'; ls / ; node -e 'f(1 / 2)'`:                 "/",
		`node x.js -e ' / '`:                                            "/", // the script's own option
		`node -e / `:                                                    "/",
		`sh -c 'ls / '`:                                                 "/", `bash -c "node -e 'f(1)'; ls / "`: "/",
		`find / -exec node -e 'f(1 / 2)' ";"`:     "/",
		"cat <<E\nnode -e '\nE\nls / ; echo '":    "/",
		"echo # don't\nls / ; node -e 'f(1)' # '": "/",
		// each of these slipped through the first version
		": \\\n#'\n: ' node -e '; ls / #'":         "/",
		": \r#'\nnode -e '; ls / #'":               "/",
		`node -e ''"$(ls / )"`:                     "/",
		`eval : node -e '; ls / ;'`:                "/",
		`echo node -e ' / ' | xargs ls`:            "/",
		`node -e ''$'\'' ; ls / #'`:                "/",
		`echo \' node -e '; ls / #'`:               "/",
		`node -e 'fs.readdirSync(path.join("/"))'`: "/",
		`node -e 'fs.readdirSync(" / ".trim())'`:   "/",
		`node -e 'console.log("ls / x")' | sh`:     "/",
		`ls $(node -e 'console.log("a / b")')`:     "/",
		`echo node -e 'a / b'`:                     "/",
		"ls /data/work/ws_job_0b2/x":               "/data/work/ws_job_0b2/x",
		`node -e 'f(1 / 2)`:                        "/", // not closed
		`echo \'node -e ' ; ls / ; echo '`:         "/",
	} {
		if got := outsideWorkspace(c); got != want {
			t.Errorf("%q: %q, want %q", c, got, want)
		}
	}
}

// The slashes of a sed substitution are no paths, whatever stands between them. Any other sed script stays as it was:
// one that writes or runs something, one that is not read to its end, and the files that sed is given.
func TestOutsideWorkspaceSed(t *testing.T) {
	for _, c := range []string{
		`sed -i 's/f.Truncate(good)/f.Truncate(int64(good))/' logfile.go && go vet ./... ; go test ./... 2>&1 | tail -20`,
		`sed -i.bak -E "s/f(a)/g(b)/g; 3,5s/(x)/(y)/" a.go`, `sed -n -e 's/f(a)/f(b)/gp' -e '$s/(c)/(d)/' a.go`,
		`cd src && sed --in-place 's/a\/(b)/c\/(d)/2' a.go`, `sed 's/[(a)]/(b)/' a.go`, `sed 's/[^[:space:]_]*(a)\[/(b)/' a.go`, `sed -i 's/(/etc/' a.go`,
	} {
		if w := outsideWorkspace(c); w != "" {
			t.Errorf("%q wrongly refused because of %q", c, w)
		}
	}
	for c, want := range map[string]string{
		`sed -i 's/f(a)/f(b)/' /etc/passwd`:      "/etc/passwd",
		`sed 's/f(a)/f(b)/' a.go ../b.go`:        "../b.go",
		`sed 's/f(a)/f(b)/' a.go > /tmp/x`:       "/tmp/x",
		`sed 's/f(a)/f(b)/' a.go; ls /`:          "/",
		`sed 's/f(a)/f(b)/w /etc/x' a.go`:        "/etc/x",
		`sed 's/(a)/ls / e' a.go`:                "/",
		`sed 's/f(a)/f(b)/;r /etc/passwd' a.go`:  "/",
		`sed -n 's/f(a)/f(b)/' -f /etc/x a.go`:   "/etc/x",
		"sed 's/f(a)/f(b)/\nr /etc/passwd' a.go": "/",
		`sed "s/f(a)/$(cat /etc/passwd)/" a.go`:  "/etc/passwd",
		`sed 's/(a)/ls (b)/' a.go | sh`:          "/",
		`sed 's/[/]/(b)/' a.go`:                  "/",
		// each of these slipped through the first version: a "/" in brackets, then a command of sed's own
		`sed 's/[[:upper:]/]/;s/;e ls -d /etc/' f`: "/etc/",
		`sed -n 's/[[:upper:]/]/g;s/w /tmp/g' f`:   "/tmp/g",
		`sed -n 's/[[:upper:]/]/g;s/w ../x/g' f`:   "../x/g",
		`sed 's/[[.X.]/]/;s/;r /etc/' f`:           "/etc/",
		`sed 's/[[=X=]/]/;s/;r /etc/' f`:           "/etc/",
		`sed 's/[]/]/;s/;r /etc/' f`:               "/etc/",
		`sed 's/f(a)/f(b)/'"$(ls / )" a.go`:        "/",
		`echo sed 's/f(a)/f(b)/'`:                  "/",
		`sed 's/f(a)/f(b)/`:                        "/",
	} {
		if got := outsideWorkspace(c); got != want {
			t.Errorf("%q: %q, want %q", c, got, want)
		}
	}
}

func TestDropJobFolderCd(t *testing.T) {
	const mine, other = "/home/u/.outpost/node/work/ws_job_0a1", "/home/u/.outpost/node/work/ws_job_0b2"
	own := func(id string) bool { return id == "job_0a1" }
	for c, want := range map[string]string{
		"cd " + mine + " && npm test":        "npm test",
		"cd " + mine + "/ ; npm test":        "npm test",
		" cd '" + mine + "'\nnpm test":       "npm test",
		`cd "` + mine + `" && npm test && x`: "npm test && x",
		`cd "/Users/u/Library/Application Support/outpost/work/ws_job_0a1" && npm test`: "npm test",
		`cd C:\ProgramData\outpost\node\work\ws_job_0a1; npm test`:                      "npm test",
		"cd " + mine + " && cat /etc/passwd":                                            "cat /etc/passwd",
		"cd " + mine + " && cd " + mine + " && ls":                                      "cd " + mine + " && ls",
	} {
		if got := dropJobFolderCd(c, own); got != want {
			t.Errorf("%q: %q, want %q", c, got, want)
		}
	}
	for _, c := range []string{
		"cd " + other + " && ls", "cd " + mine + "/../ws_job_0b2 && ls", "cd " + other + "/../ws_job_0a1 && ls", "cd " + mine + "/src && ls",
		"cd " + mine, "cd " + mine + " &&", "cd " + mine + " || ls", "cd " + mine + " & ls", "cd " + mine + " | ls", "ls && cd " + mine + " && ls",
		"cd " + mine + "\\\n/x && ls", "cd " + mine + " ;; ls", "cd /data/work/ws_job_0b2 && ls",
		"cd /tmp && ls", "cd /home/u/ws_job_0a1 && ls", `cd "$(ls /)/work/ws_job_0a1" && ls`, "cd $HOME/work/ws_job_0a1 && ls",
		"cd /home/x && cat /work/ws_job_0a1 && ls", "cd " + mine + " " + other + " && ls",
	} {
		if got := dropJobFolderCd(c, own); got != c {
			t.Errorf("%q became %q", c, got)
		}
		if outsideWorkspace(c) == "" && !strings.Contains(c, "$") {
			t.Errorf("%q should be refused", c)
		}
	}
}

// The agent repeats a path it read in an earlier run's output: the rest of the command runs. Another task's folder, and
// one nobody knows, are refused.
func TestAgentRunsWithoutTheJobFolderCd(t *testing.T) {
	r, a := agentRig(t, nil)
	r.c.jobs = map[string]*JobRec{"job_0a1": {ID: "job_0a1", item: r.task.ID}, "job_0b2": {ID: "job_0b2", item: "task_other"}, "job_0c3": {ID: "job_0c3"}}
	run := func(id, rest string) string {
		return a.do("run", map[string]any{"command": "cd /home/u/.outpost/node/work/ws_" + id + " && " + rest})
	}
	if got := run("job_0a1", "python3 dice.py"); !strings.HasPrefix(got, "exit code 0") || len(r.cmds) != 1 || strings.Contains(r.cmds[0], "ws_job") {
		t.Errorf("%q %q", got, r.cmds)
	}
	n := len(r.cmds)
	for _, id := range []string{"job_0b2", "job_0c3", "job_0d4"} {
		if got := run(id, "ls"); !strings.HasPrefix(got, "skipped: ") || len(r.cmds) != n {
			t.Errorf("%s: %q", id, got)
		}
	}
	if got := run("job_0a1", "cat /etc/passwd"); got != scopeRefusal("cat /etc/passwd", "/etc/passwd") || len(r.cmds) != n {
		t.Errorf("%q", got)
	}
}

func TestShellWords(t *testing.T) {
	const s = `a "b c"'d' e;g # h 'i` + "\n" + `"\"" j`
	words, ok := shellWords(s)
	var got []string
	for _, w := range words {
		got = append(got, s[w.from:w.to])
	}
	if want := []string{"a", `"b c"'d'`, "e", ";", "g", "\n", `"\""`, "j"}; !ok || !slices.Equal(got, want) {
		t.Errorf("%q %v", got, ok)
	}
	for _, s := range []string{`a \`, `a\ b`, "a\r", "a 'b", `a "b\"`, "a `b`", "a $(b)", "a $'b'", "a <<b", "a <(b)"} {
		if _, ok := shellWords(s); ok {
			t.Errorf("%q", s)
		}
	}
}

func FuzzOutsideWorkspace(f *testing.F) {
	f.Add(`X=1 timeout 5 node -e 'f(1 / 2)' | head`)
	f.Add(`node -e`)
	f.Add(`sed -n -e 's/f(a)/f(b)/gp; 2s/a/b/' -e`)
	f.Fuzz(func(t *testing.T, s string) {
		if got := blankCodeSlashes(s); len(got) != len(s) {
			t.Errorf("%q became %q", s, got)
		}
		dropJobFolderCd(s, func(string) bool { return true })
	})
}

func TestNoSuchFolderNote(t *testing.T) {
	for _, c := range []struct{ command, output string }{
		{"cd /testbed && python -m pytest", "sh: 1: cd: can't cd to /testbed"},
		{"cd /testbed && ls", "bash: line 1: cd: /testbed: No such file or directory"},
		{`cd "my app"; npm test`, "bash: line 1: cd: my app: No such file or directory\nok"},
		{"cd /testbed; ls", "cd : Cannot find path 'C:\\testbed' because it does not exist."},
	} {
		if !strings.Contains(noSuchFolderNote(c.command, c.output), "already in the project folder") {
			t.Errorf("%q with %q: no note", c.command, c.output)
		}
	}
	for _, c := range []struct{ command, output string }{
		{"cd src && ls", "a.py"},
		{"cd src && cat x", "cat: x: No such file or directory"},
		{"pytest", "cd: /testbed: No such file or directory"},
		{"cd src && ./run.sh", "./run.sh: line 2: cd: /data: No such file or directory"},
	} {
		if n := noSuchFolderNote(c.command, c.output); n != "" {
			t.Errorf("%q with %q: %q", c.command, c.output, n)
		}
	}
}
