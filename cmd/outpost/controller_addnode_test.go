package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// addNodeStub serves two releases: the newest (v99.0.0, the test binary relabelled) and, when ownTag is
// set, the one that matches this controller (v<Version>, the test binary as it is).
func addNodeStub(t *testing.T, ownTag, badOwnSum bool) *httptest.Server {
	t.Helper()
	exe, _ := os.Executable()
	own, _ := os.ReadFile(exe)
	newest, _ := relabelTestBinary(exe)
	name := releaseFileName(thisPlatform())
	pub, priv, _ := ed25519.GenerateKey(nil)
	old := releaseSigningKey
	releaseSigningKey = base64.StdEncoding.EncodeToString(pub)
	t.Cleanup(func() { releaseSigningKey = old })
	mux := http.NewServeMux()
	var srv *httptest.Server
	serve := func(prefix, tag string, bin []byte, bad bool) {
		s := sha256.Sum256(bin)
		sums := hex.EncodeToString(s[:]) + "  " + name + "\n"
		if bad {
			sums = hex.EncodeToString(make([]byte, 32)) + "  " + name + "\n"
		}
		sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(sums)))
		mux.HandleFunc(prefix+"/SHA256SUMS", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(sums)) })
		mux.HandleFunc(prefix+"/SHA256SUMS.sig", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(sig)) })
		mux.HandleFunc(prefix+"/bin", func(w http.ResponseWriter, r *http.Request) { w.Write(bin) })
	}
	body := func(tag, prefix string) string {
		return fmt.Sprintf(`{"tag_name":%q,"assets":[{"name":"SHA256SUMS","browser_download_url":"%[3]s%[2]s/SHA256SUMS"},{"name":"SHA256SUMS.sig","browser_download_url":"%[3]s%[2]s/SHA256SUMS.sig"},{"name":%[4]q,"browser_download_url":"%[3]s%[2]s/bin"}]}`, tag, prefix, srv.URL, name)
	}
	serve("/dl/new", "v99.0.0", newest, false)
	mux.HandleFunc("/repos/"+ghDefaultRepo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body("v99.0.0", "/dl/new")) })
	if ownTag {
		serve("/dl/own", "v"+Version, own, badOwnSum)
		mux.HandleFunc("/repos/"+ghDefaultRepo+"/releases/tags/v"+Version, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body("v"+Version, "/dl/own")) })
	}
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func addNodeCtl(t *testing.T) *Controller {
	if runtime.GOOS != "linux" {
		t.Skip("uses the test binary as an ELF")
	}
	// The test binary is itself this version: hide it, so a test sees what a stored program or copy gives.
	ownProgram = func() (string, error) { return "", os.ErrNotExist }
	t.Cleanup(func() { ownProgram = os.Executable })
	return &Controller{dataDir: t.TempDir(), releases: map[string]*Release{}, nodes: map[string]*NodeRec{}, ghWantAll: true}
}

