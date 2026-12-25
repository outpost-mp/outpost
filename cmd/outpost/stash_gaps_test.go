package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// Tests for the Stash that mutation testing (testing/mutate) showed were missing: files and passages survive a
// restart, a failed save is not called ready, and the passages are cut and ranked as the settings say.

func (r *stashRig) create(body string) stashView {
	r.t.Helper()
	rec := r.do("POST", "/api/stash", body)
	var v stashView
	json.Unmarshal(rec.Body.Bytes(), &v)
	if rec.Code != 200 {
		r.t.Fatalf("create %s: %d %s", body, rec.Code, rec.Body)
	}
	return v
}

func (r *stashRig) upload(id, name, body string) Resource {
	r.t.Helper()
	rec := r.do("POST", "/api/stash/"+id+"/resources?name="+name, body)
	var v Resource
	json.Unmarshal(rec.Body.Bytes(), &v)
	if rec.Code != 200 {
		r.t.Fatalf("upload %s: %d %s", name, rec.Code, rec.Body)
	}
	return v
}

// idle waits until nothing is being indexed.
func (r *stashRig) idle(s *Stash) {
	r.t.Helper()
	for range 500 {
		s.mu.RLock()
		w := s.working
		s.mu.RUnlock()
		if !w {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.t.Fatal("indexing never ended")
}

// restarted reads the stashes from disk as a new controller does.
func (r *stashRig) restarted() *Controller { return &Controller{dataDir: r.c.dataDir} }

func TestStashSurvivesARestart(t *testing.T) {
	r := newStashRig(t)
	v := r.create(`{"name":" Pump   manuals ","description":" for the shed "}`)
	r.upload(v.ID, "a.txt", "The warranty covers the pump for twelve months.")
	r.upload(v.ID, "b.md", "Clean the filter weekly.")
	s := r.c.stashGet(v.ID)
	r.waitReady(v.ID)
	r.idle(s)
	back := r.restarted().stashGet(v.ID)
	if back == nil || back.Name != "Pump manuals" || back.Description != "for the shed" || back.Model != s.Model || back.Dim != s.Dim || !back.vectorsOK() ||
		!slices.Equal(back.idx.ps, s.idx.ps) || !slices.Equal(back.idx.vecs, s.idx.vecs) || len(back.idx.vecs) == 0 {
		t.Fatalf("after a restart: %+v", back)
	}
	for _, x := range back.Resources {
		if x.Status != resReady || x.Passages != 1 {
			t.Errorf("%s: %+v", x.Name, x)
		}
	}
	// Removing one file takes its passages and its vectors, on disk too, and leaves the other's.
	gone := s.Resources[0]
	if rec := r.do("DELETE", "/api/stash/"+v.ID+"/resources/"+gone.ID, ""); rec.Code != 200 {
		t.Fatalf("remove: %d", rec.Code)
	}
	keep := back.idx.vecs[back.Dim:]
	back = r.restarted().stashGet(v.ID)
	if len(back.idx.ps) != 1 || !strings.Contains(back.idx.ps[0].Text, "filter") || !slices.Equal(back.idx.vecs, keep) || len(back.Resources) != 1 {
		t.Errorf("after removing one: %+v", back.idx)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "files", gone.File)); err == nil {
		t.Error("the removed file is still on disk")
	}
	for _, p := range []string{"/resources/" + gone.ID, "/resources/none"} {
		if rec := r.do("DELETE", "/api/stash/"+v.ID+p, ""); rec.Code != 404 {
			t.Errorf("removing %s again: %d", p, rec.Code)
		}
	}
	// With the last one gone, another embedding model may be used without a re-index.
	r.do("DELETE", "/api/stash/"+v.ID+"/resources/"+s.Resources[0].ID, "")
	if s.Model != "" || s.Dim != 0 || s.idx.dim != 0 {
		t.Errorf("an empty stash is tied to %s", s.Model)
	}
	// Deleted is deleted.
	r.do("DELETE", "/api/stash/"+v.ID, "")
	if r.restarted().stashGet(v.ID) != nil {
		t.Error("a deleted stash came back")
	}
	if rec := r.do("DELETE", "/api/stash/"+v.ID, ""); rec.Code != 404 {
		t.Errorf("deleting it again: %d", rec.Code)
	}
	if _, err := r.c.stashAddResource(s, "late.txt", []byte("late")); err == nil {
		t.Error("a file was added to a deleted stash")
	}
}

func TestStashInterruptedByARestart(t *testing.T) {
	c := chatController(t)
	s, err := c.stashCreate("", "Manuals", "", "")
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	for i, st := range []string{resQueued, resIndexing, resReady} {
		s.Resources = append(s.Resources, &Resource{ID: fmt.Sprint(i), Status: st, Done: 3})
	}
	s.saveLocked()
	s.mu.Unlock()
	for name, b := range map[string]string{"damaged": `{"id":"dam`, "renamed": `{"id":"other"}`, "empty": ""} {
		d := filepath.Join(c.stashDir(), name)
		os.MkdirAll(d, 0o755)
		if b != "" {
			os.WriteFile(filepath.Join(d, "stash.json"), []byte(b), 0o600)
		}
	}
	os.WriteFile(filepath.Join(c.stashDir(), "note"), nil, 0o600)
	c2 := &Controller{dataDir: c.dataDir}
	if l := c2.stashList(); len(l) != 1 {
		t.Fatalf("%d stashes", len(l))
	}
	rs := c2.stashGet(s.ID).Resources
	if rs[0].Status != resFailed || rs[1].Status != resFailed || !strings.Contains(rs[1].Error, "Re-index") || rs[0].Done != 0 || rs[2].Status != resReady || rs[2].Error != "" {
		t.Errorf("after the restart: %+v %+v %+v", rs[0], rs[1], rs[2])
	}
}

func TestStashNamesAndLimits(t *testing.T) {
	c := chatController(t)
	mk := func(owner, name, project string) error { _, err := c.stashCreate(owner, name, "", project); return err }
	if err := mk("u1", "Notes", ""); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		owner, name, project string
		ok                   bool
	}{{"u1", "NOTES", "", false}, {"u2", "Notes", "", true}, {"u1", "Notes", "p1", true}, {"u1", " \x00 ", "", true}, {"u1", " \xff ", "", false}} {
		if err := mk(x.owner, x.name, x.project); (err == nil) != x.ok {
			t.Errorf("%+v: %v", x, err)
		}
	}
	for i := range maxStashes {
		if err := mk("u3", fmt.Sprintf("S%02d", i), ""); err != nil {
			t.Fatalf("stash %d: %v", i+1, err)
		}
	}
	if err := mk("u3", "one more", ""); err == nil || !strings.Contains(err.Error(), "too many") {
		t.Errorf("past the limit: %v", err)
	}
	if err := mk("u2", "still fine", ""); err != nil {
		t.Errorf("one person's stashes filled it for another: %v", err)
	}
	l := c.stashList()
	if !slices.IsSortedFunc(l, func(a, b *Stash) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) }) {
		t.Error("the list is not by name")
	}
	if got := cleanStashText(strings.Repeat("é", 90), stashNameMax); got != strings.Repeat("é", stashNameMax) {
		t.Errorf("a long name: %q", got)
	}
	for in, want := range map[string]string{" a.txt ": "a.txt", `C:\docs\a b.txt`: "a b.txt", "../../etc/x.md": "x.md", "": "Pasted text.txt", "/": "Pasted text.txt", ".": "Pasted text.txt", "a\x07b.txt": "ab.txt"} {
		if got := cleanResourceName(in); got != want {
			t.Errorf("file name %q: %q", in, got)
		}
	}
	if got := cleanResourceName(strings.Repeat("é", 130) + ".txt"); len(got) > maxFileName || !utf8.ValidString(got) || !strings.HasPrefix(got, "ééé") || !strings.HasSuffix(got, ".txt") {
		t.Errorf("a long file name: %q", got)
	}
}

