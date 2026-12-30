package main

// Toolchains on nodes (roadmap row 15): which developer tools a node has,
// which shell its exec jobs use, and installing Go that Outpost carries itself.
// Shared types and helpers live here; the node side is at the bottom.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ToolInfo is one developer tool found on a node.
type ToolInfo struct {
	Name    string `json:"name"`              // canonical: go, python, node, gcc, git, zip, chromium, openscad
	Cmd     string `json:"cmd"`               // command that starts it here (python3 on Linux, python on Windows)
	Version string `json:"version,omitempty"` // empty when it could not be read
	Path    string `json:"path,omitempty"`
	Managed bool   `json:"managed,omitempty"` // installed by Outpost into its own data folder
}

// ToolInstall asks a node to install a toolchain from GET /v1/toolchain/<tool>/<archive>.
type ToolInstall struct {
	Tool    string `json:"tool"`           // go, chromium or openscad
	Libs    bool   `json:"libs,omitempty"` // chromium: install system libraries with apt, then test the unpacked copy again
	Version string `json:"version"`
	Archive string `json:"archive"`
	SHA256  string `json:"sha256"`
	Bytes   int64  `json:"bytes"`
}

// Shell names a node reports in Hello.Shell.
const (
	shellSh         = "sh"
	shellPowerShell = "powershell"
	shellCmd        = "cmd"
)

// toolSpec says how to find one tool and read its version.
type toolSpec struct {
	name       string
	cmds       []string // candidates, first hit wins
	winPaths   []string // extra absolute locations on Windows (env vars expanded)
	macPaths   []string
	versionArg []string
	trust      bool // list it when found even if the version command fails (a Chrome or Edge whose file does not say one)
}

