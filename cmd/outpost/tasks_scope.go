package main

// Two guards for fix rounds run by small local planners:
//   - noTestsToRun: a test runner was asked to run tests that do not exist, so
//     fix rounds would only hunt for them.
//   - outsideWorkspace: only the project folder exists on a build node, so a
//     command that explores / or ../ is refused before it runs.

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

var testRunnerRe = regexp.MustCompile(`(?i)\b(unittest|pytest|py\.test|nosetests|go\s+test|npm\s+(run\s+)?test|npx\s+(jest|vitest|mocha)|jest|vitest|mocha|cargo\s+test|mvn\s+(-\S+\s+)*test|gradle\w*\s+test|dotnet\s+test|rspec|phpunit|ctest)\b`)

// cargoTestRe: Rust keeps its unit tests in the source files, so file names do not say whether there are any. cargo test
// also compiles the project, and passes when there are none.
var cargoTestRe = regexp.MustCompile(`(?i)\bcargo\s+test\b`)

// isTestFilePath reports whether a project file looks like a test by the usual
// conventions of Python, Go, JavaScript/TypeScript, Rust, Java, Kotlin, C, C++, C# and Ruby.
func isTestFilePath(p string) bool {
	p = strings.ReplaceAll(p, `\`, "/")
	if strings.HasSuffix(p, "Test.kt") || strings.HasSuffix(p, "Tests.kt") { // not Latest.kt
		return true
	}
	p = strings.ToLower(p)
	base := path.Base(p)
	switch {
	case strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py"),
		strings.HasSuffix(base, "_test.py"), strings.HasSuffix(base, "_test.go"),
		strings.HasSuffix(base, "_spec.rb"), strings.HasSuffix(base, "_test.rb"),
		strings.HasSuffix(base, "test.java"), strings.HasSuffix(base, "tests.java"),
		strings.HasSuffix(base, "tests.cs"), strings.HasSuffix(base, "test.cs"),
		strings.HasSuffix(base, "test.php"), strings.HasSuffix(base, "_test.cpp"), strings.HasSuffix(base, "_test.cc"), strings.HasSuffix(base, "_test.c"):
		return true
	case strings.HasPrefix(base, "test_"):
		switch path.Ext(base) {
		case ".c", ".cc", ".cpp":
			return true
		}
	}
	for _, ext := range []string{".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs"} {
		name, ok := strings.CutSuffix(base, ext)
		if !ok {
			continue
		}
		// the last four are the other names that node --test looks for
		if strings.HasSuffix(name, ".test") || strings.HasSuffix(name, ".spec") || name == "test" ||
			strings.HasPrefix(name, "test-") || strings.HasSuffix(name, "-test") || strings.HasSuffix(name, "_test") {
			return true
		}
	}
	for _, seg := range strings.Split(path.Dir(p), "/") {
		if seg == "tests" || seg == "test" || seg == "__tests__" || seg == "spec" {
			return strings.HasSuffix(base, ".py") || strings.HasSuffix(base, ".rs") || strings.HasSuffix(base, ".js") || strings.HasSuffix(base, ".mjs") || strings.HasSuffix(base, ".cjs") ||
				strings.HasSuffix(base, ".ts") || strings.HasSuffix(base, ".rb") || strings.HasSuffix(base, ".java") || strings.HasSuffix(base, ".go") ||
				strings.HasSuffix(base, ".c") || strings.HasSuffix(base, ".cc") || strings.HasSuffix(base, ".cpp") || strings.HasSuffix(base, ".kt")
		}
	}
	return false
}

// noTestsToRun is true when the command is a test runner (not a script or
// "make test", which might hold its own checks) and the project has no test files.
func noTestsToRun(files []repoFile, cmd string) bool {
	if !testRunnerRe.MatchString(cmd) || cargoTestRe.MatchString(cmd) {
		return false
	}
	for _, f := range files {
		if isTestFilePath(f.Path) {
			return false
		}
	}
	return true
}

var noTestsOutputRe = regexp.MustCompile(`(?im)(^NO TESTS RAN|^Ran 0 tests|collected 0 items|no tests ran|no test files|Start directory is not importable|can't open file .*tests?|No tests found|Cannot find (module|any tests))`)

// noTestsOutput recognises a runner's complaint that it found nothing to run.
func noTestsOutput(output string) bool { return noTestsOutputRe.MatchString(output) }

var (
	cmdWordRe   = regexp.MustCompile(`[\s;&|<>()]+`)
	winDriveRe  = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
	systemRoots = map[string]bool{"tmp": true, "home": true, "etc": true, "var": true, "root": true, "usr": true, "opt": true,
		"mnt": true, "proc": true, "sys": true, "srv": true, "media": true, "users": true, "lib": true, "lib64": true, "boot": true, "run": true, "dev": true}
)

// outsideWorkspace returns the first word of a command that points outside the
// project folder ("/", "/tmp/x", "..", "../x", "~", "C:\"), or "". Programs
// under /usr/bin, /bin and /usr/local/bin and /dev/null-style files are fine.
func outsideWorkspace(command string) string {
	for _, w := range cmdWordRe.Split(command, -1) {
		w = strings.Trim(w, `"'`)
		if w == "" {
			continue
		}
		if i := strings.Index(w, "="); i > 0 && !strings.HasPrefix(w, "/") && strings.HasPrefix(w[i+1:], "/") {
			w = w[i+1:] // VAR=/path
		}
		switch {
		case w == "..", strings.HasPrefix(w, "../"), strings.Contains(w, "/../"), w == "~", strings.HasPrefix(w, "~/"), winDriveRe.MatchString(w):
			return w
		case w == "/":
			return w
		case strings.HasPrefix(w, "/"):
			if strings.HasPrefix(w, "/usr/bin/") || strings.HasPrefix(w, "/bin/") || strings.HasPrefix(w, "/usr/local/bin/") ||
				w == "/dev/null" || w == "/dev/stdout" || w == "/dev/stderr" || w == "/dev/stdin" {
				continue
			}
			if systemRoots[strings.ToLower(strings.SplitN(w[1:], "/", 2)[0])] {
				return w
			}
		}
	}
	return ""
}

// scopeRefusal is the tool result for a command that was not run.
func scopeRefusal(word string) string {
	return fmt.Sprintf("skipped: this command was not run because it uses %q, which is outside the project. Only the project folder exists on the build node, and every command starts there: use relative paths, and use the list_files and search tools to look around.", word)
}
