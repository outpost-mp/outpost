package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// backupTo gives c a nightly schedule into dir.
func backupTo(t *testing.T, c *Controller, dir, pass string) {
	t.Helper()
	enc, err := c.encrypt(pass)
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.settings.BackupEnabled, c.settings.BackupDir, c.settings.BackupPassEnc = true, dir, enc
	c.mu.Unlock()
}

// agedBackup writes a backup of c as it was named before names carried the controller, age old.
func agedBackup(t *testing.T, c *Controller, dir, pass string, age time.Duration) string {
	t.Helper()
	p := filepath.Join(dir, "outpost-backup-"+time.Now().Add(-age).Format("20060102-150405")+".opb")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := writeBackup(f, c.dataDir, pass, false); err != nil {
		t.Fatal(err)
	}
	return p
}

func opbFiles(dir string) []string {
	f, _ := filepath.Glob(filepath.Join(dir, "*.opb"))
	return f
}

// Two controllers with one backup folder each make their own copies and remove only their own.
func TestTwoControllersShareABackupFolder(t *testing.T) {
	a, b := testController(t), testController(t)
	dir := t.TempDir()
	backupTo(t, a, dir, "the same passphrase")
	backupTo(t, b, dir, "the same passphrase")
	var others []string
	for i := range backupKeep { // the other's copies, from before the update
		others = append(others, agedBackup(t, b, dir, "the same passphrase", time.Duration(i+2)*24*time.Hour))
	}
	if err := a.runScheduledBackup(); err != nil {
		t.Fatal(err)
	}
	for _, p := range others {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("the other controller's copy %s is gone", filepath.Base(p))
		}
	}
	n := len(opbFiles(dir))
	if err := b.runScheduledBackup(); err != nil { // the first one's fresh copy does not stand for this one's
		t.Fatal(err)
	}
	if b.lastBackup == nil || !b.lastBackup.Verified {
		t.Fatalf("%+v", b.lastBackup)
	}
	if _, err := os.Stat(filepath.Join(dir, a.lastBackup.File)); err != nil {
		t.Error("the first controller's copy is gone")
	}
	// The second one's own older copies are pruned: one new and six of the old ones.
	if got := len(opbFiles(dir)); got != n {
		t.Errorf("%d copies, want %d", got, n)
	}
}

// Copies from before the update are still pruned by the controller that made them.
func TestOwnOlderBackupsArePruned(t *testing.T) {
	c := testController(t)
	dir := t.TempDir()
	backupTo(t, c, dir, "a long passphrase")
	var old []string
	for i := range backupKeep + 2 {
		old = append(old, agedBackup(t, c, dir, "a long passphrase", time.Duration(i+2)*24*time.Hour))
	}
	mine := filepath.Join(dir, "outpost-backup-20200101-000000 (copy).opb")
	writeAt(t, mine, "a person's own file")
	if err := c.runScheduledBackup(); err != nil {
		t.Fatal(err)
	}
	if got := len(opbFiles(dir)); got != backupKeep+1 {
		t.Errorf("%d files, want %d copies and the person's file", got, backupKeep)
	}
	for _, p := range []string{old[len(old)-1], old[len(old)-2]} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s is still there", filepath.Base(p))
		}
	}
	if _, err := os.Stat(mine); err != nil {
		t.Error("removed a file Outpost did not name")
	}
}