func binVersion(t *testing.T, path string) string {
	t.Helper()
	_, v, err := inspectBinary(path)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// A controller that is behind the newest release hands a new node its own version, while its stored
// program (what node updates use) stays the newest.
func TestAddNodeGetsControllersOwnVersion(t *testing.T) {
	srv := addNodeStub(t, true, false)
	t.Setenv("OUTPOST_GITHUB_API", srv.URL)
	c := addNodeCtl(t)
	_, _ = c.checkGitHub(t.Context()) // the stub only carries this platform; the others report as missing
	p := thisPlatform()
	if r := c.releases[p]; r == nil || r.Version != "99.0.0" {
		t.Fatalf("stored release %+v, want the newest", r)
	}
	rel, path := c.addNodeBuild(p)
	if rel == nil || rel.Version != Version || path != c.addNodePath(p) {
		t.Fatalf("add node build %+v %s, want v%s from the copy", rel, path, Version)
	}
	if v := binVersion(t, path); v != Version {
		t.Fatalf("the served file is v%s, want v%s", v, Version)
	}
	if v := binVersion(t, c.releasePath(p)); v != "99.0.0" {
		t.Fatalf("the stored program is v%s, want v99.0.0", v)
	}
	// A restart keeps the copy; one for another version is dropped.
	c.loadReleases()
	if c.addNodeCopy(p) == nil {
		t.Fatal("the copy was lost at restart")
	}
	_ = os.WriteFile(filepath.Join(c.addNodeDir(p), "release.json"), []byte(fmt.Sprintf(`{"platform":%q,"version":"0.0.9"}`, p)), 0o600)
	c.loadReleases()
	if _, err := os.Stat(c.addNodeDir(p)); err == nil {
		t.Fatal("a copy of another version was kept")
	}
	if rel, _ := c.addNodeBuild(p); rel != nil {
		t.Fatalf("without a copy a program newer than the controller was handed out: %+v", rel)
	}
}

// When the controller's own release is gone, or its checksum is wrong, the newest is not handed out
// instead: the new node would be newer than its controller. The refusal says what to do.
func TestAddNodeNeverHandsOutNewer(t *testing.T) {
	for name, stub := range map[string]func(t *testing.T) *httptest.Server{
		"tag gone":     func(t *testing.T) *httptest.Server { return addNodeStub(t, false, false) },
		"bad checksum": func(t *testing.T) *httptest.Server { return addNodeStub(t, true, true) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("OUTPOST_GITHUB_API", stub(t).URL)
			c := addNodeCtl(t)
			_, _ = c.checkGitHub(t.Context())
			p := thisPlatform()
			if r := c.releases[p]; r == nil || r.Version != "99.0.0" {
				t.Fatalf("stored release %+v, want the newest", r)
			}
			if rel, _ := c.addNodeBuild(p); rel != nil {
				t.Fatalf("handed out %+v", rel)
			}
			have, newer := c.addNodeOffer()
			if len(have) != 0 || newer[p] != "99.0.0" {
				t.Fatalf("offer %v %v, want nothing and the newer version named", have, newer)
			}
			if why := c.addNodeWhyNot(p); !strings.Contains(why, "99.0.0") || !strings.Contains(why, Version) || !strings.Contains(why, "Update the controller") {
				t.Fatalf("unclear refusal: %s", why)
			}
			if _, err := os.Stat(c.addNodeDir(p)); err == nil {
				t.Fatal("a copy was stored")
			}
		})
	}
}

// A routine update check does not promise a program that could not be fetched before.
func TestAddNodeFetchingAfterFailure(t *testing.T) {
	c := addNodeCtl(t)
	c.ghState.Busy = "checking"
	if !c.addNodeFetchingLocked() {
		t.Fatal("the first fetch is not reported")
	}
	c.ghState.AddNodeTried = time.Now()
	if c.addNodeFetchingLocked() {
		t.Fatal("a routine check is reported as fetching after a failed try")
	}
	c.ghAllQueued = true
	if !c.addNodeFetchingLocked() {
		t.Fatal("a try started by Add node is not reported")
	}
}

// The controller can always hand out its own program for its own platform, whatever is stored.
func TestAddNodeServesTheRunningProgram(t *testing.T) {
	c := addNodeCtl(t)
	ownProgram = os.Executable
	p := thisPlatform()
	c.releases[p] = &Release{Platform: p, Version: "99.0.0"}
	rel, path := c.addNodeBuild(p)
	exe, _ := os.Executable()
	if rel == nil || rel.Version != Version || path != exe {
		t.Fatalf("got %+v %s, want the running program", rel, path)
	}
	if sum, _, _ := fileSHA256(exe); rel.SHA256 != sum {
		t.Fatal("wrong checksum")
	}
	// The file was replaced by another version while this controller still runs: not served.
	other := filepath.Join(t.TempDir(), "outpost")
	b, _ := relabelTestBinary(exe)
	if err := os.WriteFile(other, b, 0o755); err != nil {
		t.Fatal(err)
	}
	ownProgram = func() (string, error) { return other, nil }
	if rel, _ := c.addNodeBuild(p); rel != nil {
		t.Fatalf("served a replaced file as %+v", rel)
	}
}

