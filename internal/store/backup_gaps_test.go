package store

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Tests added after breaking this package on purpose (docs/roadmap/mutation-testing.md): each one covers a
// break that no other test noticed.

const gapPass = "a long passphrase"

// sealArchive builds an encrypted backup with exactly these tar entries, as a hostile or odd file would hold.
func sealArchive(t *testing.T, hs []*tar.Header, body string) []byte {
	t.Helper()
	var out bytes.Buffer
	ew, err := newBackupWriter(&out, gapPass)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(ew)
	tw := tar.NewWriter(gz)
	for _, h := range hs {
		h.Mode = 0o600
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			io.WriteString(tw, body)
		}
	}
	for _, c := range []io.Closer{tw, gz, ew} {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return out.Bytes()
}

func put(t *testing.T, body string, parts ...string) string {
	t.Helper()
	p := filepath.Join(parts...)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func content(parts ...string) string {
	b, err := os.ReadFile(filepath.Join(parts...))
	if err != nil {
		return "missing"
	}
	return string(b)
}

// AES-GCM with a repeated nonce gives its secrets away, so no two chunks of a backup may use the same one.
// A reader and writer that both forgot to count would still agree with each other: look at the bytes.
func TestBackupChunksNeverShareANonce(t *testing.T) {
	var out bytes.Buffer
	w, err := newBackupWriter(&out, gapPass)
	if err != nil {
		t.Fatal(err)
	}
	plain := make([]byte, 3*BackupChunk) // equal chunks: with equal nonces they would seal to equal bytes
	if n, err := w.Write(plain); err != nil || n != len(plain) {
		t.Fatalf("write: %d, %v", n, err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	const head = len(backupMagic) + 16 + 4
	const sealed = BackupChunk + 16
	b := out.Bytes()[head:]
	seen := map[string]bool{}
	for i := range 3 {
		n := int(binary.BigEndian.Uint32(b))
		if n != sealed {
			t.Fatalf("chunk %d is %d bytes, want %d", i, n, sealed)
		}
		k := string(b[4 : 4+64])
		if seen[k] {
			t.Fatalf("chunk %d is sealed like an earlier one: the nonce was used twice", i)
		}
		seen[k] = true
		b = b[4+n:]
	}
	// Chunks put in another order must not open.
	swapped := append([]byte(nil), out.Bytes()...)
	first, second := swapped[head:head+4+sealed], swapped[head+4+sealed:head+2*(4+sealed)]
	tmp := append([]byte(nil), first...)
	copy(first, second)
	copy(second, tmp)
	r, err := newBackupReader(bytes.NewReader(swapped), gapPass)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, r); !errors.Is(err, ErrBadBackup) {
		t.Fatalf("a backup with its chunks swapped was read: %v", err)
	}
	r, _ = newBackupReader(bytes.NewReader(out.Bytes()), gapPass)
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("the untouched file must read back: %d bytes, %v", len(got), err)
	}
}

// A restore must never write outside the folder it was given, whatever the archive says.
func TestRestoreRefusesPathsOutsideTheFolder(t *testing.T) {
	names := []string{"../out.txt", "a/../../out.txt", "..", "/out.txt"}
	if runtime.GOOS == "windows" {
		names = append(names, `C:../../out.txt`, `C:..\..\out.txt`, `C:out.txt`, `C:\out.txt`, `\\host\share\out.txt`)
	}
	for _, name := range names {
		root := t.TempDir()
		in := filepath.Join(root, "in")
		os.Mkdir(in, 0o700)
		b := sealArchive(t, []*tar.Header{{Name: name, Typeflag: tar.TypeReg}}, "x")
		if n, err := RestoreBackup(bytes.NewReader(b), in, gapPass); err == nil || !strings.Contains(err.Error(), "unsafe path") || n != 0 {
			t.Errorf("%s: %d files, %v; want a refusal that names the path", name, n, err)
		}
		if content(root, "out.txt") != "missing" || content(in, "out.txt") != "missing" {
			t.Errorf("%s: a file was written", name)
		}
	}
	// Links and folders in an archive are passed over: only plain files are written and counted.
	in := t.TempDir()
	b := sealArchive(t, []*tar.Header{
		{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc"},
		{Name: "dir/", Typeflag: tar.TypeDir},
		{Name: "..fine/file.txt", Typeflag: tar.TypeReg},
	}, "ok")
	if n, err := RestoreBackup(bytes.NewReader(b), in, gapPass); err != nil || n != 1 {
		t.Fatalf("restored %d files, %v; want 1", n, err)
	}
	if _, err := os.Lstat(filepath.Join(in, "link")); err == nil {
		t.Error("a link from the archive was made")
	}
	if content(in, "..fine", "file.txt") != "ok" {
		t.Error("a name that only starts with two dots must be restored")
	}
	p := put(t, string(b), t.TempDir(), "b.opb")
	if n, err := VerifyBackup(p, gapPass); err != nil || n != 1 {
		t.Errorf("verify counts %d files, %v; want 1", n, err)
	}
}

func TestBackupHeaderIsChecked(t *testing.T) {
	good := sealArchive(t, []*tar.Header{{Name: "a", Typeflag: tar.TypeReg}}, "x")
	iterAt := len(backupMagic) + 16
	change := func(f func(b []byte) []byte) error {
		_, err := RestoreBackup(bytes.NewReader(f(append([]byte(nil), good...))), t.TempDir(), gapPass)
		return err
	}
	iter := func(n uint32) error {
		return change(func(b []byte) []byte { binary.BigEndian.PutUint32(b[iterAt:], n); return b })
	}
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"another kind of file": {change(func(b []byte) []byte { b[0] = 'X'; return b }), "not an Outpost backup"},
		"cut in the header":    {change(func(b []byte) []byte { return b[:iterAt] }), "not an Outpost backup"},
		"empty":                {change(func(b []byte) []byte { return nil }), "not an Outpost backup"},
		// The count comes from the file: too low is a weakened key, too high ties up the CPU for minutes.
		"999 rounds":           {iter(999), "a header this version cannot read"},
		"5000001 rounds":       {iter(5_000_001), "a header this version cannot read"},
		"1000 rounds":          {iter(1000), ErrBadBackup.Error()}, // allowed, but not this file's key
		"cut before any chunk": {change(func(b []byte) []byte { return b[:iterAt+4] }), ErrBadBackup.Error()},
		"cut inside a length":  {change(func(b []byte) []byte { return b[:iterAt+6] }), ErrBadBackup.Error()},
		"a huge chunk length": {change(func(b []byte) []byte {
			binary.BigEndian.PutUint32(b[iterAt+4:], 0xffffffff)
			return b
		}), ErrBadBackup.Error()},
	} {
		if c.err == nil || !strings.Contains(c.err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, c.err, c.want)
		}
	}
}

