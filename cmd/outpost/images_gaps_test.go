package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// What broken picture code went unnoticed (docs/roadmap/mutation-testing.md, fourth round): the queue after a restart,
// what the cleanup deletes, the size limits, who sees which picture, and getting a node ready.

// genAsk calls the pictures API and returns the status code and the answer.
func genAsk(t *testing.T, c *Controller, method, path, body string) (int, string) {
	t.Helper()
	w := httptest.NewRecorder()
	genMux(c).ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w.Code, w.Body.String()
}

// oldGen puts a finished request on disk and in the list.
func oldGen(t *testing.T, c *Controller, id string, age time.Duration, size int64, statuses ...string) *GenRec {
	t.Helper()
	if len(statuses) == 0 {
		statuses = []string{"done"}
	}
	rec := &GenRec{ID: id, Kind: genImage, Model: "flux1-schnell-q8", Prompt: "a " + id, Created: time.Now().Add(-age)}
	for i, s := range statuses {
		rec.Items = append(rec.Items, &GenItem{Index: i, Status: s})
	}
	c.gens.mu.Lock()
	c.gens.recs[id] = rec
	c.gens.mu.Unlock()
	c.saveGen(rec)
	if size > 0 {
		f, err := os.Create(genFile(filepath.Join(c.genDir(), id), 0))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(size); err != nil { // sparse: takes no room
			t.Fatal(err)
		}
		f.Close()
	}
	return rec
}

func TestPicturesAfterARestart(t *testing.T) {
	c := genController(t)
	oldGen(t, c, "gen_mixed", time.Hour, 10, "done", "running", "queued", "preparing", "failed", "cancelled")
	c.gens.mu.Lock()
	c.gens.recs["gen_mixed"].Items[4].Error = "out of memory"
	c.gens.mu.Unlock()
	c.saveGen(c.gens.recs["gen_mixed"])
	if code, out := genAsk(t, c, "POST", "/api/images/settings", `{"retention_days":7,"max_gb":3,"api_enabled":true,"pause_for_tasks":true}`); code != 200 {
		t.Fatalf("%d %s", code, out)
	}
	genAsk(t, c, "POST", "/api/images/models/sdxl-turbo/accept", "")
	// What does not belong there is passed over: a loose file, an empty folder, a damaged file, a copied folder.
	writeAt(t, filepath.Join(c.genDir(), "notes.txt"), "mine")
	os.MkdirAll(filepath.Join(c.genDir(), "empty"), 0o755)
	writeAt(t, filepath.Join(c.genDir(), "gen_bad/meta.json"), "{half")
	writeAt(t, filepath.Join(c.genDir(), "gen_copy/meta.json"), `{"id":"gen_mixed"}`)

	after := genController(t) // another one, as after a restart: the first may still be cleaning up for the new settings
	after.dataDir = c.dataDir
	c = after
	c.loadGens()
	if len(c.gens.recs) != 1 {
		t.Fatalf("%d requests after the restart, want 1", len(c.gens.recs))
	}
	var got []string
	for _, it := range c.gens.recs["gen_mixed"].Items {
		got = append(got, it.Status+":"+it.Error)
	}
	cut := "failed:interrupted by a controller restart"
	if s := strings.Join(got, "|"); s != "done:|"+cut+"|"+cut+"|"+cut+"|failed:out of memory|cancelled:" {
		t.Errorf("items after the restart: %s", s)
	}
	st := c.gens.settings
	if st.RetentionDays != 7 || st.MaxGB != 3 || !st.APIEnabled || !st.PauseForTasks || st.Accepted["sdxl-turbo"].IsZero() {
		t.Errorf("settings after the restart: %+v", st)
	}
	// A controller that never had settings starts with the defaults.
	fresh := genController(t)
	if st := fresh.gens.settings; st.RetentionDays != genDefaultDays || st.MaxGB != genDefaultGB {
		t.Errorf("first settings: %+v", st)
	}
}

func TestPictureRequestStatusWords(t *testing.T) {
	for in, want := range map[string]string{
		"done": "done", "done,done": "done", "done,failed": "partial", "done,cancelled": "partial", "failed,failed": "failed",
		"cancelled,cancelled": "cancelled", "cancelled,failed": "failed", "queued,done": "queued", "running,queued": "running", "preparing,done": "running",
	} {
		g := &GenRec{}
		for _, s := range strings.Split(in, ",") {
			g.Items = append(g.Items, &GenItem{Status: s})
		}
		if got := g.status(); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
		if g.finished() == (want == "queued" || want == "running") {
			t.Errorf("%s: finished = %v", in, g.finished())
		}
	}
}

// With both limits on, what goes for its age already makes room: newer pictures used to be deleted with it.
func TestPictureCleanupCountsWhatAgeAlreadyRemoved(t *testing.T) {
	c := genController(t)
	c.gens.settings.RetentionDays, c.gens.settings.MaxGB = 30, 1
	oldGen(t, c, "gen_old", 40*24*time.Hour, 700<<20)
	oldGen(t, c, "gen_mid", 48*time.Hour, 400<<20)
	oldGen(t, c, "gen_new", time.Hour, 400<<20)
	c.pruneGens()
	if c.gens.recs["gen_old"] != nil || c.gens.recs["gen_mid"] == nil || c.gens.recs["gen_new"] == nil {
		t.Fatalf("left: %v", c.gens.recs)
	}
	// Exactly at the limit nothing goes.
	c.gens.settings.RetentionDays = 0
	total := dirBytes(c.genDir())
	oldGen(t, c, "gen_fill", time.Minute, 1)
	extra := dirBytes(c.genDir()) - total - 1
	os.Truncate(genFile(filepath.Join(c.genDir(), "gen_fill"), 0), 1<<30-total-extra)
	if n := dirBytes(c.genDir()); n != 1<<30 {
		t.Fatalf("the test's folder holds %d bytes", n)
	}
	c.pruneGens()
	if len(c.gens.recs) != 3 {
		t.Errorf("something was deleted at exactly the limit: %v", c.gens.recs)
	}
	// No limits: nothing goes. What a person keeps, and what is being made, stays also over the limit.
	c.gens.settings.MaxGB = 0
	oldGen(t, c, "gen_ancient", 9000*24*time.Hour, 3<<30)
	c.pruneGens()
	if c.gens.recs["gen_ancient"] == nil {
		t.Error("deleted with both limits off")
	}
	c.gens.settings.MaxGB = 1
	c.gens.recs["gen_ancient"].Keep = true
	oldGen(t, c, "gen_busy", 9000*24*time.Hour, 10, "queued")
	c.pruneGens()
	if c.gens.recs["gen_ancient"] == nil || c.gens.recs["gen_busy"] == nil {
		t.Error("a kept or unfinished request was deleted")
	}
	if len(c.gens.recs) != 2 {
		t.Errorf("over the limit the others go: %v", c.gens.recs)
	}
}

