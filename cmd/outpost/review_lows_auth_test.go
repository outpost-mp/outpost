package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Tests for the small findings of the December 2026 line-by-line review: updates, install and sign-in.

// A damaged accounts file never turns into "only the first admin".
func TestDamagedAccountsAreNotReplaced(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	c.users = []*User{{ID: adminID, Name: "root", Role: roleAdmin, Pw: quickPw("a")}, {ID: "b", Name: "bea", Pw: quickPw("b")}}
	c.saveUsersLocked() // this writes the .bak too, with the same accounts
	if err := os.WriteFile(c.usersPath(), []byte(`{`), 0o600); err != nil {
		t.Fatal(err)
	}
	c2 := &Controller{dataDir: c.dataDir}
	if err := c2.loadAdmin(false); err != nil || len(c2.users) != 2 || len(c2.recoveredList()) != 1 {
		t.Fatalf("the previous copy was not used: %v, %d accounts, notes %v", err, len(c2.users), c2.recoveredList())
	}
	os.WriteFile(c.usersPath(), []byte(`{`), 0o600)
	os.WriteFile(c.usersPath()+".bak", []byte(`{`), 0o600)
	c3 := &Controller{dataDir: c.dataDir}
	if err := c3.loadAdmin(false); err == nil {
		t.Fatal("started without the accounts")
	}
	if b, _ := os.ReadFile(c.usersPath()); string(b) != `{` {
		t.Fatalf("the damaged file was overwritten: %s", b)
	}
}

func TestInviteTokenIsNotLogged(t *testing.T) {
	var b bytes.Buffer
	old := log.Writer()
	log.SetOutput(&b)
	defer log.SetOutput(old)
	h := logRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(400) }))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/invite/s3cret-token", nil))
	if !strings.Contains(b.String(), "/api/invite/") || strings.Contains(b.String(), "s3cret") {
		t.Fatalf("logged: %s", b.String())
	}
}