// Damage in the middle, at the end or in what the chunks hold fails Verify exactly as it fails a restore.
func TestDamagedBackupNeitherVerifiesNorRestores(t *testing.T) {
	src := t.TempDir()
	noise := make([]byte, 5<<19) // 2.5 MiB that gzip cannot shrink, so the file has several chunks
	x := uint32(1)
	for i := range noise {
		x = x*1664525 + 1013904223
		noise[i] = byte(x >> 24)
	}
	put(t, string(noise), src, "big.bin")
	var buf bytes.Buffer
	if err := WriteBackup(&buf, src, gapPass, false); err != nil {
		t.Fatal(err)
	}
	good := buf.Bytes()
	flip := func(at int) []byte { b := append([]byte(nil), good...); b[at] ^= 1; return b }
	raw := func(plain []byte) []byte {
		var out bytes.Buffer
		w, _ := newBackupWriter(&out, gapPass)
		w.Write(plain)
		w.Close()
		return out.Bytes()
	}
	var gz bytes.Buffer
	g := gzip.NewWriter(&gz)
	g.Write(bytes.Repeat([]byte("not a tar file"), 100))
	g.Close()
	for name, b := range map[string][]byte{
		"a bit in the first chunk":  flip(200),
		"a bit in the second chunk": flip(BackupChunk + 500),
		"a bit in the last byte":    flip(len(good) - 1),
		"the last chunk cut off":    good[:len(backupMagic)+20+2*(4+BackupChunk+16)],
		"no compressed data":        raw([]byte("hello")),
		"no archive inside":         raw(gz.Bytes()),
	} {
		if _, err := RestoreBackup(bytes.NewReader(b), t.TempDir(), gapPass); !errors.Is(err, ErrBadBackup) {
			t.Errorf("%s: restore said %v", name, err)
		}
		if _, err := VerifyBackup(put(t, string(b), t.TempDir(), "b.opb"), gapPass); !errors.Is(err, ErrBadBackup) {
			t.Errorf("%s: verify said %v", name, err)
		}
	}
	if n, err := VerifyBackup(put(t, string(good), t.TempDir(), "b.opb"), gapPass); err != nil || n != 1 {
		t.Errorf("the untouched backup: %d, %v", n, err)
	}
	if _, err := VerifyBackup(filepath.Join(src, "nope.opb"), gapPass); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing file: %v", err)
	}
	if _, err := VerifyBackup(put(t, "plain text, long enough to hold a whole header", t.TempDir(), "b.opb"), gapPass); err == nil {
		t.Error("a text file verified as a backup")
	}
}

