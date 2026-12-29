package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// testing/damage_drill.py damages every file of a real controller and node; these are the decisions behind it.

func notesOf(c *Controller) string { return strings.Join(c.recoveredList(), "\n") }

func fileBytes(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestKeyFilesComeBackFromTheirCopies(t *testing.T) {
	dir := t.TempDir()
	c := &Controller{dataDir: dir}
	enc, err := c.encrypt("sk-secret")
	if err != nil {
		t.Fatal(err)
	}
	c.settings.AnthropicKeyEnc = enc
	if err := saveSettingsNow(c); err != nil {
		t.Fatal(err)
	}
	_, fp, err := loadOrCreateCert(dir)
	if err != nil {
		t.Fatal(err)
	}
	if notes := healKeyFiles(dir); len(notes) != 0 {
		t.Fatalf("nothing is wrong yet: %v", notes)
	}
	good := map[string][]byte{}
	for _, f := range []string{"secret.key", "tls.crt", "tls.key"} {
		good[f] = fileBytes(t, filepath.Join(dir, f))
		if !bytes.Equal(good[f], fileBytes(t, filepath.Join(dir, f+".bak"))) {
			t.Fatalf("%s has no second copy", f)
		}
	}
	flip := func(b []byte, at int) []byte { b = bytes.Clone(b); b[at] ^= 1; return b }
	for f, damaged := range map[string][][]byte{
		"secret.key": {nil, good["secret.key"][:10], flip(good["secret.key"], 5), {}}, // the third has the right length
		"tls.crt":    {nil, good["tls.crt"][:100], flip(good["tls.crt"], len(good["tls.crt"])-40), {}},
		"tls.key":    {nil, good["tls.key"][:100], {}},
	} {
		p := filepath.Join(dir, f)
		for i, b := range damaged {
			if os.Remove(p); b != nil {
				os.WriteFile(p, b, 0o600)
			}
			notes := healKeyFiles(dir)
			if len(notes) != 1 || !strings.Contains(notes[0], f) {
				t.Errorf("%s, damage %d: %v", f, i, notes)
			}
			if !bytes.Equal(fileBytes(t, p), good[f]) {
				t.Errorf("%s, damage %d: not put back", f, i)
			}
			if !bytes.Equal(fileBytes(t, p+".bak"), good[f]) {
				t.Fatalf("%s, damage %d: the copy was overwritten", f, i)
			}
		}
	}
	if _, again, err := loadOrCreateCert(dir); err != nil || again != fp {
		t.Errorf("the nodes know another certificate: %v", err)
	}

	// With both gone it is said, and nothing is made up.
	os.Remove(filepath.Join(dir, "secret.key"))
	os.Remove(filepath.Join(dir, "secret.key.bak"))
	if notes := healKeyFiles(dir); len(notes) != 1 || !strings.Contains(notes[0], "secret.key is missing") {
		t.Errorf("%v", notes)
	}
	// A new key pair put there by hand is not undone.
	other := t.TempDir()
	if _, _, err := loadOrCreateCert(other); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"tls.crt", "tls.key"} {
		good[f] = fileBytes(t, filepath.Join(other, f))
		os.WriteFile(filepath.Join(dir, f), good[f], 0o600)
	}
	healCert(dir)
	for _, f := range []string{"tls.crt", "tls.key"} {
		if !bytes.Equal(fileBytes(t, filepath.Join(dir, f)), good[f]) || !bytes.Equal(fileBytes(t, filepath.Join(dir, f+".bak")), good[f]) {
			t.Errorf("%s: a new certificate was undone, or not copied", f)
		}
	}
}