// An older stored program is still handed out: the controller offers that node an update.
func TestAddNodeServesOlderStoredProgram(t *testing.T) {
	c := addNodeCtl(t)
	c.releases["windows-amd64"] = &Release{Platform: "windows-amd64", Version: "0.0.9"}
	if rel, path := c.addNodeBuild("windows-amd64"); rel == nil || path != c.releasePath("windows-amd64") {
		t.Fatalf("got %+v %s", rel, path)
	}
}

// Replacing a stored program of the controller's version keeps it for Add node (branch builds are deleted
// from the release page after a few newer ones).
func TestAddNodeKeepsReplacedOwnVersion(t *testing.T) {
	c := addNodeCtl(t)
	p := thisPlatform()
	exe, _ := os.Executable()
	own, _ := os.ReadFile(exe)
	newest, _ := relabelTestBinary(exe)
	if err := os.MkdirAll(c.releasesDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, b := range [][]byte{own, newest} {
		src := filepath.Join(c.releasesDir(), ".upload-x")
		if err := os.WriteFile(src, b, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := c.installRelease(src, "x"); err != nil {
			t.Fatal(err)
		}
	}
	rel, path := c.addNodeBuild(p)
	if rel == nil || rel.Version != Version || path != c.addNodePath(p) || binVersion(t, path) != Version {
		t.Fatalf("got %+v %s, want the kept copy", rel, path)
	}
	if sum, _, _ := fileSHA256(path); sum != rel.SHA256 {
		t.Fatal("the kept copy does not match its checksum")
	}
	if v := binVersion(t, c.releasePath(p)); v != "99.0.0" {
		t.Fatalf("stored program is %s, want the newest", v)
	}
}

// A refused install answers with the reason, and the script prints it.
func TestInstallScriptShowsWhyNot(t *testing.T) {
	c, _ := installTestController(t)
	ownProgram = func() (string, error) { return "", os.ErrNotExist }
	t.Cleanup(func() { ownProgram = os.Executable })
	c.releases["linux-amd64"].Version = "99.0.0"
	w := installGet(c, "/install/sha256/linux-amd64?t="+mustToken(c, "sekrit"), "192.168.1.50")
	if w.Code != 404 || !strings.Contains(w.Body.String(), "must not be newer than its controller") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if w := installGet(c, "/install/bin/linux-amd64?t="+mustToken(c, "sekrit"), "192.168.1.50"); w.Code != 404 {
		t.Fatalf("the newer program was served: %d", w.Code)
	}
	if !strings.Contains(installShellScript("https://192.0.2.10:8443", "pin", "code"), `cat "$tmp/sum" >&2; exit 1`) {
		t.Fatal("the script no longer shows the controller's reason")
	}
}

// With every platform already stored at the newest version, opening Add node still fetches the
// controller's own version (and does not retry straight after a failure).
func TestFetchForAddNodeWhenControllerBehind(t *testing.T) {
	srv := addNodeStub(t, true, false)
	t.Setenv("OUTPOST_GITHUB_API", srv.URL)
	c := addNodeCtl(t)
	c.ghWantAll, c.ghRunning = false, true
	for _, p := range allPlatforms {
		c.releases[p] = &Release{Platform: p, Version: "99.0.0"}
	}
	c.fetchForAddNode()
	c.mu.Lock()
	queued := c.ghAllQueued
	c.mu.Unlock()
	if !queued {
		t.Fatal("a controller behind the newest release did not fetch its own version")
	}
	for i := 0; i < 500; i++ { // let the background check end before the stub goes away
		c.mu.Lock()
		q := c.ghAllQueued
		c.mu.Unlock()
		if !q {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	c2 := addNodeCtl(t)
	c2.ghWantAll, c2.ghRunning = false, true
	for _, p := range allPlatforms {
		c2.releases[p] = &Release{Platform: p, Version: Version}
	}
	c2.fetchForAddNode()
	if c2.ghAllQueued {
		t.Fatal("fetched although the stored programs are the controller's own version")
	}
}

func TestAddNodeBuildRefusesUnknownPlatform(t *testing.T) {
	c := addNodeCtl(t)
	for _, p := range []string{"../linux-amd64", "linux-amd64/..", "", "plan9-mips"} {
		if rel, path := c.addNodeBuild(p); rel != nil || path != "" {
			t.Fatalf("%q was served", p)
		}
	}
}
