package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The second half of the access table: testdata/access_tools.txt says who may use each chat tool, typed command,
// MCP tool and CLI command. A new one fails this test until it has a line.

const accessToolsFile = "testdata/access_tools.txt"

type toolLine struct{ rule, kind, name string }

func readAccessTools(t *testing.T) []toolLine {
	t.Helper()
	b, err := os.ReadFile(accessToolsFile)
	if err != nil {
		t.Fatal(err)
	}
	rules := map[string][]string{"tool": {"owner", "admin", "task"}, "command": {"owner", "admin"}, "mcp": {"account"}, "cli": {"none", "chat", "run", "full", "admin"}}
	var out []toolLine
	seen := map[string]bool{}
	for n, line := range strings.Split(string(b), "\n") {
		line, _, _ = strings.Cut(line, "#")
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) != 3 || !slices.Contains(rules[f[1]], f[0]) {
			t.Fatalf("%s line %d: want a rule, a kind and a name (the rules of each kind are at the top of the file)", accessToolsFile, n+1)
		}
		if seen[f[1]+" "+f[2]] {
			t.Fatalf("%s line %d: %s %s is listed twice", accessToolsFile, n+1, f[1], f[2])
		}
		seen[f[1]+" "+f[2]] = true
		out = append(out, toolLine{f[0], f[1], f[2]})
	}
	return out
}

// toolNamesInCode finds every tool a model can be offered: the tool definitions and the constants that name tools.
func toolNamesInCode(t *testing.T) map[string]bool {
	t.Helper()
	defs := regexp.MustCompile(`\{Name: +"([a-z_0-9]+)", +Description`)
	consts := regexp.MustCompile(`\b((?:tool|act)[A-Z][A-Za-z0-9]*|connAllTools) += +"([a-z_0-9]+)"`)
	out := map[string]bool{}
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range defs.FindAllStringSubmatch(string(b), -1) {
			out[m[1]] = true
		}
		for _, m := range consts.FindAllStringSubmatch(string(b), -1) {
			if !strings.HasSuffix(m[1], "Prefix") {
				out[m[2]] = true
			}
		}
	}
	for name := range clusterToolDefs {
		out[name] = true
	}
	if len(out) < 30 {
		t.Fatalf("found only %d tools; the scan is broken", len(out))
	}
	return out
}

func TestAccessToolsTable(t *testing.T) {
	lines := readAccessTools(t)
	listed := map[string]map[string]string{"tool": {}, "command": {}, "mcp": {}, "cli": {}}
	for _, l := range lines {
		listed[l.kind][l.name] = l.rule
	}
	inCode := map[string]map[string]bool{"tool": toolNamesInCode(t), "command": {}, "mcp": {}, "cli": {}}
	inCode["tool"]["mcp_*"] = true // the tools of connectors, named by the connector
	for _, cmd := range chatCommands {
		inCode["command"][cmd.Name] = true
		if want := map[bool]string{true: "admin", false: "owner"}[cmd.Admin]; listed["command"][cmd.Name] != "" && listed["command"][cmd.Name] != want {
			t.Errorf("/%s: the table says %q, the command list says %q", cmd.Name, listed["command"][cmd.Name], want)
		}
	}
	for _, m := range mcpTools() {
		inCode["mcp"][m["name"].(string)] = true
	}
	for name, subs := range cliCommands {
		if len(subs) == 0 {
			inCode["cli"][name] = true
		}
		for _, s := range subs {
			inCode["cli"][name+"."+s] = true
		}
	}
	for kind, names := range inCode {
		for name := range names {
			if listed[kind][name] == "" {
				t.Errorf("%s %s has no line in %s: add one that says who may use it", kind, name, accessToolsFile)
			}
		}
		for name := range listed[kind] {
			if !names[name] {
				t.Errorf("%s lists %s %s, which the code does not have any more: remove the line", accessToolsFile, kind, name)
			}
		}
	}

	// The admin lines, held against the code: an ordinary account's chat is neither offered such a tool nor
	// can it run one, and a typed admin command is refused.
	c, _ := shareFixture(t)
	c.chats = map[string]*Chat{"cA": {ID: "cA", Owner: adminID}, "cB": {ID: "cB", Owner: "uB"}}
	admin, plain := c.newClusterTools("cA", true, ""), c.newClusterTools("cB", true, "")
	if admin == nil || plain == nil {
		t.Fatal("no tools for the fixture's chats")
	}
	for name, rule := range listed["tool"] {
		if rule != "admin" {
			continue
		}
		if slices.Contains(plain.names(), name) {
			t.Errorf("%s is offered in an ordinary account's chat; the table says admin", name)
		}
		if _, known := clusterToolDefs[name]; known || name == actLoadModel || name == actUnload {
			if out, ok := plain.exec(t.Context(), name, map[string]any{"node": "n1", "model": "m", "server": "s", "command": "id"}); ok {
				t.Errorf("%s run for an ordinary account: ok=%v %q", name, ok, out)
			}
		}
	}
	for _, name := range []string{actLoadModel, actUnload} {
		if !slices.Contains(admin.names(), name) {
			t.Errorf("%s is not offered to an admin", name)
		}
	}
	r := newReq("POST", "/api/chats/cB/command")
	c.withUser(r, c.users[1]) // uB, typing in their own chat
	for name, rule := range listed["command"] {
		out := c.runCommand(r, c.chats["cB"], "/"+name+" x on y")
		if refused := strings.Contains(out, "Only an admin") || strings.Contains(out, "only in an admin's own chat"); refused != (rule == "admin") {
			t.Errorf("/%s typed by an ordinary account: %q; the table says %s", name, out, rule)
		}
	}
	// Every MCP tool is behind the route's rule.
	if ru := readAccessTable(t)["POST /mcp"]; ru.base != "mcp" {
		t.Errorf("POST /mcp has rule %q; the MCP tools are listed under that rule", ru.base)
	}
}