// An older version, after a rollback, saves a list without its second copy. What was removed then must not come back later.
func TestCopiesAreBroughtUpToDate(t *testing.T) {
	c := testController(t)
	c.users = []*User{{ID: adminID, Name: "admin", Role: roleAdmin}, {ID: "u2", Name: "eve", Role: roleUser}}
	c.saveUsersLocked()
	b, _ := json.Marshal(c.users[:1])
	writeAt(t, c.usersPath(), string(b))
	writeAt(t, c.apiTokensPath(), "[]")
	writeAt(t, c.apiTokensPath()+".bak", `[{"id":"revoked"}]`)
	again := &Controller{dataDir: c.dataDir}
	if err := again.loadUsers(); err != nil {
		t.Fatal(err)
	}
	again.loadAPITokens()
	for _, p := range []string{c.usersPath(), c.apiTokensPath()} {
		if !bytes.Equal(fileBytes(t, p), fileBytes(t, p+".bak")) {
			t.Errorf("%s: the copy still holds what was removed", filepath.Base(p))
		}
	}
	n := newTestPeerNode(t)
	writeAt(t, n.autoloadPath()+".bak", `{"name":"unloaded"}`)
	if ml := n.savedAutoload(); ml != nil {
		t.Errorf("a model that was unloaded comes back: %+v", ml)
	}
}

// users.json gone with its copy there used to look like a first start: one admin, and everybody else locked out.
func TestAccountsMissingUseTheCopy(t *testing.T) {
	c := testController(t)
	c.users = []*User{{ID: adminID, Name: "admin", Role: roleAdmin}, {ID: "u2", Name: "eve", Role: roleUser}}
	c.saveUsersLocked()
	os.Remove(c.usersPath())
	again := &Controller{dataDir: c.dataDir}
	if err := again.loadUsers(); err != nil || len(again.users) != 2 {
		t.Fatalf("%d accounts, %v", len(again.users), err)
	}
	if !strings.Contains(notesOf(again), "users.json was missing") {
		t.Errorf("notices: %s", notesOf(again))
	}
}

func TestDamagedChats(t *testing.T) {
	c := testController(t)
	os.MkdirAll(c.chatsDir(), 0o700)
	put := func(name, s string) { writeAt(t, filepath.Join(c.chatsDir(), name), s) }
	put("a.json", `{"id":"a","title":"A"}`)
	put("b.json", `{"id":"b","ti`)
	put("b.json.bak", `{"id":"b","title":"B"}`)
	put("c.json", `{"id":"c"`)
	put("d.json.bak", `{"id":"d","title":"D"}`)
	c.loadChats()
	if len(c.chats) != 2 || c.chats["a"] == nil || c.chats["b"] == nil {
		t.Fatalf("loaded %v", c.chats)
	}
	if !c.takeLost("d") {
		t.Error("the chat with only its second copy is not asked about")
	}
	for _, want := range []string{`chat "B": b.json was damaged; loaded the previous copy`, "1 chat could not be read and left out: chats/c.json"} {
		if !strings.Contains(notesOf(c), want) {
			t.Errorf("no notice with %q in:\n%s", want, notesOf(c))
		}
	}
	if string(fileBytes(t, filepath.Join(c.chatsDir(), "c.json"))) != `{"id":"c"` {
		t.Error("the damaged chat was touched")
	}
}

// A version without second copies deletes a chat and leaves its copy, so a rollback to one takes the copies away first.
func TestRollbackDropsChatCopies(t *testing.T) {
	for to, dropped := range map[string]bool{"1.5.14": true, "1.5.16-dev.400": true, "1.5.16": false, "1.6.0": false} {
		c := testController(t)
		os.MkdirAll(c.chatsDir(), 0o700)
		put := func(name, s string) { writeAt(t, filepath.Join(c.chatsDir(), name), s) }
		for _, name := range []string{"a.json", "a.json.bak", "b.json.bak", "c.json.bak"} {
			put(name, `{"id":"`+name[:1]+`"}`)
		}
		put("b.json", `{"id":"b","ti`)
		ch := &Chat{ID: "a", dir: c.chatsDir()}
		c.chats = map[string]*Chat{"a": ch}
		c.dropChatCopies(to)
		ch.mu.Lock()
		ch.saveLocked() // an answer that ends before the older version starts
		ch.mu.Unlock()
		noChatCopies.Store(false)
		var left []string
		ents, _ := os.ReadDir(c.chatsDir())
		for _, e := range ents {
			left = append(left, e.Name())
		}
		want := "a.json b.json b.json.bak c.json.bak" // the damaged and the missing chat keep theirs
		if !dropped {
			want = "a.json a.json.bak b.json b.json.bak c.json.bak"
		}
		if got := strings.Join(left, " "); got != want {
			t.Errorf("rollback to %s leaves %s, want %s", to, got, want)
		}
	}
}

