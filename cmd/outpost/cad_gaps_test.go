package main

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// 3D models: what broken code went unnoticed (docs/roadmap/mutation-testing.md, fourth round).

func (ct *cadTest) code(h http.HandlerFunc, id, query, body string, who *User) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/x"+query, strings.NewReader(body))
	if id != "" {
		r.SetPathValue("id", id)
	}
	if who != nil {
		ct.c.withUser(r, who)
	}
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

// cadCtl is a controller with one exec node "lin" that has OpenSCAD, answering through answer.
func cadCtl(t *testing.T, answer func(JobDispatch, ExecSpec) JobResult) (*Controller, *execNode) {
	c, _ := runCtl(t)
	delete(c.nodes, "win")
	c.nodes["lin"].Hello.Tools = []ToolInfo{{Name: "openscad", Cmd: "openscad", Path: "/opt/openscad"}}
	c.loadGens()
	c.loadCad()
	return c, execNodeRig(t, c, "lin", answer)
}

func TestCadRendersOnANode(t *testing.T) {
	var res JobResult
	c, node := cadCtl(t, func(JobDispatch, ExecSpec) JobResult { return res })
	rec := &CadRec{ID: "cad_a", Title: "Bracket", Owner: adminID}
	c.cad.recs["cad_a"] = rec
	stl := binarySTL(3, 4, 5)
	render := func() ([]byte, string, error) {
		return c.cadRender(t.Context(), rec, "cube(w);", map[string]string{"w": "2", "a": "1"})
	}
	res = execDone(ExecOutput{}, inlineEntry("model.stl", stl))
	got, msg, err := render()
	if err != nil || msg != "" || !slices.Equal(got, stl) || rec.Renderer != "lin" {
		t.Fatalf("render: %d bytes %q %v on %q", len(got), msg, err, rec.Renderer)
	}
	job, spec := node.last(t)
	if len(job.Inputs) != 1 || job.Inputs[0].Path != "model.scad" || job.Inputs[0].InlineB64 != inlineEntry("", []byte("cube(w);")).InlineB64 || job.Inputs[0].SHA256 != sha256Hex([]byte("cube(w);")) || !slices.Equal(job.Collect, []string{"model.stl"}) {
		t.Errorf("job: %+v", job)
	}
	if a := strings.Join(spec.Argv, " "); a != "/opt/openscad -o model.stl --export-format binstl -D a=1 -D w=2 model.scad" {
		t.Errorf("command: %s", a)
	}
	if left, _ := filepath.Glob(filepath.Join(c.dataDir, ".cad-*")); len(left) != 0 {
		t.Errorf("temporary folders left: %v", left)
	}

	// What OpenSCAD says about the file goes to the model; anything else is an error.
	res = execDone(ExecOutput{ExitCode: 1, StderrTail: "ERROR: Parser error in line 3"})
	if _, msg, err := render(); err != nil || !strings.Contains(msg, "line 3") {
		t.Errorf("a mistake in the file: %q %v", msg, err)
	}
	res = execDone(ExecOutput{ExitCode: 4})
	if _, msg, err := render(); err != nil || !strings.Contains(msg, "exited with code 4") {
		t.Errorf("no words: %q %v", msg, err)
	}
	res = execDone(ExecOutput{})
	if _, msg, err := render(); err != nil || msg == "" {
		t.Errorf("no file came back: %q %v", msg, err)
	}
	res = execDone(ExecOutput{ExitCode: 1, StderrTail: "Permission denied", SandboxDenied: true})
	if _, _, err := render(); err == nil || !strings.Contains(err.Error(), "sandbox on lin blocked OpenSCAD: Permission denied") {
		t.Errorf("sandbox: %v", err)
	}
	for _, empty := range []string{"WARNING: No top level geometry to render", "Current top level object is empty."} {
		res = execDone(ExecOutput{StderrTail: empty}, inlineEntry("model.stl", stl))
		if got, msg, err := render(); err != nil || got != nil || !strings.Contains(msg, empty) {
			t.Errorf("%s: %q %v", empty, msg, err)
		}
	}
	res = JobResult{Status: "failed", Error: errf("exec_failed", false, "no such program")}
	if _, _, err := render(); err == nil || !strings.HasPrefix(err.Error(), "render on lin: ") {
		t.Errorf("the node failed: %v", err)
	}
	res = execDone(ExecOutput{}, FileEntry{Path: "model.stl", InlineB64: "%%"})
	if _, _, err := render(); err == nil {
		t.Error("a damaged file was accepted")
	}
}

