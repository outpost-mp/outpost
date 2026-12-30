package main

import (
	"context"
	"encoding/binary"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Small faults found by reading the whole repository (2026-12-29): security, locking and node messages.

// Tokens made before there were accounts belong to the admin, also when the admin's tokens are counted.
func TestOldTokensCountAgainstTheAdminsLimit(t *testing.T) {
	c, _, _ := clusterFixture(t)
	for i := 0; i < maxTokensPerPerson; i++ {
		c.apiTokens = append(c.apiTokens, apiToken{ID: randHex(6), Name: "old"})
	}
	r := httptest.NewRequest("POST", "/api/tokens", strings.NewReader(`{"name":"one more"}`))
	c.withUser(r, c.users[0])
	w := httptest.NewRecorder()
	c.handleNewAPIToken(w, r)
	if w.Code != 400 || len(c.apiTokens) != maxTokensPerPerson {
		t.Errorf("HTTP %d, %d tokens", w.Code, len(c.apiTokens))
	}
}

// A link test keeps results for nodes only, and drops the ones too old to be shown.
func TestLinkResultsDoNotPileUp(t *testing.T) {
	c := linkRig()
	w := httptest.NewRecorder()
	c.handleLinkTest(w, httptest.NewRequest("POST", "/api/links/test", strings.NewReader(`{"pairs":[{"from":"a","to":"nobody"}]}`)))
	if w.Code != 404 {
		t.Errorf("an unknown node: HTTP %d %s", w.Code, w.Body)
	}
	for wait := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		c.links.mu.Lock()
		running := c.links.running
		c.links.mu.Unlock()
		if !running || time.Now().After(wait) {
			break
		}
	}
	c.links.mu.Lock()
	c.links.recs = map[string]*LinkRec{"gone|b": {From: "gone", To: "b", At: time.Now().Add(-48 * time.Hour)}}
	c.links.mu.Unlock()
	c.testLink("a", "a")
	c.links.mu.Lock()
	defer c.links.mu.Unlock()
	if len(c.links.recs) != 1 || c.links.recs["a|a"] == nil {
		t.Errorf("kept: %v", c.links.recs)
	}
}

// A connector that is given another address does not keep the old server's tools and "Always", when the new one cannot
// be asked. "Off" stays: it only ever holds a tool back.
func TestConnectorWithANewAddressForgetsTheOldTools(t *testing.T) {
	c, _, _, _, id := connFixture(t)
	mux := connMux(c)
	edit := func(body string) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/connectors/"+id, strings.NewReader(body)))
		if rec.Code != 200 {
			t.Fatalf("edit: %d %s", rec.Code, rec.Body)
		}
	}
	x := c.connByID(id)
	edit(`{"policies":{"` + x.Tools[0].Name + `":"always","` + x.Tools[1].Name + `":"off"}}`)
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer down.Close()
	edit(`{"url":"` + down.URL + `"}`)
	got := c.connByID(id)
	if got.Error == "" || len(got.Tools) != 0 || got.Policies[x.Tools[0].Name] != "" || got.Policies[x.Tools[1].Name] != connOff {
		t.Errorf("error %q, tools %d, policies %v", got.Error, len(got.Tools), got.Policies)
	}
}

// A new address takes people's "Always allow" with it, also when the new server has tools of the very same shape.
func TestConnectorWithANewAddressDropsPeoplesAlwaysAllow(t *testing.T) {
	c, _, _, _, id := connFixture(t)
	x := c.connByID(id)
	key := connKind(id, x.Tools[0].Name, x.toolSig(x.Tools[0]))
	c.users[1].Prefs.AlwaysAllow = []string{key, "other"}
	twin := newStubMCP(t)
	rec := httptest.NewRecorder()
	connMux(c).ServeHTTP(rec, httptest.NewRequest("POST", "/api/connectors/"+id, strings.NewReader(`{"url":"`+twin.srv.URL+`","header_value":"Bearer secret"}`)))
	if got := c.connByID(id); rec.Code != 200 || len(got.Tools) != 2 {
		t.Fatalf("edit: %d %s", rec.Code, rec.Body)
	}
	if got := c.users[1].Prefs.AlwaysAllow; len(got) != 1 || got[0] != "other" {
		t.Errorf("kept: %v", got)
	}
}

