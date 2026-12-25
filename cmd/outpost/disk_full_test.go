package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"outpost/internal/store"
)

// breakDisk makes every save of c fail, as a full disk does, until the returned function is called.
func breakDisk(t *testing.T, c *Controller) (repair func()) {
	t.Helper()
	aside := c.dataDir + "-aside"
	if err := os.Rename(c.dataDir, aside); err != nil {
		t.Fatal(err)
	}
	broken := true
	repair = func() {
		if broken {
			broken = false
			if err := os.Rename(aside, c.dataDir); err != nil {
				t.Error(err)
			}
			c.retryUnsaved()
		}
	}
	t.Cleanup(func() { repair(); forgetUnsaved(c.dataDir) })
	return repair
}

func diskFullController(t *testing.T) *Controller {
	c := testController(t)
	c.dataDir = filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(c.dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	c.users = []*User{{ID: adminID, Name: "admin", Role: roleAdmin}}
	c.loadSettings()
	return c
}

func TestSettingsThatWereNotSavedAreNotInEffect(t *testing.T) {
	c := diskFullController(t)
	c.settings.DefaultCapUSD = 3
	if err := c.saveSettingsLocked(); err != nil {
		t.Fatal(err)
	}
	repair := breakDisk(t, c)
	c.settings.DefaultCapUSD = 9
	if err := c.saveSettingsLocked(); err == nil || c.settings.DefaultCapUSD != 3 {
		t.Fatalf("err %v, cap %v", err, c.settings.DefaultCapUSD)
	}
	// A change nobody waits for stays, is saved later, and a refused one after it falls back to it.
	c.settings.GitHubHoldVersion = "1.2.3"
	c.saveSettingsKeptLocked()
	c.settings.DefaultCapUSD = 9
	if err := c.saveSettingsLocked(); err == nil || c.settings.DefaultCapUSD != 3 || c.settings.GitHubHoldVersion != "1.2.3" {
		t.Fatalf("err %v, cap %v, hold %q", err, c.settings.DefaultCapUSD, c.settings.GitHubHoldVersion)
	}
	repair()
	c.settings = Settings{}
	c.loadSettings()
	if c.settings.DefaultCapUSD != 3 || c.settings.GitHubHoldVersion != "1.2.3" {
		t.Fatalf("after a restart: cap %v, hold %q", c.settings.DefaultCapUSD, c.settings.GitHubHoldVersion)
	}
}

func TestFullDiskRefusesNewAccountsAndTokensAndKeepsTheRest(t *testing.T) {
	c := diskFullController(t)
	c.saveUsersLocked()
	repair := breakDisk(t, c)
	for name, h := range map[string]http.HandlerFunc{"account": c.handleCreateUser, "token": c.handleNewAPIToken} {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest("POST", "/x", strings.NewReader(`{"name":"bob"}`)))
		if w.Code != 507 || !strings.Contains(w.Body.String(), "cannot be saved now") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if len(c.users) != 1 || len(c.apiTokens) != 0 {
		t.Fatalf("made anyway: %d users, %d tokens", len(c.users), len(c.apiTokens))
	}
	if _, code, err := c.createTask(createReq{Prompt: "x", Planner: "node:n"}, nil, createOpts{Owner: adminID}); err == nil || len(c.tasks) != 0 {
		t.Fatalf("a task was made: %d %v", code, err)
	}
	// Turning an account off takes effect now and must still be so after a restart.
	c.users = append(c.users, &User{ID: "u1", Name: "eve", Role: roleUser})
	c.users[1].Disabled = true
	c.saveUsersLocked()
	c.auditAs("admin", "admin", "192.0.2.1", "user.update", "eve")
	repair()
	if a, b := readString(t, c.usersPath()), readString(t, c.usersPath()+".bak"); a != b || !strings.Contains(a, "eve") {
		t.Fatalf("the previous copy still has the old accounts: %s", b)
	}
	c.users = nil
	if err := c.loadUsers(); err != nil || len(c.users) != 2 || !c.users[1].Disabled {
		t.Fatalf("after a restart: %v, %d users", err, len(c.users))
	}
	if b, _ := os.ReadFile(filepath.Join(c.dataDir, "audit.log")); strings.Count(string(b), "\n") != 1 || !strings.Contains(string(b), "eve") {
		t.Fatalf("audit log: %q", b)
	}
}

func TestDeletedChatDoesNotComeBackWhenThereIsRoom(t *testing.T) {
	c := diskFullController(t)
	mk := func(id string) *Chat {
		ch := &Chat{ID: id, Owner: adminID, dir: c.chatsDir()}
		c.chatMu.Lock()
		if c.chats == nil {
			c.chats = map[string]*Chat{}
		}
		c.chats[id] = ch
		c.chatMu.Unlock()
		return ch
	}
	keep, gone := mk("chat_keep"), mk("chat_gone")
	// A file where the data folder was: the chats folder cannot be made either.
	repair := breakDisk(t, c)
	if err := os.WriteFile(c.dataDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	keep.saveLocked()
	gone.saveLocked()
	c.removeChat(gone.ID)
	os.Remove(c.dataDir)
	repair()
	c.loadChats()
	if c.chats["chat_keep"] == nil || c.chats["chat_gone"] != nil {
		t.Fatalf("chats after a restart: %v", c.chats)
	}
}

// A paid model is not asked for an answer that could not be saved.
func TestNoPaidCallWhileTheDiskIsFull(t *testing.T) {
	c := diskFullController(t)
	tk := &Task{ID: "t", Owner: adminID, Planner: "claude", CapUSD: 5}
	breakDisk(t, c)
	if _, err := c.plannerCall(context.Background(), tk, llmRequest{User: "x"}); err == nil || !strings.Contains(err.Error(), "cannot be saved now") {
		t.Fatalf("got %v", err)
	}
}

func fakeRoom(t *testing.T, free, keep uint64) {
	t.Helper()
	swap(t, diskFreeNow, func(string) uint64 { return free })
	k := diskKeep
	diskKeep = func(string) uint64 { return keep }
	t.Cleanup(func() { diskKeep = k })
}

func TestRoomFor(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		free, keep uint64
		need       int64
		ok         bool
	}{{100, 10, 90, true}, {100, 10, 91, false}, {0, 10, 1, false}, {0, 10, 0, true}, {5, 10, 1, false}} {
		fakeRoom(t, tc.free, tc.keep)
		if err := roomFor(dir, tc.need); (err == nil) != tc.ok {
			t.Errorf("%+v: %v", tc, err)
		}
	}
	fakeRoom(t, 0, 10)
	if err := roomFor(filepath.Join(dir, "no", "such"), 1); err != nil {
		t.Errorf("an unknown disk must not refuse: %v", err)
	}
}

// 0 bytes free used to be read as "unknown": the copy was tried, and nothing was removed to make room for it.
func TestMakeRoomOnACompletelyFullDisk(t *testing.T) {
	n := testNode(t)
	smallHeadroom(t, 0)
	writeStoredModel(t, n, "old", 100, true)
	swap(t, diskFreeNow, func(string) uint64 {
		if exist(n, "old") {
			return 0
		}
		return 100
	})
	if err := n.makeRoom(50, "new", nil); err == nil || !strings.Contains(err.Error(), "not enough disk space") {
		t.Fatalf("without clean-up: %v", err)
	}
	if err := n.makeRoom(50, "new", &Reclaim{Enabled: true, Names: []string{"old"}}); err != nil || exist(n, "old") {
		t.Fatalf("with clean-up: %v, old model there: %v", err, exist(n, "old"))
	}
}

func TestDownloadStopsBeforeTheDiskIsFull(t *testing.T) {
	const size = 4 << 20
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "m.gguf", time.Time{}, strings.NewReader(strings.Repeat("x", size)))
	}))
	defer srv.Close()
	dst := filepath.Join(t.TempDir(), "m.gguf")
	get := func() error {
		_, err := downloadResumable(context.Background(), srv.Client(), srv.URL, "", dst, size, func(int64) {})
		return err
	}
	fakeRoom(t, 5, 10)
	if err := get(); err == nil || !strings.Contains(err.Error(), "stopped before the disk was full") {
		t.Fatalf("got %v", err)
	}
	fakeRoom(t, 1<<30, 10)
	if err := get(); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(dst); err != nil || st.Size() != size {
		t.Fatal(fmt.Sprint("not whole: ", err))
	}
}

