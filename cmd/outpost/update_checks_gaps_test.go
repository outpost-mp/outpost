package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Tests for looking up, checking and storing updates, found missing by breaking the code on purpose (testing/mutate).
// The programs in them are a few hundred bytes: a file header of the right system, and the marker with the version.

// tinyProgram is the smallest file that Outpost takes for its own program of that system and version.
func tinyProgram(platform, version string) []byte {
	goos, arch, _ := strings.Cut(platform, "-")
	head := make([]byte, 512)
	le := binary.LittleEndian
	switch goos {
	case "linux":
		copy(head, "\x7fELF\x02\x01\x01")
		le.PutUint16(head[16:], 2)
		le.PutUint16(head[18:], map[string]uint16{"amd64": 62, "arm64": 183, "riscv64": 243}[arch])
		le.PutUint32(head[20:], 1)
		le.PutUint16(head[52:], 64) // header size
		le.PutUint16(head[54:], 56)
		le.PutUint16(head[58:], 64)
	case "darwin":
		le.PutUint32(head, 0xfeedfacf)
		le.PutUint32(head[4:], map[string]uint32{"amd64": 0x01000007, "arm64": 0x0100000c, "ppc64": 0x01000012}[arch])
		le.PutUint32(head[12:], 2)
	case "windows":
		copy(head, "MZ")
		le.PutUint32(head[0x3c:], 0x80)
		copy(head[0x80:], "PE\x00\x00")
		le.PutUint16(head[0x84:], map[string]uint16{"amd64": 0x8664, "arm64": 0xaa64, "386": 0x14c}[arch])
	}
	if version == "" {
		return head
	}
	return append(head, buildMark(version)...)
}

// buildMark is put together here: written out, the marker would be found first in the test program itself.
func buildMark(version string) string {
	return strings.Split(buildInfo, "|")[0] + "|" + version + "|"
}

func tinyFile(t *testing.T, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "program")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestWhichProgramAFileIs(t *testing.T) {
	for _, p := range append([]string{"windows-arm64"}, allPlatforms...) {
		if got, v, err := inspectBinary(tinyFile(t, tinyProgram(p, "1.2.3-dev.4"))); err != nil || got != p || v != "1.2.3-dev.4" {
			t.Errorf("%s: read as %q %q %v", p, got, v, err)
		}
	}
	for _, p := range []string{"linux-riscv64", "darwin-ppc64", "windows-386"} {
		if _, _, err := inspectBinary(tinyFile(t, tinyProgram(p, "1.2.3"))); err == nil || !strings.Contains(err.Error(), "unsupported CPU") {
			t.Errorf("%s: %v", p, err)
		}
	}
	if _, _, err := inspectBinary(tinyFile(t, tinyProgram("linux-amd64", ""))); err == nil || !strings.Contains(err.Error(), "not an Outpost program") {
		t.Errorf("another program: %v", err)
	}
	if _, _, err := inspectBinary(tinyFile(t, []byte("#!/bin/sh\n"+buildMark("1.2.3")))); err == nil || !strings.Contains(err.Error(), "not a Linux, macOS or Windows program") {
		t.Errorf("a script: %v", err)
	}
	// The file is read a megabyte at a time: the marker may lie anywhere across that border.
	mark := buildMark("1.2.3")
	for _, at := range []int{1<<20 - len(mark), 1<<20 - len(mark) + 1, 1<<20 - len(mark)/2, 1<<20 - 1, 1 << 20, 3 << 20} {
		b := append(bytes.Repeat([]byte("x"), at), mark...)
		if v, err := findBuildVersion(bytes.NewReader(append(b, "tail"...))); err != nil || v != "1.2.3" {
			t.Errorf("marker at %d: %q %v", at, v, err)
		}
	}
}

// updForge is a small Gitea server with one repository. Its releases can be changed between checks.
type updForge struct {
	*httptest.Server
	mu       sync.Mutex
	releases []updForgeRelease
	pageSize int
	asked    map[string]int
	block    map[string]chan struct{} // a file that is only sent once its channel closes
	onAsk    func(path string)
}

