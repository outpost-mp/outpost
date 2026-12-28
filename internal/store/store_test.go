package store

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestWriteFileAtomicKeepsBackup(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.json")
	if err := WriteFileAtomicBackup(p, []byte(`{"v":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p + ".bak"); err == nil {
		t.Fatal("first save has nothing to back up")
	}
	if err := WriteFileAtomicBackup(p, []byte(`{"v":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != `{"v":2}` {
		t.Fatalf("got %s", b)
	}
	if b, _ := os.ReadFile(p + ".bak"); string(b) != `{"v":1}` {
		t.Fatalf("backup %s", b)
	}
	if runtime.GOOS != "windows" {
		if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", st.Mode())
		}
	}
	// no temp files left behind
	ents, _ := os.ReadDir(filepath.Dir(p))
	for _, e := range ents {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Fatalf("left %s", e.Name())
		}
	}
}

func TestReadWithBackupFallsBack(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.json")
	os.WriteFile(p, []byte(`{"v":`), 0o600) // cut off mid-write
	os.WriteFile(p+".bak", []byte(`{"v":7}`), 0o600)
	var v struct{ V int }
	used, err := ReadWithBackup(p, func(b []byte) error { return json.Unmarshal(b, &v) })
	if err != nil || !used || v.V != 7 {
		t.Fatalf("used=%v err=%v v=%d", used, err, v.V)
	}
	if b, _ := os.ReadFile(p); string(b) != `{"v":7}` { // put back, and what was damaged is kept
		t.Fatalf("the file holds %q", b)
	}
	if b, _ := os.ReadFile(p + ".damaged"); string(b) != `{"v":` {
		t.Fatalf(".damaged holds %q", b)
	}
	os.WriteFile(p, []byte(`{"v":`), 0o600)
	os.WriteFile(p+".bak", []byte(`nope`), 0o600)
	if _, err := ReadWithBackup(p, func(b []byte) error { return json.Unmarshal(b, &v) }); err != ErrBothDamaged {
		t.Fatalf("want ErrBothDamaged, got %v", err)
	}
}

func TestBackupRoundTrip(t *testing.T) {
	src := t.TempDir()
	must := func(p, s string) {
		t.Helper()
		full := filepath.Join(src, p)
		_ = os.MkdirAll(filepath.Dir(full), 0o700)
		if err := os.WriteFile(full, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	must("admin.json", "{}")
	must("secret.key", "0123456789abcdef0123456789abcdef")
	must("tasks/t1/task.json", "task")
	must("models/big.gguf", "weights")
	// State added after the first backup code was written must be in too:
	// the list is "everything except", not "only these".
	must("chats/c1/chat.json", "chat")
	must("groups.json", "[]")
	must("something-new/state.json", "{}")
	must("agent/outpost-1.0.0", "program copy")
	must("local-node/models/m.gguf", "weights")
	must("nightly/outpost-backup-1.opb", "older backup")
	must("settings.json.tmp", "half written")
	must("projects/p1/files/Cargo.lock", "a person's file, kept")
	big := strings.Repeat("x", 3*BackupChunk+17) // spans several encrypted chunks
	must("tasks/t1/big.txt", big)

	var buf bytes.Buffer
	if err := WriteBackup(&buf, src, "hunter2hunter2", false); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(buf.Bytes(), []byte("0123456789abcdef")) {
		t.Fatal("backup is not encrypted")
	}
	dst := t.TempDir()
	n, err := RestoreBackup(bytes.NewReader(buf.Bytes()), dst, "hunter2hunter2")
	if err != nil || n != 8 {
		t.Fatalf("restore: %d files, %v", n, err)
	}
	for _, want := range []string{"chats/c1/chat.json", "groups.json", "something-new/state.json", "projects/p1/files/Cargo.lock"} {
		if _, err := os.Stat(filepath.Join(dst, want)); err != nil {
			t.Fatalf("%s is missing from the backup", want)
		}
	}
	for _, not := range []string{"agent/outpost-1.0.0", "local-node/models/m.gguf", "nightly/outpost-backup-1.opb", "settings.json.tmp"} {
		if _, err := os.Stat(filepath.Join(dst, not)); err == nil {
			t.Fatalf("%s should not be in a backup", not)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "tasks/t1/big.txt")); string(b) != big {
		t.Fatal("large file corrupted")
	}
	if _, err := os.Stat(filepath.Join(dst, "models/big.gguf")); err == nil {
		t.Fatal("models should be left out by default")
	}
	if _, err := RestoreBackup(bytes.NewReader(buf.Bytes()), t.TempDir(), "wrong passphrase"); err == nil {
		t.Fatal("wrong passphrase accepted")
	}
	// A truncated backup must fail, not restore silently.
	if _, err := RestoreBackup(bytes.NewReader(buf.Bytes()[:buf.Len()-40]), t.TempDir(), "hunter2hunter2"); err == nil {
		t.Fatal("truncated backup accepted")
	}
	var bigBuf bytes.Buffer
	if err := WriteBackup(&bigBuf, src, "hunter2hunter2", true); err != nil {
		t.Fatal(err)
	}
	d2 := t.TempDir()
	if _, err := RestoreBackup(&bigBuf, d2, "hunter2hunter2"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d2, "models/big.gguf")); err != nil {
		t.Fatal("include_large should keep models")
	}
}

func TestVerifyBackupCatchesTruncation(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"x":1}`), 0o600)
	os.MkdirAll(filepath.Join(dir, "tasks", "t1"), 0o700)
	os.WriteFile(filepath.Join(dir, "tasks", "t1", "task.json"), bytes.Repeat([]byte("task "), 50000), 0o600)
	var buf bytes.Buffer
	if err := WriteBackup(&buf, dir, "correct horse", false); err != nil {
		t.Fatal(err)
	}
	good := filepath.Join(t.TempDir(), "good.opb")
	os.WriteFile(good, buf.Bytes(), 0o600)
	n, err := VerifyBackup(good, "correct horse")
	if err != nil || n < 2 {
		t.Fatalf("good backup: n=%d err=%v", n, err)
	}
	if _, err := VerifyBackup(good, "wrong pass"); err == nil {
		t.Fatal("wrong passphrase passed")
	}
	cut := filepath.Join(t.TempDir(), "cut.opb")
	os.WriteFile(cut, buf.Bytes()[:buf.Len()*2/3], 0o600)
	if _, err := VerifyBackup(cut, "correct horse"); err == nil {
		t.Fatal("truncated backup passed")
	}
}

// A state file must not be replaced by nothing when the caller's encoding failed.
func TestWriteFileAtomicBackupRefusesEmpty(t *testing.T) {
	p := filepath.Join(t.TempDir(), "nodes.json")
	if err := WriteFileAtomicBackup(p, []byte(`[{"id":"n1"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomicBackup(p, nil, 0o600); err == nil {
		t.Fatal("an empty save was accepted")
	}
	if b, _ := os.ReadFile(p); string(b) != `[{"id":"n1"}]` {
		t.Fatalf("file changed: %q", b)
	}
	// The plain variant still writes an empty file: a saved source file may be empty.
	q := filepath.Join(t.TempDir(), "empty.txt")
	if err := WriteFileAtomic(q, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreStagedLeavesFolderAloneWhenBackupIsBad(t *testing.T) {
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "admin.json"), []byte("new"), 0o600)
	var buf bytes.Buffer
	if err := WriteBackup(&buf, src, "hunter2hunter2", false); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	os.WriteFile(filepath.Join(dst, "admin.json"), []byte("old"), 0o600)
	if _, _, err := RestoreStagedChecked(bytes.NewReader(buf.Bytes()), dst, "wrong-passphrase", nil); err == nil {
		t.Fatal("wrong passphrase must fail")
	}
	cut := buf.Bytes()[:buf.Len()-40]
	if _, _, err := RestoreStagedChecked(bytes.NewReader(cut), dst, "hunter2hunter2", nil); err == nil {
		t.Fatal("a cut-off backup must fail")
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "admin.json")); string(b) != "old" {
		t.Fatalf("folder changed by a failed restore: %q", b)
	}
	ents, _ := os.ReadDir(dst)
	if len(ents) != 1 {
		t.Fatalf("leftovers after a failed restore: %v", ents)
	}
}

func TestRestoreStagedMovesStaleStateAsideAndKeepsCaches(t *testing.T) {
	src := t.TempDir()
	w := func(root, p, s string) {
		full := filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(full), 0o700)
		os.WriteFile(full, []byte(s), 0o600)
	}
	w(src, "admin.json", "backup")
	w(src, "chats/c1/chat.json", "chat")
	w(src, "models/m1/model.json", "record-from-backup")
	var buf bytes.Buffer
	if err := WriteBackup(&buf, src, "hunter2hunter2", false); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	w(dst, "admin.json", "old")
	w(dst, "stale.json", "deleted after the backup")
	w(dst, "agent/outpost-1.0.0", "program copy")
	w(dst, "models/m1/big.gguf", "weights")
	w(dst, "models/m1/model.json", "record-on-disk")
	n, aside, err := RestoreStagedChecked(bytes.NewReader(buf.Bytes()), dst, "hunter2hunter2", nil)
	if err != nil || n != 3 || aside == "" {
		t.Fatalf("restore: n=%d aside=%q err=%v", n, aside, err)
	}
	rd := func(p string) string { b, _ := os.ReadFile(filepath.Join(dst, p)); return string(b) }
	if rd("admin.json") != "backup" || rd("chats/c1/chat.json") != "chat" {
		t.Fatal("restored files are not in place")
	}
	if _, err := os.Stat(filepath.Join(dst, "stale.json")); err == nil {
		t.Fatal("a file the backup does not hold must be moved aside")
	}
	if b, _ := os.ReadFile(filepath.Join(aside, "stale.json")); string(b) != "deleted after the backup" {
		t.Fatal("stale file was not kept in the aside folder")
	}
	if b, _ := os.ReadFile(filepath.Join(aside, "admin.json")); string(b) != "old" {
		t.Fatal("old admin.json was not kept")
	}
	if rd("agent/outpost-1.0.0") != "program copy" || rd("models/m1/big.gguf") != "weights" {
		t.Fatal("caches must stay in place")
	}
	if rd("models/m1/model.json") != "record-from-backup" {
		t.Fatal("the model record must come from the backup")
	}
	// A backup taken now must not swallow the restore folders.
	var again bytes.Buffer
	if err := WriteBackup(&again, dst, "hunter2hunter2", false); err != nil {
		t.Fatal(err)
	}
	os.Mkdir(filepath.Join(dst, ".inputs-123"), 0o700) // a project packed for a job that runs right now
	items, _ := BackupItems(dst, false)
	for _, it := range items {
		if strings.HasPrefix(it, ".inputs-") || strings.HasPrefix(it, ".before-restore-") || strings.HasPrefix(it, ".restore-") {
			t.Fatalf("%s must not be backed up", it)
		}
	}
}

func TestBackupKeepsModelRecordsButNotModelFiles(t *testing.T) {
	src := t.TempDir()
	w := func(p, s string) {
		full := filepath.Join(src, p)
		os.MkdirAll(filepath.Dir(full), 0o700)
		os.WriteFile(full, []byte(s), 0o600)
	}
	w("models/m1/model.json", "{}")
	w("models/m1/a.gguf", "weights")
	var buf bytes.Buffer
	if err := WriteBackup(&buf, src, "hunter2hunter2", false); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	if _, err := RestoreBackup(bytes.NewReader(buf.Bytes()), dst, "hunter2hunter2"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst, "models/m1/model.json")); err != nil {
		t.Fatal("model record missing")
	}
	if _, err := os.Stat(filepath.Join(dst, "models/m1/a.gguf")); err == nil {
		t.Fatal("model file must stay out of a normal backup")
	}
}