// A node's job output is bounded also when it is made of empty pieces and long stream names.
func TestJobOutputBoundsWhatANodeSends(t *testing.T) {
	g := newNodeLink(t)
	j := &JobRec{ID: "j1", NodeID: "n1", Kind: "exec", Status: "running"}
	g.c.jobs["j1"] = j
	send := func(o JobOutput) {
		b, _ := makeEnvelope("job.output", o)
		g.c.handleNodeMessage("n1", &b)
	}
	for i := 0; i < 1000; i++ {
		send(JobOutput{JobID: "j1", Seq: i, Stream: "stdout"})
	}
	if len(j.Chunks) != 0 {
		t.Errorf("%d empty pieces kept", len(j.Chunks))
	}
	for i := 0; i < maxJobOutputChunks+10; i++ {
		send(JobOutput{JobID: "j1", Seq: i, Stream: "stdout", Data: "x"})
	}
	if len(j.Chunks) != maxJobOutputChunks || !j.Truncated {
		t.Errorf("%d pieces, truncated %v", len(j.Chunks), j.Truncated)
	}
	long := &JobRec{ID: "j2", NodeID: "n1", Kind: "exec", Status: "running"}
	g.c.jobs["j2"] = long
	send(JobOutput{JobID: "j2", Stream: strings.Repeat("s", 1000), Data: "x"})
	if len(long.Chunks) != 0 || !long.Truncated {
		t.Errorf("a long stream name: %d pieces kept", len(long.Chunks))
	}
}

// A time read before a long wait for a lock is not a clock that was set back.
func TestAnOldTimeIsNoClockJump(t *testing.T) {
	var w clockWatch
	w.start(t.TempDir(), time.Now())
	stepped := w.stepped
	late := time.Now().Add(-90 * time.Second) // as read by a caller that then waited 90 s
	w.settled(late)
	w.steady(time.Now())
	if w.stepped != stepped {
		t.Error("the old time was taken for a clock set back")
	}
	c := &Controller{dataDir: t.TempDir()}
	c.clk.start(c.dataDir, time.Now())
	stepped = c.clk.stepped
	c.clockTick(time.Now().Add(-90 * time.Second))
	c.clk.steady(time.Now())
	if c.clk.stepped != stepped {
		t.Error("a late tick was taken for a clock set back and forward")
	}
}

// A 3D model deleted as its render comes back leaves no folder behind.
func TestCadSaveAfterDeleteLeavesNothing(t *testing.T) {
	ct := newCadTest(t)
	rec := &CadRec{ID: "cad_gone"}
	ct.c.cad.recs[rec.ID] = rec
	ct.c.deleteCad(rec.ID)
	stl := make([]byte, 84+50)
	binary.LittleEndian.PutUint32(stl[80:], 1)
	for i, v := range []float32{0, 0, 0, 1, 0, 0, 0, 1, 0} {
		binary.LittleEndian.PutUint32(stl[96+4*i:], math.Float32bits(v))
	}
	dir := filepath.Join(ct.c.cadDir(), rec.ID)
	if err := ct.c.cadSaveResult(rec, "cube(1);", stl, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("the render brought the folder back")
	}
	if err := ct.c.cadSaveCode(rec, "cube(1);", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("the code brought the folder back")
	}
}

// The page browser reads a task's plan under the task's lock (run with -race).
func TestBrowseReadsThePlanUnderTheTaskLock(t *testing.T) {
	c := testController(t)
	task := &Task{ID: "t", dir: t.TempDir()}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			task.mu.Lock()
			task.Plan = &Plan{}
			task.mu.Unlock()
		}
	}()
	a := &agentRun{c: c, t: task}
	for i := 0; i < 200; i++ {
		a.browse(context.Background(), "http://127.0.0.1:9/", nil)
	}
	wg.Wait()
}