type updForgeRelease struct {
	tag        string
	prerelease bool
	files      map[string][]byte
}

// with builds a release with a program for each platform and their checksums.
func releaseWith(tag string, plats ...string) updForgeRelease {
	r := updForgeRelease{tag: tag, files: map[string][]byte{}}
	sums := ""
	for _, p := range plats {
		b := tinyProgram(p, strings.TrimPrefix(tag, "v"))
		r.files[releaseFileName(p)] = b
		sums += sumHex(b) + "  " + releaseFileName(p) + "\n"
	}
	r.files["SHA256SUMS"] = []byte(sums)
	return r
}

func newUpdForge(t *testing.T, releases ...updForgeRelease) *updForge {
	t.Helper()
	f := &updForge{releases: releases, asked: map[string]int{}, block: map[string]chan struct{}{}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.asked[r.URL.Path]++
		onAsk, wait := f.onAsk, f.block[r.URL.Path]
		f.mu.Unlock()
		if onAsk != nil {
			onAsk(r.URL.Path)
		}
		if wait != nil {
			<-wait
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		switch p := r.URL.Path; {
		case p == "/api/v1/repos/me/outpost":
			w.Write([]byte(`{"private":false}`))
		case p == "/api/v1/repos/me/outpost/releases":
			list := f.releases
			if f.pageSize > 0 {
				page := 1
				fmt.Sscan(r.URL.Query().Get("page"), &page)
				from := min((page-1)*f.pageSize, len(list))
				list = list[from:min(from+f.pageSize, len(list))]
			} else if r.URL.Query().Get("page") != "" {
				list = nil
			}
			out := []map[string]any{}
			for _, rel := range list {
				assets := []map[string]any{}
				for name := range rel.files {
					assets = append(assets, map[string]any{"name": name, "browser_download_url": f.URL + "/dl/" + rel.tag + "/" + name})
				}
				out = append(out, map[string]any{"tag_name": rel.tag, "prerelease": rel.prerelease, "assets": assets})
			}
			json.NewEncoder(w).Encode(out)
		default:
			for _, rel := range f.releases {
				if b, ok := rel.files[strings.TrimPrefix(p, "/dl/"+rel.tag+"/")]; ok && strings.HasPrefix(p, "/dl/"+rel.tag+"/") {
					w.Write(b)
					return
				}
			}
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *updForge) set(releases ...updForgeRelease) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.releases = releases
}

// forgeController follows that server and has a node of every system in plats besides its own.
func forgeController(t *testing.T, f *updForge, plats ...string) *Controller {
	t.Helper()
	c := stubController(t, f.URL+"/me/outpost", kindGitea, "")
	for i, p := range plats {
		goos, arch, _ := strings.Cut(p, "-")
		c.nodes[fmt.Sprint("n", i)] = &NodeRec{Hello: &Hello{OS: goos, Arch: arch}}
	}
	c.nodes["never-connected"] = &NodeRec{}
	return c
}

func storedVersions(c *Controller) map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string]string{}
	for p, r := range c.releases {
		out[p] = r.Version
	}
	return out
}

func leftDownloads(c *Controller) []string {
	l, _ := filepath.Glob(filepath.Join(c.releasesDir(), ".*"))
	return l
}

// otherPlatform is a system this test does not run on.
func otherPlatform() string { return otherPlatforms(allPlatforms, thisPlatform())[0] }

