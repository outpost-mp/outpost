package main

// Two guards for fix rounds run by small local planners:
//   - noTestsToRun: a test runner was asked to run tests that do not exist, so
//     fix rounds would only hunt for them.
//   - outsideWorkspace: only the project folder exists on a build node, so a
//     command that explores / or ../ is refused before it runs.

import (
	"bytes"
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
// under /usr/bin, /bin and /usr/local/bin and /dev/null-style files are fine, and
// so is a "/" that is no path in inline code or a sed substitution (blankCodeSlashes).
func outsideWorkspace(command string) string {
	for _, w := range cmdWordRe.Split(blankCodeSlashes(command), -1) {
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
			if systemRoots[strings.ToLower(strings.SplitN(w[1:], "/", 2)[0])] || strings.Contains(w, "/work/ws_job_") { // a job's folder, wherever the node keeps it
				return w
			}
		}
	}
	return ""
}

// inlineCodeRe is a command that gives a program its code on the command line.
var inlineCodeRe = regexp.MustCompile(`\b(node|nodejs|python[0-9.]*)\s+(-[A-Za-z]*[cep]|--eval|--print)\s`)

// jobFolderPathRe is a path to the folder of a job on a node.
var jobFolderPathRe = regexp.MustCompile(`[/\\]work[/\\]ws_`)

// scopeRefusal is the tool result for a command that was not run.
func scopeRefusal(command, word string) string {
	if jobFolderPathRe.MatchString(word) && !strings.Contains(word, "..") { // another run's, or mistyped
		return fmt.Sprintf("skipped: this command was not run because it uses %q. You are already in the project folder. Run it again without that path.", word)
	}
	hint := ""
	if inlineCodeRe.MatchString(command) {
		hint = " If that is part of your inline code and not a path, write the code another way (new RegExp(\"...\") instead of /.../, or string joining instead of a \"/\" on its own), or run the project's own tests instead."
	}
	return fmt.Sprintf("skipped: this command was not run because it uses %q, which is outside the project. Only the project folder exists on the build node, and every command starts there: use relative paths, and use the list_files and search tools to look around.", word) + hint
}

// jobFolderCdRe matches a command that first changes into the folder of a job on a node (<data>/work/ws_<job id>), and
// takes the job id, bare or in quotes. Only the whole folder: not one inside it, and nothing the shell would expand.
var jobFolderCdRe = regexp.MustCompile(`^\s*cd\s+(?:` +
	`"/[^"'\\$` + "`" + `\n]*/work/ws_(job_[0-9a-z]+)/?"|` +
	`'/[^"'\\\n]*/work/ws_(job_[0-9a-z]+)/?'|` +
	`/[^\s"'\\$` + "`" + `;&|<>()*?\[\]{}]*/work/ws_(job_[0-9a-z]+)/?|` +
	`["']?[A-Za-z]:\\[^\s"'$%` + "`" + `;&|<>()*?\[\]{}]*\\work\\ws_(job_[0-9a-z]+)\\?["']?` +
	`)[ \t]*(?:&&|;|\n)\s*`)

// dropJobFolderCd takes a leading "cd <job folder> &&" off a command when own says that the job was this task's. A model
// reads that path in the output of an earlier run, such as a traceback. Every run gets a folder of its own, which is gone
// when it ends, and starts in it: so the path is never the coming run's, and the rest of the command alone does what was
// meant. The folder of any other job stays in the command, and outsideWorkspace refuses it.
func dropJobFolderCd(command string, own func(jobID string) bool) string {
	m := jobFolderCdRe.FindStringSubmatch(command)
	if m == nil || strings.Contains(m[0], "..") || !own(m[1]+m[2]+m[3]+m[4]) { // one of the four is set
		return command
	}
	if rest := command[len(m[0]):]; rest != "" && rest[0] != ';' && rest[0] != '&' {
		return rest
	}
	return command
}

