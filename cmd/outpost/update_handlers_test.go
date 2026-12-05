package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The test binary is itself an Outpost binary for this platform: it carries the OUTPOST_BUILD_INFO marker.
func TestInspectBinaryReadsPlatformAndVersion(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	platform, version, err := inspectBinary(self)
	if err != nil || platform != thisPlatform() || version != Version {
		t.Fatalf("inspectBinary(self) = %q %q %v, want %s %s", platform, version, err, thisPlatform(), Version)
	}
	junk := filepath.Join(t.TempDir(), "junk")
	os.WriteFile(junk, []byte("not an executable"), 0o755)
	if _, _, err := inspectBinary(junk); err == nil {
		t.Fatal("a file that is not an executable must be refused")
	}
}

func updateController(t *testing.T) *Controller {
	c := chatController(t)
	c.releases = map[string]*Release{}
	c.updates = map[string]*UpdateStatus{}
	return c
}

func TestStartNodeUpdateRefusals(t *testing.T) {
	c := updateController(t)
	if err := c.startNodeUpdate("n"); err == nil || !strings.Contains(err.Error(), "offline") {
		t.Fatalf("offline node: %v", err)
	}
	c.conns["n"] = &nodeConn{}
	c.nodes["n"].Hello = &Hello{OS: "linux", Arch: "amd64", AgentVersion: "1.0.0"}
	if err := c.startNodeUpdate("n"); err == nil || !strings.Contains(err.Error(), "no newer release") {
		t.Fatalf("no release uploaded: %v", err)
	}
	c.releases["linux-amd64"] = &Release{Platform: "linux-amd64", Version: "1.0.0"}
	if err := c.startNodeUpdate("n"); err == nil || !strings.Contains(err.Error(), "no newer release") {
		t.Fatalf("release not newer must not be offered: %v", err)
	}
	c.releases["linux-amd64"] = &Release{Platform: "linux-amd64", Version: "1.0.1"}
	c.jobs["j"] = &JobRec{NodeID: "n", Status: "running"}
	if err := c.startNodeUpdate("n"); err == nil || !strings.Contains(err.Error(), "running jobs") {
		t.Fatalf("busy node: %v", err)
	}
	if len(c.updates) != 0 {
		t.Fatalf("a refused update must leave no status behind: %+v", c.updates)
	}
}

func TestServeReleaseNeedsANodeKey(t *testing.T) {
	c := updateController(t)
	c.releases["linux-amd64"] = &Release{Platform: "linux-amd64", Version: "1.0.1"}
	req := httptest.NewRequest("GET", "/v1/releases/linux-amd64", nil)
	req.SetPathValue("platform", "linux-amd64")
	rec := httptest.NewRecorder()
	c.handleServeRelease(rec, req)
	if rec.Code != 401 {
		t.Fatalf("a release must not be served without a node key, got %d", rec.Code)
	}
}

func TestUploadReleaseStoresBinaryAndRefusesJunk(t *testing.T) {
	c := updateController(t)
	self, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	b, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	up := func(body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/releases", bytes.NewReader(body))
		req.Header.Set("X-Filename", "outpost-test")
		rec := httptest.NewRecorder()
		c.handleUploadRelease(rec, req)
		return rec
	}
	if rec := up([]byte("this is not an Outpost binary")); rec.Code != http.StatusBadRequest {
		t.Fatalf("junk upload got %d: %s", rec.Code, rec.Body)
	}
	if rec := up(b); rec.Code != 200 {
		t.Fatalf("binary upload got %d: %s", rec.Code, rec.Body)
	}
	rel := c.releases[thisPlatform()]
	if rel == nil || rel.Version != Version || rel.SHA256 == "" || rel.Bytes != int64(len(b)) {
		t.Fatalf("release record: %+v", rel)
	}
	if _, err := os.Stat(c.releasePath(thisPlatform())); err != nil {
		t.Fatal("the uploaded binary is not stored:", err)
	}
	if left, _ := filepath.Glob(filepath.Join(c.releasesDir(), ".upload-*")); len(left) != 0 {
		t.Fatalf("temporary upload left behind: %v", left)
	}
}

func TestNodeApplyUpdateRefusals(t *testing.T) {
	cases := []struct {
		name string
		u    NodeUpdate
		jobs int
	}{
		{"other platform", NodeUpdate{Version: "99.0.0", Platform: "plan9-386"}, 0},
		{"not newer", NodeUpdate{Version: "0.0.1", Platform: thisPlatform()}, 0},
		{"jobs running", NodeUpdate{Version: "99.0.0", Platform: thisPlatform()}, 1},
	}
	for _, tc := range cases {
		n := testNode(t)
		for i := 0; i < tc.jobs; i++ {
			n.jobs[string(rune('a'+i))] = func() {}
		}
		n.applyUpdate(tc.u)
		if n.updating {
			t.Errorf("%s: the node is left stuck in 'updating'", tc.name)
		}
		if ents, _ := os.ReadDir(n.agentDir()); len(ents) != 0 {
			t.Errorf("%s: nothing may be downloaded or installed, found %v", tc.name, ents)
		}
	}
	n := testNode(t)
	n.local = true
	n.applyUpdate(NodeUpdate{Version: "99.0.0", Platform: thisPlatform()})
	if n.updating {
		t.Error("the built-in node must refuse its own update")
	}
}

func TestNodeApplyRollbackRefusals(t *testing.T) {
	n := testNode(t)
	n.applyRollback("0.0.1") // nothing installed
	if n.updating {
		t.Fatal("a failed rollback must not leave the node stuck in 'updating'")
	}
	if _, err := os.Stat(pinPath(n.agentDir())); err == nil {
		t.Fatal("no pin may be written for a version that is not installed")
	}
	n.jobs["j"] = func() {}
	os.MkdirAll(n.agentDir(), 0o755)
	os.WriteFile(filepath.Join(n.agentDir(), agentBinaryName("0.0.1")), []byte("x"), 0o755)
	n.applyRollback("0.0.1")
	if _, err := os.Stat(pinPath(n.agentDir())); err == nil {
		t.Fatal("a node with running jobs must not roll back")
	}
	if n.updating {
		t.Fatal("a refused rollback must not leave the node stuck in 'updating'")
	}
}
