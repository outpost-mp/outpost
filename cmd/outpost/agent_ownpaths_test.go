package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRewriteOwnPaths(t *testing.T) {
	own := func(jobID string) bool { return jobID == "test_job" }
	const p = "/home/USER/.outpost/node/work/ws_test_job"
	const other = "/home/USER/.outpost/node/work/ws_other_job/a.txt"

	type rewriteCase struct {
		command, rel, sh string

		n int

		outside bool
	}
	cases := []rewriteCase{
		{p, ".", `"$OUTPOST_WS"`, 1, false},
		{p + "/", "./", `"$OUTPOST_WS"/`, 1, false},
		{p + "/test/a.js", "./test/a.js", `"$OUTPOST_WS"/test/a.js`, 1, false},
		{"cat " + p + "/test/a.js | head -30", "cat ./test/a.js | head -30", `cat "$OUTPOST_WS"/test/a.js | head -30`, 1, false},
		{`cat "` + p + `/test/a.js"`, `cat "./test/a.js"`, `cat "${OUTPOST_WS}/test/a.js"`, 1, false},
		{"cat '" + p + "/test/a.js'", "cat './test/a.js'", `cat ''"$OUTPOST_WS"'/test/a.js'`, 1, false},
		{`cat "` + p + `/test/my file.js"`, `cat "./test/my file.js"`, `cat "${OUTPOST_WS}/test/my file.js"`, 1, false},
		{p + "/a.txt " + p + "/b.txt", "./a.txt ./b.txt", `"$OUTPOST_WS"/a.txt "$OUTPOST_WS"/b.txt`, 2, false},
		{"--file=" + p + "/a", "--file=./a", `--file="$OUTPOST_WS"/a`, 1, false},
		{"echo x >" + p + "/a", "echo x >./a", `echo x >"$OUTPOST_WS"/a`, 1, false},
		{`"` + p + `"/test/a.js`, `"."/test/a.js`, `"${OUTPOST_WS}"/test/a.js`, 1, false},
		{p + `/"sub"/a`, `./"sub"/a`, `"$OUTPOST_WS"/"sub"/a`, 1, false},
		{p + "/test", "./test", `"$OUTPOST_WS"/test`, 1, false},
		{p + "/-n", "./-n", `"$OUTPOST_WS"/-n`, 1, false},
		{"cat " + p + "/~/a", "cat ./~/a", `cat "$OUTPOST_WS"/~/a`, 1, false},
		{other, other, other, 0, true},
		{p + "/../x", p + "/../x", p + "/../x", 0, true},
		{p + "/a/../../x", p + "/a/../../x", p + "/a/../../x", 0, true},
		{`"` + p + `"/../x`, `"` + p + `"/../x`, `"` + p + `"/../x`, 0, true},
		{p + "/$X", p + "/$X", "", 0, true},
		{p + "/.*/x", p + "/.*/x", p + "/.*/x", 0, true},
		{p + "x/a", p + "x/a", p + "x/a", 0, true},
		{"/etc/passwd", "/etc/passwd", "/etc/passwd", 0, true},
		{p + "/a.txt /etc/passwd", "./a.txt /etc/passwd", `"$OUTPOST_WS"/a.txt /etc/passwd`, 1, true},
	}

	for _, tc := range cases {
		rel, sh, n, _ := rewriteOwnPaths(tc.command, own)
		if rel != tc.rel || sh != tc.sh || n != tc.n {
			t.Errorf("%q: got %q, %q, %d, want %q, %q, %d", tc.command, rel, sh, n, tc.rel, tc.sh, tc.n)
		}
		if w := outsideWorkspace(rel); (w != "") != tc.outside {
			t.Errorf("%q: outsideWorkspace %q, want outside=%v", tc.command, w, tc.outside)
		}
	}
}

// The path reaches the file in the copy the command runs in, also after a cd.
func TestRewriteOwnPathsExec(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("exec test is for POSIX nodes only")
	}
	own := func(jobID string) bool { return jobID == "test_job" }
	const p = "/home/USER/.outpost/node/work/ws_test_job"

	for _, cmd := range []string{
		"cd sub && cat " + p + "/a.txt",
		`cd sub && cat "` + p + `/a.txt"`,
		"cd sub && cat '" + p + "/a.txt'",
	} {
		_, sh, n, late := rewriteOwnPaths(cmd, own)
		if n != 1 || !late || sh == "" {
			t.Fatalf("%s: n=%d late=%v sh=%q", cmd, n, late, sh)
		}

		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "sub"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello from copy\n"), 0644); err != nil {
			t.Fatal(err)
		}

		run := exec.Command("sh", "-c", inRunningCopy(sh))
		run.Dir = dir
		out, err := run.CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != "hello from copy" {
			t.Errorf("%s: %v %q", cmd, err, out)
		}
	}
}