// A full backup (with the downloads) holds whole trees under models/, releases/ and runtime/. Restoring one,
// into an empty folder or over a running controller's, used to stop partway at the first plain file there.
func TestRestoreStagedFullBackup(t *testing.T) {
	src := t.TempDir()
	write := func(dir, name, body string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(src, "settings.json", `{"v":1}`)
	write(src, "releases/outpost-linux-amd64", "binary")
	write(src, "runtime/linux-x64/b1/llama-server", "server")
	write(src, "models/m/model.json", `{"name":"m"}`)
	write(src, "models/m/m.gguf", "weights")
	var buf bytes.Buffer
	if err := WriteBackup(&buf, src, "pw", true); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"empty folder", "existing controller"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if name == "existing controller" {
				write(dir, "settings.json", `{"v":2}`)
				write(dir, "releases/outpost-linux-amd64", "older binary")
				write(dir, "models/m/model.json", `{"name":"m","old":true}`)
				write(dir, "models/other/other.gguf", "kept")
			}
			_, aside, err := RestoreStagedChecked(bytes.NewReader(buf.Bytes()), dir, "pw", nil)
			if err != nil {
				t.Fatalf("restore: %v", err)
			}
			for file, want := range map[string]string{
				"settings.json": `{"v":1}`, "releases/outpost-linux-amd64": "binary", "runtime/linux-x64/b1/llama-server": "server",
				"models/m/model.json": `{"name":"m"}`, "models/m/m.gguf": "weights",
			} {
				if b, err := os.ReadFile(filepath.Join(dir, file)); err != nil || string(b) != want {
					t.Errorf("%s = %q (%v), want %q", file, b, err, want)
				}
			}
			if name == "existing controller" {
				if b, _ := os.ReadFile(filepath.Join(dir, "models/other/other.gguf")); string(b) != "kept" {
					t.Error("a model the backup does not hold was not kept")
				}
				if b, _ := os.ReadFile(filepath.Join(aside, "models/m/model.json")); string(b) != `{"name":"m","old":true}` {
					t.Errorf("the replaced model record was not moved aside (aside %q)", aside)
				}
				if b, _ := os.ReadFile(filepath.Join(aside, "settings.json")); string(b) != `{"v":2}` {
					t.Error("the replaced settings were not moved aside")
				}
			}
		})
	}
}

