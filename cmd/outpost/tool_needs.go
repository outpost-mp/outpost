package main

// What a project needs on the node that runs its commands, beyond the first word of each command: the tools that the
// script behind "sh check.sh" or "make test" starts, and the version of a language that a file of the project asks for
// (go.mod, .nvmrc, ...). A node that has them is preferred, and Go, Node.js and uv are installed or brought up to date
// where no node does. When that fails the command still runs, and the task's log says what is missing.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// toolWant is the version of a tool that a project asks for, as the oldest that will do.
type toolWant struct {
	tool, version string
	file          string // the project's file that says so
}

var (
	goModGoRe   = regexp.MustCompile(`(?m)^(?:go[ \t]+|toolchain[ \t]+go)(\d+(?:\.\d+)*[a-z0-9]*)[ \t]*(?://.*)?\r?$`)
	plainVerRe  = regexp.MustCompile(`^\s*(?:[a-z]*[-=^~>v]*\s*)?(\d+(?:\.\d+)*)`) // "v22.3", ">=20", "^22", "node-22"
	pyRequireRe = regexp.MustCompile(`(?m)^\s*requires-python\s*=\s*["'][^"'\d]*>=\s*(\d+(?:\.\d+)*)`)
	shellWordRe = regexp.MustCompile(`(?m)(^|[;&|(){}])[ \t]*(?:(?:if|elif|then|else|do|while|until|!|@|-)[ \t]*)+([^\s=]*)`)
	raceWordRe  = regexp.MustCompile(`(^|[^A-Za-z])race([^A-Za-z]|$)`)
	recipeRe    = regexp.MustCompile(`(?m)^\t.*$`)
	shCommentRe = regexp.MustCompile(`(?m)^[ \t]*#.*$`)
)

// smallProjectFile reads one of the project's own settings files; "" when it is missing or no plain, small file.
func smallProjectFile(repo, rel string) string {
	p, err := safeJoin(repo, rel)
	if err != nil {
		return ""
	}
	f, err := openPlainFile(p, 256<<10)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 256<<10))
	if err != nil {
		return ""
	}
	return string(b)
}

// projectToolVersions reads the versions of languages the project's files ask for.
func projectToolVersions(repo string) []toolWant {
	var out []toolWant
	add := func(tool, version, file string) {
		if version == "" {
			return
		}
		for i := range out {
			if out[i].tool == tool {
				if compareVersions(version, out[i].version) > 0 {
					out[i].version, out[i].file = version, file
				}
				return
			}
		}
		out = append(out, toolWant{tool, version, file})
	}
	first := func(re *regexp.Regexp, s string) string {
		if m := re.FindStringSubmatch(s); m != nil {
			return m[1]
		}
		return ""
	}
	for _, f := range listRepo(repo) { // a repository can hold more than one Go module
		if path.Base(f.Path) != "go.mod" && f.Path != "go.work" {
			continue
		}
		if slices.ContainsFunc(strings.Split(f.Path, "/"), func(d string) bool { return d == "testdata" || d == "vendor" || d == "node_modules" }) {
			continue
		}
		for _, m := range goModGoRe.FindAllStringSubmatch(smallProjectFile(repo, f.Path), -1) {
			add("go", m[1], f.Path)
		}
	}
	for _, f := range []string{".nvmrc", ".node-version"} {
		add("node", first(plainVerRe, smallProjectFile(repo, f)), f)
	}
	var pkg struct {
		Engines struct {
			Node string `json:"node"`
		} `json:"engines"`
	}
	if json.Unmarshal([]byte(smallProjectFile(repo, "package.json")), &pkg) == nil {
		add("node", first(plainVerRe, pkg.Engines.Node), "package.json")
	}
	add("python", first(plainVerRe, smallProjectFile(repo, ".python-version")), ".python-version")
	add("python", first(pyRequireRe, smallProjectFile(repo, "pyproject.toml")), "pyproject.toml")
	return out
}