// Ways out stay refused, and a quoted command line is not taken for one path. A path with spaces is one in quotes.
func TestRewriteOwnPathsSides(t *testing.T) {
	own := func(jobID string) bool { return jobID == "job_0a1" }
	const mine = "/home/USER/.outpost/node/work/ws_job_0a1"
	for _, c := range []string{
		`sh -c '/bin/cat /etc/passwd ` + mine + `/a'`, "cat " + mine + "/{..,a}/x", "cat " + mine + `/".."/x`,
		"cat " + mine + ".bak", "cat /home/USER/work/ws_job_0b2/a",
	} {
		if rel, _, _, _ := rewriteOwnPaths(c, own); outsideWorkspace(rel) == "" {
			t.Errorf("%q passed as %q", c, rel)
		}
	}
	for _, c := range [][2]string{
		{`ls "/Users/u/Library/Application Support/outpost/work/ws_job_0a1/src"`, `ls "./src"`},
		{`type C:\ProgramData\outpost\node\work\ws_job_0a1\a.txt`, `type .\a.txt`},
		{"# don't\ncat " + mine + "/a", "# don't\ncat ./a"},
	} {
		if rel, _, _, _ := rewriteOwnPaths(c[0], own); rel != c[1] {
			t.Errorf("%q: %q, want %q", c[0], rel, c[1])
		}
	}
}

// The variable is only for a command whose quoting is plain; any other runs as it was checked.
func TestRewriteOwnPathsNotPlain(t *testing.T) {
	own := func(string) bool { return true }
	const a = "/x/work/ws_job_1/a"
	for _, c := range []string{
		`echo $'\'' ` + a, `echo "$(echo '"' ` + a + `)"`, "echo `true`; cat " + a, "(true)#'\ncat " + a,
		"cat <<E\n'\nE\ncat " + a, "true x\\\n#'\ncat " + a, "OUTPOST_WS=..; cat " + a + " $X",
	} {
		if _, sh, n, _ := rewriteOwnPaths(c, own); n == 0 || sh != "" {
			t.Errorf("%q: n=%d sh=%q, want no sh", c, n, sh)
		}
	}
	for c, want := range map[string]bool{
		"cat " + a: false, "cd " + a + " && ls": false, "ls && cat " + a: false, "cat abcd; cat " + a: false,
		"cd sub && cat " + a: true, "pushd sub; cat " + a: true, "cd sub\ncat " + a: true, "sh -c 'cd sub; cat " + a + "'": true,
	} {
		if _, _, _, late := rewriteOwnPaths(c, own); late != want {
			t.Errorf("%q: late=%v, want %v", c, late, want)
		}
	}
}

// A command cannot point the variable somewhere else: the shell stops it.
func TestInRunningCopyVariableStays(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("exec test is for POSIX nodes only")
	}
	for _, change := range []string{"OUTPOST_WS=..", "export OUTPOST_WS=..", "read OUTPOST_WS </dev/null", "unset OUTPOST_WS"} {
		_, sh, _, _ := rewriteOwnPaths(change+"; echo /x/work/ws_job_1/a", func(string) bool { return true })
		run := exec.Command("sh", "-c", inRunningCopy(sh))
		run.Dir = t.TempDir()
		if out, _ := run.Output(); strings.Contains(string(out), "../a") || strings.TrimSpace(string(out)) == "/a" {
			t.Errorf("%s: printed %q", change, out)
		}
	}
}

func TestScopeRefusalJobFolder(t *testing.T) {
	for _, w := range []string{"/x/work/ws_job_0b2/a", "/home/u/work/ws_jbo_1", `C:\o\work\ws_job_1\a`} {
		if got := scopeRefusal("cat "+w, w); !strings.HasSuffix(got, "You are already in the project folder. Run it again without that path.") {
			t.Errorf("%s: %s", w, got)
		}
	}
}
