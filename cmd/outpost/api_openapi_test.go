package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// openapi.json is written by hand, so these tests hold it to the program: every route it describes is registered,
// has the access rule it says and lets an API token in; every field it describes is in the type the handler reads or
// writes, with that JSON type; and the answers of a running router fit it. A field the program has and the
// description leaves out is fine: the description says clients ignore what they do not know.

type oaSchema struct {
	Ref        string               `json:"$ref"`
	Type       string               `json:"type"`
	Nullable   bool                 `json:"nullable"`
	Required   []string             `json:"required"`
	Properties map[string]*oaSchema `json:"properties"`
	Items      *oaSchema            `json:"items"`
	Additional *oaSchema            `json:"additionalProperties"`
	GoType     string               `json:"x-go-type"`
}

type oaContent map[string]struct {
	Schema *oaSchema `json:"schema"`
}

type oaOp struct {
	ID         string   `json:"operationId"`
	Access     string   `json:"x-outpost-access"`
	Kinds      []string `json:"x-outpost-token-kinds"`
	DecodedIn  string   `json:"x-outpost-decoded-in"`
	Parameters []struct {
		Name, In string
	} `json:"parameters"`
	RequestBody *struct{ Content oaContent } `json:"requestBody"`
	Responses   map[string]struct{ Content oaContent }
}

type oaDoc struct {
	OpenAPI    string
	Info       struct{ Version string }
	Paths      map[string]map[string]*oaOp
	Components struct{ Schemas map[string]*oaSchema }
}

// The Go types that x-go-type names.
var openAPITypes = map[string]any{
	"Artifact": Artifact{}, "Chat": Chat{}, "ChatMsg": ChatMsg{}, "ModelFile": ModelFile{}, "ModelRec": ModelRec{}, "Plan": Plan{},
	"PlanSubtask": PlanSubtask{}, "Question": Question{}, "SubtaskState": SubtaskState{}, "TaskEvent": TaskEvent{}, "TaskMessage": TaskMessage{},
	"chatReq": chatReq{}, "createReq": createReq{}, "imageUpload": imageUpload{}, "repoFile": repoFile{}, "taskDetail": taskDetail{}, "taskSummary": taskSummary{},
}

func readOpenAPI(t *testing.T) *oaDoc {
	t.Helper()
	d := &oaDoc{}
	if err := json.Unmarshal(openAPIDoc(), d); err != nil {
		t.Fatal(err)
	}
	return d
}

func (d *oaDoc) resolve(t *testing.T, s *oaSchema) *oaSchema {
	t.Helper()
	if s == nil || s.Ref == "" {
		return s
	}
	r := d.Components.Schemas[strings.TrimPrefix(s.Ref, "#/components/schemas/")]
	if r == nil {
		t.Fatalf("no schema %s", s.Ref)
	}
	return r
}

// openAPIRoute is the route pattern of the router for a path of the description.
func openAPIRoute(method, path string) string {
	return strings.ToUpper(method) + " " + strings.Replace(path, "/v1/models/{id}", "/v1/models/{id...}", 1)
}

func TestOpenAPIRoutesAndAccess(t *testing.T) {
	d := readOpenAPI(t)
	if d.OpenAPI != "3.0.3" || d.Info.Version != Version {
		t.Fatalf("openapi %q, version %q", d.OpenAPI, d.Info.Version)
	}
	table := readAccessTable(t)
	pats := muxPatterns(t, accessFixture(t).controllerRoutes())
	ids := map[string]bool{}
	for path, ops := range d.Paths {
		for method, op := range ops {
			pat := openAPIRoute(method, path)
			ru, ok := table[pat]
			if !ok || !slices.Contains(pats, pat) {
				t.Errorf("%s is described but is not a route", pat)
				continue
			}
			if op.ID == "" || ids[op.ID] {
				t.Errorf("%s: operationId %q is empty or used twice", pat, op.ID)
			}
			ids[op.ID] = true
			if got := ruleText(ru); got != op.Access {
				t.Errorf("%s: x-outpost-access is %q, %s says %q", pat, op.Access, accessRoutesFile, got)
			}
			// TestAccessTable holds the router to the table; this holds the description to it.
			var kinds []string
			switch {
			case ru.session:
			case ru.base == "api":
				kinds = []string{"Chat only", "Chat and pictures", "Full access"}
			case ru.base == "account", ru.base == "own", ru.base == "project":
				kinds = []string{"Full access"}
			}
			if kinds == nil {
				t.Errorf("%s: no API token may use it (%s), so it is not to be described", pat, op.Access)
			} else if !slices.Equal(kinds, op.Kinds) {
				t.Errorf("%s: x-outpost-token-kinds %v, want %v", pat, op.Kinds, kinds)
			}
		}
	}
}