// failAfter fails every write once n bytes went through, like a disk that fills up.
type failAfter struct{ n int }

var errFull = errors.New("disk full")

func (f *failAfter) Write(p []byte) (int, error) {
	if f.n < len(p) {
		return 0, errFull
	}
	f.n -= len(p)
	return len(p), nil
}

// A backup that could not be written whole must say so, wherever the disk filled up: a nightly copy that
// reports success and cannot be restored is worse than none.
func TestBackupReportsAFullDisk(t *testing.T) {
	src := t.TempDir()
	noise := make([]byte, 3<<19)
	x := uint32(7)
	for i := range noise {
		x = x*1664525 + 1013904223
		noise[i] = byte(x >> 24)
	}
	put(t, string(noise), src, "big.bin")
	var whole bytes.Buffer
	if err := WriteBackup(&whole, src, gapPass, false); err != nil {
		t.Fatal(err)
	}
	head := len(backupMagic) + 20
	for _, n := range []int{0, head, head + 4, head + 4 + BackupChunk + 16, whole.Len() - 1} {
		if err := WriteBackup(&failAfter{n}, src, gapPass, false); !errors.Is(err, errFull) {
			t.Errorf("disk full after %d of %d bytes: %v", n, whole.Len(), err)
		}
	}
	if err := WriteBackup(io.Discard, filepath.Join(src, "nope"), gapPass, false); err == nil {
		t.Error("a backup of a folder that is not there succeeded")
	}
}

func TestBackupLeavesOutLeftoversAndBackups(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	for _, keep := range []string{"settings.json", ".hidden", "notes.tmp-1", "copies/a.txt", "work/Cargo.lock"} {
		put(t, "x", src, keep)
	}
	for _, skip := range []string{".settings.json.tmp-12", "a.part", "b.tmp", "c.lock", "old.opb", "new.opb.part", "copies/n.opb", "copies/n.opb.part"} {
		put(t, "x", src, skip)
	}
	if err := os.Symlink("settings.json", filepath.Join(src, "link")); err != nil {
		t.Skip("no symlinks here")
	}
	var buf bytes.Buffer
	if err := WriteBackup(&buf, src, gapPass, false); err != nil {
		t.Fatal(err)
	}
	n, err := RestoreBackup(&buf, dst, gapPass)
	if err != nil || n != 5 {
		t.Fatalf("restored %d files, %v; want the 5 that count", n, err)
	}
	for _, keep := range []string{"settings.json", ".hidden", "notes.tmp-1", "copies/a.txt", "work/Cargo.lock"} {
		if content(dst, keep) != "x" {
			t.Errorf("%s is not in the backup", keep)
		}
	}
}