// leadingCdRe takes the folder of a command that begins with a cd.
var leadingCdRe = regexp.MustCompile(`^\s*cd\s+(?:"([^"\n]+)"|'([^'\n]+)'|([^\s"';&|]+))`)

// noSuchFolderNote follows the output of a command whose first cd failed for want of the folder. A model that was trained
// with its project at some fixed path ("cd /testbed && pytest") tries it again and again, and its round ends.
func noSuchFolderNote(command, output string) string {
	m := leadingCdRe.FindStringSubmatch(command)
	if m == nil {
		return ""
	}
	dir := strings.TrimPrefix(m[1]+m[2]+m[3], "./") // one of the three is set; a shell may name the folder in full
	for _, line := range strings.Split(output, "\n") {
		// sh, bash and zsh name cd and the folder; PowerShell writes the path out in full, with its own slashes.
		sh := strings.Contains(line, "cd:") && strings.Contains(line, dir) &&
			(strings.Contains(line, "No such file or directory") || strings.Contains(line, "no such file or directory") || strings.Contains(line, "can't cd to"))
		win := strings.Contains(line, "Cannot find path") && strings.Contains(line, path.Base(strings.TrimRight(dir, `/\`)))
		if sh || win {
			return fmt.Sprintf("\n(There is no folder %q. You are already in the project folder: every command starts there. Run it again without the cd.)", dir)
		}
	}
	return ""
}

// jobOf reports whether a job was one of this item's (a task's, a chat's). A job too old to be kept is nobody's.
func (c *Controller) jobOf(jobID, item string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	j := c.jobs[jobID]
	return j != nil && item != "" && j.item == item
}

var (
	codeProgramRe = regexp.MustCompile(`^(?:\S*/)?(?:node|nodejs|python[0-9.]*)$`)
	codeOptionRe  = regexp.MustCompile(`^(?:-[A-Za-z]*[cep]|--eval|--print)$`)
	// startsProgramsRe: code that can start another program, whose command line may be in one of its strings.
	startsProgramsRe = regexp.MustCompile(`(?i)child_process|process\.binding|spawn|exec|shell|system|popen|subprocess|\bpty\b|\bzx\b|\bsh\b`)
	// runsTextRe: words that run what another program printed or what they are given.
	runsTextRe = regexp.MustCompile(`^(?:\S*/)?(?:eval|source|\.|xargs|parallel|sh|bash|dash|zsh|ksh|fish|su|sudo|ssh)$`)
	// readsPipeRe: programs that may stand after a pipe, as they only show what they get.
	readsPipeRe  = regexp.MustCompile(`^(?:head|tail|grep|wc|cat|sort|uniq)$`)
	assignRe     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	timeoutArgRe = regexp.MustCompile(`^[0-9.]+[smh]?$`)
	// onlySlashRe is a text of a "/" and spaces, which code can trim to a path.
	onlySlashRe = regexp.MustCompile("[\"'`]\\s*/\\s*[\"'`]")
	// slashArgRe is a text method that is given "/": s.split("/").
	slashArgRe = regexp.MustCompile(`\.(?:split|rsplit|startsWith|endsWith|startswith|endswith|includes|indexOf|lastIndexOf)\((?:'/'|"/")\)`)
)

// blankCodeSlashes returns the command without the "/" that are no paths in code given to node -e or python3 -c: a
// division (a / b), a tag's end (<br />), s.split("/"). A path in code stands in quotes of its own ('/'), and those stay.
// The "/" of sed substitutions are masked too (maskSedScripts).
// It changes nothing when in doubt: code that can start programs ("find / -name x"), a command that runs what the code
// prints, and one that shellWords cannot read. It reads a command as sh does; the shells of Windows quote differently.
func blankCodeSlashes(command string) string {
	words, ok := shellWords(command)
	if !ok {
		return command
	}
	text := func(i int) string { return command[words[i].from:words[i].to] }
	for i := range words {
		if runsTextRe.MatchString(text(i)) {
			return command
		}
		pipe := text(i) == "|" && (i == 0 || text(i-1) != "|") && (i+1 == len(words) || text(i+1) != "|") // not ||
		if pipe && (i+1 == len(words) || !readsPipeRe.MatchString(text(i+1))) {
			return command
		}
	}
	out := []byte(command)
	for i := 0; i < len(words); i++ {
		// Here a command starts.
		for i < len(words) && assignRe.MatchString(text(i)) {
			i++
		}
		if i+1 < len(words) && text(i) == "timeout" && timeoutArgRe.MatchString(text(i+1)) {
			i += 2
		}
		if i < len(words) && codeProgramRe.MatchString(text(i)) {
			node := strings.HasPrefix(path.Base(text(i)), "node")
			for i++; i < len(words) && text(i)[0] == '-'; i++ {
				if codeOptionRe.MatchString(text(i)) {
					if i++; i < len(words) {
						// Plain -c is node's syntax check of a file: what follows is a path, not code.
						if node && text(i-1) != "-c" {
							maskRegexes(out[words[i].from:words[i].to])
						}
						blankSlashesIn(out[words[i].from:words[i].to])
					}
					break
				}
			}
		}
		if i < len(words) && text(i) == "sed" {
			var rest [][]byte
			for _, w := range words[i+1:] {
				rest = append(rest, out[w.from:w.to])
			}
			maskSedScripts(rest)
		}
		for i < len(words) && !strings.Contains("\n;&|", text(i)) { // on to the next one
			i++
		}
	}
	return string(out)
}

var (
	sedOptionRe = regexp.MustCompile(`^(?:-[nErsuz]*e?|-i[.A-Za-z0-9_]*|--in-place|--quiet|--silent|--regexp-extended|--expression)$`)
	sedScriptRe = regexp.MustCompile(`^(?:-[nErsuz]*e|--expression)$`)
	// sedSubstRe is one s/old/new/ with nothing but line numbers before it and g, p, i or a number after it, so not the
	// flags that write a file (w) or run the result (e).
	sedSubstRe = regexp.MustCompile(`^(\s*[0-9,$]*\s*s)/((?:[^/\\\n]|\\[^\n])*)/(?:[^/\\\n]|\\[^\n])*/[0-9gpIi]*[ \t]*(?:;|$)`)
	// sedOldRe is an old text whose [...] all close in it, and simply: sed takes a "/" inside [...] for a character, not
	// for the end of the text, so in s/[[:upper:]/]/;s/;e ls / the last part is a command.
	sedOldRe = regexp.MustCompile(`^(?:[^\[\\]|\\.|\[\^?(?:[^\]\[\\^]|\[:[a-z]+:\])+\])*$`)
)

// maskSedScripts masks the "/" of the scripts in one sed command. words are the words of the command line from the one
// after "sed" on, as parts of the line.
func maskSedScripts(words [][]byte) {
	given := false // an option gave a script, so the next plain word is a file
	i := 0
	for ; i < len(words) && sedOptionRe.Match(words[i]); i++ {
		if sedScriptRe.Match(words[i]) {
			if i++; i == len(words) {
				return
			}
			given = true
			maskSedSlashes(words[i])
		}
	}
	if !given && i < len(words) {
		maskSedSlashes(words[i])
	}
}

// maskSedSlashes puts "_" for the three "/" of each s/old/new/ in a sed script, one word of a command. They only part the
// texts, but cmdWordRe cuts at a bracket in those and leaves a "/" of its own. The script must be one text in quotes that
// is substitutions to its end; any other stays as it is.
func maskSedSlashes(word []byte) {
	n, q := len(word), word[0]
	if q != '\'' && q != '"' || quoteEnd(string(word), 0) != n-1 || q == '"' && strings.ContainsAny(string(word), "\\$`") {
		return
	}
	var slashes []int
	for at := 1; at < n-1; {
		m := sedSubstRe.FindSubmatchIndex(word[at : n-1])
		if m == nil {
			return
		}
		if !sedOldRe.Match(word[at+m[4] : at+m[5]]) {
			return
		}
		slashes = append(slashes, at+m[3], at+m[5], at+strings.LastIndexByte(string(word[at:at+m[1]]), '/'))
		at += m[1]
	}
	for _, i := range slashes {
		word[i] = '_'
	}
}

// maskRegexes puts "_" for the regular expressions and comments of JavaScript in one word of a command, which must be
// one text in quotes. Neither is a path, but cmdWordRe cuts "/([0-9]+)/" at the bracket and leaves a "/" of its own. It
// stops where it cannot tell what is what, which leaves the check as strict as before.
func maskRegexes(word []byte) {
	n, q := len(word), word[0]
	if q != '\'' && q != '"' || quoteEnd(string(word), 0) != n-1 {
		return
	}
	code := word[1 : n-1]
	// In double quotes the shell rewrites some of the text before node sees it.
	if q == '"' && (shellExpandsRe.Match(code) || bytes.Contains(code, []byte(`\\`)) || bytes.Contains(code, []byte(`\"`))) {
		return
	}
	mask := func(from, to int) {
		for k := from; k < to; k++ {
			if code[k] != '\n' {
				code[k] = '_'
			}
		}
	}
	prev := byte(0) // the last byte that was code, 0 at the start
	for i := 0; i < len(code); i++ {
		switch c := code[i]; {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			continue
		case c == '\'' || c == '"' || c == '`':
			j := quoteEndJS(code, i)
			if j < 0 || c == '`' && bytes.Contains(code[i:j], []byte("${")) {
				return
			}
			i = j
		case c == '/' && i+1 < len(code) && code[i+1] == '/':
			j := bytes.IndexByte(code[i:], '\n')
			if j < 0 {
				j = len(code) - i
			}
			mask(i, i+j)
			i += j - 1
			continue
		case c == '/' && i+1 < len(code) && code[i+1] == '*':
			j := bytes.Index(code[i+2:], []byte("*/"))
			if j < 0 {
				return
			}
			mask(i, i+j+4)
			i += j + 3
			continue
		case c == '/' && (strings.IndexByte("=(,:[!&|?{;>\x00", prev) >= 0 || returnBeforeRe.Match(code[:i])):
			j := regexEnd(code, i)
			if j < 0 {
				return
			}
			mask(i, j)
			i = j - 1
		case c == '/' && !dividesAfter(code[:i]):
			// A division, or a regular expression after ")", "+", "typeof" and the like. A quote or "//" inside one
			// would be read as the start of a string or comment, and hide what follows: so go no further.
			rest, _, _ := bytes.Cut(code[i+1:], []byte("\n"))
			if bytes.ContainsAny(rest, "'\"`\\/") {
				return
			}
		}
		prev = code[i]
	}
}

var (
	returnBeforeRe  = regexp.MustCompile(`(^|[^A-Za-z0-9_$.])return[ \t]*$`)
	keywordBeforeRe = regexp.MustCompile(`(^|[^A-Za-z0-9_$.])(typeof|case|else|do|in|of|void|delete|throw|new|yield|await|instanceof)[ \t\r\n]*$`)
	operandEndRe    = regexp.MustCompile(`[A-Za-z0-9_$\]][ \t\r\n]*$`)
)

// dividesAfter reports whether a "/" after this code can only be a division: it follows a name, a number or "]".
func dividesAfter(before []byte) bool {
	return operandEndRe.Match(before) && !keywordBeforeRe.Match(before)
}

// shellExpandsRe is what sh replaces inside double quotes: a variable, a command.
var shellExpandsRe = regexp.MustCompile("`|\\$[A-Za-z0-9_{(@*#?$!-]")

// quoteEndJS is where the JavaScript string that opens at i closes, -1 when it does not.
func quoteEndJS(code []byte, i int) int {
	for j := i + 1; j < len(code); j++ {
		switch code[j] {
		case '\\':
			j++
		case code[i]:
			return j
		}
	}
	return -1
}

// regexEnd is the end, flags included, of the regular expression that opens at i, -1 when what stands there is not one
// that is closed on its line and followed by what may follow one. So the "/" of a path in a later string, as in
// "a = /x + read('/etc/y')", is not taken for its end.
func regexEnd(code []byte, i int) int {
	class := false
	for j := i + 1; j < len(code) && code[j] != '\n'; j++ {
		switch code[j] {
		case '\\':
			j++
		case '[':
			class = true
		case ']':
			class = false
		case '/':
			if class {
				continue
			}
			k := j + 1
			for k < len(code) && strings.IndexByte("dgimsuvy", code[k]) >= 0 {
				k++
			}
			if k < len(code) && strings.IndexByte(" \t\r\n.,;)]}:?&|=!", code[k]) < 0 {
				return -1
			}
			return k
		}
	}
	return -1
}

// blankSlashesIn blanks them in one word of a command, which must be one text in quotes, those included.
func blankSlashesIn(code []byte) {
	q := code[0]
	if q != '\'' && q != '"' || quoteEnd(string(code), 0) != len(code)-1 || startsProgramsRe.Match(code) {
		return
	}
	if q == '"' && strings.ContainsAny(strings.ReplaceAll(string(code), "${", ""), "$`") {
		return // the shell runs $(...) and `...` in double quotes
	}
	for _, m := range slashArgRe.FindAllIndex(code, -1) {
		code[m[1]-3] = ' '
	}
	if onlySlashRe.Match(code[1 : len(code)-1]) {
		return
	}
	const around = " \t\r\n;&|<>()" // what cmdWordRe splits at
	for i := 1; i < len(code)-1; i++ {
		if code[i] == '/' && strings.IndexByte(around, code[i-1]) >= 0 && strings.IndexByte(around, code[i+1]) >= 0 {
			code[i] = ' '
		}
	}
}

// quoteEnd is where the quote that opens at i closes, -1 when it does not.
func quoteEnd(s string, i int) int {
	for j := i + 1; j < len(s); j++ {
		if s[j] == s[i] {
			return j
		}
		if s[i] == '"' && s[j] == '\\' {
			j++
		}
	}
	return -1
}

// shellWord is where a word of a command stands, its quotes included. An operator (; & | < > and brackets) or the end of
// a line is a word of its own.
type shellWord struct{ from, to int }

// shellWords splits a command as sh does. ok is false for what it does not follow: a quote that is not closed, a
// backslash outside quotes, a carriage return, $'...', a command inside a command, and <<, whose lines are not commands.
func shellWords(s string) (words []shellWord, ok bool) {
	start := -1
	end := func(i int) {
		if start >= 0 {
			words = append(words, shellWord{start, i})
			start = -1
		}
	}
	for i := 0; i < len(s); i++ {
		for _, no := range []string{`\`, "\r", "`", "$'", `$"`, "$(", "<<", "<(", ">("} {
			if strings.HasPrefix(s[i:], no) {
				return nil, false
			}
		}
		switch b := s[i]; {
		case b == ' ' || b == '\t':
			end(i)
		case strings.IndexByte("\n;&|<>()", b) >= 0:
			end(i)
			words = append(words, shellWord{i, i + 1})
		case b == '#' && start < 0: // a comment
			for i+1 < len(s) && s[i+1] != '\n' {
				i++
			}
		default:
			if start < 0 {
				start = i
			}
			if b == '\'' || b == '"' {
				if i = quoteEnd(s, i); i < 0 {
					return nil, false
				}
			}
		}
	}
	end(len(s))
	return words, true
}
