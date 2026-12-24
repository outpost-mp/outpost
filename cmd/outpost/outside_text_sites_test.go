package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// J-13: every place that fetches text an outsider may have written must mark the answer, hold the plan
// or tag the document as coming from a link. The behaviour tests in tainted_answers_test.go cover the
// paths one by one; this test fails when a new fetch call or fetch helper appears that nobody marked.

// fetchers return outside text to their caller.
var outsideFetchers = []string{"fetchPageText", "fetchWebPage", "fetchWebPageMax", "chatPageFetch", "resultPageFetch", "fetchURLDoc", "fetchYouTubeDoc", "webContext", "webSearch"}

// A caller must contain one of these (the mark, the plan hold, or the "web" flag sent to the page).
var outsideMarks = []string{".taint()", "plannerWebHold", `"web": true`}

// Callers that are fine without a mark, each with the reason.
var outsideCallerAllow = map[string]string{
	"fetchURLDoc":         "helper chain: its caller, handleChatDocURL, sends web:true",
	"webContext":          "helper chain: calls fetchPageText for its own callers, which mark",
	"cadFetch":            "3D page: the page text only reaches a model that writes OpenSCAD, run by the render sandbox; no tool calls or plans",
	"cadSearch":           "3D page, as cadFetch",
	"fetchWebPage":        "helper chain: fetchWebPageMax with the usual limits",
	"realResultPageFetch": "what resultPageFetch is; readResults marks",
	"fetchPageText":       "helper chain: hands the page of fetchWebPage to its own callers, which mark",
}

// Functions that open a connection to an outside address. A new one must be added here after its
// callers are checked above.
var outsideNetFuncs = map[string]bool{
	"fetchWebPageMax": true, "fetchURLDoc": true, "fetchYouTubeDoc": true, "ytGet": true,
	"searxSearch": true, "mojeekSearch": true, "ddgSearch": true, "braveSearch": true, // callers of webSearch
	"searchClient": true, "webClient": true, // make the client only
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
		netFile := f == "weblookup.go" || f == "web_page.go" || f == "chat_docs_url.go" || f == "chat_docs_youtube.go" ||
			f == "websearch.go" || f == "cad_lookup.go"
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
			if outsideCallerAllow[fn.Name.Name] != "" {
				continue
			}
			text := func(n ast.Node) string {
				return string(src[fset.Position(n.Pos()).Offset:fset.Position(n.End()).Offset])
			}
			var path []ast.Node // from the function down to the node being looked at
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if n == nil {
					path = path[:len(path)-1]
					return true
				}
				path = append(path, n)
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
				if !slices.Contains(outsideFetchers, name) {
					return true
				}
				// The mark must be in the same case of a switch as the call: another case's mark says nothing about this one.
				scope := ast.Node(fn.Body)
				for _, p := range path {
					if cc, ok := p.(*ast.CaseClause); ok {
						scope = cc
					}
				}
				if s := text(scope); !slices.ContainsFunc(outsideMarks, func(m string) bool { return strings.Contains(s, m) }) {
					problems = append(problems, f+": "+fn.Name.Name+" calls "+name+" but never marks the text as outside")
				}
				return true
			})
		}
	}
	sort.Strings(problems)
	for _, p := range problems {
		t.Error(p)
	}
}