// openAPISource is the functions of the program and, for each route, what its registration says.
type openAPISource struct {
	funcs  map[string]*ast.FuncDecl
	routes map[string]ast.Expr // "METHOD /path" -> the handler expression
}

func readOpenAPISource(t *testing.T) openAPISource {
	t.Helper()
	src := openAPISource{map[string]*ast.FuncDecl{}, map[string]ast.Expr{}}
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, e := range files {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, e.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				src.funcs[n.Name.Name] = n
			case *ast.CallExpr:
				// "mux" is the router; other muxes hand the controller's own requests to a handler
				if s, ok := n.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "HandleFunc" && len(n.Args) == 2 && fmt.Sprint(s.X) == "mux" {
					pat := ""
					ast.Inspect(n.Args[0], func(a ast.Node) bool { // "GET " + prefix + "/v1/models": the literals
						if l, ok := a.(*ast.BasicLit); ok {
							v, _ := strconv.Unquote(l.Value)
							pat += v
						}
						return true
					})
					src.routes[pat] = n.Args[1]
				}
			}
			return true
		})
	}
	return src
}

// handlerOf is the name of the handler in a registration, and whether c.once wraps it.
func handlerOf(e ast.Expr) (name string, once bool) {
	ast.Inspect(e, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok {
			if strings.HasPrefix(s.Sel.Name, "handle") {
				name = s.Sel.Name
			}
			once = once || s.Sel.Name == "once"
		}
		return true
	})
	return
}

// queryNames are the string arguments of Get calls in f and in the functions it hands the request to.
func queryNames(src openAPISource, f *ast.FuncDecl) map[string]bool {
	names := map[string]bool{}
	var walk func(f *ast.FuncDecl, depth int)
	walk = func(f *ast.FuncDecl, depth int) {
		ast.Inspect(f, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fn := c.Fun.(type) {
			case *ast.SelectorExpr:
				if fn.Sel.Name == "Get" && len(c.Args) == 1 {
					if l, ok := c.Args[0].(*ast.BasicLit); ok {
						v, _ := strconv.Unquote(l.Value)
						names[v] = true
					}
				}
			case *ast.Ident:
				if next := src.funcs[fn.Name]; next != nil && depth < 1 {
					walk(next, depth+1)
				}
			}
			return true
		})
	}
	walk(f, 0)
	return names
}

// decodedType is the type of the variable "req" in f: a named type's name, or the fields of a struct written there.
func decodedType(f *ast.FuncDecl) (named string, fields map[string]string) {
	ast.Inspect(f, func(n ast.Node) bool {
		v, ok := n.(*ast.ValueSpec)
		if !ok || len(v.Names) != 1 || v.Names[0].Name != "req" {
			return true
		}
		switch ty := v.Type.(type) {
		case *ast.Ident:
			named = ty.Name
		case *ast.StructType:
			fields = map[string]string{}
			for _, fl := range ty.Fields.List {
				if fl.Tag == nil {
					continue
				}
				tag, _ := strconv.Unquote(fl.Tag.Value)
				name, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
				fields[name] = astJSONType(fl.Type)
			}
		}
		return false
	})
	return
}

func astJSONType(e ast.Expr) string {
	switch ty := e.(type) {
	case *ast.StarExpr:
		return astJSONType(ty.X)
	case *ast.ArrayType:
		return "array"
	case *ast.MapType:
		return "object"
	case *ast.Ident:
		switch {
		case ty.Name == "string":
			return "string"
		case ty.Name == "bool":
			return "boolean"
		case strings.HasPrefix(ty.Name, "int"), strings.HasPrefix(ty.Name, "uint"):
			return "integer"
		case strings.HasPrefix(ty.Name, "float"):
			return "number"
		}
	}
	return "object"
}