// Internet access stays off when what is left of the settings says that it was.
func TestDamagedSettingsStayLocal(t *testing.T) {
	c := testController(t)
	writeAt(t, c.settingsPath(), `{"local_only": true, "x`)
	os.Remove(c.settingsPath() + ".bak")
	c.loadSettings()
	defer func() { c.settings = defaultSettings(); os.Remove(c.settingsPath()); c.loadSettings() }() // netguard is global
	if !c.settings.LocalOnly || !strings.Contains(notesOf(c), "settings.json could not be read") {
		t.Errorf("local only %v; %s", c.settings.LocalOnly, notesOf(c))
	}
	if string(fileBytes(t, c.settingsPath()+".bad")) != `{"local_only": true, "x` {
		t.Error("the damaged settings are not kept")
	}
}

func TestDataFoldersMustBeReadable(t *testing.T) {
	dir := t.TempDir()
	if err := checkDataFolders(dir); err != nil {
		t.Fatalf("a first start: %v", err)
	}
	writeAt(t, filepath.Join(dir, "tasks"), "not a folder")
	if err := checkDataFolders(dir); err == nil || !strings.Contains(err.Error(), "tasks") {
		t.Errorf("%v", err)
	}
}

// One letter of the node's key changed on the disk: the file still reads well, and the controller refuses it. The other copy is tried.
func TestNodeTriesItsOtherConfig(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "node.json")
	good := NodeConfig{Controller: "https://127.0.0.1:1", Fingerprint: "aa", NodeID: "node_1", NodeKey: "abcd"}
	if err := writeNodeConfig(p, good); err != nil {
		t.Fatal(err)
	}
	if otherNodeConfig(p, good) != nil {
		t.Error("the same copy is no other one")
	}
	bad := good
	bad.NodeKey = "abcf"
	b, _ := json.Marshal(bad)
	writeAt(t, p, string(b))
	cfg, usedBak, err := readNodeConfig(p)
	if err != nil || usedBak || cfg != bad {
		t.Fatalf("%+v %v %v", cfg, usedBak, err)
	}
	n := &Node{dataDir: dir, cfg: cfg, otherCfg: otherNodeConfig(p, cfg)}
	if n.tryOtherConfig(); n.cfg != good || n.pin() != "aa" {
		t.Fatalf("goes on with %+v", n.cfg)
	}
	n.settleConfig()
	for _, f := range []string{p, p + ".bak"} {
		if got, _, err := readNodeConfig(f); err != nil || got != good {
			t.Errorf("%s: %+v %v", f, got, err)
		}
	}
	if n.tryOtherConfig(); n.cfg != good {
		t.Error("switched again after it was settled")
	}
	// Nor the pin of a certificate that was replaced (older versions kept the previous config as the copy).
	pinned := good
	pinned.Fingerprint = "old"
	b, _ = json.Marshal(pinned)
	writeAt(t, p+".bak", string(b))
	if otherNodeConfig(p, good) != nil {
		t.Error("would trust the old certificate again")
	}
	// The copy of an earlier join, to another controller, is not to be tried.
	old := NodeConfig{Controller: "https://192.0.2.9:8443", Fingerprint: "bb", NodeID: "node_9", NodeKey: "zz"}
	b, _ = json.Marshal(old)
	writeAt(t, p+".bak", string(b))
	if otherNodeConfig(p, good) != nil {
		t.Error("would go back to an earlier controller")
	}
}