// OpenSCAD from before 2021 does not know --export-format: the render is tried again without it.
func TestCadRendersOnAnOldOpenSCAD(t *testing.T) {
	c, node := cadCtl(t, func(_ JobDispatch, s ExecSpec) JobResult {
		if slices.Contains(s.Argv, "--export-format") {
			return execDone(ExecOutput{ExitCode: 1, StderrTail: "unrecognised option '--export-format'"})
		}
		return execDone(ExecOutput{}, inlineEntry("model.stl", binarySTL(1, 1, 1)))
	})
	c.nodes["lin"].Hello.Tools[0].Path = ""
	rec := &CadRec{ID: "cad_a"}
	if b, msg, err := c.cadRender(t.Context(), rec, "cube(1);", nil); err != nil || msg != "" || len(b) == 0 {
		t.Fatalf("%q %v", msg, err)
	}
	if _, s := node.last(t); s.Argv[0] != "openscad" || len(node.jobs) != 2 {
		t.Errorf("%d tries, last %v", len(node.jobs), s.Argv)
	}
}

func TestCadNodeForAPlainUser(t *testing.T) {
	c, _ := cadCtl(t, func(JobDispatch, ExecSpec) JobResult { return JobResult{} })
	list := func(who *User) string {
		return (&cadTest{c: c}).code(c.handleListCad, "", "", "", who).Body.String()
	}
	user := &User{ID: "u1", Role: roleUser}
	if s := list(user); !strings.Contains(s, `"render_nodes":["lin"]`) || !strings.Contains(s, `"note":""`) {
		t.Errorf("a node that confines files: %s", s)
	}
	c.nodes["lin"].Hello.SandboxLayers = nil
	if s := list(nil); !strings.Contains(s, `"render_nodes":["lin"]`) {
		t.Errorf("the admin may use it: %s", s)
	}
	// It said to install OpenSCAD on a node, which does not help here.
	if s := list(user); !strings.Contains(s, "allow it per node") {
		t.Errorf("a plain user's note: %s", s)
	}
	delete(c.nodes, "lin")
	if s := list(user); !strings.Contains(s, noOpenSCADNote[:30]) {
		t.Errorf("nothing has it: %s", s)
	}
}

func TestCadListAndFilesAreYours(t *testing.T) {
	ct := newCadTest(t)
	ct.c.nodes = map[string]*NodeRec{}
	put := func(id, owner string, age time.Duration) *CadRec {
		rec := &CadRec{ID: id, Owner: owner, Title: "Wall hook", Status: "done", Created: time.Now().Add(-age), Log: []string{"a secret line"}}
		ct.c.cad.recs[id] = rec
		ct.c.cad.mu.Lock()
		ct.c.saveCadLocked(rec)
		ct.c.cad.mu.Unlock()
		return rec
	}
	put("cad_old", "", time.Hour)
	put("cad_new", "", time.Minute)
	put("cad_hers", "u_ann", time.Minute)
	s := ct.code(ct.c.handleListCad, "", "", "", nil).Body.String()
	if strings.Contains(s, "cad_hers") || strings.Index(s, "cad_new") > strings.Index(s, "cad_old") || !strings.Contains(s, "cad_old") || strings.Contains(s, "secret line") {
		t.Errorf("list: %s", s)
	}

	dir := filepath.Join(ct.c.cadDir(), "cad_new")
	file := func(name, q string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/x"+q, nil)
		r.SetPathValue("id", "cad_new")
		r.SetPathValue("file", name)
		w := httptest.NewRecorder()
		ct.c.handleCadFile(w, r)
		return w
	}
	if w := file("model.stl", ""); w.Code != 404 || !strings.Contains(w.Body.String(), "not rendered yet") {
		t.Errorf("before the render: %d %s", w.Code, w.Body)
	}
	writeAt(t, filepath.Join(dir, "model.stl"), "solid")
	writeAt(t, filepath.Join(dir, "model.scad"), "cube();")
	if w := file("model.stl", ""); w.Code != 200 || w.Body.String() != "solid" || w.Header().Get("Content-Type") != "model/stl" || w.Header().Get("Content-Disposition") != "" || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("shape: %d %v", w.Code, w.Header())
	}
	if w := file("model.scad", "?download=1"); w.Header().Get("Content-Disposition") != `attachment; filename="wall-hook.scad"` || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") {
		t.Errorf("download: %v", w.Header())
	}
	ct.c.cad.recs["cad_new"].Title = "日本"
	if w := file("model.stl", "?download=1"); w.Header().Get("Content-Disposition") != `attachment; filename="download.stl"; filename*=UTF-8''%E6%97%A5%E6%9C%AC.stl` {
		t.Errorf("a title in Japanese: %v", w.Header())
	}
	if w := file("meta.json", ""); w.Code != 404 {
		t.Errorf("another file of the folder: %d", w.Code)
	}
}