// jsonFields are the fields a Go type has in JSON, an embedded struct's among them.
func jsonFields(ty reflect.Type, out map[string]reflect.StructField) {
	for i := range ty.NumField() {
		f := ty.Field(i)
		if f.Anonymous && f.Tag.Get("json") == "" {
			e := f.Type
			if e.Kind() == reflect.Pointer {
				e = e.Elem()
			}
			inner := map[string]reflect.StructField{}
			jsonFields(e, inner)
			for k, v := range inner {
				if _, has := out[k]; !has {
					out[k] = v
				}
			}
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if f.IsExported() && name != "-" && name != "" {
			out[name] = f
		}
	}
}

// checkGo holds a schema to a Go type. With answer, what may be null or absent is held to it too.
func (d *oaDoc) checkGo(t *testing.T, where string, s *oaSchema, ty reflect.Type, answer bool) {
	t.Helper()
	for ty.Kind() == reflect.Pointer {
		ty = ty.Elem()
	}
	if s.Ref != "" {
		r := d.resolve(t, s)
		if r.GoType != "" && r.GoType != ty.Name() {
			t.Errorf("%s: described as %s, the program has %s", where, r.GoType, ty.Name())
		}
		return // the component is checked on its own
	}
	want := "object"
	switch {
	case ty == reflect.TypeOf(time.Time{}):
		want = "string"
	case ty.Kind() == reflect.String:
		want = "string"
	case ty.Kind() == reflect.Bool:
		want = "boolean"
	case ty.Kind() >= reflect.Int && ty.Kind() <= reflect.Uint64:
		want = "integer"
	case ty.Kind() == reflect.Float32 || ty.Kind() == reflect.Float64:
		want = "number"
	case ty.Kind() == reflect.Slice || ty.Kind() == reflect.Array:
		want = "array"
	}
	if s.Type != want {
		t.Errorf("%s: described as %s, the program has %s (%s)", where, s.Type, want, ty)
		return
	}
	switch {
	case want == "array" && s.Items != nil:
		d.checkGo(t, where+"[]", s.Items, ty.Elem(), answer)
	case ty.Kind() == reflect.Map && s.Additional != nil:
		d.checkGo(t, where+".*", s.Additional, ty.Elem(), answer)
	case ty.Kind() == reflect.Struct && want == "object":
		fields := map[string]reflect.StructField{}
		jsonFields(ty, fields)
		for name, p := range s.Properties {
			f, ok := fields[name]
			if !ok {
				t.Errorf("%s: %s has no field %q", where, ty.Name(), name)
				continue
			}
			omit := strings.Contains(f.Tag.Get("json"), ",omitempty")
			if answer {
				k := f.Type.Kind()
				if !omit && (k == reflect.Slice || k == reflect.Map || k == reflect.Pointer) && !p.Nullable && p.Ref == "" {
					t.Errorf("%s.%s can be null: say nullable", where, name)
				}
				if omit && slices.Contains(s.Required, name) {
					t.Errorf("%s.%s is required but the program leaves it out when empty", where, name)
				}
			}
			d.checkGo(t, where+"."+name, p, f.Type, answer)
		}
	}
}

func TestOpenAPIFields(t *testing.T) {
	d := readOpenAPI(t)
	src := readOpenAPISource(t)
	requests := map[string]bool{}
	for path, ops := range d.Paths {
		for method, op := range ops {
			pat := openAPIRoute(method, path)
			e := src.routes[pat]
			if e == nil {
				t.Errorf("%s: no HandleFunc found for it", pat)
				continue
			}
			name, once := handlerOf(e)
			f := src.funcs[name]
			if f == nil {
				t.Errorf("%s: no handler found", pat)
				continue
			}
			queries, hasOnce := queryNames(src, f), false
			for _, p := range op.Parameters {
				switch p.In {
				case "query":
					if !queries[p.Name] {
						t.Errorf("%s: %s does not read the query %q", pat, name, p.Name)
					}
				case "header":
					hasOnce = hasOnce || p.Name == onceHeader
				}
			}
			if once != hasOnce {
				t.Errorf("%s: the router takes %s: %v, the description says %v", pat, onceHeader, once, hasOnce)
			}
			if op.RequestBody == nil {
				continue
			}
			ref := op.RequestBody.Content["application/json"].Schema
			requests[ref.Ref] = true
			s := d.resolve(t, ref)
			if op.DecodedIn != "" {
				f = src.funcs[op.DecodedIn]
			}
			named, fields := decodedType(f)
			switch {
			case named != "":
				if s.GoType != named {
					t.Errorf("%s: the handler reads a %s, the description says %q", pat, named, s.GoType)
				} else if v := openAPITypes[named]; v != nil {
					d.checkGo(t, pat+" request", s, reflect.TypeOf(v), false)
				}
			case fields != nil:
				for p, ps := range s.Properties {
					have := ps.Type
					if ps.Ref != "" {
						have = "object"
					}
					if fields[p] != have {
						t.Errorf("%s: request field %q is described as %s, the handler has %q", pat, p, have, fields[p])
					}
				}
			default:
				t.Errorf("%s: cannot find what %s reads the request into", pat, f.Name.Name)
			}
		}
	}
	for name, s := range d.Components.Schemas {
		if s.GoType == "" || requests["#/components/schemas/"+name] {
			continue
		}
		v := openAPITypes[s.GoType]
		if v == nil {
			t.Errorf("%s: x-go-type %q is not in openAPITypes", name, s.GoType)
			continue
		}
		plain := *s
		d.checkGo(t, name, &plain, reflect.TypeOf(v), name != "Upload")
	}
}

// fits holds a decoded answer to a schema, and notes in seen which described properties the answers had.
func (d *oaDoc) fits(t *testing.T, where string, s *oaSchema, v any, seen map[string]bool) {
	t.Helper()
	name := strings.TrimPrefix(s.Ref, "#/components/schemas/")
	s = d.resolve(t, s)
	if v == nil {
		if !s.Nullable {
			t.Errorf("%s is null", where)
		}
		return
	}
	switch s.Type {
	case "object":
		m, ok := v.(map[string]any)
		if !ok {
			t.Errorf("%s: %T, want an object", where, v)
			return
		}
		for _, r := range s.Required {
			if _, ok := m[r]; !ok {
				t.Errorf("%s: no %q", where, r)
			}
		}
		for k, val := range m {
			if p := s.Properties[k]; p != nil {
				seen[name+"."+k] = true
				d.fits(t, where+"."+k, p, val, seen)
			} else if s.Additional != nil {
				d.fits(t, where+"."+k, s.Additional, val, seen)
			}
		}
	case "array":
		a, ok := v.([]any)
		if !ok {
			t.Errorf("%s: %T, want an array", where, v)
			return
		}
		for i, val := range a {
			d.fits(t, fmt.Sprintf("%s[%d]", where, i), s.Items, val, seen)
		}
	case "string":
		if _, ok := v.(string); !ok {
			t.Errorf("%s: %T, want a string", where, v)
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			t.Errorf("%s: %T, want a boolean", where, v)
		}
	case "number", "integer":
		if n, ok := v.(float64); !ok || s.Type == "integer" && n != float64(int64(n)) {
			t.Errorf("%s: %v, want a %s", where, v, s.Type)
		}
	}
}

// The answers of the real router, asked with API tokens, fit the description. The maps that handlers write (chat
// list, served models, the library) have no Go type, so every property of theirs has to turn up here.
func TestOpenAPIAnswers(t *testing.T) {
	d := readOpenAPI(t)
	c := accessFixture(t)
	now := time.Now()
	c.projects["pS"].ConvChatID = "cMain"
	c.chats["cMain"] = &Chat{ID: "cMain", Owner: "uOwner", ProjectID: "pS", Title: "main", Created: now, Updated: now, dir: c.chatsDir()}
	c.chats["cThread"] = &Chat{ID: "cThread", Owner: "uOwner", ProjectID: "pS", ParentID: "cMain", Title: "thread", GroupID: "g", Created: now, Updated: now, dir: c.chatsDir(),
		Messages: []ChatMsg{{ID: "m1", Role: "user", Text: "hi", At: now}, {ID: "m2", Role: "assistant", Text: "which?", Model: "m", TPS: 2, At: now}}}
	c.chats["cOld"] = &Chat{ID: "cOld", Owner: "uOwner", Title: "old", Archived: true, Created: now, Updated: now, dir: c.chatsDir()}
	c.chats["cO"].dir = c.chatsDir()
	c.tasks["tO"] = &Task{ID: "tO", Owner: "uOwner", Prompt: "p", Title: "t", Status: "done", Planner: "auto", Round: 1, Created: now, Ended: &now, dir: t.TempDir(), repo: t.TempDir(),
		Plan:     &Plan{Title: "p", Summary: "s", Subtasks: []PlanSubtask{{ID: "s1", Title: "one", Files: []string{"a"}}}},
		Subtasks: []*SubtaskState{{ID: "s1", Status: "done", Attempts: 1}}, Events: []TaskEvent{{Time: now, Level: "info", Text: "x"}},
		Messages: []TaskMessage{{ID: "tm", Time: now, Role: "assistant", Kind: "questions", Questions: []Question{{ID: "q", Question: "?", Options: []string{"a"}}}}}}
	writeRepoFile(c.tasks["tO"].repoDir(), "a.txt", "a")
	c.models = map[string]*ModelRec{"m": {Name: "m", Status: "ready", Added: now, Files: []ModelFile{{Path: "m.gguf", Bytes: 1}}}}
	c.releasing = map[string]string{"m": "n1"}
	h := c.scopeGate(c.controllerRoutes())
	seen := map[string]bool{}
	ask := func(method, path, pattern, body string, want int) {
		t.Helper()
		op := d.Paths[pattern][strings.ToLower(method)]
		if op == nil {
			t.Fatalf("%s %s is not described", method, pattern)
		}
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer k-owner")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%s %s: %d %s", method, path, w.Code, w.Body)
			return
		}
		key := "default"
		if w.Code == 200 {
			key = "200"
		}
		content, ok := op.Responses[key].Content["application/json"]
		if !ok {
			return
		}
		var v any
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Errorf("%s %s: %v", method, path, err)
			return
		}
		d.fits(t, method+" "+path, content.Schema, v, seen)
	}
	ask("GET", "/api/chats?project=all", "/api/chats", "", http.StatusOK)
	ask("GET", "/api/chats?project=pS", "/api/chats", "", 200)
	ask("GET", "/api/chats?archived=1", "/api/chats", "", 200)
	ask("GET", "/api/chats/cThread", "/api/chats/{id}", "", 200)
	ask("GET", "/api/chats/cNone", "/api/chats/{id}", "", 404)
	ask("POST", "/api/chats/cThread/meta", "/api/chats/{id}/meta", `{"title":"new name"}`, 200)
	ask("POST", "/api/chats/cThread/stop", "/api/chats/{id}/stop", "", 200)
	ask("DELETE", "/api/chats/cOld", "/api/chats/{id}", "", 200)
	ask("GET", "/api/tasks", "/api/tasks", "", 200)
	ask("GET", "/api/tasks/tO", "/api/tasks/{id}", "", 200)
	ask("POST", "/api/tasks/tO/meta", "/api/tasks/{id}/meta", `{"pinned":true}`, 200)
	ask("POST", "/api/tasks/tO/cancel", "/api/tasks/{id}/cancel", "", 409)
	ask("POST", "/api/tasks", "/api/tasks", `{}`, 400)
	ask("GET", "/api/models", "/api/models", "", 200)
	ask("GET", "/v1/models", "/v1/models", "", 200)
	ask("GET", "/v1/models/auto", "/v1/models/{id}", "", 200)
	ask("GET", "/v1/models/none", "/v1/models/{id}", "", 404)
	for _, sn := range []string{"ChatSummary", "ChatMeta", "Library", "ServedModels"} {
		for p := range d.Components.Schemas[sn].Properties {
			if !seen[sn+"."+p] {
				t.Errorf("no answer had %s.%s: is it still written?", sn, p)
			}
		}
	}
	for _, p := range []string{"id", "object", "created", "owned_by"} { // the others are there only with a loaded model
		if !seen["ServedModel."+p] {
			t.Errorf("no answer had ServedModel.%s", p)
		}
	}
	for _, f := range []struct{ path, pattern string }{{"/api/tasks/tO/file?path=a.txt", "/api/tasks/{id}/file"}, {"/api/tasks/tO/download", "/api/tasks/{id}/download"}, {"/api/tasks/tO/download?artifacts=1", "/api/tasks/{id}/download"}} {
		req := httptest.NewRequest("GET", f.path, nil)
		req.Header.Set("Authorization", "Bearer k-owner")
		got := httptest.NewRecorder()
		h.ServeHTTP(got, req)
		kind, _, _ := mime.ParseMediaType(got.Header().Get("Content-Type"))
		if _, ok := d.Paths[f.pattern]["get"].Responses["200"].Content[kind]; got.Code != 200 || !ok && !(runtime.GOOS == "windows" && kind == "application/x-zip-compressed") {
			t.Errorf("GET %s: %d, a %q that is not described", f.path, got.Code, kind)
		}
	}
	ask("DELETE", "/api/tasks/tO", "/api/tasks/{id}", "", 200)
	r := httptest.NewRequest("GET", "/api/openapi.json", nil) // and the description itself, to a plain user's token
	r.Header.Set("Authorization", "Bearer k-owner")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 || !json.Valid(w.Body.Bytes()) {
		t.Errorf("the description: %d %.200s", w.Code, w.Body)
	}
}
