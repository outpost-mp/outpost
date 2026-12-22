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
// execNodesForOwner, which apply the sandbox rules for plain users and unattended tasks. The raw list is only for
// counting, describing and listing. This test finds every place that can get the raw list and fails for one that is
// not on the list below, so a new caller has to be read and added on purpose (the review found one that was not).
//
// The raw list has three spellings: execNodes(), execNodesSplit() (its first result is the same list) and
// execNodesFor(nil) (a nil task is not filtered). The first two are allowed only for the callers below, named as
// file:function so that a second function of the same name in another file is not let through; the third is never
// allowed.
var execNodesCallers = map[string]string{
	"unattended.go:execNodesFor":          "the filter itself",
	"unattended.go:execNodesForOwner":     "the filter itself",
	"tasks_calls.go:execNodes":            "the raw list itself, made from execNodesSplit",
	"unattended.go:noExecNote":            "only asks whether any node exists and which pool memory, to word a message",
	"controller_toolchain.go:toolsPrompt": "describes the nodes to the planner, runs nothing",
	"tasks_calls.go:workerCounts":         "a count for the page",
	"chat_run.go:langs":                   "lists languages; replaced by execNodesForOwner when the code belongs to a chat",
	"setting_offers.go:(package level)":   "the setting offers ask whether any node allows commands",
}

// rawExecNodeCalls reads one source file and returns the functions (as file:function) that call execNodes() or
// execNodesSplit(), and the places that call execNodesFor with a literal nil.
func rawExecNodeCalls(t *testing.T, file string, src []byte) (callers map[string]bool, nilTask []string) {
	t.Helper()
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	callers = map[string]bool{}
	for _, d := range parsed.Decls {
		name := file + ":(package level)"
		if fd, ok := d.(*ast.FuncDecl); ok {
			name = file + ":" + fd.Name.Name
		}
		ast.Inspect(d, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			fn := ""
			switch f := call.Fun.(type) {
			case *ast.SelectorExpr:
				fn = f.Sel.Name
			case *ast.Ident:
				fn = f.Name
			}
			switch fn {
			case "execNodes", "execNodesSplit":
				if len(call.Args) == 0 {
					callers[name] = true
				}
			case "execNodesFor":
				if len(call.Args) == 1 {
					if id, ok := call.Args[0].(*ast.Ident); ok && id.Name == "nil" {
						nilTask = append(nilTask, fset.Position(call.Pos()).String())
					}
				}
			}
			return true
		})
	}
	return callers, nilTask
}

func TestExecNodesIsOnlyCalledWhereItIsFiltered(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	found := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		callers, nilTask := rawExecNodeCalls(t, f, src)
		for n := range callers {
			found[n] = true
		}
		for _, pos := range nilTask {
			t.Errorf("%s: execNodesFor(nil) returns the unfiltered list; pass the task, or use execNodesForOwner", pos)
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
		if _, ok := execNodesCallers[n]; !ok {
			t.Errorf("%s gets the raw exec node list (execNodes or execNodesSplit): use execNodesFor or execNodesForOwner so plain users and unattended work get the sandbox rules, or add it to execNodesCallers with the reason", n)
		}
	}
	for n := range execNodesCallers {
		if !found[n] {
			t.Errorf("execNodesCallers lists %s but it no longer gets the raw exec node list; remove it", n)
		}
	}
}

// GB-2: the scan sees every spelling of the raw list, and names a caller by file and function.
func TestExecNodesGuardSeesEverySpelling(t *testing.T) {
	src := []byte(`package main

var table = []func(c *Controller) bool{func(c *Controller) bool { return len(c.execNodes()) == 0 }}

func (c *Controller) plain() []string { return c.execNodes() }
func (c *Controller) split() []string { ids, _ := c.execNodesSplit(); return ids }
func (c *Controller) nilTask() []string { return c.execNodesFor(nil) }
func (c *Controller) fine(t *Task) []string { return c.execNodesFor(t) }
func (c *Controller) langs() []string { return c.execNodes() }
`)
	callers, nilTask := rawExecNodeCalls(t, "new.go", src)
	var got []string
	for n := range callers {
		got = append(got, n)
		if _, ok := execNodesCallers[n]; ok {
			t.Errorf("%s in a new file is allowed by the list", n)
		}
	}
	sort.Strings(got)
	if want := "new.go:(package level) new.go:langs new.go:plain new.go:split"; strings.Join(got, " ") != want {
		t.Errorf("raw list callers: %v, want %s", got, want)
	}
	if len(nilTask) != 1 || !strings.HasPrefix(nilTask[0], "new.go:7:") {
		t.Errorf("execNodesFor(nil): %v, want the one call on line 7", nilTask)
	}
}