func TestCadRefusals(t *testing.T) {
	ct := newCadTest(t)
	rec := &CadRec{ID: "cad_a", Status: "working", Params: []CadParam{{Name: "w", Value: "1"}}}
	ct.c.cad.recs["cad_a"] = rec
	for _, h := range []http.HandlerFunc{ct.c.handleGetCad, ct.c.handleCadAsk, ct.c.handleCadParams, ct.c.handleCadStop, ct.c.handleCadKeep, ct.c.handleDeleteCad, ct.c.handleCadFile} {
		if w := ct.code(h, "cad_no", "", "{}", nil); w.Code != 404 {
			t.Errorf("a model that is not there: %d %s", w.Code, w.Body)
		}
	}
	// Both said that the model "is still being downloaded, copied or checked".
	for _, k := range []struct {
		h    http.HandlerFunc
		body string
	}{{ct.c.handleCadAsk, `{"text":"wider"}`}, {ct.c.handleCadParams, `{"values":{"w":"2"}}`}} {
		if w := ct.code(k.h, "cad_a", "", k.body, nil); w.Code != 409 || !strings.Contains(w.Body.String(), "still being worked on") {
			t.Errorf("while it works: %d %s", w.Code, w.Body)
		}
	}
	rec.Status = "done"
	long := strings.Repeat("a", cadMaxPrompt+1)
	for _, body := range []string{`{`, `{"text":"  "}`, `{"text":"` + long + `"}`} {
		if w := ct.code(ct.c.handleCadAsk, "cad_a", "", body, nil); w.Code != 400 {
			t.Errorf("ask %.20s: %d", body, w.Code)
		}
	}
	for _, body := range []string{`{`, `{"prompt":" "}`, `{"prompt":"` + long + `"}`} {
		if w := ct.code(ct.c.handleNewCad, "", "", body, nil); w.Code != 400 {
			t.Errorf("new %.20s: %d", body, w.Code)
		}
	}
	if w := ct.code(ct.c.handleCadParams, "cad_a", "", `{`, nil); w.Code != 400 {
		t.Errorf("values: %d", w.Code)
	}
	if len(rec.Asks) != 0 || rec.Status != "done" || len(ct.c.cad.recs) != 1 {
		t.Errorf("a refused request changed something: %+v", rec)
	}
}

func TestCadKeepAndDelete(t *testing.T) {
	ct := newCadTest(t, "```openscad\ncube([10, 5, 2]);\n```")
	out := ct.call(t, ct.c.handleNewCad, "POST", "/api/cad", "", `{"prompt":"`+strings.Repeat("a", cadMaxPrompt)+`","rounds":99,"check":false}`)
	id := out["model"].(map[string]any)["id"].(string)
	rec := ct.wait(t, id)
	if rec.Status != "done" || rec.MaxRounds != cadMaxRounds || rec.Node != "auto" || rec.Check || len(ct.seen) != 1 {
		t.Fatalf("%+v after %d calls", rec, len(ct.seen))
	}
	ct.call(t, ct.c.handleCadKeep, "POST", "/x", id, `{"keep":true}`)
	ct.c.loadCad()
	if r := ct.c.cad.recs[id]; r == nil || !r.Keep || r.Status != "done" || r.Tris != 12 || r.Version != 1 {
		t.Fatalf("after a restart: %+v", r)
	}
	ct.call(t, ct.c.handleDeleteCad, "DELETE", "/x", id, "")
	if _, err := os.Stat(filepath.Join(ct.c.cadDir(), id)); !os.IsNotExist(err) || len(ct.c.cad.recs) != 0 {
		t.Error("the deleted model is still there")
	}
	// Damaged and foreign folders are passed over.
	writeAt(t, filepath.Join(ct.c.cadDir(), "cad_bad", "meta.json"), "{")
	writeAt(t, filepath.Join(ct.c.cadDir(), "cad_copy", "meta.json"), `{"id":"cad_x"}`)
	writeAt(t, filepath.Join(ct.c.cadDir(), "loose"), "x")
	os.MkdirAll(filepath.Join(ct.c.cadDir(), "cad_empty"), 0o755)
	if ct.c.loadCad(); len(ct.c.cad.recs) != 0 {
		t.Errorf("loaded: %v", ct.c.cad.recs)
	}
}