func TestSaveFailingNeedsTwoInARow(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "missing", "x.json")
	_ = WriteFileAtomic(bad, []byte("{}"), 0o600)
	if SaveFailing() != "" {
		t.Fatal("one failure should not raise the banner")
	}
	_ = WriteFileAtomic(bad, []byte("{}"), 0o600)
	if SaveFailing() == "" {
		t.Fatal("two failures should")
	}
	if err := WriteFileAtomic(filepath.Join(dir, "ok.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if SaveFailing() != "" {
		t.Fatal("a good save clears it")
	}
}

// AU-5: a file that vanished after the walk listed it is skipped, with no
// header written, so the archive stays complete and restorable.
func TestBackupSkipsFileThatVanished(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "kept.json"), []byte("kept"), 0o600)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if _, err := addBackupFile(tw, dir, filepath.Join(dir, "gone.json")); err != nil {
		t.Fatalf("a vanished file failed the backup: %v", err)
	}
	if _, err := addBackupFile(tw, dir, filepath.Join(dir, "kept.json")); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(&buf)
	h, err := tr.Next()
	if err != nil || h.Name != "kept.json" {
		t.Fatalf("first entry %v, %v", h, err)
	}
	if _, err := tr.Next(); err != io.EOF {
		t.Fatalf("expected one entry only, got %v", err)
	}
}

// Windows does not replace a file that somebody has open. A save that meets a reader waits for it instead of failing.
func TestASaveWaitsForAReader(t *testing.T) {
	p := filepath.Join(t.TempDir(), "chat.json")
	for i, want := range []string{"one", "two", "three"} {
		if i > 0 {
			f, err := os.Open(p)
			if err != nil {
				t.Fatal(err)
			}
			time.AfterFunc(100*time.Millisecond, func() { f.Close() })
		}
		if err := WriteFileAtomicBackup(p, []byte(want), 0o600); err != nil {
			t.Fatalf("%s: %v", want, err)
		}
		if b, _ := os.ReadFile(p); string(b) != want {
			t.Errorf("%q, want %q", b, want)
		}
	}
}
