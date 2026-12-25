package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func usersMux(c *Controller) *http.ServeMux {
	m := http.NewServeMux()
	m.HandleFunc("POST /api/login", c.handleLogin)
	m.HandleFunc("GET /api/me", c.auth(c.handleMe))
	m.HandleFunc("GET /api/users", c.authAdmin(c.handleListUsers))
	m.HandleFunc("POST /api/users", c.authAdmin(c.handleCreateUser))
	m.HandleFunc("POST /api/users/{id}", c.authAdmin(c.handleUpdateUser))
	m.HandleFunc("POST /api/users/{id}/invite", c.authAdmin(c.handleUserInvite))
	m.HandleFunc("GET /api/invite/{token}", c.handleInviteInfo)
	m.HandleFunc("POST /api/invite/{token}", c.handleInviteAccept)
	m.HandleFunc("GET /api/tokens", c.authSession(c.handleListAPITokens))
	m.HandleFunc("POST /api/tokens", c.authSession(c.handleNewAPIToken))
	return m
}

func doReq(m *http.ServeMux, method, path, body, cookie string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = "192.0.2.5:1"
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: "outpost_session", Value: cookie})
	}
	w := httptest.NewRecorder()
	m.ServeHTTP(w, r)
	return w
}

func cookieOf(w *httptest.ResponseRecorder) string {
	for _, ck := range w.Result().Cookies() {
		if ck.Name == "outpost_session" {
			return ck.Value
		}
	}
	return ""
}

func TestUsersMigrateAdminJSON(t *testing.T) {
	dir := t.TempDir()
	c := &Controller{dataDir: dir}
	if err := c.setAdminPassword("correct horse"); err != nil {
		t.Fatal(err)
	}
	// A fresh controller on the same folder with only admin.json (an upgrade from 0.x).
	_ = os.Remove(filepath.Join(dir, "users.json"))
	c2 := &Controller{dataDir: dir}
	if err := c2.loadAdmin(false); err != nil {
		t.Fatal(err)
	}
	if len(c2.users) != 1 || c2.users[0].ID != adminID || !c2.users[0].isAdmin() || c2.needsSetup() {
		t.Fatalf("not migrated: %+v", c2.users)
	}
	if c2.authenticate("", "correct horse") == nil || c2.authenticate("", "nope") != nil {
		t.Error("password check")
	}
	// Changing the password keeps admin.json in step, so a rollback still signs in.
	if err := c2.setUserPassword("admin", "second password"); err != nil {
		t.Fatal(err)
	}
	c3 := &Controller{dataDir: dir}
	_ = os.Remove(filepath.Join(dir, "users.json"))
	_ = c3.loadAdmin(false)
	if c3.authenticate("", "second password") == nil {
		t.Error("admin.json was not kept in step")
	}
}