func TestPictureSettingsLimits(t *testing.T) {
	c := genController(t)
	for _, body := range []string{`{"retention_days":-1}`, `{"retention_days":3651}`, `{"max_gb":-1}`, `{"max_gb":100001}`, `{"retention_days":5,"max_gb":-2}`, `{`} {
		if code, _ := genAsk(t, c, "POST", "/api/images/settings", body); code != 400 {
			t.Errorf("%s: %d, want 400", body, code)
		}
	}
	if st := c.gens.settings; st.RetentionDays != genDefaultDays || st.MaxGB != genDefaultGB {
		t.Errorf("a refused change was kept: %+v", st)
	}
	for _, body := range []string{`{"retention_days":3650,"max_gb":100000}`, `{"retention_days":0,"max_gb":0}`} {
		if code, out := genAsk(t, c, "POST", "/api/images/settings", body); code != 200 {
			t.Errorf("%s: %d %s", body, code, out)
		}
	}
	// One switch changes that switch only.
	genAsk(t, c, "POST", "/api/images/settings", `{"max_gb":9,"api_enabled":true}`)
	genAsk(t, c, "POST", "/api/images/settings", `{"pause_for_tasks":true}`)
	_, out := genAsk(t, c, "GET", "/api/images/settings", "")
	var v struct {
		Days  int   `json:"retention_days"`
		GB    int   `json:"max_gb"`
		API   bool  `json:"api_enabled"`
		Pause bool  `json:"pause_for_tasks"`
		Used  int64 `json:"used_bytes"`
	}
	if json.Unmarshal([]byte(out), &v); v.Days != 0 || v.GB != 9 || !v.API || !v.Pause || v.Used == 0 {
		t.Errorf("settings: %s", out)
	}
}

func TestPictureListIsYoursNewestFirst(t *testing.T) {
	c := genController(t)
	for i := 0; i < 70; i++ {
		oldGen(t, c, fmt.Sprintf("gen_%02d", i), time.Duration(i+1)*time.Hour, 0)
	}
	c.gens.recs["gen_69"].Prompt = "a lighthouse"
	c.gens.recs["gen_03"].Owner = "somebody-else"
	list := func(q string) []string {
		_, out := genAsk(t, c, "GET", "/api/images"+q, "")
		var v struct {
			Generations []struct{ ID, Status string } `json:"generations"`
		}
		if err := json.Unmarshal([]byte(out), &v); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, g := range v.Generations {
			if g.Status != "done" {
				t.Errorf("%s has status %q", g.ID, g.Status)
			}
			ids = append(ids, g.ID)
		}
		return ids
	}
	if ids := list(""); len(ids) != 60 || strings.Join(ids[:4], " ") != "gen_00 gen_01 gen_02 gen_04" {
		t.Errorf("%d listed: %v", len(ids), ids)
	}
	for q, want := range map[string]int{"?limit=2": 2, "?limit=0": 60, "?limit=500": 69, "?limit=501": 60, "?limit=-3": 60, "?limit=x": 60} {
		if n := len(list(q)); n != want {
			t.Errorf("%s: %d listed, want %d", q, n, want)
		}
	}
	if ids := list("?q=lighthouse&limit=5"); len(ids) != 1 || ids[0] != "gen_69" {
		t.Errorf("a search looks through everything kept: %v", ids)
	}
}

