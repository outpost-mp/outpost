package store

import (
	"os"
	"path/filepath"
	"testing"
)

// A folder that is not there stands in for a full disk: every write into it fails until it is made.
func brokenDir(t *testing.T) (dir, path string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "gone")
	path = filepath.Join(dir, "users.json")
	t.Cleanup(func() { ForgetUnsaved(dir); _ = noteSave("", nil) })
	return dir, path
}

func mustRead(t *testing.T, p, want string) {
	t.Helper()
	if b, err := os.ReadFile(p); err != nil || string(b) != want {
		t.Fatalf("%s: %q, %v; want %q", p, b, err, want)
	}
}

func TestUnsavedFileIsSavedOnceThereIsRoom(t *testing.T) {
	dir, p := brokenDir(t)
	if again, err := WriteFileKept(p, []byte("one"), 0o600, Kept{}); err == nil || again {
		t.Fatalf("first failure: again %v, err %v", again, err)
	}
	if again, err := WriteFileKept(p, []byte("two"), 0o600, Kept{}); err == nil || !again {
		t.Fatalf("second failure: again %v, err %v", again, err)
	}
	if saved, left := RetryUnsaved(); saved != 0 || len(left) != 1 || left[0] != p {
		t.Fatalf("still broken: %d saved, left %v", saved, left)
	}
	// Another file that saves well must not hide that this one still waits.
	if err := WriteFileAtomic(filepath.Join(t.TempDir(), "ok"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if SaveFailing() == "" {
		t.Fatal("a waiting file is not reported")
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if saved, left := RetryUnsaved(); saved != 1 || len(left) != 0 {
		t.Fatalf("after the repair: %d saved, left %v", saved, left)
	}
	mustRead(t, p, "two")
	if e := SaveFailing(); e != "" {
		t.Fatalf("still reported: %s", e)
	}
}

func TestNewerSaveReplacesTheWaitingOne(t *testing.T) {
	for name, save := range map[string]func(string) error{
		"kept":  func(p string) error { _, err := WriteFileKept(p, []byte("new"), 0o600, Kept{}); return err },
		"plain": func(p string) error { return WriteFileAtomic(p, []byte("new"), 0o600) },
	} {
		dir, p := brokenDir(t)
		_, _ = WriteFileKept(p, []byte("old"), 0o600, Kept{})
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := save(p); err != nil {
			t.Fatal(err)
		}
		if saved, left := RetryUnsaved(); saved != 0 || len(left) != 0 {
			t.Fatalf("%s: %d saved, left %v", name, saved, left)
		}
		mustRead(t, p, "new")
	}
}

// What was deleted meanwhile must not come back.
func TestForgottenFileIsNotSaved(t *testing.T) {
	dir, p := brokenDir(t)
	_, _ = WriteFileKept(p, []byte("x"), 0o600, Kept{})
	ForgetUnsaved(filepath.Join(filepath.Dir(dir), "gon")) // a name that only starts the same
	if _, left := RetryUnsaved(); len(left) != 1 {
		t.Fatal("forgot a file of another folder")
	}
	ForgetUnsaved(dir)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	RetryUnsaved()
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("it came back: %v", err)
	}
}

func TestKeptFileMakesItsFolder(t *testing.T) {
	dir, p := brokenDir(t)
	if _, err := WriteFileKept(p, []byte("x"), 0o600, Kept{Folder: true}); err != nil {
		t.Fatal(err)
	}
	mustRead(t, p, "x")
	if _, err := WriteFileKept(p, []byte("y"), 0o600, Kept{Backup: true}); err != nil {
		t.Fatal(err)
	}
	mustRead(t, p+".bak", "x")
	if _, err := WriteFileKept(p, nil, 0o600, Kept{}); err == nil {
		t.Fatal("blanked the file")
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 2 {
		t.Fatalf("left behind: %v", ents)
	}
	if ProbeSave(dir) != nil || ProbeSave(filepath.Join(dir, "no")) == nil {
		t.Fatal("the probe is wrong")
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 2 {
		t.Fatalf("the probe left a file: %v", ents)
	}
}

// Two plain saves failed and nothing was saved since: the report ends when the disk takes files again.
func TestPassedTroubleIsNoLongerReported(t *testing.T) {
	dir, p := brokenDir(t)
	_ = WriteFileAtomic(p, []byte("x"), 0o600)
	_ = WriteFileAtomic(p, []byte("x"), 0o600)
	RetryUnsaved()
	if SaveFailing() == "" {
		t.Fatal("not reported while it is broken")
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	RetryUnsaved()
	if e := SaveFailing(); e != "" {
		t.Fatalf("still reported: %s", e)
	}
}

// A removal that waits for a full disk is replaced by the next save, which must still take it out of both copies.
func TestWaitingRemovalStillLeavesThePreviousCopy(t *testing.T) {
	dir, p := brokenDir(t)
	if _, err := WriteFileKept(p, []byte("removed"), 0o600, Kept{Backup: true, Twice: true}); err == nil {
		t.Fatal("saved into a folder that is not there")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("with the key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteFileKept(p, []byte("newer"), 0o600, Kept{Backup: true}); err != nil {
		t.Fatal(err)
	}
	mustRead(t, p, "newer")
	mustRead(t, p+".bak", "newer")
}
