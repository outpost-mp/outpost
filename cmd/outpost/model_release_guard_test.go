package main

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The controller's copy of a model stays while a node copies it, and one release of a model runs at a time.
func TestReleaseHeldWhileNodesCopy(t *testing.T) {
	c := loadOptsCtl(map[string]*Hello{"a": {Hostname: "node-a", ModelsFreeBytes: 100 << 30}, "b": {Hostname: "node-b", ModelsFreeBytes: 100 << 30}})
	c.dataDir = t.TempDir()
	clearOps(c)
	c.models["m"] = &ModelRec{Name: "m", Storage: "controller", Status: "ready", BytesTotal: 1 << 30}
	call := func(route string) (int, string) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/models/m/"+route, strings.NewReader(`{}`))
		req.SetPathValue("name", "m")
		if route == "release" {
			c.handleReleaseModel(rec, req)
		} else {
			c.handleUnstoreModel(rec, req)
		}
		return rec.Code, rec.Body.String()
	}

	// A file of it being streamed to a node.
	c.serveStart("m")
	if code, body := call("unstore"); code != 409 || !strings.Contains(body, "copying it from the controller") {
		t.Fatalf("unstore while serving: %d %s", code, body)
	}
	if code, body := call("release"); code != 409 || !strings.Contains(body, "copying it") {
		t.Fatalf("release while serving: %d %s", code, body)
	}
	c.mu.Lock()
	held := c.heldCopiesLocked()
	c.mu.Unlock()
	if held["m"] == "" {
		t.Fatal("the Models page is not told the copy is held")
	}
	c.serveEnd("m")

	// A node loading it, still fetching: named in the reason.
	c.liveLocked("b").op = &nodeOpView{OpStatus: OpStatus{Op: "model.load", Target: "m", State: "downloading"}, Updated: time.Now()}
	if code, body := call("unstore"); code != 409 || !strings.Contains(body, "b is copying") {
		t.Fatalf("unstore while a node fetches: %d %s", code, body)
	}
	// A copy that went quiet long ago does not hold it for ever, and a finished one not at all.
	c.peekLiveLocked("b").op.Updated = time.Now().Add(-2 * opStale)
	c.mu.Lock()
	why := c.transferBusyLocked("m", false)
	c.mu.Unlock()
	if why != "" {
		t.Fatalf("stale op still holds: %q", why)
	}
	c.liveLocked("b").op = &nodeOpView{OpStatus: OpStatus{Op: "model.load", Target: "m", State: "ready"}, Updated: time.Now()}

	// A release already running: a second click is refused, and so is Free controller space.
	c.releasing = map[string]string{"m": "node-a"}
	if code, body := call("release"); code != 409 || !strings.Contains(body, "already being released to node-a") {
		t.Fatalf("second release: %d %s", code, body)
	}
	if code, body := call("unstore"); code != 409 || !strings.Contains(body, "already being released") {
		t.Fatalf("unstore during release: %d %s", code, body)
	}
	// The release itself is not held back by its own mark.
	c.mu.Lock()
	why = c.transferBusyLocked("m", true)
	c.mu.Unlock()
	if why != "" {
		t.Fatalf("own release held: %q", why)
	}
}

func TestReleaseWaitsForOtherCopies(t *testing.T) {
	c := loadOptsCtl(map[string]*Hello{"b": {Hostname: "node-b"}})
	setOps(c, map[string]*nodeOpView{"b": {OpStatus: OpStatus{Op: "model.push", Target: "m", State: "downloading"}, Updated: time.Now()}})
	old := releaseWaitMax
	releaseWaitMax = 50 * time.Millisecond
	t.Cleanup(func() { releaseWaitMax = old })
	if why := c.waitTransfers("m", nil); !strings.Contains(why, "b is copying") {
		t.Fatalf("gave up without a reason: %q", why)
	}
	c.peekLiveLocked("b").op.State = "done"
	if why := c.waitTransfers("m", nil); why != "" {
		t.Fatalf("waited with nothing copying: %q", why)
	}
}