// A check fetches the program of every system in the cluster, and only once.
func TestCheckFetchesWhatTheClusterNeeds(t *testing.T) {
	other, unused := otherPlatform(), otherPlatforms(allPlatforms, thisPlatform())[1]
	f := newUpdForge(t, releaseWith("v99.0.0", allPlatforms...), releaseWith("v98.0.0", allPlatforms...))
	c := forgeController(t, f, other, thisPlatform())
	c.ghState.Error = "an earlier fault"
	latest, err := c.checkGitHub(context.Background())
	want := map[string]string{thisPlatform(): "99.0.0", other: "99.0.0"}
	if got := storedVersions(c); err != nil || latest != "99.0.0" || !reflect.DeepEqual(got, want) {
		t.Fatalf("check: %q %v, stored %v", latest, err, got)
	}
	s := c.ghState
	if s.Busy != "" || s.Error != "" || s.Latest != "99.0.0" || len(s.Fetched) != 2 || time.Since(s.Checked) > time.Minute {
		t.Fatalf("state after the check: %+v", s)
	}
	if left := leftDownloads(c); len(left) > 0 {
		t.Fatalf("left behind: %v", left)
	}
	if _, err := c.checkGitHub(context.Background()); err != nil || len(c.ghState.Fetched) != 0 {
		t.Fatalf("second check: %v %+v", err, c.ghState)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if n := f.asked["/dl/v99.0.0/"+releaseFileName(other)]; n != 1 {
		t.Fatalf("%s was downloaded %d times", other, n)
	}
	if n := f.asked["/dl/v99.0.0/"+releaseFileName(unused)]; n != 0 {
		t.Fatalf("%s was downloaded and no machine uses it", unused)
	}
}

// What is wrong with a release is said, nothing of it is kept, and the version in use stays.
func TestCheckRefusesABadRelease(t *testing.T) {
	own := releaseFileName(thisPlatform())
	good := func() updForgeRelease { return releaseWith("v99.0.0", thisPlatform()) }
	for name, tc := range map[string]struct {
		rel  func() updForgeRelease
		want string
	}{
		"no checksums": {func() updForgeRelease { r := good(); delete(r.files, "SHA256SUMS"); return r }, "has no SHA256SUMS file"},
		"no program":   {func() updForgeRelease { r := good(); delete(r.files, own); return r }, own + " is not in release v99.0.0"},
		"program without a checksum": {func() updForgeRelease {
			r := good()
			r.files["SHA256SUMS"] = []byte(sumHex([]byte("x")) + "  something-else\n")
			return r
		}, own + " is not in release v99.0.0"},
		"changed program": {func() updForgeRelease {
			r := good()
			r.files[own] = append(r.files[own], "more"...)
			return r
		}, "does not match SHA256SUMS"},
		"another version inside": {func() updForgeRelease {
			r := releaseWith("v99.1.0", thisPlatform())
			r.tag = "v99.0.0"
			return r
		}, "says it is version 99.1.0 but the release is 99.0.0"},
		"not a program": {func() updForgeRelease {
			r := good()
			r.files[own] = []byte("hello")
			r.files["SHA256SUMS"] = []byte(sumHex(r.files[own]) + "  " + own + "\n")
			return r
		}, "not a Linux, macOS or Windows program"},
		"no release": {func() updForgeRelease { return updForgeRelease{tag: "nightly"} }, "has no release yet"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newUpdForge(t, releaseWith("v98.0.0", thisPlatform()))
			c := forgeController(t, f)
			if _, err := c.checkGitHub(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.set(tc.rel())
			_, err := c.checkGitHub(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			if s := c.ghState; s.Busy != "" || !strings.Contains(s.Error, tc.want) || len(s.Fetched) != 0 {
				t.Errorf("state: %+v", s)
			}
			if got := storedVersions(c)[thisPlatform()]; got != "98.0.0" {
				t.Errorf("the stored program is now %q", got)
			}
			if left := leftDownloads(c); len(left) > 0 {
				t.Errorf("left behind: %v", left)
			}
		})
	}
}

// One program that cannot be fetched does not keep the others back.
func TestCheckKeepsTheGoodPrograms(t *testing.T) {
	other := otherPlatform()
	r := releaseWith("v99.0.0", thisPlatform(), other)
	r.files[releaseFileName(thisPlatform())] = []byte("damaged")
	c := forgeController(t, newUpdForge(t, r), other)
	latest, err := c.checkGitHub(context.Background())
	if err == nil || latest != "99.0.0" || !strings.Contains(err.Error(), releaseFileName(thisPlatform())) {
		t.Fatalf("check: %q %v", latest, err)
	}
	if got := storedVersions(c); len(got) != 1 || got[other] != "99.0.0" || !reflect.DeepEqual(c.ghState.Fetched, []string{other}) {
		t.Fatalf("stored %v, state %+v", got, c.ghState)
	}
}

// Another branch, repository or imported settings while a check downloads: what that check brings is of the old
// source, so it is not stored, and the state of the new source is not touched.
func TestSourceChangedDuringACheck(t *testing.T) {
	own := "/dl/v99.0.0-dev.5/" + releaseFileName(thisPlatform())
	dev := releaseWith("v99.0.0-dev.5", thisPlatform(), otherPlatform())
	dev.prerelease = true
	f := newUpdForge(t, dev, releaseWith("v98.0.0", thisPlatform(), otherPlatform()))
	gate, reached := make(chan struct{}), make(chan struct{})
	var once, open sync.Once
	defer open.Do(func() { close(gate) })
	f.block[own] = gate
	f.onAsk = func(p string) {
		if p == own {
			once.Do(func() { close(reached) })
		}
	}
	c := forgeController(t, f, otherPlatform())
	c.settings.GitHubBranch = "dev"
	old := make(chan error, 1)
	go func() { _, err := c.checkGitHub(context.Background()); old <- err }()
	select {
	case <-reached:
	case <-time.After(20 * time.Second):
		t.Fatal("the first check never asked for the program")
	}
	if _, err := c.checkGitHub(context.Background()); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("a second check of the same source: %v", err)
	}
	c.mu.Lock()
	c.settings.GitHubBranch, c.ghState = "", ghUpdateState{}
	c.mu.Unlock()
	if v, err := c.checkGitHub(context.Background()); err != nil || v != "98.0.0" {
		t.Fatalf("the check of the new source: %q %v", v, err)
	}
	after := c.ghView()
	open.Do(func() { close(gate) })
	if err := <-old; err == nil || !strings.Contains(err.Error(), "update source was changed") {
		t.Fatalf("the old check: %v", err)
	}
	if got := storedVersions(c); len(got) != 2 || got[thisPlatform()] != "98.0.0" || got[otherPlatform()] != "98.0.0" {
		t.Fatalf("the old check stored %v", got)
	}
	if now := c.ghView(); !reflect.DeepEqual(now, after) {
		t.Fatalf("the old check changed the state:\n%v\n%v", after, now)
	}
	if left := leftDownloads(c); len(left) > 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// Following a branch: its newest build is taken, and going back to Stable replaces it.
func TestBranchChannel(t *testing.T) {
	build := func(tag string, pre bool) updForgeRelease {
		r := releaseWith(tag, thisPlatform())
		r.prerelease = pre
		return r
	}
	f := newUpdForge(t, build("v99.0.0-dev.9", true), build("v99.0.0-dev.10", true), build("v99.0.0-my-test.3", true),
		build("v99.0.0-odd.4", false), build("v98.0.0", false))
	c := forgeController(t, f)
	call := func(h http.HandlerFunc, body string) (int, map[string]any) {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest("POST", "/", strings.NewReader(body)))
		var m map[string]any
		json.Unmarshal(w.Body.Bytes(), &m)
		return w.Code, m
	}
	code, m := call(c.handleGitHubBranches, "")
	if got := fmt.Sprint(m["branches"]); code != 200 || got != "[map[branch:dev version:99.0.0-dev.10] map[branch:my-test version:99.0.0-my-test.3]]" || m["selected"] != "" {
		t.Fatalf("branches: %d %v", code, m)
	}
	for body, want := range map[string]string{`{`: msgBadRequest, `{"branch":"no/such"}`: "not a branch name"} {
		if code, m := call(c.handleGitHubChannel, body); code != 400 || !strings.Contains(fmt.Sprint(m["error"]), want) {
			t.Errorf("%s: %d %v", body, code, m)
		}
	}
	c.settings.GitHubHoldVersion = "97.0.0"
	c.ghState.Latest = "97.0.0"
	if code, m = call(c.handleGitHubChannel, `{"branch":" dev "}`); code != 200 || m["branch"] != "dev" || m["hold"] != "" || m["latest"] == "97.0.0" {
		t.Fatalf("choosing a branch: %d %v", code, m)
	}
	stored := func(want string) {
		t.Helper()
		waitUntil(t, "the stored program to be "+want, func() bool {
			return storedVersions(c)[thisPlatform()] == want && c.ghView()["busy"] == ""
		})
	}
	stored("99.0.0-dev.10")
	// Choosing the same branch again keeps the hold and starts nothing.
	c.mu.Lock()
	c.settings.GitHubHoldVersion = "99.0.0-dev.10"
	c.mu.Unlock()
	if code, m = call(c.handleGitHubChannel, `{"branch":"dev"}`); code != 200 || m["hold"] != "99.0.0-dev.10" || m["latest"] != "99.0.0-dev.10" {
		t.Fatalf("the same branch again: %d %v", code, m)
	}
	if code, _ = call(c.handleGitHubChannel, `{"branch":""}`); code != 200 {
		t.Fatal(code)
	}
	stored("98.0.0")
	// A branch with a hyphen in its name, whose builds can be put on hold like any other.
	if code, _ = call(c.handleGitHubChannel, `{"branch":"my-test"}`); code != 200 {
		t.Fatal(code)
	}
	stored("99.0.0-my-test.3")
	if code, m = call(c.handleGitHubHold, `{"version":"99.0.0-my-test.3"}`); code != 200 || m["hold"] != "99.0.0-my-test.3" {
		t.Fatalf("hold of a branch build: %d %v", code, m)
	}
	c.settings.GitHubBranch = "gone"
	if _, err := c.checkGitHub(context.Background()); err == nil || !strings.Contains(err.Error(), `branch "gone" has no build`) {
		t.Fatalf("a branch without builds: %v", err)
	}
	c.settings.GitHubBranch = "../dev"
	if b := c.ghBranch(); b != "" {
		t.Fatalf("a damaged branch setting is used: %q", b)
	}
}

func TestUpdateCheckButtons(t *testing.T) {
	r := releaseWith("v99.0.0", thisPlatform())
	f := newUpdForge(t, r)
	c := forgeController(t, f)
	call := func(h http.HandlerFunc, body string) (int, string) {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest("POST", "/", strings.NewReader(body)))
		return w.Code, w.Body.String()
	}
	has := func(what string, code int, body string, wantCode int, want ...string) {
		t.Helper()
		for _, s := range want {
			if code != wantCode || !strings.Contains(body, s) {
				t.Errorf("%s: %d %s, want %d %q", what, code, body, wantCode, s)
			}
		}
	}
	code, body := call(c.handleCheckGitHub, "")
	has("check", code, body, 200, `"latest":"99.0.0"`)
	code, body = call(c.handleTestGitHub, "{}")
	has("test", code, body, 200, "Gitea, public", "Latest release v99.0.0 has a SHA256SUMS file.", "plain http://", `"sums":true`)
	other := forgeController(t, newUpdForge(t))
	code, body = call(other.handleTestGitHub, `{"repo":"`+f.URL+`/me/outpost"}`)
	has("test of another address", code, body, 200, f.URL+"/me/outpost", "v99.0.0")
	code, body = call(c.handleTestGitHub, `{"repo":"`+f.URL+`/me/outpost","kind":"bitbucket"}`)
	has("unknown server type", code, body, 400, "unknown server type")
	code, body = call(c.handleTestGitHub, `{"repo":"`+f.URL+`/me/missing","kind":"gitea"}`)
	has("unknown repository", code, body, 502, "not found")
	delete(r.files, "SHA256SUMS")
	f.set(r)
	code, body = call(c.handleTestGitHub, "{}")
	has("no checksums", code, body, 200, "has no SHA256SUMS file, so its binaries would not be installed", `"sums":false`)
	f.set()
	code, body = call(c.handleTestGitHub, "{}")
	has("no release", code, body, 502, "repository found, but no usable release")
	code, body = call(c.handleCheckGitHub, "")
	has("check without a release", code, body, 502, "no release yet")
	f.Close()
	code, body = call(c.handleGitHubBranches, "")
	has("server down", code, body, 502, "error")
	code, body = call(c.handleGitHubHold, "{")
	has("hold", code, body, 400, msgBadRequest)
	code, body = call(c.handleGitHubHold, `{"version":" v1.4.2 "}`)
	has("hold", code, body, 200, `"hold":"1.4.2"`)
}

