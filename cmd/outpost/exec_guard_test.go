package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Job spec J-10 (Fable review): work that runs a command on a node must pick the node through execNodesFor or
// execNodesForOwner, which apply the sandbox rules for plain users and unattended tasks. The raw execNodes() list is
// only for counting, describing and listing. This test finds every call of execNodes() and fails for a caller that is
// not on the list below, so a new caller has to be read and added on purpose (the review found one that was not).
var execNodesCallers = map[string]string{
	"execNodesFor":      "the filter itself",
	"execNodesForOwner": "the filter itself",
	"noExecNote":        "only asks whether any node exists, to word a message",
	"toolsPrompt":       "describes the nodes to the planner, runs nothing",
	"workerCounts":      "a count for the page",
	"langs":             "lists languages; replaced by execNodesForOwner when the code belongs to a chat",
	"(package level)":   "the setting offers ask whether any node allows commands",
}

func TestExecNodesIsOnlyCalledWhereItIsFiltered(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	found := map[string][]string{}
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			name := "(package level)"
			if fd, ok := d.(*ast.FuncDecl); ok {
				name = fd.Name.Name
			}
			ast.Inspect(d, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "execNodes" && len(call.Args) == 0 {
					found[name] = append(found[name], f)
				}
				return true
			})
		}
	}
	if len(found) == 0 {
		t.Fatal("found no call of execNodes(); the scan is broken")
	}
	var names []string
	for n := range found {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if n == "execNodes" { // the helper's own definition is a FuncDecl, not a call
			continue
		}
		if _, ok := execNodesCallers[n]; !ok {
			t.Errorf("%s (%s) calls execNodes() directly: use execNodesFor or execNodesForOwner so plain users and unattended work get the sandbox rules, or add it to execNodesCallers with the reason", n, strings.Join(found[n], ", "))
		}
	}
	for n := range execNodesCallers {
		if _, ok := found[n]; !ok {
			t.Errorf("execNodesCallers lists %s but it no longer calls execNodes(); remove it", n)
		}
	}
}