// Folders the backup knows as caches are merged; where one side has a file and the other a folder of the same
// name, the backup wins, and the model record that is replaced is kept aside.
func TestRestoreMergesClashingCacheFolders(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	put(t, "new", src, "models", "m", "model.json")
	put(t, "tree", src, "models", "x", "part", "file")
	put(t, "flat", src, "models", "y")
	var buf bytes.Buffer
	if err := WriteBackup(&buf, src, gapPass, true); err != nil {
		t.Fatal(err)
	}
	put(t, "old", dst, "models", "m", "model.json")
	put(t, "keep", dst, "models", "m", "weights.gguf")
	put(t, "a file", dst, "models", "x", "part")      // a folder in the backup
	put(t, "a tree", dst, "models", "y", "deep", "f") // a file in the backup
	n, aside, err := RestoreStagedChecked(&buf, dst, gapPass, nil)
	if err != nil || n != 3 {
		t.Fatalf("restored %d, %v", n, err)
	}
	for _, c := range [][2]string{
		{content(dst, "models", "m", "model.json"), "new"},
		{content(dst, "models", "m", "weights.gguf"), "keep"},
		{content(dst, "models", "x", "part", "file"), "tree"},
		{content(dst, "models", "y"), "flat"},
		{content(aside, "models", "m", "model.json"), "old"},
	} {
		if c[0] != c[1] {
			t.Errorf("got %q, want %q", c[0], c[1])
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dst, ".restore-*")); len(left) != 0 {
		t.Errorf("the unpacked copy was left behind: %v", left)
	}
}

func TestRestoreCheckStopsBeforeAnythingMoves(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	put(t, "new", src, "settings.json")
	var buf bytes.Buffer
	if err := WriteBackup(&buf, src, gapPass, false); err != nil {
		t.Fatal(err)
	}
	backup := buf.Bytes()
	put(t, "old", dst, "settings.json")
	put(t, "mine", dst, "later.json")
	no := errors.New("made by a newer version")
	n, aside, err := RestoreStagedChecked(bytes.NewReader(backup), dst, gapPass, func(stage string) error {
		if content(stage, "settings.json") != "new" {
			t.Error("the check does not see the unpacked backup")
		}
		return no
	})
	if !errors.Is(err, no) || n != 0 || aside != "" {
		t.Fatalf("a refused restore: %d, %q, %v", n, aside, err)
	}
	if content(dst, "settings.json") != "old" || content(dst, "later.json") != "mine" {
		t.Fatal("a refused restore changed the folder")
	}
	// Into an empty folder nothing is moved aside, and the answer names no folder that is not there.
	empty := t.TempDir()
	if n, aside, err = RestoreStagedChecked(bytes.NewReader(backup), empty, gapPass, nil); err != nil || n != 1 || aside != "" {
		t.Fatalf("restore into an empty folder: %d, %q, %v", n, aside, err)
	}
	if content(empty, "settings.json") != "new" {
		t.Fatal("not restored")
	}
}

// A folder moved to another disk and linked from the data folder is not in the backup, and the backup says so.
func TestBackupNamesLinksThatLeadAway(t *testing.T) {
	src, dst, other := t.TempDir(), t.TempDir(), t.TempDir()
	put(t, "x", src, "settings.json")
	put(t, "x", src, "projects/p1/a.txt")
	put(t, "x", other, "c1.json")
	link := func(to, name string) {
		if err := os.Symlink(to, filepath.Join(src, filepath.FromSlash(name))); err != nil {
			t.Skip("no symlinks here")
		}
	}
	link(other, "chats")
	link(filepath.Join(other, "c1.json"), "projects/p1/away")
	link(filepath.Join(other, "not-mounted"), "tasks")
	link("projects", "inside")
	link(other, "models") // left out of a plain backup anyway
	var buf bytes.Buffer
	err := WriteBackup(&buf, src, gapPass, false)
	var part *IncompleteBackup
	if !errors.As(err, &part) || len(part.Files) != 0 {
		t.Fatalf("got %v", err)
	}
	slices.Sort(part.Links)
	if !slices.Equal(part.Links, []string{"chats", "projects/p1/away", "tasks"}) || !strings.Contains(err.Error(), "chats") {
		t.Errorf("links named: %v (%v)", part.Links, err)
	}
	if n, err := RestoreBackup(&buf, dst, gapPass); err != nil || n != 2 || content(dst, "projects/p1/a.txt") != "x" {
		t.Errorf("restored %d files, %v", n, err)
	}
}