func TestCheckIntervalLimits(t *testing.T) {
	c := stubController(t, "", "", "")
	for hours, want := range map[int]time.Duration{
		-1: ghCheckInterval, 0: ghCheckInterval, ghMinHours: ghMinHours * time.Hour,
		ghMaxHours: ghMaxHours * time.Hour, ghMaxHours + 1: ghMaxHours * time.Hour,
	} {
		c.settings.GitHubCheckHours = hours
		if a, b := c.ghInterval(), c.ghIntervalLocked(); a != want || b != want {
			t.Errorf("%d hours: %v and %v, want %v", hours, a, b, want)
		}
	}
	for _, tc := range []struct {
		off, auto bool
	}{{false, false}, {false, true}, {true, true}} {
		c.settings.GitHubUpdatesOff, c.settings.GitHubAutoInstall = tc.off, tc.auto
		if check, auto := c.ghEnabled(); check == tc.off || auto != tc.auto {
			t.Errorf("%+v: check %v, install %v", tc, check, auto)
		}
	}
}

// The newest version counts, not the first in the list, and it may be pages down behind many branch builds.
func TestNewestReleaseIsFound(t *testing.T) {
	var list []updForgeRelease
	for i := 9; i > 0; i-- {
		list = append(list, updForgeRelease{tag: fmt.Sprintf("v2.0.0-dev.%d", i), prerelease: true})
	}
	list = append(list, updForgeRelease{tag: "v1.9.0"}, updForgeRelease{tag: "v1.10.0"}, updForgeRelease{tag: "v1.2.0"}, updForgeRelease{tag: "nightly"})
	f := newUpdForge(t, list...)
	f.pageSize = 4
	src, _ := parseUpdateSource(f.URL+"/me/outpost", kindGitea)
	if rel, err := src.latestRelease(context.Background(), ""); err != nil || rel.Tag != "v1.10.0" {
		t.Fatalf("newest: %q %v", rel.Tag, err)
	}
	if rel, err := src.releaseByTag(context.Background(), "", "v1.2.0"); err != nil || rel.Tag != "v1.2.0" {
		t.Fatalf("by tag: %q %v", rel.Tag, err)
	}
	if _, err := src.releaseByTag(context.Background(), "", "v1.3.0"); err == nil || !strings.Contains(err.Error(), "v1.3.0 not found") {
		t.Fatalf("missing tag: %v", err)
	}
}