func TestPictureActionsOnWhatIsNotThere(t *testing.T) {
	c := genController(t)
	for _, call := range []string{"GET /api/images/gen_no", "GET /api/images/gen_no/files/0", "POST /api/images/gen_no/cancel", "POST /api/images/gen_no/retry",
		"POST /api/images/gen_no/keep", "DELETE /api/images/gen_no", "POST /api/images/models/none/accept"} {
		m, p, _ := strings.Cut(call, " ")
		if code, _ := genAsk(t, c, m, p, "{}"); code != 404 {
			t.Errorf("%s: %d, want 404", call, code)
		}
	}
	if code, _ := genAsk(t, c, "POST", "/api/images", "{"); code != 400 {
		t.Errorf("half a request: %d", code)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/x", strings.NewReader(`{"node":"gone"}`))
	r.SetPathValue("id", "flux1-schnell-q8")
	if c.handleImageInstall(w, r); w.Code != 409 {
		t.Errorf("install on a node that is offline: %d", w.Code)
	}
	w = httptest.NewRecorder()
	r = httptest.NewRequest("POST", "/x", strings.NewReader(`{"node":"n"}`))
	r.SetPathValue("id", "none")
	if c.handleImageInstall(w, r); w.Code != 404 {
		t.Errorf("install a model there is not: %d", w.Code)
	}
}

func TestPictureFilesServed(t *testing.T) {
	c := genController(t)
	rec := oldGen(t, c, "gen_a", time.Hour, 0, "done", "failed", "done")
	dir := filepath.Join(c.genDir(), rec.ID)
	os.WriteFile(filepath.Join(dir, "0.png"), genTestPNG(t), 0o600)
	os.WriteFile(filepath.Join(dir, "2.webm"), []byte("a clip"), 0o600)
	rec.Items[2].Ext = "webm"
	get := func(p string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		genMux(c).ServeHTTP(w, httptest.NewRequest("GET", "/api/images/gen_a/files/"+p, nil))
		return w
	}
	if w := get("0"); w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || w.Header().Get("Content-Disposition") != "" || !bytes.Equal(w.Body.Bytes(), genTestPNG(t)) {
		t.Errorf("picture: %d %v", w.Code, w.Header())
	}
	if w := get("2?download=1"); w.Code != 200 || w.Header().Get("Content-Type") != "video/webm" || w.Header().Get("Content-Disposition") != `attachment; filename="gen_a-2.webm"` {
		t.Errorf("clip: %d %v", w.Code, w.Header())
	}
	for _, p := range []string{"1", "3", "-1", "x"} {
		if w := get(p); w.Code != 404 {
			t.Errorf("file %s: %d, want 404", p, w.Code)
		}
	}
	os.Remove(filepath.Join(dir, "0.png"))
	if w := get("0"); w.Code != 404 || !strings.Contains(w.Body.String(), "deleted") {
		t.Errorf("a file that is gone: %d %s", w.Code, w.Body)
	}
}

func TestPictureKeepRetryDelete(t *testing.T) {
	c := genController(t) // no loop runs: what is queued stays queued
	rec := oldGen(t, c, "gen_a", time.Hour, 10, "done", "failed", "cancelled", "cancelled")
	rec.Items[1].Attempts, rec.Items[1].Error, rec.Items[1].Node = 2, "it broke", "n"
	rec.Items[3].active = true // the cancelled run is still ending
	if code, _ := genAsk(t, c, "POST", "/api/images/gen_a/keep", `{"keep":true}`); code != 200 {
		t.Fatal(code)
	}
	if code, _ := genAsk(t, c, "POST", "/api/images/gen_a/retry", ""); code != 200 {
		t.Fatal(code)
	}
	if it := rec.Items[1]; it.Status != "queued" || it.Attempts != 0 || it.Error != "" || it.Node != "" {
		t.Errorf("retried: %+v", it)
	}
	if rec.Items[0].Status != "done" || rec.Items[2].Status != "queued" || rec.Items[3].Status != "cancelled" || !rec.Items[3].again {
		t.Errorf("items: %+v %+v %+v", rec.Items[0], rec.Items[2], rec.Items[3])
	}
	c.loadGens()
	if !c.gens.recs["gen_a"].Keep {
		t.Error("Keep was lost at the restart")
	}
	genAsk(t, c, "POST", "/api/images/gen_a/keep", `{"keep":false}`)
	if c.gens.recs["gen_a"].Keep {
		t.Error("Keep cannot be taken off")
	}
	rec = oldGen(t, c, "gen_run", time.Hour, 10, "queued")
	if code, _ := genAsk(t, c, "DELETE", "/api/images/gen_run", ""); code != 200 || c.gens.recs["gen_run"] != nil || rec.Items[0].Status != "cancelled" {
		t.Errorf("delete while waiting: %d %+v", code, rec.Items[0])
	}
	if _, err := os.Stat(filepath.Join(c.genDir(), "gen_run")); !os.IsNotExist(err) {
		t.Error("its files are still there")
	}
	c.saveGen(rec) // a late save of a deleted request
	if _, err := os.Stat(filepath.Join(c.genDir(), "gen_run")); !os.IsNotExist(err) {
		t.Error("a late save brought it back")
	}
}

func TestPictureFailuresTryAgainOnce(t *testing.T) {
	c := genController(t)
	rec := oldGen(t, c, "gen_a", time.Hour, 0, "running")
	it := rec.Items[0]
	c.gens.busy["n"] = true
	c.failGenItem(rec, it, "n", errors.New("no answer"), true)
	if it.Status != "queued" || it.Error != "" || c.gens.busy["n"] {
		t.Fatalf("first failure: %+v busy %v", it, c.gens.busy)
	}
	it.Status = "running"
	c.failGenItem(rec, it, "n", errors.New("no answer"), true)
	if it.Status != "failed" || !strings.Contains(it.Error, "no answer") {
		t.Fatalf("second failure: %+v", it)
	}
	it.Status, it.Attempts = "running", 0
	c.failGenItem(rec, it, "n", errors.New("bad request"), false)
	if it.Status != "failed" {
		t.Errorf("a failure that will not pass was tried again: %+v", it)
	}
	// Cancelled, and asked for again while it was ending.
	it.Status, it.again = "cancelled", true
	c.failGenItem(rec, it, "n", errGenCancelled, false)
	if it.Status != "queued" || it.Attempts != 0 || it.again {
		t.Errorf("asked for again: %+v", it)
	}
	var disk GenRec
	b, _ := os.ReadFile(filepath.Join(c.genDir(), "gen_a", "meta.json"))
	if json.Unmarshal(b, &disk); disk.Items[0].Status != "queued" {
		t.Errorf("on disk: %s", b)
	}
}

func TestPicturePreparationFailureIsSaid(t *testing.T) {
	c := genController(t)
	c.gens.prepStub = func(context.Context, string, *ImageModelDef) error { return errors.New("the disk is full") }
	runGenLoop(t, c)
	rec, err := c.newGen(GenRequest{Model: "flux1-schnell-q8", Prompt: "x"}, "web")
	if err != nil {
		t.Fatal(err)
	}
	waitGen(t, c, rec.ID, "failed")
	genSettled(t, c, rec.ID)
	c.gens.mu.Lock()
	defer c.gens.mu.Unlock()
	if it := rec.Items[0]; !strings.Contains(it.Error, "disk is full") || it.Attempts != 1 || c.gens.busy["n"] {
		t.Errorf("%+v busy %v", it, c.gens.busy)
	}
}

// What a node measured on a real run is used for the next estimate, also after a restart, and only for pictures.
func TestPictureMemoryIsLearned(t *testing.T) {
	c := genController(t)
	var specs []GenSpec
	var mu sync.Mutex
	fakeGenNode(t, c, "n", genTestPNG(t), &specs, &mu, func(GenSpec) *ErrInfo { return nil })
	runGenLoop(t, c)
	for _, model := range []string{"flux1-schnell-q8", "wan21-t2v-1.3b"} {
		rec, err := c.newGen(GenRequest{Model: model, Prompt: "x"}, "web")
		if err != nil {
			t.Fatal(err)
		}
		waitGen(t, c, rec.ID, "done")
		genSettled(t, c, rec.ID)
	}
	c.gens.mu.Lock()
	seen := fmt.Sprint(c.gens.settings.Observed)
	c.gens.mu.Unlock()
	want := map[string]int64{"flux1-schnell-q8|n|1024x1024": 700 << 20}
	if seen != fmt.Sprint(want) {
		t.Errorf("learned: %s", seen)
	}
	var st genSettings
	b, _ := os.ReadFile(filepath.Join(c.genDir(), "settings.json"))
	if json.Unmarshal(b, &st); fmt.Sprint(st.Observed) != fmt.Sprint(want) {
		t.Errorf("on disk: %s", b)
	}
}

func TestPictureRequestDefaultsAndLimits(t *testing.T) {
	c := genController(t)
	seed := int64(40)
	rec, err := c.newGen(GenRequest{Model: "flux1-schnell-q8", Prompt: "  a barn ", Negative: "people", Frames: 9, FPS: 9, Count: genMaxCount, Seed: &seed}, "web")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Prompt != "a barn" || rec.Negative != "" || rec.Frames != 0 || rec.FPS != 0 || rec.Width != 1024 || rec.Height != 1024 || rec.Steps != 4 || rec.CFG != 1 || rec.Sampler != "euler" {
		t.Errorf("defaults: %+v", rec)
	}
	if n := len(rec.Items); n != genMaxCount || rec.Items[n-1].Seed != seed+int64(n)-1 || rec.Items[n-1].Index != n-1 {
		t.Errorf("%d items, last %+v", n, rec.Items[n-1])
	}
	clip, err := c.newGen(GenRequest{Model: "wan21-t2v-1.3b", Prompt: "a wave", Negative: "text"}, "web")
	if err != nil {
		t.Fatal(err)
	}
	if clip.Width != 832 || clip.Height != 480 || clip.Frames != 33 || clip.FPS != 16 || clip.Negative != "text" || len(clip.Items) != 1 {
		t.Errorf("clip defaults: %+v", clip)
	}
	if _, err := c.newGen(GenRequest{Model: "wan21-t2v-1.3b", Prompt: "x", Count: genMaxVideos + 1}, "web"); err == nil {
		t.Error("too many clips accepted")
	}
	if _, err := c.newGen(GenRequest{Model: "flux1-schnell-q8", Prompt: "x", Count: genMaxCount + 1}, "web"); err == nil {
		t.Error("too many pictures accepted")
	}
	if _, err := c.newGen(GenRequest{Model: "flux1-schnell-q8", Prompt: "x", Count: -1}, "web"); err == nil {
		t.Error("less than none accepted")
	}
}

func TestPictureSpecLimits(t *testing.T) {
	good := func() GenSpec {
		return GenSpec{Kind: genImage, Prompt: "x", Width: 512, Height: 512, Steps: 4, CFG: 1, Files: []GenArg{{Flag: "-m", File: "a"}}}
	}
	clip := func() GenSpec { s := good(); s.Kind, s.Frames, s.FPS = genVideo, 33, 16; return s }
	for name, f := range map[string]func() GenSpec{
		"longest prompt": func() GenSpec {
			s := good()
			s.Prompt, s.Negative = strings.Repeat("ж", 4000), strings.Repeat("中", 4000)
			return s
		},
		"smallest":       func() GenSpec { s := good(); s.Width, s.Height, s.Steps, s.CFG = 256, 256, 1, 0; return s },
		"largest":        func() GenSpec { s := good(); s.Width, s.Height, s.Steps, s.CFG = 2048, 2048, 150, 30; return s },
		"clip, smallest": func() GenSpec { s := clip(); s.Frames, s.FPS = 5, 4; return s },
		"clip, largest": func() GenSpec {
			s := clip()
			s.Width, s.Height, s.Frames, s.FPS = 1280, 1280, 129, 60
			return s
		},
	} {
		if s := f(); s.validate() != nil {
			t.Errorf("%s: %v", name, s.validate())
		}
	}
	for name, f := range map[string]func(*GenSpec){
		"blank prompt": func(s *GenSpec) { s.Prompt = " \n" }, "long prompt": func(s *GenSpec) { s.Prompt = strings.Repeat("a", 4001) },
		"long negative": func(s *GenSpec) { s.Negative = strings.Repeat("a", 4001) },
		"narrow":        func(s *GenSpec) { s.Width = 248 }, "low": func(s *GenSpec) { s.Height = 248 }, "wide": func(s *GenSpec) { s.Width = 2056 }, "tall": func(s *GenSpec) { s.Height = 2056 },
		"odd width": func(s *GenSpec) { s.Width = 516 }, "odd height": func(s *GenSpec) { s.Height = 516 },
		"no steps": func(s *GenSpec) { s.Steps = 0 }, "many steps": func(s *GenSpec) { s.Steps = 151 },
		"guidance below": func(s *GenSpec) { s.CFG = -0.1 }, "guidance above": func(s *GenSpec) { s.CFG = 30.1 },
		"sampler": func(s *GenSpec) { s.Sampler = "best" }, "no files": func(s *GenSpec) { s.Files = nil },
		"flag":       func(s *GenSpec) { s.Files[0].Flag = "--listen-ip" },
		"path":       func(s *GenSpec) { s.Files[0].File = "../a" },
		"wide clip":  func(s *GenSpec) { s.Kind, s.Frames, s.FPS, s.Width = genVideo, 33, 16, 1288 },
		"few frames": func(s *GenSpec) { s.Kind, s.Frames, s.FPS = genVideo, 4, 16 }, "many frames": func(s *GenSpec) { s.Kind, s.Frames, s.FPS = genVideo, 130, 16 },
		"slow clip": func(s *GenSpec) { s.Kind, s.Frames, s.FPS = genVideo, 33, 3 }, "fast clip": func(s *GenSpec) { s.Kind, s.Frames, s.FPS = genVideo, 33, 61 },
	} {
		s := good()
		f(&s)
		if s.validate() == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestPictureFitAtTheEdge(t *testing.T) {
	d := &ImageModelDef{Files: []ImageFileDef{{Bytes: 4 << 30}, {Bytes: 2 << 30, Aux: true}}, ComputeMB: 1000}
	full, gpu := estimateGen(d, 1000, 1000, 0, 0)
	if full != 6<<30+1000<<20+genOverheadBytes || gpu != full-2<<30 {
		t.Fatalf("estimate %d %d", full, gpu)
	}
	if small, _ := estimateGen(d, 256, 256, 0, 0); small != 6<<30+250<<20+genOverheadBytes {
		t.Errorf("small pictures count as a quarter megapixel: %d", small)
	}
	if clip, _ := estimateGen(d, 1000, 1000, 5, 0); clip != 6<<30+2000<<20+genOverheadBytes {
		t.Errorf("a clip of five frames has two latent frames: %d", clip)
	}
	if obs, _ := estimateGen(d, 1000, 1000, 0, 7); obs != 6<<30+7+genOverheadBytes {
		t.Errorf("a measured buffer replaces the guess: %d", obs)
	}
	least := func(need, pct int64) int64 { return (need*100 + pct - 1) / pct }
	fit := func(vram, ram int64) string {
		f, off := genFit(d, 1000, 1000, 0, 0, vram, ram)
		return fmt.Sprint(f, off)
	}
	v, g := least(full, 92), least(gpu, 92)
	aux, r := least(2<<30, 75), least(full, 75)
	for _, k := range []struct {
		vram, ram int64
		want      string
	}{
		{v, 0, fmt.Sprint(fitVRAM, false)}, {v - 2, aux, fmt.Sprint(fitSplit, true)}, {v - 2, aux - 2, fmt.Sprint(fitNo, false)},
		{g, aux, fmt.Sprint(fitSplit, true)}, {g - 2, r * 2, fmt.Sprint(fitNo, false)}, {0, r, fmt.Sprint(fitRAM, false)}, {0, r - 2, fmt.Sprint(fitNo, false)},
	} {
		if got := fit(k.vram, k.ram); got != k.want {
			t.Errorf("%d MB of graphics memory, %d MB of memory: %s, want %s", k.vram>>20, k.ram>>20, got, k.want)
		}
	}
	for frames, want := range map[int]int{0: 1, 1: 1, 4: 1, 5: 2, 33: 9} {
		if n := videoLatentFrames(frames); n != want {
			t.Errorf("%d frames: %d, want %d", frames, n, want)
		}
	}
}

func TestPictureNodesSayWhyNot(t *testing.T) {
	c := genController(t)
	def := imageModel("flux1-schnell-q8")
	look := func(frames int) GenNode {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.gens.mu.Lock()
		defer c.gens.mu.Unlock()
		for _, n := range c.genNodesFramesLocked(def, 1024, 1024, frames) {
			if n.ID == "n" {
				return n
			}
		}
		t.Fatal("the node is not listed")
		return GenNode{}
	}
	h := c.nodes["n"].Hello
	h.Models = []ModelInfo{{Name: def.Dir()}}
	if n := look(0); !n.CanRun || !n.HasModel || !n.Ready || n.Busy || n.Why != "" {
		t.Errorf("ready: %+v", n)
	}
	h.Models[0].Name = "img-other"
	if n := look(0); n.HasModel || n.Ready || !n.CanRun {
		t.Errorf("without the model: %+v", n)
	}
	h.Models[0].Name = def.Dir()
	h.SDRuntime.Variant = "linux-x64-cpu"
	if n := look(0); !n.HasModel || n.Ready {
		t.Errorf("with the wrong build: %+v", n)
	}
	c.gens.busy["n"] = true
	if n := look(0); !n.Busy || n.Why != "busy" || !n.CanRun {
		t.Errorf("busy with a picture: %+v", n)
	}
	delete(c.gens.busy, "n")
	c.liveLocked("n").hb = &Heartbeat{InferenceBusy: 1}
	if n := look(0); !n.Busy {
		t.Errorf("busy with an answer: %+v", n)
	}
	c.liveLocked("n").hb = &Heartbeat{GPUYielding: true, GPUGame: true}
	if n := look(0); !n.Busy || n.Why != "a game is running" {
		t.Errorf("during a game: %+v", n)
	}
	c.liveLocked("n").hb = &Heartbeat{GPUYielding: true} // the picture before this one may be what keeps the GPU busy
	if n := look(0); n.Busy {
		t.Errorf("the GPU is busy without a game: %+v", n)
	}
	c.liveLocked("n").hb = &Heartbeat{Paused: true}
	if n := look(0); n.CanRun || n.Why != "paused" {
		t.Errorf("paused: %+v", n)
	}
	c.liveLocked("n").hb = nil
	h.Features = []string{"node.gen"}
	if n := look(33); n.CanRun || !strings.Contains(n.Why, "video") && n.Fit != fitNo {
		t.Errorf("too old for clips: %+v", n)
	}
	if n := look(0); !n.CanRun {
		t.Errorf("pictures still go: %+v", n)
	}
	h.GPUs = nil
	if n := look(0); n.VRAM != 0 || n.Fit != fitRAM {
		t.Errorf("without a graphics card: %+v", n)
	}
	h.OS = "plan9"
	if n := look(0); n.CanRun || n.Why == "" {
		t.Errorf("no build for it: %+v", n)
	}
	c.nodes["n"].Hello = nil
	if n := look(0); n.CanRun || !strings.Contains(n.Why, "hardware") {
		t.Errorf("no report: %+v", n)
	}
}

// ---------- getting a node ready ----------

// sdCloud stands in for GitHub (one stable-diffusion.cpp release) and Hugging Face (every catalog file).
func sdCloud(t *testing.T) (*httptest.Server, map[string]int, *sync.Mutex) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f, _ := zw.Create("sd-server")
	f.Write([]byte("#!/bin/sh\n"))
	zw.Close()
	sum := sha256.Sum256(buf.Bytes())
	hits := map[string]int{}
	var mu sync.Mutex
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		name := "sd-master-abc-bin-Linux-Ubuntu-24.04-x86_64-vulkan.zip"
		switch {
		case strings.HasSuffix(r.URL.Path, "/releases"):
			hits["releases"]++
			if hits["fail releases"] > 0 {
				w.WriteHeader(500)
				return
			}
			fmt.Fprintf(w, `[{"tag_name":"master-new","assets":[{"name":"notes.txt"}]},{"tag_name":"master-abc","assets":[{"name":%q,"browser_download_url":"%s/dl/%s","size":%d,"digest":"sha256:%s"}]}]`,
				name, srv.URL, name, buf.Len(), hex.EncodeToString(sum[:]))
		case strings.HasPrefix(r.URL.Path, "/dl/"):
			hits["download"]++
			b := buf.Bytes()
			if hits["damaged"] > 0 {
				b = bytes.Repeat([]byte("x"), len(b))
			}
			w.Write(b)
		case strings.HasPrefix(r.URL.Path, "/api/models/"):
			hits["tree"]++
			var out []map[string]any
			listed := map[string]bool{}
			for i := range imageCatalog {
				for _, f := range imageCatalog[i].Files {
					if strings.Contains(r.URL.Path, f.Repo) && !listed[f.Match] {
						listed[f.Match] = true
						out = append(out, map[string]any{"type": "file", "path": "split/" + f.Match, "size": 130, "lfs": map[string]any{"oid": strings.Repeat("ab", 32), "size": f.Bytes}})
					}
				}
			}
			json.NewEncoder(w).Encode(out)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_GITHUB_API", srv.URL)
	return srv, hits, &mu
}

// sdNode connects a fake node that answers "install this build" and "fetch this model" as told by ok.
func sdNode(t *testing.T, c *Controller, id string, ok func(kind string) string) (seen func() []string) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		c.mu.Lock()
		c.liveLocked(id).conn = &nodeConn{conn: conn}
		c.mu.Unlock()
		holdConn(conn)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c.mu.Lock()
	c.peekLiveLocked(id).conn = nil
	c.mu.Unlock()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	ws.SetReadLimit(1 << 20)
	go func() {
		for {
			_, b, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var env Envelope
			json.Unmarshal(b, &env)
			op := OpStatus{State: "done"}
			switch env.Type {
			case "runtime.install":
				var ri RuntimeInstall
				json.Unmarshal(env.Body, &ri)
				op.Op, op.Target = "runtime.sd", ri.Variant
			case "model.fetch":
				var mf ModelFetch
				json.Unmarshal(env.Body, &mf)
				op.Op, op.Target = "model.fetch", mf.Name
			case "model.push":
				var mp ModelPush
				json.Unmarshal(env.Body, &mp)
				op.Op, op.Target = "model.push", mp.Name
			default:
				continue
			}
			mu.Lock()
			got = append(got, env.Type+" "+string(env.Body))
			mu.Unlock()
			if msg := ok(env.Type); msg != "" {
				op.State, op.Error = "failed", msg
			}
			body, _ := json.Marshal(op)
			c.handleNodeMessage(id, &Envelope{Type: "node.op_status", Body: body})
		}
	}()
	for i := 0; i < 200; i++ {
		c.mu.Lock()
		on := c.peekLiveLocked(id).conn != nil
		c.mu.Unlock()
		if on {
			return func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), got...) }
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the fake node did not connect")
	return nil
}

func sdPrepController(t *testing.T) *Controller {
	srvC := genController(t)
	srvC.gens.prepStub, srvC.gens.argsStub = nil, nil
	srvC.nodes["n"].Hello.SDRuntime = nil
	clearOps(srvC)
	for _, lv := range srvC.lives {
		lv.opFinal = nil
	}
	return srvC
}

// Getting a model onto the node can take hours: it answers chats and coding calls meanwhile, and the picture then waits
// for the answer that is still being written.
func TestNodeAnswersWhileItIsMadeReadyForAPicture(t *testing.T) {
	c, _ := twoGenNodes(t, 0)
	answered := make(chan struct{})
	ready := make(chan string, 1)
	c.gens.mu.Lock()
	c.gens.prepStub = func(_ context.Context, id string, _ *ImageModelDef) error {
		if c.nodeMakingPicture(id) {
			t.Error("the node takes no calls while the model downloads")
		}
		if !c.pictureComing(id) {
			t.Error("a model may be loaded there by itself while the picture's model downloads")
		}
		c.mu.Lock()
		c.liveLocked(id).reserved++ // a chat begins
		c.mu.Unlock()
		ready <- id
		return nil
	}
	c.gens.mu.Unlock()
	pic := askPicture(t, c, 1)
	id := <-ready
	go func() {
		defer close(answered)
		for !c.nodeMakingPicture(id) { // no new calls once the model is there
			time.Sleep(5 * time.Millisecond)
		}
		c.mu.Lock()
		c.pipelines[id] = &pipeline{} // and somebody loads a chat model
		c.liveLocked(id).reserved--
		c.mu.Unlock()
		time.Sleep(500 * time.Millisecond)
		c.gens.mu.Lock()
		if st := c.gens.recs[pic].Items[0].Status; st != "preparing" {
			t.Errorf("the picture did not wait for the answer: %s", st)
		}
		c.gens.mu.Unlock()
		c.mu.Lock()
		delete(c.pipelines, id)
		c.mu.Unlock()
	}()
	<-answered
	waitGen(t, c, pic, "done")
}

func TestGettingANodeReadyForPictures(t *testing.T) {
	c := sdPrepController(t)
	srv, hits, mu := sdCloud(t)
	c.settings.ModelSource = srv.URL
	seen := sdNode(t, c, "n", func(string) string { return "" })
	def := imageModel("flux1-schnell-q8")
	if err := c.ensureSDOnNode(context.Background(), "n", def); err != nil {
		t.Fatal(err)
	}
	got := seen()
	if len(got) != 2 || !strings.HasPrefix(got[0], "runtime.install") || !strings.HasPrefix(got[1], "model.fetch") {
		t.Fatalf("the node was told: %v", got)
	}
	var ri RuntimeInstall
	json.Unmarshal([]byte(strings.TrimPrefix(got[0], "runtime.install ")), &ri)
	if ri.Runtime != "sd" || ri.Build != "master-abc" || ri.Variant != "linux-x64-vulkan" || ri.Bytes == 0 || len(ri.SHA256) != 64 {
		t.Errorf("install: %+v", ri)
	}
	if st, err := os.Stat(filepath.Join(c.runtimeDir(), "sd-linux-x64-vulkan", ri.Archive)); err != nil || st.Size() != ri.Bytes {
		t.Errorf("the controller's copy: %v", err)
	}
	var mf ModelFetch
	json.Unmarshal([]byte(strings.TrimPrefix(got[1], "model.fetch ")), &mf)
	if mf.Name != def.Dir() || len(mf.Files) != len(def.Files) || mf.Files[0].Bytes != def.Files[0].Bytes || mf.Files[0].Path != def.Files[0].Match ||
		len(mf.Files[0].SHA256) != 64 || !strings.Contains(mf.Files[0].URL, "/split/") || mf.Token != "" {
		t.Errorf("fetch: %+v", mf)
	}
	// A second node takes the controller's copy; GitHub is not asked again.
	c.nodes["n"].Hello.Models = []ModelInfo{{Name: def.Dir()}}
	if err := c.ensureSDOnNode(context.Background(), "n", def); err != nil {
		t.Fatal(err)
	}
	if got := seen(); len(got) != 3 || !strings.HasPrefix(got[2], "runtime.install") {
		t.Errorf("a node with the model gets only the program: %v", got[2:])
	}
	c.nodes["n"].Hello.SDRuntime = &RuntimeInfo{Build: "older", Variant: "linux-x64-vulkan"}
	if err := c.ensureSDOnNode(context.Background(), "n", def); err != nil || len(seen()) != 3 {
		t.Errorf("a node that has both was told something: %v %v", err, seen())
	}
	mu.Lock()
	if hits["releases"] != 1 || hits["download"] != 1 {
		t.Errorf("GitHub was asked: %v", hits)
	}
	mu.Unlock()
	args, err := c.genArgs(context.Background(), "n", def)
	if err != nil || len(args) != len(def.Files) || args[0] != (GenArg{Flag: "--diffusion-model", File: "q8_0.gguf"}) {
		t.Errorf("arguments: %+v %v", args, err)
	}
	mu.Lock()
	if hits["tree"] != 3 { // two of the four files share a repository
		t.Errorf("Hugging Face was asked %d times", hits["tree"])
	}
	mu.Unlock()
}

func TestGettingANodeReadyFails(t *testing.T) {
	ctx := context.Background()
	def := imageModel("flux1-schnell-q8")
	state := func(c *Controller) string {
		c.mu.Lock()
		defer c.mu.Unlock()
		if st := c.peekLiveLocked("n").op; st != nil {
			return st.State + ": " + st.Error
		}
		return ""
	}
	c := sdPrepController(t)
	srv, hits, mu := sdCloud(t)
	c.settings.ModelSource = srv.URL
	set := func(k string, v int) { mu.Lock(); hits[k] = v; mu.Unlock() }
	answer := map[string]string{}
	sdNode(t, c, "n", func(k string) string { return answer[k] })

	set("fail releases", 1)
	if err := c.ensureSDOnNode(ctx, "n", def); err == nil || !strings.Contains(err.Error(), "release check failed") {
		t.Errorf("GitHub down: %v", err)
	}
	if s := state(c); !strings.HasPrefix(s, "failed: ") {
		t.Errorf("the page would keep spinning: %q", s)
	}
	set("fail releases", 0)
	set("damaged", 1)
	if err := c.ensureSDOnNode(ctx, "n", def); err == nil {
		t.Error("a damaged download was accepted")
	}
	if len(c.runtimes) != 0 {
		t.Errorf("a damaged build was kept: %v", c.runtimes)
	}
	set("damaged", 0)
	answer["runtime.install"] = "no room"
	if err := c.ensureSDOnNode(ctx, "n", def); err == nil || !strings.Contains(err.Error(), "installing") || !strings.Contains(err.Error(), "no room") {
		t.Errorf("the node could not install it: %v", err)
	}
	answer["runtime.install"], answer["model.fetch"] = "", "checksum"
	if err := c.ensureSDOnNode(ctx, "n", def); err == nil || !strings.Contains(err.Error(), "downloading") {
		t.Errorf("the node could not fetch the model: %v", err)
	}
	c.nodes["n"].Hello.Features = nil
	if err := c.ensureSDOnNode(ctx, "n", def); err == nil || !strings.Contains(err.Error(), "older Outpost") {
		t.Errorf("old node: %v", err)
	}
	c.nodes["n"].Hello.Features = []string{"node.gen"}
	c.nodes["n"].Hello.Arch = "arm64"
	if err := c.ensureSDOnNode(ctx, "n", def); err == nil || !strings.Contains(err.Error(), "no stable-diffusion.cpp build") {
		t.Errorf("no build: %v", err)
	}
	c.mu.Lock()
	c.peekLiveLocked("n").conn = nil
	c.mu.Unlock()
	if err := c.ensureSDOnNode(ctx, "n", def); err == nil || !strings.Contains(err.Error(), "offline") {
		t.Errorf("offline: %v", err)
	}
}

func TestPictureModelFilesThatDoNotFitTheCatalog(t *testing.T) {
	c := genController(t)
	tree := []hfTreeEntry{{Type: "file", Path: "a/ae.safetensors"}, {Type: "file", Path: "b/other.bin"}, {Type: "directory", Path: "ae.safetensors"}}
	c.gens.hf["r"] = hfCacheEntry{at: time.Now(), tree: tree}
	two := &ImageModelDef{ID: "x", Files: []ImageFileDef{{Repo: "r", Match: "ae.safetensors"}, {Repo: "r", Match: "ae.safetensors"}}}
	if _, err := c.resolveImageFiles(context.Background(), two); err == nil || !strings.Contains(err.Error(), "both called") {
		t.Errorf("one name twice: %v", err)
	}
	none := &ImageModelDef{ID: "x", Files: []ImageFileDef{{Repo: "r", Match: "nothing"}}}
	if _, err := c.resolveImageFiles(context.Background(), none); err == nil || !strings.HasPrefix(err.Error(), "r: ") {
		t.Errorf("no such file: %v", err)
	}
	one := &ImageModelDef{ID: "x", Files: []ImageFileDef{{Repo: "r", Match: "other.bin"}}}
	c.gens.hf["r"].tree[1].Size = 5
	if got, err := c.resolveImageFiles(context.Background(), one); err != nil || got[0].Bytes != 5 || got[0].Path != "other.bin" || got[0].SHA256 != "" {
		t.Errorf("a file without a checksum: %+v %v", got, err)
	}
}

// ---------- the OpenAI-style API ----------

func TestV1ImagesAnswersForWhatGoesWrong(t *testing.T) {
	c := genController(t)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/images/generations", c.handleV1Images)
	post := func(body string) (int, string) {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(body)))
		return w.Code, w.Body.String()
	}
	for body, want := range map[string]int{
		`{`: 400, `{"prompt":"x","response_format":"tiff"}`: 400, `{"prompt":"x","model":"nope"}`: 404, `{"prompt":"x","model":"wan21-t2v-1.3b"}`: 400,
		`{"prompt":"x","size":"512"}`: 400, `{"prompt":"x","size":"512xbig"}`: 400, `{"prompt":"x","size":"bigx512"}`: 400, `{"prompt":""}`: 400, `{"prompt":"x","n":99}`: 400,
	} {
		if code, out := post(body); code != want || !strings.Contains(out, `"error"`) {
			t.Errorf("%s: %d %s, want %d", body, code, out, want)
		}
	}
	if len(c.gens.recs) != 0 {
		t.Errorf("a refused request was queued: %v", c.gens.recs)
	}

	var specs []GenSpec
	var mu sync.Mutex
	png := genTestPNG(t)
	fakeGenNode(t, c, "n", png, &specs, &mu, func(s GenSpec) *ErrInfo {
		if s.Seed%2 == 1 {
			return errf("load_failed", false, "the card said no")
		}
		return nil
	})
	runGenLoop(t, c)
	if code, out := post(`{"prompt":"x","seed":3}`); code != 502 || !strings.Contains(out, "the card said no") {
		t.Errorf("nothing made: %d %s", code, out)
	}
	code, out := post(`{"prompt":"x","seed":2,"n":3,"size":"768x512","steps":7}`)
	var v struct {
		Created int64
		Data    []struct {
			B64 string `json:"b64_json"`
			URL string
		}
	}
	json.Unmarshal([]byte(out), &v)
	if code != 200 || len(v.Data) != 2 || v.Data[1].B64 == "" || v.Data[0].URL != "" || v.Created < time.Now().Unix()-60 {
		t.Errorf("what was made is given: %d %.200s", code, out)
	}
	mu.Lock()
	if s := specs[len(specs)-1]; s.Width != 768 || s.Height != 512 || s.Steps != 7 {
		t.Errorf("the node was asked for %+v", s)
	}
	mu.Unlock()
	for id := range c.gens.recs {
		genSettled(t, c, id)
	}
}