var toolSpecs = []toolSpec{
	{name: "go", cmds: []string{"go"}, versionArg: []string{"version"}},
	{name: "python", cmds: []string{"python3", "python"}, versionArg: []string{"--version"}},
	// uv (Astral) makes Python virtual environments and installs packages with no
	// python3-venv or pip on the node. Outpost installs it on demand (toolreg.go).
	{name: "uv", cmds: []string{"uv"}, versionArg: []string{"--version"}},
	{name: "node", cmds: []string{"node"}, versionArg: []string{"--version"}},
	{name: "gcc", cmds: []string{"gcc", "cc"}, versionArg: []string{"--version"}},
	{name: "git", cmds: []string{"git"}, versionArg: []string{"--version"}},
	{name: "zip", cmds: []string{"zip"}, versionArg: []string{"-v"}},
	{name: "chromium", cmds: []string{"chromium", "chromium-browser", "google-chrome", "google-chrome-stable", "chrome"},
		winPaths: []string{`%ProgramFiles%\Google\Chrome\Application\chrome.exe`, `%ProgramFiles(x86)%\Google\Chrome\Application\chrome.exe`,
			`%LocalAppData%\Google\Chrome\Application\chrome.exe`, `%ProgramFiles(x86)%\Microsoft\Edge\Application\msedge.exe`},
		macPaths:   []string{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", "/Applications/Chromium.app/Contents/MacOS/Chromium"},
		versionArg: []string{"--version"}, trust: true},
	// OpenSCAD renders the New 3D model page's files (cad.go). openscad.com is the
	// Windows console front end, so its output reaches the job log.
	{name: "openscad", cmds: []string{"openscad"},
		winPaths:   []string{`%ProgramFiles%\OpenSCAD\openscad.com`, `%ProgramFiles%\OpenSCAD\openscad.exe`, `%ProgramFiles(x86)%\OpenSCAD\openscad.com`},
		macPaths:   []string{"/Applications/OpenSCAD.app/Contents/MacOS/OpenSCAD"},
		versionArg: []string{"--version"}, trust: true},
}

// toolAliases maps the first word of a command to the tool that provides it.
var toolAliases = map[string]string{
	"go": "go", "gofmt": "go",
	"python": "python", "python3": "python", "py": "python", "pip": "python", "pip3": "python", "pytest": "python",
	"uv": "uv", "uvx": "uv",
	"node": "node", "npm": "node", "npx": "node", "yarn": "node",
	"gcc": "gcc", "g++": "gcc", "cc": "gcc",
	"git": "git", "zip": "zip",
	"chromium": "chromium", "chromium-browser": "chromium", "google-chrome": "chromium", "chrome": "chromium",
	"openscad": "openscad",
}

var (
	cmdSplitRe = regexp.MustCompile(`[;&|(){}\n]+`) // of a command without its quoted text (quotesOut)
	shellRunRe = regexp.MustCompile(`(^|[\s;&|(){}/])(sh|bash|dash|zsh)(\s+-[a-z]+)*\s+-[a-z]*c\s+$`)
	shellDocRe = regexp.MustCompile(`(^|[\s;&|(){}/])(sh|bash|dash|zsh)(\s+-[a-z]+)*\s*$`)
	hereDocRe  = regexp.MustCompile(`^<<-?[ \t]*(?:'([^'\n]+)'|"([^"\n]+)"|\\?([A-Za-z_][A-Za-z0-9_.+-]*))`) // see hereDocWord
	envAssign  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	versionRe  = regexp.MustCompile(`\d+(\.\d+)+`)
)

// quotesOut is a command line with every quoted text blanked out to x's, so that a bracket, a semicolon or a space in it
// does not count as one of the shell's. It has the length of cmd. What a shell runs all the same stays: "$(...)" and
// what is quoted for sh -c. A quote that nothing closes, or in a comment, is a character like any other.
func quotesOut(cmd string) string { return string(blankQuotes([]byte(cmd), 0)) }

// blankQuotes is quotesOut in place. deep counts commands inside quotes inside commands; past a few levels all is blanked.
func blankQuotes(b []byte, deep int) []byte {
	type hereDoc struct {
		word string // what ends it
		runs bool   // a shell reads it: sh <<EOF
	}
	var docs []hereDoc          // the here-documents that start behind this line
	unclosed := map[byte]bool{} // a quote, or '(', whose end was looked for once: a long text is not read to its end for each
	for i := 0; i < len(b); i++ {
		switch q := b[i]; {
		case q == '\\' && i+1 < len(b) && strings.IndexByte(`'"\;&|(){}`, b[i+1]) >= 0:
			b[i], b[i+1] = 'x', 'x' // find -exec ... \;
			i++
		case q == '#' && (i == 0 || strings.IndexByte(" \t\n;&|()", b[i-1]) >= 0):
			for i+1 < len(b) && b[i+1] != '\n' {
				i++
			}
		case q == '<' && !unclosed['<']:
			if m := hereDocRe.FindSubmatch(b[i:min(len(b), i+100)]); m != nil {
				docs = append(docs, hereDoc{hereDocWord(string(m[0])), shellDocRe.Match(b[max(0, i-80):i])})
				i += len(m[0]) - 1
			} else if bytes.HasPrefix(b[i:], []byte("<<<")) {
				i += 2
			}
		case q == '\n' && len(docs) > 0: // their text is no command
			for _, d := range docs {
				body, end := hereDocEnd(b, i+1, d.word)
				if end < 0 {
					unclosed['<'] = true
					break
				}
				if !d.runs {
					blank(b[i+1 : max(i+1, body-1)]) // its last line end stays
				}
				i = end
			}
			docs = nil
		case (q == '\'' || q == '"') && !unclosed[q]:
			end, runs := closingQuote(b, i, unclosed)
			if end < 0 {
				unclosed[q] = true
				continue
			}
			text, from := b[i+1:end], 0
			if deep < 4 && shellRunRe.Match(b[max(0, i-80):i]) {
				b[i], b[end] = '\n', '\n'
				blankQuotes(text, deep+1)
				i = end
				continue
			}
			for _, r := range runs { // the "$(...)" in it
				if deep >= 4 {
					break
				}
				blank(b[i+1+from : r[0]])
				blankQuotes(b[r[0]:r[1]], deep+1)
				from = r[1] - i - 1
			}
			blank(text[from:])
			i = end
		}
	}
	return b
}

// hereDocEnd finds the line that is word, behind any tabs, from the line that starts at b[at]: where it starts, and where
// it ends (its line end, or the end of b). Both are -1 when there is none.
func hereDocEnd(b []byte, at int, word string) (start, end int) {
	for at < len(b) {
		end = len(b)
		if n := bytes.IndexByte(b[at:], '\n'); n >= 0 {
			end = at + n
		}
		if string(bytes.TrimLeft(b[at:end], "\t")) == word {
			return at, end
		}
		at = end + 1
	}
	return -1, -1
}

func blank(b []byte) {
	for i := range b {
		b[i] = 'x'
	}
}

// closingQuote finds the end of the quoted text that starts at b[i], -1 when there is none, and where the commands of the
// "$(...)" in it stand.
func closingQuote(b []byte, i int, unclosed map[byte]bool) (end int, runs [][2]int) {
	q := b[i]
	for end = i + 1; end < len(b); end++ {
		switch {
		case b[end] == q:
			return end, runs
		case q == '"' && b[end] == '\\':
			end++
		case q == '"' && !unclosed['('] && b[end] == '$' && end+1 < len(b) && b[end+1] == '(':
			depth, k := 1, end+2
			for ; k < len(b) && depth > 0; k++ {
				switch b[k] {
				case '(':
					depth++
				case ')':
					depth--
				}
			}
			if depth > 0 {
				unclosed['('] = true
				continue
			}
			runs = append(runs, [2]int{end + 1, k}) // with its brackets
			end = k - 1
		}
	}
	return -1, nil
}

// commandWords splits a command line into its statements, and those into words. A quoted text is part of one word, with
// its quotes.
func commandWords(cmd string) (out [][]string) {
	plain, from := quotesOut(cmd), 0
	for _, cut := range append(cmdSplitRe.FindAllStringIndex(plain, -1), []int{len(plain), len(plain)}) {
		var words []string
		start := -1
		for i := from; i <= cut[0]; i++ {
			if i < cut[0] && strings.IndexByte(" \t\r\v\f", plain[i]) < 0 {
				if start < 0 {
					start = i
				}
			} else if start >= 0 {
				words = append(words, cmd[start:i])
				start = -1
			}
		}
		out = append(out, words)
		from = cut[1]
	}
	return out
}

// toolsInCommand lists the tools a shell command line starts, for routing it
// to a node that has them. Only the first word of each statement counts.
func toolsInCommand(cmd string) []string {
	seen := map[string]bool{}
	var out []string
	for _, words := range commandWords(cmd) {
		for len(words) > 0 && (envAssign.MatchString(words[0]) || words[0] == "sudo" || words[0] == "exec" || words[0] == "time" || words[0] == "&") {
			words = words[1:]
		}
		if len(words) == 0 {
			continue
		}
		w := strings.ToLower(filepath.Base(strings.ReplaceAll(strings.Trim(words[0], `"'`), `\`, "/")))
		w = strings.TrimSuffix(w, ".exe")
		if t := toolAliases[w]; t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// goNeedsCC finds a go command that calls a C compiler. It is wished for, not required: the command runs without one too
// (macOS needs none for race tests).
func goNeedsCC(cmd string) bool {
	for _, words := range commandWords(cmd) {
		cgo := false
		for len(words) > 0 && envAssign.MatchString(words[0]) {
			cgo = cgo || words[0] == "CGO_ENABLED=1"
			words = words[1:]
		}
		if len(words) > 0 && words[0] == "go" && (cgo || slices.Contains(words, "-race")) {
			return true
		}
	}
	return false
}

// shellArgv wraps a command line for the shell a node reports. A node that
// predates the inventory (Shell empty) keeps its old behaviour.
func shellArgv(h *Hello, command string) []string {
	return shellChainArgv(h, command)
}

// shellChainArgv runs the non-empty commands one after another and stops at the
// first failure, returning the exit code of the one that failed.
func shellChainArgv(h *Hello, cmds ...string) []string {
	var parts []string
	for _, c := range cmds {
		if c = strings.TrimSpace(c); c != "" {
			parts = append(parts, c)
		}
	}
	shell := shellSh
	if h != nil {
		switch {
		case h.Shell != "":
			shell = h.Shell
		case h.OS == "windows":
			shell = shellCmd
		}
	}
	switch shell {
	case shellPowerShell:
		script := powerShellChain(parts)
		return []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script}
	case shellCmd:
		return []string{"cmd", "/C", cmdSteps(parts)}
	default:
		return []string{"sh", "-c", shSteps(parts)}
	}
}

// onlyAnds says whether a command can stand in a chain of && as it is.
func onlyAnds(cmd string) bool {
	plain := strings.NewReplacer("&&", "", ">&", "").Replace(quotesOut(cmd))
	return !strings.Contains(plain, "||") && !strings.ContainsAny(plain, ";&\n#")
}

// shSteps runs the steps one after another in one sh, so that a "cd" or an activated environment in the setup still holds
// for the command, and ends with the exit code of the first that fails. A chain of && does that only when each step is a
// plain command: "setup && pytest || echo none" ends well when the setup failed, "setup && a; b" goes on with b, and a
// "set -e" does not count inside a chain.
func shSteps(parts []string) string {
	if len(parts) > 1 {
		// A here-document that a step leaves open would take the rest of the script, the test command included, as its
		// text, and end well.
		parts = slices.Clone(parts)
		for i := range parts[:len(parts)-1] {
			parts[i] = closeHereDocs(parts[i])
		}
	}
	if len(parts) < 2 || !slices.ContainsFunc(parts, func(p string) bool { return !onlyAnds(p) }) {
		return strings.Join(parts, " && ")
	}
	return strings.Join(parts, stopIfFailed)
}

// hereDocWord is the word that ends a here-document, from what hereDocRe matched.
func hereDocWord(start string) string {
	m := hereDocRe.FindStringSubmatch(start)
	return m[1] + m[2] + m[3]
}

// closeHereDocs adds the closing lines that a step's here-documents lack: sh ends them with the script, the step's
// author meant them to end with the step.
func closeHereDocs(step string) string {
	var open []string // the words still waited for, in order
	q := quotesOut(step)
	raw := strings.Split(q, "\n")
	for _, line := range raw {
		if len(open) > 0 {
			if strings.TrimLeft(line, "\t") == open[0] {
				open = open[1:]
			}
			continue
		}
		for i := 0; ; {
			n := strings.Index(line[i:], "<<")
			if n < 0 {
				break
			}
			i += n
			before := line[:i]
			if strings.HasPrefix(line[i:], "<<<") {
				i += 3
				continue
			}
			comment := strings.HasPrefix(before, "#") || strings.Contains(before, " #") || strings.Contains(before, "\t#")
			arithmetic := strings.Count(before, "((") > strings.Count(before, "))")
			if m := hereDocRe.FindStringSubmatch(line[i:]); m != nil && !comment && !arithmetic {
				open = append(open, hereDocWord(m[0]))
			}
			i += 2
		}
	}
	if len(open) == 0 {
		return step
	}
	return strings.TrimSuffix(step, "\n") + "\n" + strings.Join(open, "\n")
}

// stopIfFailed stands between two steps of a sh script.
const stopIfFailed = "\noutpost_rc=$?; [ $outpost_rc -eq 0 ] || exit $outpost_rc\n"

// cmdSteps is shSteps for cmd.exe, which knows brackets only: one in the text would end the group.
func cmdSteps(parts []string) string {
	out := slices.Clone(parts)
	for i, p := range out {
		if len(out) > 1 && !onlyAnds(p) && !strings.ContainsAny(p, "()\n") {
			out[i] = "(" + p + ")"
		}
	}
	return strings.Join(out, " && ")
}

// powerShellChain runs steps one after another in PowerShell 5.1, which has no &&, and whose -Command reports 0 or 1
// whatever a native program returned. After each step:
//   - A native program's exit code decides, when one ran. It is cleared before the step, so that it is never an earlier one's.
//   - $? decides for cmdlets, also after a native program that ended well. But 2>&1 on a native program makes an error
//     record of every line it writes to stderr, and $? false with exit code 0: those records do not count.
//
// A step that throws ends the script, and PowerShell itself reports 1.
func powerShellChain(steps []string) string {
	const (
		before = `$global:LASTEXITCODE = $null; $global:Error.Clear(); `
		after  = `; $__ok = $?; $__c = $global:LASTEXITCODE; if ($__c) { exit $__c }; ` +
			`if (-not $__ok -and ($null -eq $__c -or ($global:Error.Count -and $global:Error[0].FullyQualifiedErrorId -notlike 'NativeCommandError*'))) { exit 1 }; `
	)
	var b strings.Builder
	for _, s := range steps {
		b.WriteString(before + s + after)
	}
	return b.String() + "exit 0"
}

// nodeShell is the shell a node's exec jobs use on this OS.
func nodeShell() string {
	if runtime.GOOS != "windows" {
		return shellSh
	}
	if _, err := exec.LookPath("powershell.exe"); err == nil {
		return shellPowerShell
	}
	return shellCmd
}

// ---- node side ----

// toolchainDir holds what Outpost installed for exec jobs; Go goes to <dir>/go.
func (n *Node) toolchainDir() string { return filepath.Join(n.dataDir, "toolchains") }

func (n *Node) goBinDir() string { return filepath.Join(n.toolchainDir(), "go", "bin") }

// managedToolDirs are the folders holding tools Outpost installed (Go, Chromium,
// OpenSCAD), searched before PATH and put on PATH for exec jobs.
func (n *Node) managedToolDirs() []string {
	r := n.toolchainDir()
	return []string{n.goBinDir(), filepath.Join(r, "chromium", "bin"), filepath.Join(r, "chromium", "chrome-linux64"), filepath.Join(r, "chromium", "chrome-win64"),
		filepath.Join(r, "openscad", "bin"), filepath.Join(r, "openscad"), filepath.Join(r, "uv", "bin"), filepath.Join(r, "node", "bin"), filepath.Join(r, "gcc", "bin")}
}

type toolCache struct {
	mu   sync.Mutex
	list []ToolInfo
	at   time.Time
	late int                    // looks in a row in which a tool gave no answer in time: looked for again soon
	sent atomic.Pointer[string] // the list of the last hello, as JSON; not under mu, which is held while the tools are looked for
}

// told notes the list that the controller has been sent.
func (c *toolCache) told(list []ToolInfo) {
	b, _ := json.Marshal(list)
	s := string(b)
	c.sent.Store(&s)
}

// toolsNews looks for the tools again and reports whether the controller has yet to hear of a change. Two scans must not
// be compared with each other: the first of them, an hour after the last, sees the change already.
func (n *Node) toolsNews() bool {
	b, _ := json.Marshal(n.toolInventory(true))
	sent := n.tools.sent.Load()
	return sent == nil || string(b) != *sent
}

// toolInventory returns the tools found on this node, scanning at most once a
// minute unless force is set.
func (n *Node) toolInventory(force bool) []ToolInfo {
	n.tools.mu.Lock()
	defer n.tools.mu.Unlock()
	if !force && n.tools.list != nil && time.Since(n.tools.at) < time.Minute {
		return n.tools.list
	}
	list, late := detectTools(n.managedToolDirs(), n.toolchainDir(), n.tools.list)
	n.tools.list = list
	if n.tools.late++; !late {
		n.tools.late = 0
	}
	if t := n.pyLibsTool(n.tools.list); t != nil {
		n.tools.list = append(n.tools.list, *t)
	} else if hasTool(n.tools.list, "python") && hasTool(n.tools.list, "uv") && n.pyLibsConfined() {
		go n.fetchPyLibsIfExec() // a node that runs commands and has uv gets the packages before the first job asks
	}
	n.tools.at = time.Now()
	return n.tools.list
}

// detectTools looks for every known tool. extraDirs are searched before PATH;
// a tool found under managedDir (the toolchains folder) is flagged as installed by Outpost. One that gives no answer in
// time (late) stays as it was in the last look (was): a busy machine has not lost its Python.
func detectTools(extraDirs []string, managedDir string, was []ToolInfo) (out []ToolInfo, late bool) {
	out = []ToolInfo{}
	for _, spec := range toolSpecs {
		path, cmd := findTool(spec, extraDirs)
		if path == "" {
			continue
		}
		ver, ok, slow := toolVersionIn(toolVersionLimit, path, spec)
		if slow {
			late = true
			if i := slices.IndexFunc(was, func(t ToolInfo) bool { return t.Name == spec.name && t.Path == path }); i >= 0 {
				ver, ok = was[i].Version, true
			}
		}
		if !ok && !spec.trust {
			continue
		}
		out = append(out, ToolInfo{Name: spec.name, Cmd: cmd, Version: ver, Path: path,
			Managed: managedDir != "" && strings.HasPrefix(path, filepath.Clean(managedDir)+string(filepath.Separator))})
	}
	return out, late
}

func findTool(spec toolSpec, extraDirs []string) (path, cmd string) {
	// Tools Outpost installed win over the system's, whatever the command is called.
	for _, c := range spec.cmds {
		for _, d := range extraDirs {
			exts := []string{exeSuffix(runtime.GOOS)}
			if runtime.GOOS == "windows" && spec.name == "openscad" {
				exts = []string{".com", ".exe"} // the console front end prints to the job log
			}
			for _, x := range exts {
				p := filepath.Join(d, c+x)
				if st, err := os.Stat(p); err == nil && !st.IsDir() {
					return p, c
				}
			}
		}
	}
	for _, c := range spec.cmds {
		if p, err := exec.LookPath(c); err == nil {
			return p, c
		}
	}
	var extra []string
	switch runtime.GOOS {
	case "windows":
		extra = spec.winPaths
	case "darwin":
		extra = spec.macPaths
	}
	for _, p := range extra {
		p = os.ExpandEnv(strings.NewReplacer("%ProgramFiles%", "${ProgramFiles}", "%ProgramFiles(x86)%", "${ProgramFiles(x86)}", "%LocalAppData%", "${LocalAppData}").Replace(p))
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, strings.TrimSuffix(filepath.Base(p), ".exe")
		}
	}
	return "", ""
}

// versionInFile reports whether a tool's version is read from its program file instead of asking the program. Chrome and
// Edge on Windows do not know --version (before Chromium 157): they start as a browser, with a window, and stay.
func versionInFile(goos, tool string) bool { return goos == "windows" && tool == "chromium" }

// toolVersionLimit is how long a tool may take to say its version when the node looks for all of them, which holds up
// its start. A variable for the tests.
var toolVersionLimit = 4 * time.Second

// toolVersion checks a tool that was just unpacked. Its first start can take long: a slow disk, a virus scanner.
func toolVersion(path string, spec toolSpec) (string, bool) {
	ver, ok, _ := toolVersionIn(quickTool, path, spec)
	return ver, ok
}

// toolVersionIn runs the tool's version command. Python on Windows can be the
// Microsoft Store stub, which exits non-zero, so a failing run means "not usable". late: no answer within limit.
func toolVersionIn(limit time.Duration, path string, spec toolSpec) (ver string, ok, late bool) {
	if versionInFile(runtime.GOOS, spec.name) {
		ver, ok = programFileVersion(path)
		return ver, ok, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	b, err := runFresh(func() *exec.Cmd {
		probe := exec.CommandContext(ctx, path, spec.versionArg...)
		probe.Env = envNoSecrets(os.Environ())
		probe.WaitDelay = time.Second // a version command that leaves a child with its output must not hold the check
		return probe
	})
	if err == exec.ErrWaitDelay {
		err = nil // the command itself ended well; only a child of it still held the output
	}
	if err != nil {
		return "", false, ctx.Err() != nil
	}
	line := strings.SplitN(strings.TrimSpace(string(b)), "\n", 2)[0]
	if spec.name == "zip" { // `zip -v` starts with a copyright line
		if m := regexp.MustCompile(`(?i)this is zip (\d+(\.\d+)*)`).FindStringSubmatch(string(b)); m != nil {
			return m[1], true, false
		}
	}
	return versionRe.FindString(line), true, false
}

// execEnv is the environment for exec jobs: the process environment plus the Go
// that Outpost installed on PATH, and cache folders when the service has no HOME.
func (n *Node) execEnv() []string {
	env := envNoSecrets(os.Environ()) // a command without a sandbox still does not get the owner's tokens and keys
	var dirs []string
	for _, d := range n.managedToolDirs() {
		if st, err := os.Stat(d); err == nil && st.IsDir() && !n.yieldsToSystem(d) {
			dirs = append(dirs, d)
		}
	}
	if len(dirs) > 0 {
		env = append(env, "PATH="+strings.Join(dirs, string(os.PathListSeparator))+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	if _, err := os.UserCacheDir(); err != nil && os.Getenv("GOCACHE") == "" {
		env = append(env, "GOCACHE="+filepath.Join(n.toolchainDir(), "gocache"))
	}
	if os.Getenv("GOPATH") == "" {
		if _, err := os.UserHomeDir(); err != nil {
			env = append(env, "GOPATH="+filepath.Join(n.toolchainDir(), "gopath"))
		}
	}
	return append(env, pythonOutputEnv(runtime.GOOS)...)
}

// pythonOutputEnv makes Python on Windows use UTF-8 as it does elsewhere. Into a pipe it prints in the system's old code
// page there, and a program that prints a check mark or an emoji ends with a UnicodeEncodeError. PYTHONUTF8 and not
// PYTHONIOENCODING, which would leave a program that reads what another one prints with the old code page.
func pythonOutputEnv(goos string) []string {
	if goos != "windows" || os.Getenv("PYTHONIOENCODING") != "" || os.Getenv("PYTHONUTF8") != "" {
		return nil
	}
	return []string{"PYTHONUTF8=1"}
}

// toolsAgainIn is the time until the next look for the tools.
func (n *Node) toolsAgainIn() time.Duration {
	n.tools.mu.Lock()
	defer n.tools.mu.Unlock()
	if n.tools.late == 0 {
		return time.Hour
	}
	return min(time.Hour, time.Minute<<min(n.tools.late-1, 6)) // one that never answers must not keep the node busy
}

// toolsLoop rescans the tools every hour and tells the controller about changes.
func (n *Node) toolsLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(n.toolsAgainIn()):
			if n.toolsNews() {
				n.resendHello()
			}
		}
	}
}

// toolSwapWait is how long a new version waits for the commands that may be using the old one. The controller gives an
// install it needs for a task five minutes (autoToolWait), with the download. A variable for the tests.
var toolSwapWait = 90 * time.Second

// swapTool puts the unpacked tool in the place of the old one. A command that is running may be using that: a Go build
// starts its compiler again and again, and would meet the one of another version.
func (n *Node) swapTool(fresh, final, old string) error {
	os.RemoveAll(old)
	_, err := os.Stat(final)
	if err != nil {
		return os.Rename(fresh, final)
	}
	for end := time.Now().Add(toolSwapWait); !n.toolUse.TryLock(); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(end) {
			return fmt.Errorf("commands were running on this node all the time, and one of them may use the version that is installed: try again later")
		}
	}
	defer n.toolUse.Unlock()
	if err := os.Rename(final, old); err != nil {
		return fmt.Errorf("replace the old version: %w", err)
	}
	if err := os.Rename(fresh, final); err != nil {
		os.Rename(old, final)
		return err
	}
	os.RemoveAll(old)
	return nil
}

// installToolchain downloads a toolchain archive from the controller, unpacks it
// beside the old one and swaps it in once `go version` runs.
func (n *Node) installToolchain(ti ToolInstall) {
	const op = "toolchain"
	fail := func(format string, a ...any) {
		msg := fmt.Sprintf(format, a...)
		log.Printf("toolchain %s %s: %s", ti.Tool, ti.Version, msg)
		n.opStatus(op, ti.Tool, "failed", 0, ti.Bytes, msg)
	}
	if ti.Tool != "go" {
		n.installTool(ti)
		return
	}
	n.toolMu.Lock()
	defer n.toolMu.Unlock()
	if !validName(ti.Version) || !validName(ti.Archive) || strings.ContainsAny(ti.Archive, `/\`) {
		fail("bad toolchain request")
		return
	}
	root := n.toolchainDir()
	if err := os.MkdirAll(root, 0o755); err != nil {
		fail("%v", err)
		return
	}
	archive := filepath.Join(root, ti.Archive)
	n.opStatus(op, ti.Tool, "downloading", 0, ti.Bytes, "")
	err := n.fetchFile("/v1/toolchain/"+ti.Tool+"/"+ti.Archive, archive, ti.SHA256, ti.Bytes, func(d int64) {
		n.opStatus(op, ti.Tool, "downloading", d, ti.Bytes, "")
	})
	if err != nil {
		fail("%s", withDefenderHint("download: "+err.Error(), n.dataDir))
		return
	}
	n.opStatus(op, ti.Tool, "installing", ti.Bytes, ti.Bytes, "")
	stage := filepath.Join(root, ".go-new")
	os.RemoveAll(stage)
	if strings.HasSuffix(ti.Archive, ".zip") {
		err = extractZip(archive, stage)
	} else {
		err = extractTarGz(archive, stage)
	}
	os.Remove(archive)
	if err != nil {
		os.RemoveAll(stage)
		fail("extract: %v", err)
		return
	}
	// The official archives hold one top-level "go" folder.
	bin := filepath.Join(stage, "go", "bin", "go"+exeSuffix(runtime.GOOS))
	ver, ok := toolVersion(bin, toolSpecs[0])
	if !ok {
		os.RemoveAll(stage)
		fail("the unpacked go does not run on this node")
		return
	}
	final := filepath.Join(root, "go")
	err = n.swapTool(filepath.Join(stage, "go"), final, filepath.Join(root, ".go-old"))
	os.RemoveAll(stage)
	if err != nil {
		fail("%v", err)
		return
	}
	log.Printf("go %s installed at %s", ver, final)
	n.toolInventory(true)
	n.opStatus(op, ti.Tool, "done", ti.Bytes, ti.Bytes, "")
	n.resendHello()
}