func TestVerifyAfterAFailedStart(t *testing.T) {
	n := newTestPeerNode(t)
	dir := filepath.Join(n.modelsDir(), "m1")
	data := []byte("model bytes")
	writeAt(t, filepath.Join(dir, "a.gguf"), string(data))
	b, _ := json.Marshal(modelManifest{Name: "m1", Files: []ModelFile{{Path: "a.gguf", SHA256: sha256Hex(data), Bytes: int64(len(data))}}})
	writeAt(t, filepath.Join(dir, "manifest.json"), string(b))
	if err := n.verifyModel("m1"); err != nil {
		t.Fatal(err)
	}
	st := n.readStamps()
	s := st["m1"]
	s.At -= 7200
	st["m1"] = s
	sb, _ := json.Marshal(st)
	os.WriteFile(n.stampPath(), sb, 0o644)
	fi, _ := os.Stat(filepath.Join(dir, "a.gguf"))
	writeAt(t, filepath.Join(dir, "a.gguf"), "model byteX")
	os.Chtimes(filepath.Join(dir, "a.gguf"), fi.ModTime(), fi.ModTime())
	if err := n.verifyModel("m1"); err != nil {
		t.Fatal("this damage shows in neither size nor time")
	}
	if err := n.verifyAfterFailure("m1"); err == nil {
		t.Error("a model that did not start is not checked")
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("the damaged model is still there")
	}
}

// One file that cannot be read does not end the nightly backups, and the older copies that still hold it stay.
func TestNightlyBackupWithoutAnUnreadableFile(t *testing.T) {
	c := testController(t)
	p := filepath.Join(c.dataDir, "groups.json")
	writeAt(t, p, "[]")
	os.Chmod(p, 0)
	if _, err := os.ReadFile(p); err == nil {
		t.Skip("this account may read everything (testing/damage_drill.py --backup checks it)")
	}
	enc, err := c.encrypt("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for i := range backupKeep {
		writeAt(t, filepath.Join(dir, fmt.Sprintf("outpost-backup-2020010%d-030000", i+1)+ownerMark(t, c)), "old")
	}
	c.settings.BackupEnabled, c.settings.BackupDir, c.settings.BackupPassEnc = true, dir, enc
	if err := c.runScheduledBackup(); err != nil {
		t.Fatal(err)
	}
	if bc := c.lastBackup; bc == nil || !bc.Verified || !strings.Contains(bc.Error, "groups.json") {
		t.Errorf("%+v", bc)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "*.opb")); len(m) != backupKeep+1 {
		t.Errorf("%d copies left", len(m))
	}
}

// Deleting a chat takes its second copy along, or it would be back as a missing one.
func TestDeletedChatLeavesNoCopy(t *testing.T) {
	c := testController(t)
	ch := &Chat{ID: "chat_x", Title: "X", dir: c.chatsDir()}
	os.MkdirAll(c.chatsDir(), 0o700)
	ch.saveLocked()
	ch.saveLocked()
	c.chats = map[string]*Chat{ch.ID: ch}
	writeAt(t, filepath.Join(c.chatsDir(), "chat_x.json.bad"), "{")
	writeAt(t, filepath.Join(c.chatsDir(), "chat_x.json.damaged-20260102-030405.000"), "{")
	if !c.removeChat(ch.ID) {
		t.Fatal("not deleted")
	}
	if es, _ := os.ReadDir(c.chatsDir()); len(es) != 0 {
		t.Errorf("left: %v", es)
	}
}

