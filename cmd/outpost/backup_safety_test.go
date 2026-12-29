package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSaveStateBeforeUpdateCopiesSmallStateAndKeepsTwo(t *testing.T) {
	c := chatController(t)
	os.WriteFile(filepath.Join(c.dataDir, "settings.json"), []byte(`{"a":1}`), 0o600)
	os.WriteFile(filepath.Join(c.dataDir, "users.json"), []byte(`[]`), 0o600)
	// 1.3.10 comes after 1.3.9 as a version but before it as text.
	for _, v := range []string{"1.3.9", "1.3.10", "1.3.11"} {
		if err := c.saveStateBeforeUpdate(v); err != nil {
			t.Fatal(err)
		}
	}
	for v, want := range map[string]bool{"1.3.9": false, "1.3.10": true, "1.3.11": true} {
		_, err := os.Stat(filepath.Join(c.agentDir(), "state-before-"+v, "settings.json"))
		if (err == nil) != want {
			t.Fatalf("state-before-%s present=%v, want %v", v, err == nil, want)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(c.agentDir(), "state-before-1.3.11", "users.json")); string(b) != "[]" {
		t.Fatal("users.json not copied")
	}
	// The copy must not be swallowed by a backup (agent/ is never backed up).
	items, _ := backupItems(c.dataDir, false)
	for _, it := range items {
		if it == "agent" {
			t.Fatal("agent/ must not be in a backup")
		}
	}
}

func TestRestoredModelWithoutFilesIsMarkedFailed(t *testing.T) {
	c := chatController(t)
	dir := filepath.Join(c.modelsStoreDir(), "m1")
	os.MkdirAll(dir, 0o755)
	c.models["m1"] = &ModelRec{Name: "m1", Repo: "o/r", HFFiles: []string{"a.gguf"}, Storage: "controller", Status: "ready", Files: []ModelFile{{Path: "a.gguf", Bytes: 1}}}
	c.saveModelLocked(c.models["m1"])
	c.loadModels()
	m := c.models["m1"]
	if m == nil || m.Status != "failed" {
		t.Fatalf("a record without its files must be failed, got %+v", m)
	}
	os.WriteFile(filepath.Join(dir, "a.gguf"), []byte("x"), 0o644)
	m.Status = "ready"
	c.saveModelLocked(m)
	c.loadModels()
	if c.models["m1"].Status != "ready" {
		t.Fatal("a model with its files must stay ready")
	}
}

// Everything the controller keeps survives backup -> restore into a fresh folder (the Go side of the restore round trip).
func TestBackupRestoreRoundTripOfControllerState(t *testing.T) {
	src := t.TempDir()
	files := []string{"admin.json", "users.json", "settings.json", "secret.key", "chats/c1/chat.json", "groups.json", "templates.json",
		"memory.json", "projects/p1/project.json", "tasks/t1/task.json", "stash/s1/item.json", "generations/g1/img.png", "cad/m1/model.scad", "models/m1/model.json"}
	for _, f := range files {
		p := filepath.Join(src, f)
		os.MkdirAll(filepath.Dir(p), 0o700)
		os.WriteFile(p, []byte("data of "+f), 0o600)
	}
	var buf bytes.Buffer
	if err := writeBackup(&buf, src, "correct horse", false); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	if _, _, err := restoreStaged(&buf, dst, "correct horse", nil); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if b, err := os.ReadFile(filepath.Join(dst, f)); err != nil || string(b) != "data of "+f {
			t.Errorf("%s did not survive the round trip (%v)", f, err)
		}
	}
}

// failAfterWriter is a response writer whose body writes fail, as when the
// disk under the data folder or the connection gives out mid-download.
type failAfterWriter struct {
	*httptest.ResponseRecorder
}

func (f failAfterWriter) Write(p []byte) (int, error) { return 0, errors.New("write failed") }

// AU-5: a backup download that fails partway is cut off (the handler aborts
// the connection), it does not end as a clean, complete-looking 200.
func TestBackupDownloadThatFailsIsAborted(t *testing.T) {
	c := chatController(t)
	os.WriteFile(filepath.Join(c.dataDir, "settings.json"), []byte("{}"), 0o600)
	req := httptest.NewRequest("POST", "/api/backup", strings.NewReader(`{"passphrase":"correct horse"}`))
	var got any
	func() {
		defer func() { got = recover() }()
		c.handleBackup(failAfterWriter{httptest.NewRecorder()}, req)
	}()
	if got != http.ErrAbortHandler {
		t.Fatalf("a failed backup download ended normally (recovered %v)", got)
	}
}

// The copies in the folder open only with the passphrase before: one with the new passphrase is made at once, or a
// restart in the next hours reports the good copy as damaged.
func TestNewBackupPassphraseMakesACopyAtOnce(t *testing.T) {
	c := testController(t)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(c.dataDir, "x.json"), []byte("{}"), 0o600)
	// Two hours old, so that the new copy gets another name.
	old := filepath.Join(dir, "outpost-backup-"+time.Now().Add(-2*time.Hour).Format("20060102-150405")+ownerMark(t, c))
	f, err := os.Create(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeBackup(f, c.dataDir, "first-passphrase", false); err != nil {
		t.Fatal(err)
	}
	f.Close()
	save := func(pass string) {
		t.Helper()
		w := httptest.NewRecorder()
		body, _ := json.Marshal(map[string]any{"enabled": true, "dir": dir, "passphrase": pass})
		c.handleBackupSchedule(w, httptest.NewRequest("POST", "/api/backup/schedule", bytes.NewReader(body)))
		if w.Code != 200 {
			t.Fatalf("save: %d %s", w.Code, w.Body)
		}
	}
	last := func() backupCheck {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.lastBackup == nil {
			return backupCheck{}
		}
		return *c.lastBackup
	}
	copies := func() int { l, _ := filepath.Glob(filepath.Join(dir, "*.opb")); return len(l) }
	save("first-passphrase")
	waitFor(t, func() bool { return last().Verified })
	save("first-passphrase") // typed again: nothing to do
	c.scheduledBackup()
	if n := copies(); n != 1 {
		t.Fatalf("%d copies although the newest is 2 hours old and the passphrase is the same", n)
	}
	save("second-passphrase")
	waitFor(t, func() bool { return last().File != filepath.Base(old) })
	c.mu.Lock()
	c.lastBackup = nil // a restart
	c.mu.Unlock()
	c.scheduledBackup()
	if b := last(); !b.Verified || b.Error != "" || copies() != 2 {
		t.Errorf("after a restart: %+v, %d copies", b, copies())
	}
}