func TestLockoutCountsAnIPv6NetworkAsOne(t *testing.T) {
	for in, want := range map[string]string{
		"2001:db8::1": "2001:db8::/64", "2001:db8:0:0:ffff::2": "2001:db8::/64", "2001:db8:0:1::1": "2001:db8:0:1::/64",
		"192.0.2.5": "192.0.2.5", "::ffff:192.0.2.5": "192.0.2.5", "fe80::1": "fe80::1", "::1": "::1", "odd": "odd",
	} {
		if got := lockAddr(in); got != want {
			t.Errorf("%s counts as %s, want %s", in, got, want)
		}
	}
	g := newAccountsRig(t)
	key := g.c.loginKeyLocked("2001:db8::/64", "admin")
	g.c.loginFails = map[string][]time.Time{}
	for range lockoutFails - 1 { // put there directly: each real failure takes half a second
		g.c.loginFails[key] = append(g.c.loginFails[key], time.Now())
	}
	for i, want := range []int{401, 429} { // the last allowed guess, then one more, each from its own address
		r := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"name":"admin","password":"wrong"}`))
		r.RemoteAddr = fmt.Sprintf("[2001:db8::%x]:5000", i+1)
		w := httptest.NewRecorder()
		g.c.handleLogin(w, r)
		if w.Code != want {
			t.Fatalf("guess %d answered %d, want %d", i+1, w.Code, want)
		}
	}
}

// A session whose account is gone gives no rights that its token does not have.
func TestDeadSessionDoesNotUnlockHeldPlans(t *testing.T) {
	c := fuzzNodeController(t)
	c.users = []*User{{ID: adminID, Name: "root", Role: roleAdmin, Pw: quickPw("a")}}
	k := sessionKey("cookie")
	c.sessions[k] = savedSession{time.Now().Add(time.Hour), sessionMeta{User: "gone"}}
	c.apiTokens = []apiToken{{ID: "t", Hash: hashAPIToken("tok"), Owner: adminID}}
	r := httptest.NewRequest("POST", "/", nil)
	r.AddCookie(&http.Cookie{Name: "outpost_session", Value: "cookie"})
	r.Header.Set("Authorization", "Bearer tok")
	if !c.heldPlanBlocked(r) {
		t.Fatal("a token without the right may approve a held plan with a dead session's cookie")
	}
	c.sessions[k] = savedSession{time.Now().Add(time.Hour), sessionMeta{User: adminID}}
	if c.heldPlanBlocked(r) {
		t.Fatal("a signed-in person was refused")
	}
}

func TestImportedConfigDoesNotTakeTheNotifyTokenElsewhere(t *testing.T) {
	for url, kept := range map[string]bool{"https://ntfy.example.local/other-topic": true, "https://elsewhere.example/t": false} {
		prev := Settings{}
		prev.Notify.NtfyURL, prev.Notify.NtfyTokenEnc = "https://ntfy.example.local/topic", "sealed"
		c := &Controller{settings: prev}
		next := prev
		next.Notify.NtfyURL = url
		c.cleanImportedSettingsLocked(&next, prev)
		if (next.Notify.NtfyTokenEnc != "") != kept {
			t.Errorf("%s: token kept %v, want %v", url, !kept, kept)
		}
	}
}

// A newer program installed by hand ends an earlier rollback; the same or an older one does not.
func TestInstallEndsAnOldRollback(t *testing.T) {
	for pin, ends := range map[string]bool{"0.0.1": true, Version: false, "999.0.0": false} {
		dir := t.TempDir()
		agent := filepath.Join(dir, "agent")
		os.MkdirAll(heldDir(agent), 0o755)
		os.WriteFile(filepath.Join(heldDir(agent), "x"), []byte("x"), 0o644)
		os.WriteFile(pinPath(agent), []byte(pin), 0o644)
		endOldRollbackIn(dir)
		_, err := os.Stat(heldDir(agent))
		if gone := readPin(agent) == ""; gone != ends || (err != nil) != ends {
			t.Errorf("pinned %s, installing %s: pin gone %v, want %v (%v)", pin, Version, gone, ends, err)
		}
	}
	endOldRollbackIn(t.TempDir()) // no agent folder yet
}

func TestReleaseThatDoesNotMatchItsRecordIsNotOffered(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	for p, n := range map[string]int64{"linux-amd64": 4, "linux-arm64": 5} {
		os.MkdirAll(filepath.Dir(c.releasePath(p)), 0o700)
		os.WriteFile(c.releasePath(p), []byte("prog"), 0o755)
		b, _ := json.Marshal(Release{Platform: p, Version: "9.9.9", Bytes: n})
		os.WriteFile(filepath.Join(filepath.Dir(c.releasePath(p)), "release.json"), b, 0o600)
	}
	c.loadReleases()
	if c.releases["linux-amd64"] == nil || c.releases["linux-arm64"] != nil {
		t.Fatalf("offered: %v", c.releases)
	}
}

// What is left of one release's download is not continued with the next one's bytes.
func TestUpdateDownloadIsTiedToItsRelease(t *testing.T) {
	n := &Node{dataDir: t.TempDir()}
	os.MkdirAll(n.agentDir(), 0o755)
	for _, f := range []string{".download", ".download.part", ".download-aaaaaaaaaaaa.part", ".download-bbbbbbbbbbbb.part", "outpost-1.0.0"} {
		os.WriteFile(filepath.Join(n.agentDir(), f), []byte("x"), 0o644)
	}
	if tmp := n.updateDownload(strings.Repeat("b", 64)); tmp != filepath.Join(n.agentDir(), ".download-bbbbbbbbbbbb") {
		t.Fatal(tmp)
	}
	var left []string
	es, _ := os.ReadDir(n.agentDir())
	for _, e := range es {
		left = append(left, e.Name())
	}
	if strings.Join(left, " ") != ".download-bbbbbbbbbbbb.part outpost-1.0.0" {
		t.Fatalf("left: %v", left)
	}
}

// The newest normal release is found behind a page full of branch builds, and a server that ignores the page number ends the search.
func TestOlderReleasePagesAreSearched(t *testing.T) {
	pages, asked := []string{`[{"tag_name":"v2.0.0-dev.2","prerelease":true}]`, `[{"tag_name":"v2.0.0-dev.1","prerelease":true}]`, `[{"tag_name":"v1.9.0"},{"tag_name":"v1.8.0"}]`}, 0
	paged := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		i := 0
		if paged {
			fmt.Sscan(r.URL.Query().Get("page"), &i)
			i = max(i-1, 0)
		}
		if i >= len(pages) {
			w.Write([]byte(`[]`))
			return
		}
		w.Write([]byte(pages[i]))
	}))
	defer srv.Close()
	src, err := parseUpdateSource(srv.URL+"/me/outpost", kindGitea)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := src.latestRelease(context.Background(), ""); err != nil || r.Tag != "v1.9.0" {
		t.Fatalf("%+v %v", r, err)
	}
	if r, err := src.releaseByTag(context.Background(), "", "v1.8.0"); err != nil || r.Tag != "v1.8.0" {
		t.Fatalf("%+v %v", r, err)
	}
	paged, asked = false, 0
	if _, err := src.latestRelease(context.Background(), ""); err == nil || asked != 2 {
		t.Fatalf("%d requests, %v", asked, err)
	}
}