func TestWhatKindOfGitServer(t *testing.T) {
	for name, tc := range map[string]struct {
		path, header, body string
		code               int
		want               string
	}{
		"gitea":                 {"/api/v1/version", "", `{"version":"1.22"}`, 200, kindGitea},
		"gitea without version": {"/api/v1/version", "", `{}`, 200, ""},
		"gitlab":                {"/api/v4/version", "", `{"version":"17"}`, 200, kindGitLab},
		"gitlab needs a token":  {"/api/v4/version", "", `{"message":"401 Unauthorized"}`, 401, kindGitLab},
		"another 401":           {"/api/v4/version", "", `sign in`, 401, ""},
		"github":                {"/api/v3/meta", "X-GitHub-Enterprise-Version", `{}`, 200, kindGitHub},
		"github request id":     {"/api/v3/meta", "X-GitHub-Request-Id", `{}`, 200, kindGitHub},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != tc.path {
				http.NotFound(w, r)
				return
			}
			if tc.header != "" {
				w.Header().Set(tc.header, "1")
			}
			w.WriteHeader(tc.code)
			w.Write([]byte(tc.body))
		}))
		got, err := detectHostKind(context.Background(), srv.URL)
		srv.Close()
		if got != tc.want || (tc.want == "") != (err != nil) || (err != nil && !strings.Contains(err.Error(), "pick the server type")) {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	if _, err := detectHostKind(context.Background(), gone.URL); err == nil || !strings.Contains(err.Error(), "could not reach") {
		t.Errorf("a server that is down: %v", err)
	}
}

