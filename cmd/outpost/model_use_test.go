package main

import (
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestModelCleanupPreview(t *testing.T) {
	c := chatController(t) // node "n" has "m" loaded and set to load again
	c.liveLocked("n").conn = &nodeConn{}
	c.nodes["off"] = &NodeRec{ID: "off", Name: "offline", Hello: &Hello{Models: []ModelInfo{{Name: "old", Bytes: 9}}}}
	c.nodes["n"].Hello = &Hello{Models: []ModelInfo{{Name: "m", Bytes: 10}, {Name: "old", Bytes: 20}, {Name: "pinned", Bytes: 30},
		{Name: "found", Bytes: 40}, {Name: "fresh", Bytes: 50}, {Name: "stray", Bytes: 60}}}
	long := time.Now().Add(-100 * 24 * time.Hour)
	add := func(m *ModelRec) { m.Status, m.Added = "ready", long; c.models[m.Name] = m }
	add(&ModelRec{Name: "m", Storage: "controller", Repo: "a/m", BytesTotal: 10})
	add(&ModelRec{Name: "old", Storage: "controller", Repo: "a/old", BytesTotal: 20})
	add(&ModelRec{Name: "pinned", Storage: "controller", Repo: "a/p", Pinned: true})
	add(&ModelRec{Name: "found", Storage: "direct", Source: "node"}) // found on the node: maybe the only copy
	add(&ModelRec{Name: "fresh", Storage: "direct", Repo: "a/f"})
	add(&ModelRec{Name: "upload", Storage: "controller", Source: "upload", BytesTotal: 70}) // the controller's is the only copy
	u := loadModelUse(filepath.Join(c.dataDir, "model_use.json"))
	u.Since = long
	u.note("n", "fresh", time.Now().Add(-2*24*time.Hour))
	u.note("x", "old", time.Now().Add(-time.Hour)) // used elsewhere lately: its node copy on n is still old
	u.Models["old"] = time.Now().Add(-40 * 24 * time.Hour)
	for _, m := range c.nodes["n"].Hello.Models {
		u.Seen["n|"+m.Name] = long // the node has held them all for a long time
	}
	// A draft model set to load beside "m" is kept, like "m" itself.
	c.nodes["n"].LoadPrefs.Draft = "draft"
	c.nodes["n"].Hello.Models = append(c.nodes["n"].Hello.Models, ModelInfo{Name: "draft", Bytes: 5}, ModelInfo{Name: "newcopy", Bytes: 6})
	u.Seen["n|draft"] = long
	add(&ModelRec{Name: "draft", Storage: "controller", Repo: "a/d", BytesTotal: 5})
	add(&ModelRec{Name: "newcopy", Storage: "direct", Repo: "a/n"}) // in the library long ago, but this copy is new to n

	places, others := c.modelCleanupPreview(time.Now().Add(-30*24*time.Hour), u)
	if others != 0 || len(places) != 2 {
		t.Fatalf("places %+v others %d", places, others)
	}
	if p := places[0]; p.ID != "" || len(p.Items) != 1 || p.Items[0].Name != "old" || p.Bytes != 20 {
		t.Fatalf("controller: %+v", p)
	}
	if p := places[1]; p.ID != "n" || len(p.Items) != 1 || p.Items[0].Name != "old" || p.Items[0].Bytes != 20 {
		t.Fatalf("node: %+v", p)
	}

	// A never-loaded copy sends no "last" time at all (the dialog then says "not used since").
	if b, _ := json.Marshal(cleanupItem{Name: "x"}); strings.Contains(string(b), `"last"`) {
		t.Fatalf("zero time sent: %s", b)
	}

	// Right after an update nothing has a record: nothing counts as unused until the age has passed.
	u2 := loadModelUse(filepath.Join(t.TempDir(), "model_use.json"))
	if places, others := c.modelCleanupPreview(time.Now().Add(-7*24*time.Hour), u2); len(places) != 0 || others != 1 {
		t.Fatalf("fresh tracking listed %+v (others %d)", places, others)
	}

	// Times survive a restart.
	u.save()
	u3 := loadModelUse(u.path)
	if !u3.lastOn("n", "fresh").Equal(u.lastOn("n", "fresh")) || !u3.Since.Equal(u.Since) {
		t.Fatalf("not reloaded: %+v", u3)
	}
}

// cleanupNames lists "place:model" for every item of a preview ("" is the controller).
func cleanupNames(places []cleanupPlace) string {
	var out []string
	for _, p := range places {
		for _, it := range p.Items {
			out = append(out, p.ID+":"+it.Name)
		}
	}
	return strings.Join(out, " ")
}

// oldCleanupRig is a controller with one online node "n" whose copies have all been held, unused, for 100 days.
func oldCleanupRig(t *testing.T, recs []*ModelRec, onNode ...string) (*Controller, *modelUseStore) {
	t.Helper()
	c := chatController(t)
	c.liveLocked("n").conn = &nodeConn{}
	long := time.Now().Add(-100 * 24 * time.Hour)
	u := loadModelUse(filepath.Join(c.dataDir, "model_use.json"))
	u.Since = long
	c.nodes["n"].Hello = &Hello{}
	for _, m := range recs {
		m.Status, m.Added = "ready", long
		c.models[m.Name] = m
	}
	for _, name := range onNode {
		c.nodes["n"].Hello.Models = append(c.nodes["n"].Hello.Models, ModelInfo{Name: name, Bytes: 7})
		u.Seen["n|"+name] = long
	}
	return c, u
}

// MD-2, D2-2, D3-1: helper models run in their own servers and are never "loaded"; Clean up must not offer them.
func TestCleanupPreviewSkipsHelperModels(t *testing.T) {
	helpers := []string{"my-embed-model", "my-rerank", "my-decision", "my-whisper"}
	recs := []*ModelRec{{Name: "plain", Storage: "controller", Repo: "a/plain"}}
	for _, h := range helpers {
		if !isAuxName(h) {
			t.Fatalf("%s is not a helper name", h)
		}
		recs = append(recs, &ModelRec{Name: h, Storage: "controller", Repo: "a/" + h})
	}
	c, u := oldCleanupRig(t, recs, append([]string{"plain"}, helpers...)...)
	places, _ := c.modelCleanupPreview(time.Now().Add(-30*24*time.Hour), u)
	if got := cleanupNames(places); got != ":plain n:plain" {
		t.Fatalf("listed %q, want only the plain model's two copies", got)
	}
}

// MD-1: in Local-only mode nothing can be downloaded again, so only node copies of models the controller
// stores may be offered, and never the controller's own copy.
func TestCleanupPreviewLocalOnly(t *testing.T) {
	c, u := oldCleanupRig(t, []*ModelRec{
		{Name: "stored", Storage: "controller", Repo: "a/stored"},
		{Name: "direct", Storage: "direct", Repo: "a/direct"},
	}, "stored", "direct")
	cutoff := time.Now().Add(-30 * 24 * time.Hour)
	places, _ := c.modelCleanupPreview(cutoff, u)
	if got := cleanupNames(places); got != ":stored n:stored n:direct" && got != ":stored n:direct n:stored" {
		t.Fatalf("without Local-only: %q", got)
	}
	c.settings.LocalOnly = true
	places, _ = c.modelCleanupPreview(cutoff, u)
	if got := cleanupNames(places); got != "n:stored" {
		t.Fatalf("Local-only listed %q, want only the node copy the controller can send again", got)
	}
}

// D3-4: while a model's network folder is offline the node's copy may be the only one in reach.
func TestCleanupPreviewSkipsOfflineShare(t *testing.T) {
	c, u := oldCleanupRig(t, []*ModelRec{
		{Name: "shared", Storage: "controller", Source: "share", Share: "s1"},
	}, "shared")
	cutoff := time.Now().Add(-30 * 24 * time.Hour)
	if got := cleanupNames(first(c.modelCleanupPreview(cutoff, u))); got != "n:shared" {
		t.Fatalf("folder online: %q", got)
	}
	c.models["shared"].Offline = true
	if got := cleanupNames(first(c.modelCleanupPreview(cutoff, u))); got != "" {
		t.Fatalf("folder offline, still listed %q", got)
	}
}

func first(p []cleanupPlace, _ int) []cleanupPlace { return p }

// MD-6: a copy that left a node and came back is new; it must not inherit the old copy's age.
func TestCleanupPreviewReturnedCopyIsNew(t *testing.T) {
	c, u := oldCleanupRig(t, []*ModelRec{{Name: "back", Storage: "controller", Repo: "a/back"}}, "back")
	c.modelUse = u
	c.modelUseOnce.Do(func() {})
	u.Nodes["n|back"] = time.Now().Add(-60 * 24 * time.Hour)
	u.Nodes["x|back"] = time.Now().Add(-60 * 24 * time.Hour) // another node's times are left alone
	cutoff := time.Now().Add(-30 * 24 * time.Hour)
	if got := cleanupNames(first(c.modelCleanupPreview(cutoff, u))); !strings.Contains(got, "n:back") {
		t.Fatalf("before: %q", got)
	}
	// The node reports its list without the model (deleted), then with it again (copied back).
	c.handleNodeMessage("n", &Envelope{Type: "node.hello_update", Body: mustJSON(t, Hello{})})
	if _, ok := u.Nodes["n|back"]; ok {
		t.Fatal("the lost copy kept its last-used time")
	}
	if _, ok := u.Seen["n|back"]; ok {
		t.Fatal("the lost copy kept its first-seen time")
	}
	if _, ok := u.Nodes["x|back"]; !ok {
		t.Fatal("another node's time was dropped")
	}
	c.handleNodeMessage("n", &Envelope{Type: "node.hello_update", Body: mustJSON(t, Hello{Models: []ModelInfo{{Name: "back", Bytes: 7}}})})
	if got := cleanupNames(first(c.modelCleanupPreview(cutoff, u))); strings.Contains(got, "n:back") {
		t.Fatalf("the copy that just came back is listed as unused: %q", got)
	}
}

// The delete does not trust the list the browser holds: a copy that left the preview since (here Local-only was
// switched on while the dialog was open) is skipped, not deleted.
func TestCleanupRunChecksThePreviewAgain(t *testing.T) {
	c, u := oldCleanupRig(t, []*ModelRec{{Name: "stored", Storage: "controller", Repo: "a/stored"}}, "stored")
	c.modelUse = u
	c.modelUseOnce.Do(func() {})
	c.settings.LocalOnly = true // since the dialog listed the controller's copy
	r := newReq("POST", "/api/model-cleanup")
	r.Body = io.NopCloser(strings.NewReader(`{"days":30,"picks":[{"place":"","name":"stored"},{"place":"n","name":"nosuch"}]}`))
	w := newRec()
	c.handleModelCleanupRun(w, r)
	var out struct {
		Deleted int      `json:"deleted"`
		Skipped []string `json:"skipped"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if out.Deleted != 0 || len(out.Skipped) != 2 {
		t.Fatalf("deleted %d, skipped %v; want both picks skipped", out.Deleted, out.Skipped)
	}
	c.mu.Lock()
	st := c.models["stored"].Storage
	c.mu.Unlock()
	if st != "controller" {
		t.Fatalf("the controller's copy was freed: storage %q", st)
	}
}
