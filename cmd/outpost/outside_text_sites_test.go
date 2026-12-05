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

// J-13: every place that fetches text an outsider may have written must mark the answer, hold the plan
// or tag the document as coming from a link. The behaviour tests in tainted_answers_test.go cover the
// paths one by one; this test fails when a new fetch call or fetch helper appears that nobody marked.

// fetchers return outside text to their caller.
var outsideFetchers = []string{"fetchPageText", "fetchURLDoc", "fetchYouTubeDoc", "webContext"}

// A caller must contain one of these (the mark, the plan hold, or the "web" flag sent to the page).
var outsideMarks = []string{".taint()", "plannerWebHold", `"web": true`}

// Callers that are fine without a mark, each with the reason.
var outsideCallerAllow = map[string]string{
	"fetchURLDoc":   "helper chain: its caller, handleChatDocURL, sends web:true",
	"webContext":    "helper chain: calls fetchPageText for its own callers, which mark",
	"cadFetch":      "3D page: the page text only reaches a model that writes OpenSCAD, run by the render sandbox; no tool calls or plans",
	"fetchPageText": "defined here",
}

// Functions that open a connection to an outside address. A new one must be added here after its
// callers are checked above.
var outsideNetFuncs = map[string]bool{
	"fetchPageText": true, "fetchURLDoc": true, "fetchYouTubeDoc": true, "ytGet": true,
}

func TestOutsideTextFetchSitesAreMarked(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	fset := token.NewFileSet()
	var problems []string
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
		netFile := f == "weblookup.go" || f == "chat_docs_url.go" || f == "chat_docs_youtube.go"
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			body := string(src[fset.Position(fn.Body.Pos()).Offset:fset.Position(fn.Body.End()).Offset])
			// 1. a function that opens a connection in the fetch files must be a known helper
			if netFile && (strings.Contains(body, "webClient(") || strings.Contains(body, ".Do(")) && !outsideNetFuncs[fn.Name.Name] {
				problems = append(problems, f+": "+fn.Name.Name+" opens a connection but is not in outsideNetFuncs")
			}
			// 2. a caller of a fetcher must mark, or be allowed
			called := ""
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := ""
				switch x := call.Fun.(type) {
				case *ast.Ident:
					name = x.Name
				case *ast.SelectorExpr:
					name = x.Sel.Name
				}
				for _, fe := range outsideFetchers {
					if name == fe && called == "" {
						called = fe
					}
				}
				return true
			})
			if called == "" || outsideCallerAllow[fn.Name.Name] != "" {
				continue
			}
			marked := false
			for _, m := range outsideMarks {
				if strings.Contains(body, m) {
					marked = true
				}
			}
			if !marked {
				problems = append(problems, f+": "+fn.Name.Name+" calls "+called+" but never marks the text as outside")
			}
		}
	}
	sort.Strings(problems)
	for _, p := range problems {
		t.Error(p)
	}
}