func TestV1ImagesStopsWhenTheCallerLeaves(t *testing.T) {
	c := genController(t) // no loop: it would wait for good
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.handleV1Images(httptest.NewRecorder(), httptest.NewRequest("POST", "/", strings.NewReader(`{"prompt":"x","n":2}`)).WithContext(ctx))
	}()
	for i := 0; i < 500; i++ {
		c.gens.mu.Lock()
		n := len(c.gens.recs)
		c.gens.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	waitChan(t, done, "the request to end")
	for _, rec := range c.gens.recs {
		if rec.status() != "cancelled" {
			t.Errorf("still %s after the caller left", rec.status())
		}
	}
}

func TestV1ImageFileBelongsToItsOwner(t *testing.T) {
	c := genController(t)
	rec := oldGen(t, c, "gen_a", time.Hour, 0, "done", "failed")
	rec.Owner = "alice"
	os.WriteFile(genFile(filepath.Join(c.genDir(), "gen_a"), 0), genTestPNG(t), 0o600)
	get := func(index string, u *User) int {
		r := httptest.NewRequest("GET", "/", nil)
		r.SetPathValue("id", "gen_a")
		r.SetPathValue("index", index)
		if u != nil {
			c.mu.Lock()
			c.users = []*User{u}
			c.apiTokens = []apiToken{{ID: "t", Name: "t", Hash: hashAPIToken("tok"), Created: time.Now(), Owner: u.ID}}
			c.mu.Unlock()
			r.Header.Set("Authorization", "Bearer tok")
		}
		w := httptest.NewRecorder()
		c.handleV1ImageFile(w, r)
		return w.Code
	}
	alice, bob := &User{ID: "alice", Name: "alice", Role: roleUser, Created: time.Now()}, &User{ID: "bob", Name: "bob", Role: roleUser, Created: time.Now()}
	if got := get("0", alice); got != 200 {
		t.Errorf("the owner: %d", got)
	}
	for _, i := range []string{"1", "2", "-1", "x"} {
		if got := get(i, alice); got != 404 {
			t.Errorf("index %s: %d", i, got)
		}
	}
	if got := get("0", bob); got != 404 {
		t.Errorf("somebody else: %d", got)
	}
	if got := get("0", nil); got != 404 {
		t.Errorf("nobody: %d", got)
	}
}