// scriptTools lists the tools started by the project's own scripts that a command runs: "sh testing/all.sh",
// "./check.sh", "make test", and by the scripts those run. It does not follow what runs when, so it says what may be needed.
func scriptTools(repo, cmd string) []string {
	return scriptToolsIn(repo, cmd, raceWordRe.MatchString(cmd), map[string]bool{})
}

// scriptToolsIn is scriptTools without the files in seen; race tells that the command asks for race tests.
func scriptToolsIn(repo, cmd string, race bool, seen map[string]bool) []string {
	var out []string
	for _, seg := range cmdSplitRe.Split(cmd, -1) {
		words := strings.Fields(seg)
		for len(words) > 0 && envAssign.MatchString(words[0]) {
			words = words[1:]
		}
		if len(words) == 0 {
			continue
		}
		var files []string
		switch w := words[0]; {
		case w == "make" || w == "gmake":
			files = []string{"GNUmakefile", "Makefile", "makefile"}
		case w == "sh" || w == "bash" || w == "dash" || w == "zsh":
			for _, a := range words[1:] {
				if !strings.HasPrefix(a, "-") {
					files = []string{a}
					break
				}
			}
		case strings.Contains(w, "/"):
			files = []string{w}
		}
		for _, f := range files {
			f = strings.Trim(f, `"'`)
			text := ""
			if f = path.Clean(f); !filepath.IsAbs(f) && !seen[f] && len(seen) < 20 {
				seen[f] = true
				text = smallProjectFile(repo, f)
			}
			if text == "" || strings.Contains(text, "\x00") {
				continue
			}
			if len(files) > 1 { // a makefile: only the lines of its recipes are commands
				text = strings.Join(recipeRe.FindAllString(text, -1), "\n")
			}
			text = shellWordRe.ReplaceAllString(shCommentRe.ReplaceAllString(text, ""), "$1 $2")
			found := append(toolsInCommand(text), scriptToolsIn(repo, text, race, seen)...)
			if goNeedsCC(text) || race && strings.Contains(text, "-race") && slices.Contains(found, "go") {
				found = append(found, "gcc") // "sh check.sh race": the script passes the option on in a variable
			}
			for _, t := range found {
				if !slices.Contains(out, t) {
					out = append(out, t)
				}
			}
			break
		}
	}
	return out
}

// toolVersionOn is the version of a tool on a node; ok is false when the node does not have it. A node of an old Outpost
// version does not say what it has: ok with no version.
func (c *Controller) toolVersionOn(id, tool string) (version string, ok bool) {
	tools, known := c.nodeTools(id)
	if !known {
		return "", true
	}
	i := slices.IndexFunc(tools, func(t ToolInfo) bool { return t.Name == tool })
	if i < 0 {
		return "", false
	}
	return tools[i].Version, true
}

// hasVersion reports whether a node has a tool in this version or a newer one ("" is any). A version the node could not
// read counts as good enough.
func (c *Controller) hasVersion(id, tool, version string) bool {
	have, ok := c.toolVersionOn(id, tool)
	return ok && (version == "" || have == "" || compareVersions(have, version) >= 0)
}