func TestDownloadsLeft(t *testing.T) {
	c := testController(t)
	me := &ModelRec{Name: "me", Status: "downloading", Storage: "controller", BytesTotal: 100}
	c.models = map[string]*ModelRec{"me": me,
		"a": {Name: "a", Status: "downloading", Storage: "controller", BytesTotal: 100},
		"b": {Name: "b", Status: "ready", Storage: "controller", BytesTotal: 100},
		"c": {Name: "c", Status: "downloading", Storage: "direct", BytesTotal: 100},
		"d": {Name: "d", Status: "downloading", Storage: "controller", Share: "s", BytesTotal: 100}}
	dir := filepath.Join(c.modelsStoreDir(), "a") // 40 bytes of it are on disk, although it counts from 0 while it checks them
	if err := errors.Join(os.MkdirAll(dir, 0o755), os.WriteFile(filepath.Join(dir, "a.gguf.part"), make([]byte, 40), 0o644)); err != nil {
		t.Fatal(err)
	}
	if got := c.downloadsLeft(me); got != 60 {
		t.Fatalf("got %d", got)
	}
}

func readString(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRefusedProxiesAreNotTrusted(t *testing.T) {
	c := diskFullController(t)
	t.Cleanup(func() { setTrustedProxies("") })
	c.settings.TrustedProxies = setTrustedProxies("192.0.2.1")
	if err := c.saveSettingsLocked(); err != nil {
		t.Fatal(err)
	}
	breakDisk(t, c)
	w := httptest.NewRecorder()
	c.handleSaveSettings(w, httptest.NewRequest("POST", "/api/settings", strings.NewReader(`{"trusted_proxies":"192.0.2.9"}`)))
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "192.0.2.9:1"
	r.Header.Set("X-Forwarded-For", "198.51.100.7")
	if ip := clientIP(r); w.Code != 500 || ip != "192.0.2.9" {
		t.Fatalf("%d: the refused proxy is trusted (%s)", w.Code, ip)
	}
}

func TestFailedImportChangesNothing(t *testing.T) {
	c := diskFullController(t)
	breakDisk(t, c)
	e := &configExport{Format: configExportFormat, Settings: map[string]any{"default_cap_usd": 7.0}, Templates: []*Template{{ID: "t1", Name: "x"}}}
	if _, _, _, err := c.applyConfigImport(e, adminID); err == nil || len(c.templates) != 0 {
		t.Fatalf("err %v, %d templates", err, len(c.templates))
	}
}

func TestAuditSaysWhatItDropped(t *testing.T) {
	c := diskFullController(t)
	repair := breakDisk(t, c)
	c.auditHeld = append(bytes.Repeat([]byte("x"), auditHeldMax-1), '\n')
	c.auditAs("a", "a", "", "lost", "")
	repair()
	c.auditAs("a", "a", "", "kept", "")
	if s := readString(t, filepath.Join(c.dataDir, "audit.log")); strings.Contains(s, `"lost"`) || !strings.Contains(s, "disk was full: 1") || !strings.Contains(s, `"kept"`) {
		t.Fatalf("%q", s[auditHeldMax:])
	}
}

func TestUnloadedModelDoesNotComeBackWhenThereIsRoom(t *testing.T) {
	n := &Node{dataDir: t.TempDir()}
	if err := os.WriteFile(n.llamaDir(), nil, 0o600); err != nil { // a file where the folder should be: nothing can be saved in it
		t.Fatal(err)
	}
	n.saveAutoload(&ModelLoad{Name: "a"})
	if _, left := store.RetryUnsaved(); !slices.Contains(left, n.autoloadPath()) { // other tests may have left files waiting
		t.Fatalf("not waiting: %v", left)
	}
	n.saveAutoload(nil)
	if err := errors.Join(os.Remove(n.llamaDir()), os.MkdirAll(n.llamaDir(), 0o755)); err != nil {
		t.Fatal(err)
	}
	store.RetryUnsaved()
	if ml := n.savedAutoload(); ml != nil {
		t.Fatalf("%s would be loaded again", ml.Name)
	}
}

func TestJobInputsAndUpdatesMayUseWhatIsKeptFree(t *testing.T) {
	fakeRoom(t, 400<<20, 512<<20)
	if err := (*roomWatch)(nil).check(); err != nil {
		t.Fatal(err)
	}
	if err := roomForUpdate("x", 60<<20); err != nil {
		t.Fatal(err)
	}
	if roomFor("x", 60<<20) == nil || watchRoom("x/y").check() == nil {
		t.Fatal("a model may not")
	}
}

// The button that makes room must work on the full disk it is there for.
func TestCleanUpNowWorksOnAFullDisk(t *testing.T) {
	c := diskFullController(t)
	dir, end := t.TempDir(), time.Now().AddDate(0, 0, -60)
	rounds := filepath.Join(dir, "rounds")
	if err := os.MkdirAll(rounds, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rounds, "old"), make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	c.tasks = map[string]*Task{"t1": {ID: "t1", dir: dir, Status: "done", Ended: &end}}
	repair := breakDisk(t, c)
	w := httptest.NewRecorder()
	c.handleStorageSettings(w, httptest.NewRequest("POST", "/x", strings.NewReader(`{"cleanup_days":30,"run":true}`)))
	if w.Code != 500 || !strings.Contains(w.Body.String(), "freed 4") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if _, err := os.Stat(rounds); err == nil {
		t.Error("nothing was cleaned up")
	}
	if c.settings.CleanupDays != 0 {
		t.Error("settings that could not be saved are in effect")
	}
	repair()
}

// The record of an upload that a full disk held back does not come back after the upload was given up.
func TestGivenUpUploadStaysGone(t *testing.T) {
	c := diskFullController(t)
	store := c.modelsStoreDir()
	if err := os.WriteFile(store, []byte("x"), 0o600); err != nil { // in the way of the folder, so nothing can be saved in it
		t.Fatal(err)
	}
	c.saveModelLocked(&ModelRec{Name: "x", Source: "upload", Status: "uploading"})
	if left := c.retryUnsaved(); !slices.Contains(left, filepath.Join("models", "x", "model.json")) {
		t.Fatalf("waiting: %v", left)
	}
	removeUploadDir(filepath.Join(store, "x"))
	os.Remove(store)
	c.retryUnsaved()
	if _, err := os.Stat(filepath.Join(store, "x")); err == nil {
		t.Error("the upload is back in the library folder")
	}
}

// The controller reads 0 as "unknown", and offered such a node more models.
func TestNodeTellsOfACompletelyFullDisk(t *testing.T) {
	n := testNode(t)
	fakeRoom(t, 0, 0)
	if free := n.hello().ModelsFreeBytes; free != 1 {
		t.Errorf("a full disk is reported as %d", free)
	}
}