// No older copy is removed for a new one that cannot be read back.
func TestUnreadableNewBackupRemovesNothing(t *testing.T) {
	c := testController(t)
	dir := t.TempDir()
	backupTo(t, c, dir, "a long passphrase")
	var old []string
	for i := range backupKeep {
		old = append(old, agedBackup(t, c, dir, "a long passphrase", time.Duration(i+2)*24*time.Hour))
	}
	real := verifyBackup
	t.Cleanup(func() { verifyBackup = real })
	verifyBackup = func(string, string) (int, error) { return 0, errors.New("bad sector") }
	for range 3 { // every hour until one is good
		if err := c.runScheduledBackup(); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range old {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s is gone", filepath.Base(p))
		}
	}
	if got := len(opbFiles(dir)); got != backupKeep {
		t.Errorf("%d copies: a failed one is counted as a backup", got)
	}
	if bad, _ := filepath.Glob(filepath.Join(dir, "*.opb.failed")); len(bad) != 1 {
		t.Errorf("failed copies kept: %v", bad)
	}
	verifyBackup = real
	if err := c.runScheduledBackup(); err != nil {
		t.Fatal(err)
	}
	if bad, _ := filepath.Glob(filepath.Join(dir, "*.opb.failed")); len(bad) != 0 {
		t.Errorf("left after a good one: %v", bad)
	}
	if got := len(opbFiles(dir)); got != backupKeep || !c.lastBackup.Verified {
		t.Errorf("%d copies, %+v", got, c.lastBackup)
	}
}

// A new passphrase is still owed a copy after a restart, when the first try did not work.
func TestNewPassphraseCopySurvivesARestart(t *testing.T) {
	c := testController(t)
	dir := t.TempDir()
	backupTo(t, c, dir, "first passphrase")
	if err := c.runScheduledBackup(); err != nil {
		t.Fatal(err)
	}
	real := writeBackup
	t.Cleanup(func() { writeBackup = real })
	writeBackup = func(io.Writer, string, string, bool) error { return errors.New("the disk is full") }
	esc, _ := json.Marshal(dir)
	if code, got := scheduleBackup(c, `{"enabled":true,"dir":`+string(esc)+`,"passphrase":"second passphrase"}`); code != 200 {
		t.Fatalf("%d %s", code, got)
	}
	waitFor(t, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.lastBackup != nil && !c.lastBackup.Verified
	})
	backupMu.Lock() // the try has ended
	writeBackup = real
	backupMu.Unlock()
	c.settingsSavedNow()
	data := c.dataDir
	c = testController(t) // a restart; the old one may still be sending the news of the failure
	c.dataDir = data
	c.loadSettings()
	time.Sleep(1100 * time.Millisecond) // another name
	c.scheduledBackup()
	if _, err := verifyBackup(filepath.Join(dir, c.lastBackup.File), "second passphrase"); err != nil {
		t.Fatalf("no copy with the new passphrase: %v (%+v)", err, c.lastBackup)
	}
}

// ownerMark is what c's own backup names end in.
func ownerMark(t *testing.T, c *Controller) string {
	t.Helper()
	o, err := c.backupOwner()
	if err != nil {
		t.Fatal(err)
	}
	return "-" + o + ".opb"
}

// A backup folder inside the data folder: a failed copy does not go into the next one, and is told once.
func TestFailedCopiesStayOutOfTheNextBackup(t *testing.T) {
	c := testController(t)
	dir := filepath.Join(c.dataDir, "copies")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	backupTo(t, c, dir, "a long passphrase")
	big := make([]byte, 1<<20)
	rand.Read(big) // does not compress: a copy of a copy shows in the size
	writeAt(t, filepath.Join(c.dataDir, "big.json"), string(big))
	real := verifyBackup
	t.Cleanup(func() { verifyBackup = real })
	verifyBackup = func(string, string) (int, error) { return 0, errors.New("bad sector") }
	var first int64
	for i := range 3 {
		time.Sleep(1100 * time.Millisecond) // another name
		if err := c.runScheduledBackup(); err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(filepath.Join(dir, c.lastBackup.File))
		if err != nil || filepath.Ext(c.lastBackup.File) != ".failed" {
			t.Fatalf("%+v: %v", c.lastBackup, err)
		}
		if i == 0 {
			first = st.Size()
		} else if st.Size() > first+first/2 {
			t.Fatalf("copy %d is %d bytes, the first %d: it holds the failed one", i+1, st.Size(), first)
		}
	}
}
