package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestModelCleanupPreview(t *testing.T) {
	c := chatController(t) // node "n" has "m" loaded and set to load again
	c.conns["n"] = &nodeConn{}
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