func TestCadDeletedWhileItWorks(t *testing.T) {
	ct := newCadTest(t)
	started, ended := make(chan struct{}), make(chan struct{})
	ct.c.cad.llmStub = func(ctx context.Context, rec *CadRec, _ []ChatMessage) (string, error) {
		close(started)
		<-ctx.Done()
		close(ended)
		return "", ctx.Err()
	}
	id := ct.call(t, ct.c.handleNewCad, "POST", "/api/cad", "", `{"prompt":"x"}`)["model"].(map[string]any)["id"].(string)
	waitChan(t, started, "the model call")
	ct.call(t, ct.c.handleDeleteCad, "DELETE", "/x", id, "")
	waitChan(t, ended, "the call to be stopped")
}

func TestCadModelTrouble(t *testing.T) {
	// A reply without a file is asked again; the size check may correct the file, and that one is rendered without another call.
	ct := newCadTest(t, "I would make a cube.", "```openscad\nw = 10;\ncube([w, 5, 2]);\n```", "Too small.\n```openscad\nw = 30;\ncube([w, 5, 2]);\n```")
	id := ct.call(t, ct.c.handleNewCad, "POST", "/api/cad", "", `{"prompt":"a block","rounds":4}`)["model"].(map[string]any)["id"].(string)
	rec := ct.wait(t, id)
	if rec.Status != "done" || rec.Size[0] != 30 || rec.Version != 2 || len(ct.seen) != 3 || !strings.Contains(ct.c.cadCode(id), "w = 30") {
		t.Errorf("corrected: %+v after %d calls", rec, len(ct.seen))
	}
	if last := ct.seen[1][len(ct.seen[1])-1].Content; !strings.Contains(last, "whole OpenSCAD file") {
		t.Errorf("asked again with %q", last)
	}
	// Never a file.
	ct = newCadTest(t, "no", "still no")
	id = ct.call(t, ct.c.handleNewCad, "POST", "/api/cad", "", `{"prompt":"a block","rounds":2}`)["model"].(map[string]any)["id"].(string)
	if rec := ct.wait(t, id); rec.Status != "failed" || !strings.Contains(rec.Error, "no usable OpenSCAD file after 2 rounds") {
		t.Errorf("never a file: %+v", rec)
	}
	// The model stops answering at the first call, and at the size check.
	ct = newCadTest(t)
	id = ct.call(t, ct.c.handleNewCad, "POST", "/api/cad", "", `{"prompt":"a block"}`)["model"].(map[string]any)["id"].(string)
	if rec := ct.wait(t, id); rec.Status != "failed" || rec.Error == "" {
		t.Errorf("no answer: %+v", rec)
	}
	ct = newCadTest(t, "```openscad\ncube([10, 5, 2]);\n```")
	id = ct.call(t, ct.c.handleNewCad, "POST", "/api/cad", "", `{"prompt":"a block"}`)["model"].(map[string]any)["id"].(string)
	if rec := ct.wait(t, id); rec.Status != "done" || rec.Error != "" {
		t.Errorf("no size check: %+v", rec)
	}
	// Values the program cannot render: the error says so and the model on screen stays.
	ct.c.cad.renderStub = func(context.Context, string, map[string]string) ([]byte, string, error) {
		return nil, "ERROR: bad value", nil
	}
	ct.c.cad.recs[id].Params = []CadParam{{Name: "w", Value: "1"}}
	ct.call(t, ct.c.handleCadParams, "POST", "/x", id, `{"values":{"w":"9"}}`)
	if rec := ct.wait(t, id); rec.Status != "failed" || !strings.Contains(rec.Error, "with these values: ERROR: bad value") || rec.Tris != 12 || rec.Version != 1 {
		t.Errorf("bad values: %+v", rec)
	}
	ct.c.cad.renderStub = func(context.Context, string, map[string]string) ([]byte, string, error) {
		return nil, "", errors.New("node gone")
	}
	ct.call(t, ct.c.handleCadParams, "POST", "/x", id, `{"values":{"w":"9"}}`)
	if rec := ct.wait(t, id); rec.Status != "failed" || !strings.Contains(rec.Error, "node gone") {
		t.Errorf("no node: %+v", rec)
	}
}