// A llama.cpp build with a damaged file no longer counts as installed after a model did not start with it.
func TestDamagedBuildIsForgotten(t *testing.T) {
	n := newTestPeerNode(t)
	dir := filepath.Join(n.llamaDir(), "b1-cpu")
	writeAt(t, filepath.Join(dir, "bin", "llama-server"), "program")
	writeAt(t, filepath.Join(dir, "bin", "lib.so"), "library")
	noteBuildSums(dir)
	rt := &runtimeRecord{RuntimeInfo: RuntimeInfo{Build: "b1", Variant: "cpu"}, ServerPath: filepath.Join(dir, "bin", "llama-server")}
	b, _ := json.Marshal(rt)
	if err := writeFileAtomicTwice(filepath.Join(n.llamaDir(), "current.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	writeAt(t, filepath.Join(dir, "later.log"), "written by the program") // not part of the build
	buildChecked.Store(0)
	if err := n.runtimeAfterFailure(rt); err != nil || n.currentRuntime() == nil {
		t.Fatalf("a whole build: %v", err)
	}
	buildChecked.Store(0)
	writeAt(t, filepath.Join(dir, "bin", "lib.so"), "librarx")
	if err := n.runtimeAfterFailure(rt); err == nil || !strings.Contains(err.Error(), "bin/lib.so") {
		t.Errorf("a damaged build: %v", err)
	}
	if n.currentRuntime() != nil {
		t.Error("it still counts as installed")
	}
}

// A folder behind a link is missing from every nightly backup: that is told once, and not a reason to keep more copies.
func TestLinkedFolderIsToldOnceNotEveryNight(t *testing.T) {
	c := updateController(t)
	if err := os.Symlink(t.TempDir(), filepath.Join(c.dataDir, "elsewhere")); err != nil {
		t.Skip("no links here:", err)
	}
	texts := make(chan string, 20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		texts <- string(b)
	}))
	defer srv.Close()
	enc, err := c.encrypt("a long passphrase")
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	c.settings = Settings{BackupEnabled: true, BackupDir: out, BackupPassEnc: enc, Notify: NotifySettings{WebhookURL: srv.URL}}
	for i := 2; i < 12; i++ {
		os.WriteFile(filepath.Join(out, "outpost-backup-"+time.Now().Add(-time.Duration(i)*24*time.Hour).Format("20060102-150405")+ownerMark(t, c)), nil, 0o600)
	}
	copies := func() []string {
		fs, _ := filepath.Glob(filepath.Join(out, "outpost-backup-*.opb"))
		sort.Strings(fs)
		return fs
	}
	for night := 1; night <= 2; night++ {
		if err := c.runScheduledBackup(); err != nil {
			t.Fatal(err)
		}
		if b := c.lastBackup; b == nil || !b.Verified || !strings.Contains(b.Error, "elsewhere") {
			t.Fatalf("night %d: %+v", night, b)
		}
		fs := copies()
		if len(fs) != backupKeep {
			t.Errorf("night %d: %d copies are kept", night, len(fs))
		}
		if night == 1 { // a day goes by
			old := filepath.Join(out, "outpost-backup-"+time.Now().Add(-24*time.Hour).Format("20060102-150405")+ownerMark(t, c))
			if err := os.Rename(fs[len(fs)-1], old); err != nil {
				t.Fatal(err)
			}
		}
	}
	if s := <-texts; !strings.Contains(s, "elsewhere") {
		t.Errorf("told %s", s)
	}
	// Restarts, by day and before the next night: the settings file is all that is left of the last result.
	for night := 3; night <= 4; night++ {
		_ = saveSettingsNow(c)
		c.mu.Lock()
		c.lastBackup, c.settings.LastBackup = nil, nil
		c.mu.Unlock()
		c.loadSettings()
		if err := c.runScheduledBackup(); err != nil { // the copy is new enough: it is only read back
			t.Fatal(err)
		}
		if b := c.lastBackup; b == nil || !b.Verified || !strings.Contains(b.Error, "elsewhere") {
			t.Errorf("after a restart: %+v", b)
		}
		fs := copies()
		if err := os.Rename(fs[len(fs)-1], filepath.Join(out, "outpost-backup-"+time.Now().Add(-24*time.Hour-time.Duration(night)*time.Second).Format("20060102-150405")+ownerMark(t, c))); err != nil {
			t.Fatal(err)
		}
		if err := c.runScheduledBackup(); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case s := <-texts:
		t.Errorf("told again: %s", s)
	case <-time.After(time.Second):
	}
}

// With bot tokens as the only thing stored, a wrong secret.key was not noticed.
func TestMessagingTokensShowWhetherTheKeyFits(t *testing.T) {
	c := testController(t)
	c.dataDir = t.TempDir()
	enc, err := c.encrypt("123:bot-token")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.MarshalIndent(msgState{Bots: map[string]*msgBot{"telegram": {TokenEnc: enc, ID: "1"}}}, "", " ")
	if err := os.WriteFile(filepath.Join(c.dataDir, "messaging.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if notes := healKeyFiles(c.dataDir); len(notes) != 0 {
		t.Fatalf("nothing is wrong yet: %v", notes)
	}
	p := filepath.Join(c.dataDir, "secret.key")
	good := fileBytes(t, p)
	bad := bytes.Clone(good)
	bad[3] ^= 1
	if err := os.WriteFile(p, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	if notes := healKeyFiles(c.dataDir); len(notes) != 1 || !bytes.Equal(fileBytes(t, p), good) {
		t.Errorf("the key was not put back from its copy: %v", notes)
	}
}
