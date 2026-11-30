package main

import "testing"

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