func TestStashWhatMayBeAdded(t *testing.T) {
	r := newStashRig(t)
	v := r.create(`{"name":"M"}`)
	s := r.c.stashGet(v.ID)
	for name, tc := range map[string]struct{ body, says string }{
		"empty.txt": {"", "empty"}, "photo.bin": {"\x89PNG\x00\x01", "does not look like text"},
	} {
		if rec := r.do("POST", "/api/stash/"+v.ID+"/resources?name="+name, tc.body); rec.Code != 400 || !strings.Contains(rec.Body.String(), tc.says) {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if !textLike("x.txt", []byte(strings.Repeat("é", 5000)+"x")) || !textLike("x.txt", []byte("a"+strings.Repeat("é", 5000))) || !textLike("x.txt", []byte(strings.Repeat("😀", 3000))) || textLike("a.pdf", []byte("text")) {
		t.Error("what looks like text")
	}
	if _, err := r.c.stashAddResource(s, "big.txt", make([]byte, maxResourceBytes+1)); err == nil || !strings.Contains(err.Error(), "50 MB") {
		t.Errorf("too large: %v", err)
	}
	long := r.upload(v.ID, "x.averylongending", "words")
	short := r.upload(v.ID, "X.MD", "more words")
	if long.File != long.ID || short.File != short.ID+".md" || short.Name != "X.MD" || short.Kind != "text" || short.Bytes != 10 {
		t.Errorf("stored as %+v and %+v", long, short)
	}
	r.waitReady(v.ID)
	r.idle(s)
	s.mu.Lock()
	for len(s.Resources) < maxStashResources {
		s.Resources = append(s.Resources, &Resource{ID: "x", Status: resReady})
	}
	s.mu.Unlock()
	if _, err := r.c.stashAddResource(s, "one.txt", []byte("more")); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Errorf("too many: %v", err)
	}
	for _, p := range []string{"/api/stash/none/resources?name=a.txt", "/api/stash/none", "/api/stash/none/reindex", "/api/stash/none/search"} {
		if rec := r.do("POST", p, `{"q":"x"}`); rec.Code != 404 {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
	for _, p := range []string{"/api/stash/none/passages/0", "/api/stash/none/resources/x/file", "/api/stash/" + v.ID + "/resources/none/file"} {
		if rec := r.do("GET", p, ""); rec.Code != 404 {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
	rec := r.do("GET", "/api/stash/"+v.ID+"/resources/"+short.ID+"/file", "")
	if h := rec.Header(); h.Get("Content-Type") != "application/octet-stream" || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Content-Disposition") != `attachment; filename="X.MD"` {
		t.Errorf("a download is sent as %v", h) // never shown as a page of the controller's own
	}
	os.Remove(filepath.Join(s.dir, "files", short.File))
	if rec := r.do("GET", "/api/stash/"+v.ID+"/resources/"+short.ID+"/file", ""); rec.Code != 404 || !strings.Contains(rec.Body.String(), "add it again") {
		t.Errorf("a file missing on disk: %d %s", rec.Code, rec.Body)
	}
}

// inTheWay puts a folder where a file is to be written, so writing it fails; the returned function takes it away.
func inTheWay(t *testing.T, path string) func() {
	os.Remove(path)
	if err := os.MkdirAll(filepath.Join(path, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	return func() { os.RemoveAll(path) }
}

// When the index cannot be written, the file is not called ready: after a restart its passages would be gone.
func TestStashFailedSavesAreTold(t *testing.T) {
	r := newStashRig(t)
	v := r.create(`{"name":"M"}`)
	s := r.c.stashGet(v.ID)
	r.upload(v.ID, "a.txt", "The pump.")
	r.waitReady(v.ID)
	r.idle(s)
	undo := inTheWay(t, filepath.Join(s.dir, "vectors.bin"))
	r.upload(v.ID, "b.txt", "The filter.")
	r.idle(s)
	if x := s.Resources[1]; x.Status != resFailed || x.Error == "" {
		t.Errorf("not written to disk, but shown as %s", x.Status)
	}
	undo()
	if rec := r.do("POST", "/api/stash/"+v.ID+"/reindex", ""); rec.Code != 200 {
		t.Fatalf("re-index: %d", rec.Code)
	}
	r.idle(s)
	back := r.restarted().stashGet(v.ID)
	if len(back.idx.ps) != 2 || !back.vectorsOK() || back.Resources[1].Status != resReady || back.Resources[1].Error != "" {
		t.Errorf("after re-indexing: %+v, %d passages", back.Resources[1], len(back.idx.ps))
	}
	// Re-embedding for another model: the old vectors and the old model's name stay together.
	s.mu.Lock()
	s.Model = "older"
	old := slices.Clone(s.idx.vecs)
	s.mu.Unlock()
	undo = inTheWay(t, filepath.Join(s.dir, "vectors.bin"))
	r.do("POST", "/api/stash/"+v.ID+"/reindex", "")
	r.idle(s)
	if s.Model != "older" || !slices.Equal(s.idx.vecs, old) || s.Resources[0].Status != resFailed {
		t.Errorf("model %s, first file %s", s.Model, s.Resources[0].Status)
	}
	undo()
	r.do("POST", "/api/stash/"+v.ID+"/reindex", "")
	r.idle(s)
	back = r.restarted().stashGet(v.ID)
	if back.Model != "nomic-embed-text-v1.5-q8" || !back.vectorsOK() || back.Resources[0].Status != resReady || back.Resources[1].Status != resReady {
		t.Errorf("re-embedded: %+v", back)
	}
	// A file that could not be listed is not kept half added.
	undo = inTheWay(t, filepath.Join(s.dir, "stash.json"))
	if rec := r.do("POST", "/api/stash/"+v.ID+"/resources?name=c.txt", "The valve."); rec.Code != 400 || len(s.Resources) != 2 {
		t.Errorf("not saved: %d, %d files listed", rec.Code, len(s.Resources))
	}
	if ents, _ := os.ReadDir(filepath.Join(s.dir, "files")); len(ents) != 2 {
		t.Errorf("%d files on disk", len(ents))
	}
	if rec := r.do("POST", "/api/stash/"+v.ID, `{"name":"N"}`); rec.Code != 500 {
		t.Errorf("a rename that was not saved: %d", rec.Code)
	}
	undo()
}

func TestStashReindexRetriesWhatFailed(t *testing.T) {
	r := newStashRig(t)
	v := r.create(`{"name":"M"}`)
	s := r.c.stashGet(v.ID)
	r.upload(v.ID, "a.txt", "The pump.")
	r.upload(v.ID, "blank.txt", "  \n ")
	r.idle(s)
	if x := s.Resources[1]; x.Status != resFailed || !strings.Contains(x.Error, "no text") {
		t.Errorf("a file without text: %+v", x)
	}
	var list struct{ Stash stashView }
	json.Unmarshal(r.do("GET", "/api/stash/"+v.ID, "").Body.Bytes(), &list)
	if list.Stash.Failed != 1 || list.Stash.Bytes != int64(len("The pump.")+4) || list.Stash.Resources != 2 {
		t.Errorf("counted: %+v", list.Stash)
	}
	os.WriteFile(filepath.Join(s.dir, "files", s.Resources[1].File), []byte("The filter."), 0o600)
	s.mu.Lock()
	s.working = true
	s.mu.Unlock()
	if rec := r.do("POST", "/api/stash/"+v.ID+"/reindex", ""); rec.Code != 409 {
		t.Errorf("twice at once: %d", rec.Code)
	}
	s.mu.Lock()
	s.working = false
	s.mu.Unlock()
	r.do("POST", "/api/stash/"+v.ID+"/reindex", "")
	r.idle(s)
	if len(s.idx.ps) != 2 || s.Resources[1].Status != resReady {
		t.Errorf("tried again: %+v, %d passages", s.Resources[1], len(s.idx.ps))
	}
	// No embedding model: said, and nothing is marked.
	delete(r.c.models, "nomic-embed-text-v1.5-q8")
	if rec := r.do("POST", "/api/stash/"+v.ID+"/reindex", ""); rec.Code != 409 || s.Resources[0].Status != resReady {
		t.Errorf("without a model: %d", rec.Code)
	}
	r.upload(v.ID, "c.txt", "The valve.")
	r.idle(s)
	if x := s.Resources[2]; x.Status != resFailed || x.Error == "" {
		t.Errorf("indexed without a model: %+v", x)
	}
}

// Passage size and overlap are the ones shown, also when they were never set or the overlap is none.
func TestStashCutOfOlderVersions(t *testing.T) {
	for in, want := range map[string][2]int{
		`{}`:                                {stashChunkDefault, stashOverlapDefault}, // never set
		`{"chunk_chars":600}`:               {600, 0},                                 // none, chosen in a version that left it out
		`{"chunk_chars":600,"overlap":-1}`:  {600, 0},
		`{"chunk_chars":600,"overlap":120}`: {600, 120},
	} {
		var s Stash
		if err := json.Unmarshal([]byte(in), &s); err != nil {
			t.Fatal(err)
		}
		if size, ov := s.cut(); size != want[0] || ov != want[1] {
			t.Errorf("%s: %d, %d", in, size, ov)
		}
	}
}

func TestStashCutAsShown(t *testing.T) {
	r := newStashRig(t)
	v := r.create(`{"name":"M"}`)
	s := r.c.stashGet(v.ID)
	if v.ChunkChars != stashChunkDefault || v.Overlap != stashOverlapDefault {
		t.Fatalf("a new stash: %+v", v)
	}
	var words []string
	for i := range 600 {
		words = append(words, fmt.Sprintf("w%03d", i))
	}
	r.upload(v.ID, "a.txt", strings.Join(words, " "))
	r.waitReady(v.ID)
	r.idle(s)
	overlap := func() int {
		n := 0
		for i := 1; i < len(s.idx.ps); i++ {
			if head, _, ok := strings.Cut(s.idx.ps[i].Text, " … "); ok {
				if !strings.HasSuffix(s.idx.ps[i-1].Text, head) {
					t.Fatalf("passage %d repeats %q, which is not the end of the one before", i, head)
				}
				n = max(n, len(head))
			}
		}
		return n
	}
	if n := overlap(); n < 100 || n > stashOverlapDefault || len(s.idx.ps) != 4 {
		t.Errorf("by default %d passages repeat %d characters", len(s.idx.ps), n)
	}
	set := func(body string, code, size, over int) {
		t.Helper()
		rec := r.do("POST", "/api/stash/"+v.ID, body)
		var got stashView
		json.Unmarshal(rec.Body.Bytes(), &got)
		if rec.Code != code || (code == 200 && (got.ChunkChars != size || got.Overlap != over)) {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
		r.idle(s)
	}
	set(`{"overlap":0}`, 200, 800, 0)
	if n := overlap(); n != 0 {
		t.Errorf("with no overlap set, %d characters are repeated", n)
	}
	if b := r.restarted().stashGet(v.ID); r.c.stashViewOf(b).Overlap != 0 {
		t.Error("no overlap is forgotten by a restart")
	}
	set(`{"chunk_chars":2400}`, 200, 2400, 0)
	set(`{"chunk_chars":900,"overlap":300}`, 200, 900, 300)
	set(`{"chunk_chars":300}`, 200, 300, 100) // smaller passages bring the overlap down with them
	for _, bad := range []string{`{"chunk_chars":299}`, `{"chunk_chars":2401}`, `{"overlap":101}`, `{"overlap":-1}`, `{"name":" "}`, `{`} {
		set(bad, 400, 0, 0)
	}
	was := s.idx
	set(`{"chunk_chars":300,"overlap":100,"description":"same"}`, 200, 300, 100)
	if s.idx != was || s.Description != "same" {
		t.Error("saving the same sizes cut everything again")
	}
}

func TestStashListPerPersonAndProject(t *testing.T) {
	r := newStashRig(t)
	r.c.stashCreate("", "Mine", "", "")
	r.c.stashCreate("", "Of the project", "", "p1")
	r.c.stashCreate("u1", "Theirs", "", "")
	names := func(q string) string {
		var v struct {
			Stashes    []stashView
			EmbedModel string `json:"embed_model"`
			EmbedReady bool   `json:"embed_ready"`
		}
		json.Unmarshal(r.do("GET", "/api/stash"+q, "").Body.Bytes(), &v)
		if v.EmbedModel != "nomic-embed-text-v1.5-q8" || !v.EmbedReady {
			t.Errorf("the model in use: %+v", v)
		}
		var out []string
		for _, s := range v.Stashes {
			out = append(out, s.Name)
		}
		return strings.Join(out, ", ")
	}
	for q, want := range map[string]string{"": "Mine", "?all=1": "Mine, Of the project", "?project=p1": "Of the project", "?project=p2": ""} {
		if got := names(q); got != want {
			t.Errorf("%q lists %q", q, got)
		}
	}
	// Kept after its project is deleted: an ordinary one, under a name that says where it came from.
	var id string
	for _, s := range r.c.stashList() {
		if s.ProjectID != "" {
			id = s.ID
		}
	}
	r.c.stashDetach(id, "Shed")
	if s := r.restarted().stashGet(id); s.ProjectID != "" || s.Name != "Archived: Shed" {
		t.Errorf("detached: %+v", s)
	}
}

func TestStashStatusAndProgress(t *testing.T) {
	c, _, _ := embedController(t)
	res := func(st ...string) (out []*Resource) {
		for _, x := range st {
			out = append(out, &Resource{Status: x})
		}
		return
	}
	const m = "nomic-embed-text-v1.5-q8"
	full := &stashIndex{dim: 1, ps: []Passage{{}, {}}, vecs: []float32{1, 1}}
	for name, tc := range map[string]struct {
		s    *Stash
		want string
	}{
		"empty":            {&Stash{}, "empty"},
		"queued":           {&Stash{Resources: res(resReady, resQueued)}, "indexing"},
		"indexing":         {&Stash{Resources: res(resIndexing)}, "indexing"},
		"ready":            {&Stash{Resources: res(resReady), Model: m, Dim: 1, idx: full}, "ready"},
		"another model":    {&Stash{Resources: res(resReady), Model: "older", Dim: 1, idx: full}, "needs_reindex"},
		"vectors missing":  {&Stash{Resources: res(resReady), Model: m, Dim: 1, idx: &stashIndex{dim: 1, ps: full.ps, vecs: []float32{1}}}, "needs_reindex"},
		"nothing inside":   {&Stash{Resources: res(resFailed), Model: "older"}, "ready"},
		"never had vector": {&Stash{Resources: res(resReady), idx: &stashIndex{ps: full.ps}}, "needs_reindex"},
	} {
		if got := c.stashViewOf(tc.s).Status; got != tc.want {
			t.Errorf("%s: %s", name, got)
		}
	}
	s := &Stash{Resources: []*Resource{{Status: resReady, Done: 9, Total: 9}, {Status: resIndexing, Done: 3, Total: 4}, {Status: resQueued}, {Status: resQueued}}}
	if got := c.stashViewOf(s).Progress; got != 50 {
		t.Errorf("progress %d%%", got)
	}
}

func TestStashPassageNeighbours(t *testing.T) {
	r := newStashRig(t)
	v := r.create(`{"name":"M"}`)
	s := r.c.stashGet(v.ID)
	s.Resources = []*Resource{{ID: "a", Name: "a.txt"}}
	s.idx = &stashIndex{ps: []Passage{{Res: "a", Text: "one"}, {Res: "a", Text: "two"}, {Res: "a", Text: "three"}, {Res: "b", Text: "four"}}}
	get := func(n string) (int, map[string]any) {
		rec := r.do("GET", "/api/stash/"+v.ID+"/passages/"+n, "")
		var m map[string]any
		json.Unmarshal(rec.Body.Bytes(), &m)
		return rec.Code, m
	}
	for n, want := range map[string][3]any{"0": {nil, "two", "a.txt"}, "1": {"one", "three", "a.txt"}, "2": {"two", nil, "a.txt"}, "3": {nil, nil, "(removed)"}} {
		if code, m := get(n); code != 200 || m["before"] != want[0] || m["after"] != want[1] || m["resource"] != want[2] || m["stash"] != "M" {
			t.Errorf("passage %s: %d %v", n, code, m)
		}
	}
	for _, n := range []string{"4", "-1"} {
		if code, _ := get(n); code != 404 {
			t.Errorf("passage %s: %d", n, code)
		}
	}
}

func TestStashSearchAcrossSeveral(t *testing.T) {
	r := newStashRig(t)
	a, b := r.create(`{"name":"A"}`), r.create(`{"name":"B"}`)
	r.upload(a.ID, "a.txt", "The pump warranty is twelve months.")
	r.upload(b.ID, "b.txt", "The pump needs oil.")
	for _, id := range []string{a.ID, b.ID} {
		r.waitReady(id)
		r.idle(r.c.stashGet(id))
	}
	ctx := context.Background()
	hits, note, err := r.c.stashSearch(ctx, []string{a.ID, "none", b.ID}, "pump warranty", 5)
	if err != nil || note != "" || len(hits) != 2 || hits[0].Stash != a.ID || hits[0].ResName != "a.txt" || hits[1].Stash != b.ID || hits[0].Terms != 2 {
		t.Fatalf("%+v %q %v", hits, note, err)
	}
	if hits, _, _ := r.c.stashSearch(ctx, []string{a.ID, b.ID}, "pump", 1); len(hits) != 1 {
		t.Errorf("%d hits, asked for one", len(hits))
	}
	if _, _, err := r.c.stashSearch(ctx, []string{"none"}, "pump", 1); err == nil {
		t.Error("nothing to search")
	}
	r.c.stashGet(b.ID).Model = "older"
	if hits, note, _ := r.c.stashSearch(ctx, []string{a.ID, b.ID}, "pump", 5); len(hits) != 2 || !strings.Contains(note, "re-indexing") {
		t.Errorf("one made with an older model: %d hits, %q", len(hits), note)
	}
	delete(r.c.models, "nomic-embed-text-v1.5-q8")
	if hits, note, _ := r.c.stashSearch(ctx, []string{a.ID}, "pump", 5); len(hits) != 1 || !strings.Contains(note, "no embedding model") {
		t.Errorf("no model: %d hits, %q", len(hits), note)
	}
	for body, code := range map[string]int{`{"q":" "}`: 400, `{`: 400, `{"q":"pump"}`: 200} {
		rec := r.do("POST", "/api/stash/"+a.ID+"/search", body)
		if rec.Code != code || (code == 200 && strings.Count(rec.Body.String(), `"resource"`) != 1) {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
}

// Scores by hand: rarer words count more, repeats count less each time, longer passages count less.
func TestStashWordScores(t *testing.T) {
	ix := &stashIndex{ps: []Passage{{Text: "pump pump valve"}, {Text: "pump oil and more oil in the shed"}, {Text: "a b paint"}}}
	ix.build()
	if ix.avg != 14.0/3 || !slices.Equal(ix.lens, []int{3, 8, 3}) || len(ix.post["a"]) != 0 {
		t.Fatalf("lengths %v, average %v", ix.lens, ix.avg)
	}
	near := func(got, want float64) bool { return math.Abs(got-want) < 1e-9 }
	idf := func(df float64) float64 { return math.Log(1 + (3-df+0.5)/(df+0.5)) }
	w := func(tf, dl float64) float64 { return tf * 2.2 / (tf + 1.2*(0.25+0.75*dl/(14.0/3))) }
	sc, terms, _ := ix.bm25("Pump, pump the valve? zebra")
	if len(sc) != 2 || !near(sc[0], idf(2)*w(2, 3)+idf(1)*w(1, 3)) || !near(sc[1], idf(2)*w(1, 8)) || terms[0] != 2 || terms[1] != 1 {
		t.Errorf("scores %v, words %v", sc, terms)
	}
	h := ix.search("pump valve", nil, 5)
	if len(h) != 2 || h[0].Index != 0 || h[0].Score != 1 || !near(h[1].Score, sc[1]/sc[0]) || h[0].Fused != 1 || !near(h[1].Fused, sc[1]/sc[0]) || h[0].Cos != 0 {
		t.Errorf("words only: %+v", h)
	}
	ix.dim, ix.vecs = 2, []float32{0, 1, 0.5, 0.5, -1, 0}
	h = ix.search("valve", []float32{1, 0}, 5)
	if len(h) != 3 || h[0].Index != 0 || !near(h[0].Fused, 0.5) || h[1].Index != 1 || !near(h[1].Cos, 0.5) || !near(h[1].Score, 0.5) || h[2].Cos != 0 {
		t.Errorf("both: %+v", h)
	}
	if len(ix.search("valve", nil, 0)) != 0 || len((&stashIndex{}).search("valve", nil, 5)) != 0 || len(ix.search("valve", []float32{1}, 5)) != 1 {
		t.Error("nothing asked, nothing there, or a question of another length")
	}
	for hit, want := range map[StashHit]bool{{Cos: 0.45}: true, {Cos: 0.44, Terms: 1}: false, {Terms: 2}: true} {
		if hit.relevant() != want {
			t.Errorf("%+v relevant: %v", hit, !want)
		}
	}
}

func TestChunkTextEdges(t *testing.T) {
	texts := func(ps []Passage) (out []string) {
		for _, p := range ps {
			out = append(out, fmt.Sprintf("%d/%d:%s", p.N, p.Page, p.Text))
		}
		return
	}
	for name, tc := range map[string]struct {
		text       string
		size, over int
		want       []string
	}{
		"paragraphs that fit are joined":     {"aaa\n\nbbb\n \n\ncccc", 8, 0, []string{"1/0:aaa\n\nbbb", "2/0:cccc"}},
		"just too long to join":              {"aaa\n\nbbbb", 8, 0, []string{"1/0:aaa", "2/0:bbbb"}},
		"pages stay apart":                   {"front\n[page 3]\none\n[page 4]\ntwo", 100, 10, []string{"1/0:front", "2/3:one", "3/4:two"}},
		"a page that begins the text":        {"[page 1]\none", 100, 10, []string{"1/1:one"}},
		"sentences are kept whole":           {"One two. Three four! Five.", 14, 0, []string{"1/0:One two.", "2/0:Three four!", "3/0:Five."}},
		"lines of one paragraph":             {"first line\nsecond line\nthird", 23, 0, []string{"1/0:first line\nsecond line", "2/0:third"}},
		"words of a long sentence":           {"alpha beta gamma delta", 11, 0, []string{"1/0:alpha beta", "2/0:gamma delta"}},
		"a word longer than a passage":       {"hi abcdefghij yo", 4, 0, []string{"1/0:hi", "2/0:abcd", "3/0:efgh", "4/0:ij", "5/0:yo"}},
		"the end is repeated from a word on": {"alpha beta gamma delta", 12, 5, []string{"1/0:alpha beta", "2/0:beta … gamma delta"}},
	} {
		if got := texts(chunkText("r", tc.text, tc.size, tc.over)); !slices.Equal(got, tc.want) {
			t.Errorf("%s:\n%q\nwant\n%q", name, got, tc.want)
		}
	}
	if got := wordTail("short", 5); got != "" {
		t.Errorf("a passage shorter than the overlap is repeated whole: %q", got)
	}
	// No words are lost, whatever the size.
	text := strings.Repeat("Der Fluß fließt. Ein sehr langes Wort: Donaudampfschifffahrtsgesellschaft!\nNächste Zeile\n\n", 20)
	for size := 5; size < 200; size += 13 {
		var all string
		for _, p := range chunkText("r", text, size, 0) {
			if n := utf8.RuneCountInString(p.Text); n > size+1 {
				t.Fatalf("size %d: a passage of %d", size, n)
			}
			all += p.Text
		}
		squeeze := func(s string) string { return strings.Join(strings.Fields(s), "") }
		if squeeze(all) != squeeze(text) {
			t.Fatalf("size %d: words were lost", size)
		}
	}
}

func TestStashChatHelpers(t *testing.T) {
	c := chatController(t)
	var ids []string
	for i := range 7 {
		s, err := c.stashCreate(map[bool]string{true: "u2", false: "u1"}[i == 0], fmt.Sprint(i), "", "")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, s.ID)
	}
	got := c.validStashIDsFor("u1", append([]string{ids[1], "none"}, ids...))
	if !slices.Equal(got, ids[1:6]) {
		t.Errorf("a chat may search %v of %v", got, ids)
	}
	u := func(s ...string) (h []ChatMessage) {
		for _, x := range s {
			h = append(h, ChatMessage{Role: "user", Content: x}, ChatMessage{Role: "assistant", Content: "ok"})
		}
		return
	}
	for want, h := range map[string][]ChatMessage{
		"":                                       nil,
		"before how long is it covered":          u("before", "how long is it covered"),
		"how long is the pump covered":           u("before", "how long is the pump covered"),
		"weight of the 400? What about the 600?": u("weight of the 400?", "What about the 600?"),
		"the pump and the filter?":               u("the pump", "and the filter?"),
		"and it?":                                u("and it?"),
		"what does this document say":            u("text of a file\n---\nUser question:\nwhat does this document say"),
	} {
		if got := stashQuestion(h); got != want {
			t.Errorf("searched for %q, want %q", got, want)
		}
	}
	f := &stashFound{searched: "Searched M", sources: []StashSource{{N: 1}, {N: 2}, {N: 3}}}
	m := &ChatMsg{Text: "As [2] says."}
	f.apply(m)
	if len(m.Sources) != 1 || m.Sources[0].N != 2 || m.Searched != "Searched M" {
		t.Errorf("cited one: %+v", m)
	}
	m.Text = "No citation."
	if f.apply(m); len(m.Sources) != 3 {
		t.Errorf("cited none: %+v", m)
	}
}

// The number saved with an answer still opens its passage when the list around it has changed, and nothing else.
func TestSourceChipOpensItsOwnPassage(t *testing.T) {
	r := newStashRig(t)
	v := r.create(`{"name":"M"}`)
	ids := map[string]string{}
	for _, f := range [][2]string{{"a.txt", "The office closes at noon in December."}, {"b.txt", "The pump warranty lasts twelve months."}, {"c.txt", "Parking costs four euros."}} {
		var res Resource
		json.Unmarshal(r.do("POST", "/api/stash/"+v.ID+"/resources?name="+f[0], f[1]).Body.Bytes(), &res)
		ids[f[0]] = res.ID
		r.waitReady(v.ID)
	}
	_, f := r.c.withStash(t.Context(), []string{v.ID}, []ChatMessage{{Role: "user", Content: "How long is the pump warranty in months?"}})
	if f == nil || len(f.sources) == 0 || f.sources[0].Resource != "b.txt" {
		t.Fatalf("%+v", f)
	}
	src := f.sources[0]
	b, _ := json.Marshal(src)
	var back, old StashSource
	if json.Unmarshal(b, &back); back != src {
		t.Errorf("saved and read again: %+v", back)
	}
	was := src
	was.Index = 1 // what older versions saved: its place in the list
	b, _ = json.Marshal(was)
	if json.Unmarshal(b, &old); old.Index < minPassageRef {
		t.Errorf("an answer of an older version: %+v", old)
	} else if s := r.c.stashGet(v.ID); s.findPassageLocked(old.Index) != s.findPassageLocked(src.Index) {
		t.Errorf("an answer of an older version opens passage %d", s.findPassageLocked(old.Index))
	}
	open := func() (int, string) {
		rec := r.do("GET", "/api/stash/"+v.ID+"/passages/"+strconv.Itoa(src.Index), "")
		return rec.Code, rec.Body.String()
	}
	r.do("DELETE", "/api/stash/"+v.ID+"/resources/"+ids["a.txt"], "")
	if code, body := open(); code != 200 || !strings.Contains(body, "warranty") {
		t.Errorf("after another file was removed: %d %s", code, body)
	}
	r.do("POST", "/api/stash/"+v.ID+"/reindex", "")
	r.waitReady(v.ID)
	if code, body := open(); code != 200 || !strings.Contains(body, "warranty") {
		t.Errorf("after Re-index: %d %s", code, body)
	}
	r.do("DELETE", "/api/stash/"+v.ID+"/resources/"+ids["b.txt"], "")
	if code, body := open(); code != 404 || !strings.Contains(body, "no longer in the folder") {
		t.Errorf("after its file was removed: %d %s", code, body)
	}
}

func TestQuestionsWithoutSpacesStandAlone(t *testing.T) {
	ask := func(q string) string {
		return stashQuestion([]ChatMessage{{Role: "user", Content: "公司的年假政策是怎样规定的？"}, {Role: "assistant", Content: "x"}, {Role: "user", Content: q}})
	}
	if q := ask("水泵的保修期是多少个月？"); strings.Contains(q, "年假") {
		t.Errorf("a whole question is searched for as %q", q)
	}
	if q := ask("那酒店呢？"); !strings.Contains(q, "年假") {
		t.Errorf("a question that leans on the one before it is searched for as %q", q)
	}
}

func TestFollowUpSearchesTheDocumentsForItself(t *testing.T) {
	c := chatController(t)
	p := &Project{ID: "p1", Name: "Dice", dir: t.TempDir(), slot: make(chan struct{}, 1)}
	c.projects = map[string]*Project{"p1": p}
	s, _ := c.projectStash(p, true)
	s.Resources = []*Resource{{ID: "r1", Name: "dice.md", Status: resReady}, {ID: "r2", Name: "tax.md", Status: resReady}}
	s.idx = &stashIndex{ps: []Passage{{Res: "r1", N: 1, Text: "The dice roller supports custom faces, twelve sides."}, {Res: "r2", N: 1, Text: "Invoice export: tax rate is 21 percent, rounded per line."}}}
	s.idx.build()
	tk := &Task{ID: "t1", dir: t.TempDir(), ProjectID: "p1", Planner: "node:n", Prompt: "Add custom faces to the dice roller", Round: 2,
		Messages: []TaskMessage{{Role: "user", Kind: "text", Round: 1, Text: "Add custom faces to the dice roller"}, {Role: "user", Kind: "text", Round: 2, Text: "Now add the invoice export with the right tax rate"}}}
	if got := c.stashContext(t.Context(), tk); !strings.Contains(got, "21 percent") {
		t.Errorf("round 2 planner gets %q", got)
	}
	tk.Messages = nil
	if q := tk.roundQuestion(); q != tk.Prompt {
		t.Errorf("with nothing written: %q", q)
	}
}

func TestProjectFoldersDoNotCountAsArtifactsFolders(t *testing.T) {
	c := chatController(t)
	c.projects = map[string]*Project{}
	for i := 0; i <= maxStashes; i++ {
		p := &Project{ID: fmt.Sprint("p", i), Name: fmt.Sprint("P", i), dir: t.TempDir(), slot: make(chan struct{}, 1)}
		if _, err := c.projectStash(p, true); err != nil {
			t.Fatalf("project %d: %v", i+1, err)
		}
	}
	for i := 0; i <= maxStashes; i++ {
		if _, err := c.stashCreate("", fmt.Sprint("F", i), "", ""); (err != nil) != (i == maxStashes) {
			t.Fatalf("folder %d: %v", i+1, err)
		}
	}
	if _, err := c.projectStash(&Project{ID: "px", Name: "X", dir: t.TempDir(), slot: make(chan struct{}, 1)}, true); err != nil {
		t.Errorf("a project beside %d ordinary folders: %v", maxStashes, err)
	}
}

// Run with -race: names change while chats and lists read them.
func TestFolderNamesAreReadUnderTheirLock(t *testing.T) {
	c := chatController(t)
	s, err := c.stashCreate("", "A", "", "")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 50 {
			n := fmt.Sprint("N", i)
			_ = c.stashApplyUpdate(s, &n, nil, nil, nil)
		}
	}()
	for range 50 {
		c.stashList()
		c.stashName(s.ID)
		c.withStash(t.Context(), []string{s.ID}, []ChatMessage{{Role: "user", Content: "How long is the pump warranty in months?"}})
		_, _ = c.stashCreate("", "N1", "", "")
	}
	<-done
}

// The passages of a table all begin with its first row; each answer still opens its own.
func TestSourceOfALongTableOpensItsOwnPassage(t *testing.T) {
	head := "Order number\tCustomer name\tDelivery address\tPostal code\tCity\tCountry\tProduct description\tQuantity ordered\tUnit price\tDiscount\tShipping method\tTracking number\tOrder status\tResponsible employee\tRemarks from customer\tInvoice sent"
	var b strings.Builder
	for p := range 3 {
		fmt.Fprintf(&b, "[page %d]\n%s\n", p+1, head)
		for i := range 40 {
			fmt.Fprintf(&b, "%d\tCust%d\tStreet\t1\tCity\tNL\tpump\t2\t3\t4\tpost\tT%d\topen\tAnn\tnone\tyes\n", i, i, p)
		}
	}
	ps := cutPassages("r", "orders.pdf", b.String(), 800, 120)
	if len(ps) < 6 || snippetOf(ps[0].Text) != snippetOf(ps[1].Text) {
		t.Fatalf("%d passages, or they do not begin alike", len(ps))
	}
	s := &Stash{Resources: []*Resource{{ID: "r", Name: "orders.pdf"}}, idx: &stashIndex{ps: ps}}
	for i, p := range ps {
		if got := s.findPassageLocked(passageRef("orders.pdf", p.Text, 0)); got != i {
			t.Errorf("passage %d opens %d", i, got)
		}
	}
	// Of an answer of an older version only the start and the page are known.
	if got := s.findPassageLocked(snippetRef("orders.pdf", snippetOf(ps[0].Text), 1)); got != -1 {
		t.Errorf("several on that page fit, and %d was taken", got)
	}
	s.idx.ps = []Passage{ps[0], ps[len(ps)-1]}
	if got := s.findPassageLocked(snippetRef("orders.pdf", snippetOf(ps[0].Text), 3)); got != 1 {
		t.Errorf("the one on page 3 is 1, not %d", got)
	}
	s.idx.ps = s.idx.ps[:1]
	if got := s.findPassageLocked(snippetRef("orders.pdf", snippetOf(ps[0].Text), 2)); got != 0 {
		t.Errorf("the only one is 0, not %d", got)
	}
	// The same text more than once in a file.
	s.idx.ps = []Passage{{Res: "r", Text: "Same."}, {Res: "r", Text: "Other."}, {Res: "r", Text: "Same."}}
	for before, want := range []int{0, 2, 2} {
		if got := s.findPassageLocked(passageRef("orders.pdf", "Same.", before)); got != want {
			t.Errorf("repeat %d opens %d, want %d", before, got, want)
		}
	}
}

// What the search says of a passage leads back to it, also when its file holds the same text twice.
func TestSearchTellsRepeatsApart(t *testing.T) {
	r := newStashRig(t)
	v := r.create(`{"name":"M"}`)
	r.upload(v.ID, "a.txt", "[page 1]\nThe pump warranty lasts twelve months.\n[page 2]\nThe pump warranty lasts twelve months.\n")
	s := r.c.stashGet(v.ID)
	r.idle(s)
	hits, _, err := r.c.stashSearch(t.Context(), []string{v.ID}, "pump warranty months", 5)
	if err != nil || len(hits) != 2 {
		t.Fatalf("%d hits, %v", len(hits), err)
	}
	for _, h := range hits {
		if got := s.findPassageLocked(passageRef(h.ResName, h.Text, h.before)); got != h.Index {
			t.Errorf("the hit at %d opens %d", h.Index, got)
		}
	}
}