func TestUserInviteLoginAndRoles(t *testing.T) {
	c := authTestController(t)
	m := usersMux(c)
	w := doReq(m, "POST", "/api/login", `{"Password":"correct horse"}`, "")
	adm := cookieOf(w)
	if w.Code != 200 || adm == "" {
		t.Fatalf("admin login %d", w.Code)
	}
	w = doReq(m, "POST", "/api/users", `{"name":"Robin"}`, adm)
	var created struct {
		User   userView
		Invite string
	}
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	if w.Code != 200 || created.User.Role != roleUser || !created.User.Pending || !strings.HasPrefix(created.Invite, "/#/invite/") {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	if doReq(m, "POST", "/api/users", `{"name":"robin"}`, adm).Code != 409 {
		t.Error("duplicate name (case-insensitive) accepted")
	}
	tok := strings.TrimPrefix(created.Invite, "/#/invite/")
	// A pending user cannot sign in; the link sets the password once.
	if doReq(m, "POST", "/api/login", `{"Name":"Robin","Password":"whatever1"}`, "").Code != 401 {
		t.Error("pending user signed in")
	}
	if doReq(m, "GET", "/api/invite/"+tok, "", "").Code != 200 {
		t.Error("invite info")
	}
	if doReq(m, "POST", "/api/invite/"+tok, `{"password":"short"}`, "").Code != 400 {
		t.Error("short password accepted")
	}
	w = doReq(m, "POST", "/api/invite/"+tok, `{"password":"robins password"}`, "")
	usr := cookieOf(w)
	if w.Code != 200 || usr == "" {
		t.Fatalf("accept: %d %s", w.Code, w.Body.String())
	}
	if doReq(m, "POST", "/api/invite/"+tok, `{"password":"another one 1"}`, "").Code != 404 {
		t.Error("an invite link worked twice")
	}
	if w = doReq(m, "GET", "/api/me", "", usr); !strings.Contains(w.Body.String(), `"role":"user"`) || !strings.Contains(w.Body.String(), "Robin") {
		t.Errorf("me: %s", w.Body.String())
	}
	// A plain user cannot manage users.
	if doReq(m, "GET", "/api/users", "", usr).Code != 403 || doReq(m, "POST", "/api/users", `{"name":"x"}`, usr).Code != 403 {
		t.Error("a user reached the admin routes")
	}
	// Sign-in by name works; the old name-less form still means the admin.
	if doReq(m, "POST", "/api/login", `{"Name":"robin","Password":"robins password"}`, "").Code != 200 || doReq(m, "POST", "/api/login", `{"Password":"correct horse"}`, "").Code != 200 {
		t.Error("login by name")
	}
	// A user's token belongs to them; disabling them signs them out and removes it.
	w = doReq(m, "POST", "/api/tokens", `{"Name":"laptop"}`, usr)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if l := doReq(m, "GET", "/api/tokens", "", adm).Body.String(); !strings.Contains(l, `"owner":"Robin"`) {
		t.Errorf("admin should see the owner: %s", l)
	}
	if l := doReq(m, "GET", "/api/tokens", "", usr).Body.String(); !strings.Contains(l, "laptop") {
		t.Errorf("user should see their token: %s", l)
	}
	if l := doReq(m, "GET", "/api/tokens", "", adm).Body.String(); !strings.Contains(l, "laptop") {
		t.Error("admin lost sight of the token")
	}
	if doReq(m, "POST", "/api/users/"+created.User.ID, `{"disabled":true}`, adm).Code != 200 {
		t.Fatal("disable")
	}
	if doReq(m, "GET", "/api/me", "", usr).Code != 401 {
		t.Error("a disabled user kept their session")
	}
	if doReq(m, "POST", "/api/login", `{"Name":"Robin","Password":"robins password"}`, "").Code != 401 {
		t.Error("a disabled user signed in")
	}
	c.mu.Lock()
	left := len(c.apiTokens)
	c.mu.Unlock()
	if left != 0 {
		t.Errorf("tokens left: %d", left)
	}
}

func TestLastAdminIsProtected(t *testing.T) {
	c := authTestController(t)
	m := usersMux(c)
	adm := cookieOf(doReq(m, "POST", "/api/login", `{"Password":"correct horse"}`, ""))
	for _, body := range []string{`{"role":"user"}`, `{"disabled":true}`} {
		if w := doReq(m, "POST", "/api/users/"+adminID, body, adm); w.Code != 409 {
			t.Errorf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
	// With a second admin the first can step down.
	doReq(m, "POST", "/api/users", `{"name":"Second","role":"admin"}`, adm)
	var id string
	c.mu.Lock()
	for _, u := range c.users {
		if u.Name == "Second" {
			id = u.ID
		}
	}
	c.mu.Unlock()
	if w := doReq(m, "POST", "/api/users/"+id, `{"disabled":false}`, adm); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	// "Second" has not set a password yet, so the primary admin cannot step down; once they can sign in, it can.
	if w := doReq(m, "POST", "/api/users/"+adminID, `{"role":"user"}`, adm); w.Code != 409 {
		t.Errorf("stepped down with no one else able to sign in: %d", w.Code)
	}
	if err := c.setUserPassword("Second", "second admin pw"); err != nil {
		t.Fatal(err)
	}
	if w := doReq(m, "POST", "/api/users/"+adminID, `{"role":"user"}`, adm); w.Code != 200 {
		t.Errorf("a second admin should allow stepping down: %d %s", w.Code, w.Body.String())
	}
}

func TestResetUserWithClearPrintsLink(t *testing.T) {
	c := authTestController(t)
	m := usersMux(c)
	adm := cookieOf(doReq(m, "POST", "/api/login", `{"Password":"correct horse"}`, ""))
	doReq(m, "POST", "/api/users", `{"name":"Robin"}`, adm)
	w := doReq(m, "POST", "/api/users/"+func() string { c.mu.Lock(); defer c.mu.Unlock(); return c.userByNameLocked("Robin").ID }()+"/invite", "", adm)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "/#/invite/") {
		t.Errorf("invite: %d %s", w.Code, w.Body.String())
	}
}

func newReq(method, path string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader("{}"))
	r.RemoteAddr = "192.0.2.5:1"
	return r
}

func newRec() *httptest.ResponseRecorder { return httptest.NewRecorder() }

func farFuture() time.Time { return time.Now().Add(24 * time.Hour) }

func TestNoLinkForADisabledAccount(t *testing.T) {
	c := authTestController(t)
	u := &User{ID: "u1", Name: "Ann", Role: roleUser, Disabled: true}
	c.users = append(c.users, u)
	ask := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/users/u1/invite", nil)
		r.SetPathValue("id", "u1")
		w := httptest.NewRecorder()
		c.handleUserInvite(w, r)
		return w
	}
	if w := ask(); w.Code != 409 || u.InviteHash != "" {
		t.Errorf("disabled: %d %s", w.Code, w.Body)
	}
	u.Disabled = false
	if w := ask(); w.Code != 200 || u.InviteHash == "" {
		t.Errorf("enabled: %d %s", w.Code, w.Body)
	}
}