func TestSTLNumbers(t *testing.T) {
	// One triangle, not at the origin: 80 bytes of header, a count, a normal, three corners.
	b := make([]byte, 84+50)
	binary.LittleEndian.PutUint32(b[80:], 1)
	for i, v := range []float32{-1, 2, 3, 4.256, 2, 3, -1, 7, 3.5} {
		binary.LittleEndian.PutUint32(b[84+12+4*i:], math.Float32bits(v))
	}
	if size, tris, err := stlStats(b); err != nil || tris != 1 || size != [3]float64{5.26, 5, 0.5} {
		t.Errorf("binary: %v %d %v", size, tris, err)
	}
	text := "solid x\nfacet normal 0 0 1\nouter loop\nvertex -1 2 3\nvertex 4.256 2 3\nvertex -1 7 3.5\nendloop\nendfacet\nendsolid\n"
	if size, tris, err := stlStats([]byte(text)); err != nil || tris != 1 || size != [3]float64{5.26, 5, 0.5} {
		t.Errorf("text: %v %d %v", size, tris, err)
	}
	for what, bad := range map[string][]byte{"empty": nil, "no triangles": make([]byte, 84), "cut off": b[:120], "text without corners": []byte("solid x\nendsolid"), "a bad number": []byte("solid x\nvertex 1 b 2\n")} {
		if _, _, err := stlStats(bad); err == nil {
			t.Errorf("%s was accepted", what)
		}
	}
}

func TestCadApplyOverridesOnlyAtTheTop(t *testing.T) {
	code := "w = 10; // [1:50]\n h = 2;\nmodule m() { // { in a comment\n  w = 3;\n}\nw2 = 4;"
	got := cadApplyOverrides(code, map[string]string{"w": "20", "w2": "5"})
	if want := "w = 20; // [1:50]\n h = 2;\nmodule m() { // { in a comment\n  w = 3;\n}\nw2 = 5;"; got != want {
		t.Errorf("got %q", got)
	}
	if cadApplyOverrides(code, nil) != code {
		t.Error("changed without values")
	}
	if s := cadAsksSuffix(&CadRec{Asks: []CadTurn{{Text: "first"}, {Text: "wider"}, {Text: "taller"}}}); s != "; then: wider; then: taller" {
		t.Errorf("asks: %q", s)
	}
}

func TestCadLookupParts(t *testing.T) {
	if q := cadQueries("1. dimensions of a bolt\n- \"M8 nut\"\n\nNONE\n```\n" + strings.Repeat("x", 201) + "\n* third\nfourth\nfifth\nsixth"); len(q) != cadLookupQueries || q[0] != "dimensions of a bolt" || q[1] != "M8 nut" {
		t.Errorf("queries: %q", q)
	}
	if r := parseCadRefs(`Here: [{"name":" bolt ","value":"8 mm","source":"a.example"},{"name":"","value":"x"},{"name":"y","value":" "}] ok`); len(r) != 1 || r[0].Name != "bolt" || r[0].Source != "a.example" {
		t.Errorf("measurements: %+v", r)
	}
	for _, bad := range []string{"", "[", "] [", "[1", `[{"name":1}]`} {
		if r := parseCadRefs(bad); r != nil {
			t.Errorf("%q: %+v", bad, r)
		}
	}
	many := "[" + strings.TrimSuffix(strings.Repeat(`{"name":"a","value":"b"},`, cadMaxRefs+5), ",") + "]"
	if r := parseCadRefs(many); len(r) != cadMaxRefs {
		t.Errorf("%d measurements", len(r))
	}
	for u, want := range map[string]string{"https://www.shop.example:8080/a": "shop.example", "not an address": "not an address"} {
		if s := siteName(u); s != want {
			t.Errorf("%s: %s", u, s)
		}
	}
	if s := cadRefsText([]CadRef{{Name: "bolt", Value: "8 mm", Source: "a.example"}, {Name: "nut", Value: "13 mm"}}, true); !strings.HasSuffix(s, "- bolt: 8 mm (a.example)\n- nut: 13 mm\n") {
		t.Errorf("text: %q", s)
	}
	if cadRefsText(nil, false) != "" || cadRefsText(nil, true) == "" {
		t.Error("the text without measurements")
	}
}