// A node that has the program and the model makes pictures without the internet.
func TestPictureWithoutTheInternet(t *testing.T) {
	c, _ := twoGenNodes(t, 0)
	def := imageModel("flux1-schnell-q8")
	var files []ModelFile
	for _, f := range def.Files {
		files = append(files, ModelFile{Path: f.Match, Bytes: f.Bytes})
	}
	c.mu.Lock()
	h := *c.nodes["n"].Hello
	h.Models = []ModelInfo{{Name: def.Dir(), Files: files}}
	c.nodes["n"].Hello = &h
	c.settings.ModelSource = deadURL()
	c.mu.Unlock()
	waitGen(t, c, askPicture(t, c, 1), "done")
	names := []string{"flux1-schnell-q8_0.gguf", "ae.safetensors", "clip_l.safetensors", "t5xxl_fp16.safetensors"}
	if a := genArgsFrom(names, def); len(a) != 4 || a[0] != (GenArg{Flag: "--diffusion-model", File: names[0]}) {
		t.Errorf("%+v", a)
	}
	if a := genArgsFrom(names[:3], def); a != nil {
		t.Errorf("a file is missing: %+v", a)
	}
}

// Getting a model onto the node may take longer than a picture may; a picture that takes too long says so.
func TestPictureTimeStartsWhenTheNodeIsReady(t *testing.T) {
	was := genDrawLimit
	t.Cleanup(func() { genDrawLimit = was })
	c, _ := twoGenNodes(t, 0)
	c.gens.mu.Lock()
	genDrawLimit = 2 * time.Second
	c.gens.prepStub = func(ctx context.Context, _ string, _ *ImageModelDef) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
			return nil
		}
	}
	c.gens.mu.Unlock()
	waitGen(t, c, askPicture(t, c, 1), "done")
	sdNode(t, c, "n", func(string) string { return "" }) // from here on the node answers no picture: a quick answer could win against the limit
	c.gens.mu.Lock()
	genDrawLimit = time.Nanosecond
	c.gens.prepStub = func(context.Context, string, *ImageModelDef) error { return nil }
	c.gens.mu.Unlock()
	if it := waitGen(t, c, askPicture(t, c, 1), "failed").Items[0]; !strings.Contains(it.Error, "it took longer than") {
		t.Errorf("%q", it.Error)
	}
}