// nodesForCommand narrows execs to the nodes that can run a task's command, after installing what Outpost can install.
// None: missing names the tools the command starts with that no node has. What only a script of the project starts, or a
// version that no node has, does not keep the command from running.
func (c *Controller) nodesForCommand(ctx context.Context, t *Task, execs []string, cmd string) (nodes []string, missing string) {
	need := toolsInCommand(cmd)
	nodes = execs
	if len(need) > 0 {
		if nodes = c.execNodesWithAuto(ctx, t, execs, need); len(nodes) == 0 {
			return nil, c.missingToolsNote(execs, need)
		}
	}
	repo := t.repoDir()
	used := slices.Clone(need)
	wished := scriptTools(repo, cmd)
	if goNeedsCC(cmd) {
		wished = append(wished, "gcc")
	}
	for _, tool := range wished {
		if slices.Contains(used, tool) {
			continue
		}
		used = append(used, tool)
		if autoInstallTools[tool] {
			c.autoInstallTool(ctx, t, nodes, tool, "", true)
		}
		if with := c.execNodesWith(nodes, []string{tool}); len(with) > 0 {
			nodes = with
		} else if ctx.Err() == nil {
			t.logOnce("warn", "The command also uses %s, which no node that runs it has. That part may fail.", tool)
		}
	}
	for _, w := range projectToolVersions(repo) {
		if ctx.Err() != nil || !slices.Contains(used, w.tool) {
			continue
		}
		with := c.nodesWithVersion(nodes, w)
		if len(with) == 0 && autoInstallTools[w.tool] {
			c.updateToolFor(ctx, t, nodes, w)
			with = c.nodesWithVersion(nodes, w)
		}
		if len(with) > 0 {
			nodes = with
			continue
		}
		if ctx.Err() == nil {
			have, _ := c.toolVersionOn(nodes[0], w.tool)
			t.logOnce("warn", "%s asks for %s %s, and the newest on a node that runs commands is %s.%s", w.file, toolName(w.tool), w.version, c.newestOn(nodes, w.tool, have), oldToolHint(w.tool))
		}
	}
	return nodes, ""
}

func (c *Controller) nodesWithVersion(nodes []string, w toolWant) []string {
	var out []string
	for _, id := range nodes {
		if c.hasVersion(id, w.tool, w.version) {
			out = append(out, id)
		}
	}
	return out
}

func (c *Controller) newestOn(nodes []string, tool, best string) string {
	for _, id := range nodes {
		if v, ok := c.toolVersionOn(id, tool); ok && compareVersions(v, best) > 0 {
			best = v
		}
	}
	return best
}

func toolName(tool string) string {
	if n := installableTools[tool]; n != "" {
		return n
	}
	if tool == "python" {
		return "Python"
	}
	return tool
}

// oldToolHint says what still works with a version that is too old.
func oldToolHint(tool string) string {
	switch tool {
	case "go":
		return " Go downloads the right one for each task then, if the command has the network."
	case "python":
		return " Commands that start with uv (uv venv, uv run) get the right one by themselves."
	}
	return ""
}

// updateToolFor brings a tool of a node up to the version that a project asks for. It is tried once per task: what
// failed does not change between two test runs, and waiting for it again would hold up each of them.
func (c *Controller) updateToolFor(ctx context.Context, t *Task, nodes []string, w toolWant) {
	// A copy that Outpost installed is replaced before a node gets one beside its own.
	order := slices.Clone(nodes)
	slices.SortStableFunc(order, func(a, b string) int {
		switch own := c.ownsTool(a, w.tool); {
		case own == c.ownsTool(b, w.tool):
			return 0
		case own:
			return -1
		}
		return 1
	})
	c.autoInstallTool(ctx, t, order, w.tool, w.version, true)
}

func (c *Controller) ownsTool(id, tool string) bool {
	tools, _ := c.nodeTools(id)
	return slices.ContainsFunc(tools, func(t ToolInfo) bool { return t.Name == tool && t.Managed })
}

// toolTold notes key for the task and reports whether it was noted before.
func (t *Task) toolTold(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	told := t.toolTried[key]
	if t.toolTried == nil {
		t.toolTried = map[string]bool{}
	}
	t.toolTried[key] = true
	return told
}

// logOnce logs a line that would be the same for every command of the task.
func (t *Task) logOnce(level, format string, a ...any) {
	if line := fmt.Sprintf(format, a...); !t.toolTold(line) {
		t.logf(level, "%s", line)
	}
}

// autoInstallable reports whether Outpost has a build of the tool for a node's system.
func autoInstallable(tool, goos, goarch string) bool {
	switch tool {
	case "go":
		return true
	case "uv":
		return uvPins[goos+"/"+goarch].file != ""
	case "node":
		return nodeJSPins[goos+"/"+goarch].file != ""
	case "gcc":
		return zigPins[goos+"/"+goarch].file != ""
	}
	return toolPlatformOK(tool, goos, goarch) == nil
}