func newCadID(t *testing.T, ct *cadTest, body string) string {
	t.Helper()
	return ct.call(t, ct.c.handleNewCad, "POST", "/api/cad", "", body)["model"].(map[string]any)["id"].(string)
}

func TestCadAskAfterARunWithoutAFile(t *testing.T) {
	ct := newCadTest(t) // the first model call fails
	id := newCadID(t, ct, `{"prompt":"a 10 mm block","rounds":2}`)
	if rec := ct.wait(t, id); rec.Status != "failed" {
		t.Fatalf("%+v", rec)
	}
	ct.mu.Lock()
	ct.seen, ct.replies = nil, []string{"```openscad\ncube([10, 5, 2]);\n```", "OK"}
	ct.mu.Unlock()
	ct.call(t, ct.c.handleCadAsk, "POST", "/x", id, `{"text":"only a plain plate, no screw holes"}`)
	if rec := ct.wait(t, id); rec.Status != "done" {
		t.Fatalf("%+v", rec)
	}
	if got := ct.seen[0][1].Content; !strings.Contains(got, "a 10 mm block") || !strings.Contains(got, "no screw holes") {
		t.Errorf("the model was asked only: %q", got)
	}
}

func TestCadKeepsAGoodModelWhenItsCorrectionIsLost(t *testing.T) {
	for name, second := range map[string]struct {
		stl []byte
		err error
	}{"the renderer is away": {nil, errors.New("render on n: it ran past its time limit")}, "nothing solid in it": {[]byte("solid x\nendsolid x\n"), nil}} {
		ct := newCadTest(t, "```openscad\ncube([10, 5, 2]);\n```", "```openscad\ncube([11, 5, 2]);\n```")
		in, n := ct.c.cad.renderStub, 0
		ct.c.cad.renderStub = func(ctx context.Context, code string, defs map[string]string) ([]byte, string, error) {
			if n++; n == 2 {
				return second.stl, "", second.err
			}
			return in(ctx, code, defs)
		}
		id := newCadID(t, ct, `{"prompt":"a block","rounds":4}`)
		if rec := ct.wait(t, id); rec.Status != "done" || rec.Version != 1 || !strings.Contains(ct.c.cadCode(id), "[10, 5, 2]") {
			t.Errorf("%s: status %s, version %d, error %q", name, rec.Status, rec.Version, rec.Error)
		}
	}
}

func TestCadAnOKWithWordsIsNoFile(t *testing.T) {
	ct := newCadTest(t, "```openscad\ncube([10, 5, 2]);\n```", "OK. The part is 70 x 50 mm (as asked); nothing to change.")
	id := newCadID(t, ct, `{"prompt":"a block","rounds":4}`)
	if rec := ct.wait(t, id); rec.Status != "done" || rec.Version != 1 || len(ct.renders) != 1 {
		t.Errorf("status %s, version %d, %d renders", rec.Status, rec.Version, len(ct.renders))
	}
	for in, want := range map[string]bool{
		"The part is 70 x 50 mm (as asked); nothing to change.":          false,
		"w = 30;\nmodule m() {\n  cube(w);\n}\nm();\n// the end of it\n": true,
		"w = 30;\ndifference() {\n  cube(w);\n}\n/* a last\n   word */":  true,
	} {
		if code, ok := cadExtract(in); ok != want {
			t.Errorf("cadExtract(%q) = %q, %v", in, code, ok)
		}
	}
}

func TestCadCountsCharacters(t *testing.T) {
	ct := newCadTest(t, "```openscad\ncube([10, 5, 2]);\n```", "OK", "```openscad\ncube([12, 5, 2]);\n```", "OK")
	long := strings.Repeat("ж", cadMaxPrompt)
	id := newCadID(t, ct, `{"prompt":"`+long+`"}`)
	ct.wait(t, id)
	ct.call(t, ct.c.handleCadAsk, "POST", "/x", id, `{"text":"`+long+`"}`)
	ct.wait(t, id)
	r := httptest.NewRequest("POST", "/x", strings.NewReader(`{"text":"`+long+`ж"}`))
	r.SetPathValue("id", id)
	w := httptest.NewRecorder()
	ct.c.handleCadAsk(w, r)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "too long") {
		t.Errorf("one more: %d %s", w.Code, w.Body.String())
	}
}