// An upload whose record cannot be written is not offered to nodes: after a restart it would be gone.
func TestInstallReleaseWithoutARecord(t *testing.T) {
	c := stubController(t, "", "", "")
	p := otherPlatform()
	upload := func(version string) error {
		tmp := filepath.Join(c.releasesDir(), ".upload-1")
		os.MkdirAll(c.releasesDir(), 0o700)
		if err := os.WriteFile(tmp, tinyProgram(p, version), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := c.installRelease(tmp, "x")
		return err
	}
	if err := upload("99.0.0"); err != nil || storedVersions(c)[p] != "99.0.0" {
		t.Fatalf("upload: %v %v", err, storedVersions(c))
	}
	c.loadReleases()
	if storedVersions(c)[p] != "99.0.0" {
		t.Fatal("the release is gone after a restart")
	}
	record := filepath.Join(filepath.Dir(c.releasePath(p)), "release.json")
	os.Remove(record)
	os.MkdirAll(filepath.Join(record, "in the way"), 0o755)
	if err := upload("99.1.0"); err == nil {
		t.Fatal("no error for a record that cannot be written")
	}
	if v, ok := storedVersions(c)[p]; ok {
		t.Fatalf("still offered: %q", v)
	}
	// A record of another system's folder is not believed.
	os.RemoveAll(record)
	b, _ := json.Marshal(Release{Platform: thisPlatform(), Version: "99.1.0"})
	os.WriteFile(record, b, 0o600)
	os.WriteFile(filepath.Join(c.releasesDir(), ".github-1"), []byte("half"), 0o600)
	c.loadReleases()
	if got := storedVersions(c); len(got) != 0 || len(leftDownloads(c)) != 0 {
		t.Fatalf("loaded %v, left %v", got, leftDownloads(c))
	}
}

func TestDeleteRelease(t *testing.T) {
	p := thisPlatform()
	c := forgeController(t, newUpdForge(t, releaseWith("v99.0.0", p)))
	if _, err := c.checkGitHub(context.Background()); err != nil {
		t.Fatal(err)
	}
	del := func() int {
		r := httptest.NewRequest("DELETE", "/", nil)
		r.SetPathValue("platform", p)
		w := httptest.NewRecorder()
		c.handleDeleteRelease(w, r)
		return w.Code
	}
	if code := del(); code != 200 {
		t.Fatal(code)
	}
	if _, err := os.Stat(filepath.Dir(c.releasePath(p))); err == nil {
		t.Fatal("the program is still there")
	}
	if code := del(); code != 404 {
		t.Fatalf("a second delete: %d", code)
	}
}

// Programs for Add node are of the controller's own version, checked like an update, and a failed try is remembered.
func TestAddNodeProgramsAreChecked(t *testing.T) {
	old := ownProgram
	ownProgram = func() (string, error) { return "", os.ErrNotExist }
	defer func() { ownProgram = old }()
	tag := "v" + Version
	others := otherPlatforms(allPlatforms, thisPlatform())
	p := others[0]
	newest := releaseWith("v99.0.0", allPlatforms...)
	for name, tc := range map[string]struct {
		change func(r *updForgeRelease)
		want   string
	}{
		"good":         {func(*updForgeRelease) {}, ""},
		"no checksums": {func(r *updForgeRelease) { delete(r.files, "SHA256SUMS") }, "no SHA256SUMS"},
		"missing one":  {func(r *updForgeRelease) { delete(r.files, releaseFileName(p)) }, releaseFileName(p) + " is not in release"},
		"damaged one":  {func(r *updForgeRelease) { r.files[releaseFileName(p)] = []byte("x") }, releaseFileName(p) + ": the download does not match"},
		"wrong system": {func(r *updForgeRelease) {
			r.files[releaseFileName(p)] = r.files[releaseFileName(others[1])]
			sums := ""
			for n, b := range r.files {
				if n != "SHA256SUMS" {
					sums += sumHex(b) + "  " + n + "\n"
				}
			}
			r.files["SHA256SUMS"] = []byte(sums)
		}, "the file is a " + others[1] + " program, not " + p},
		"not there": {func(r *updForgeRelease) { r.tag = "v0.0.2" }, tag + " not found"},
	} {
		t.Run(name, func(t *testing.T) {
			own := releaseWith(tag, allPlatforms...)
			tc.change(&own)
			c := forgeController(t, newUpdForge(t, newest, own))
			err := c.fetchAddNodeTag(context.Background(), 0, allPlatforms)
			if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			if cp := c.addNodeCopy(p); (cp != nil) != (tc.want == "") {
				t.Fatalf("copy for %s: %+v", p, cp)
			}
			if name == "damaged one" && c.addNodeCopy(others[1]) == nil {
				t.Fatal("the good programs were not kept")
			}
			c.ghWantAll, c.ghState = true, ghUpdateState{}
			if _, err := c.checkGitHub(context.Background()); err != nil {
				t.Fatal(err)
			}
			if tried := !c.ghState.AddNodeTried.IsZero(); tried != (tc.want != "") {
				t.Fatalf("remembered as failed: %v", tried)
			}
			if left := leftDownloads(c); len(left) > 0 {
				t.Fatalf("left behind: %v", left)
			}
		})
	}
}

// The last look at the update source comes after everything that can take long: the download, the checksum, the disk.
func TestSourceChangedAtTheLastMoment(t *testing.T) {
	rel := releaseWith("v"+Version, thisPlatform())
	c := forgeController(t, newUpdForge(t, rel))
	tmp := filepath.Join(c.releasesDir(), ".github-1")
	os.MkdirAll(c.releasesDir(), 0o700)
	os.WriteFile(tmp, tinyProgram(thisPlatform(), "99.0.0"), 0o600)
	if _, err := c.installReleaseIf(tmp, "x", func() error { return errSourceChanged }); !errors.Is(err, errSourceChanged) || len(storedVersions(c)) != 0 || fileExists(c.releasePath(thisPlatform())) {
		t.Errorf("a program of the old source was stored: %v %v", err, storedVersions(c))
	}

	const old = 7 // a check that no longer counts
	src, token, err := c.updResolved(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got, err := src.releaseByTag(context.Background(), token, "v"+Version)
	if err != nil {
		t.Fatal(err)
	}
	name := releaseFileName(thisPlatform())
	i := slices.IndexFunc(got.Assets, func(a ghAsset) bool { return a.Name == name })
	sum := sha256Hex(tinyProgram(thisPlatform(), Version))
	if err := c.storeAddNodeCopy(context.Background(), old, src, got.Assets[i], thisPlatform(), sum, token); !errors.Is(err, errSourceChanged) || fileExists(c.addNodePath(thisPlatform())) {
		t.Errorf("a copy for Add node of the old source was kept: %v", err)
	}
	if err := c.storeAddNodeCopy(context.Background(), 0, src, got.Assets[i], thisPlatform(), sum, token); err != nil || !fileExists(c.addNodePath(thisPlatform())) {
		t.Errorf("the check that counts: %v", err)
	}
}
