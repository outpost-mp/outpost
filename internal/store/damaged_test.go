package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readsBack(t *testing.T, p, want string) {
	t.Helper()
	if b, err := os.ReadFile(p); err != nil || string(b) != want {
		t.Errorf("%s holds %q (%v), want %q", filepath.Base(p), b, err, want)
	}
}

func TestReadState(t *testing.T) {
	var v struct{ V int }
	parse := func(b []byte) error { v.V = 0; return json.Unmarshal(b, &v) }
	for name, tc := range map[string]struct {
		main, bak string // "-" for no file
		want      int
		st        StateRead
		err       error // os.ErrInvalid: any
		bad       string
	}{
		"good":               {`{"v":1}`, `{"v":2}`, 1, StateRead{}, nil, "-"},
		"good, no copy":      {`{"v":1}`, "-", 1, StateRead{}, nil, "-"},
		"damaged":            {`{"v":`, `{"v":2}`, 2, StateRead{UsedBackup: true, Kept: ".damaged"}, nil, `{"v":`},
		"empty":              {``, `{"v":2}`, 2, StateRead{UsedBackup: true}, nil, "-"},
		"missing":            {"-", `{"v":2}`, 2, StateRead{UsedBackup: true, Missing: true}, nil, "-"},
		"both damaged":       {`{"v":`, `x`, 0, StateRead{}, ErrBothDamaged, "-"},
		"damaged, no copy":   {`{"v":`, "-", 0, StateRead{}, os.ErrInvalid, "-"},
		"missing, bad copy":  {"-", `x`, 0, StateRead{Missing: true}, ErrBothDamaged, "-"},
		"neither file there": {"-", "-", 0, StateRead{Missing: true}, os.ErrNotExist, "-"},
	} {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "s.json")
			for f, s := range map[string]string{p: tc.main, p + ".bak": tc.bak} {
				if s != "-" {
					os.WriteFile(f, []byte(s), 0o600)
				}
			}
			v.V = 0
			st, err := ReadState(p, parse)
			if st.Kept != "" {
				st.Kept = strings.TrimPrefix(st.Kept, p)
			}
			if (err == nil) != (tc.err == nil) || (tc.err != nil && tc.err != os.ErrInvalid && !errors.Is(err, tc.err)) || st != tc.st {
				t.Fatalf("%+v, %v", st, err)
			}
			if err != nil { // left as they are, for whoever repairs them
				if tc.main != "-" {
					readsBack(t, p, tc.main)
				}
				return
			}
			if v.V != tc.want {
				t.Errorf("read %d", v.V)
			}
			if st.UsedBackup {
				readsBack(t, p, tc.bak)
			}
			if tc.bad != "-" {
				readsBack(t, p+".damaged", tc.bad)
			} else if _, err := os.Stat(p + ".damaged"); err == nil {
				t.Error("a kept file for nothing")
			}
		})
	}
}

// A second damaged file does not take the place of the first, and the same one is not kept twice.
func TestKeepBadKeepsEach(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.json")
	for _, s := range []string{"one", "one", "two"} {
		os.WriteFile(p, []byte(s), 0o600)
		if kept, err := KeepBad(p); err != nil {
			t.Fatal(err)
		} else {
			readsBack(t, kept, s)
		}
	}
	if m, _ := filepath.Glob(p + ".bad*"); len(m) != 2 {
		t.Errorf("kept %v", m)
	}
	readsBack(t, p+".bad", "one")

	// With only a damaged copy left, that is what is kept, and it is out of the way of the next start.
	q := filepath.Join(t.TempDir(), "s.json")
	os.WriteFile(q+".bak", []byte("x"), 0o600)
	if kept, err := KeepBad(q); err != nil || kept != q+".bad" {
		t.Fatalf("%q %v", kept, err)
	}
	readsBack(t, q+".bad", "x")
	if _, err := os.Stat(q + ".bak"); err == nil {
		t.Error("the damaged copy is still there")
	}
}

func TestWriteFileAtomicTwice(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.json")
	for _, s := range []string{"a secret", "none"} {
		if err := WriteFileAtomicTwice(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	readsBack(t, p, "none")
	readsBack(t, p+".bak", "none")
}

// A backup of several chunks: damaged in the middle, it says that the passphrase is right and which file was the last whole
// one, and a partial restore brings back everything before the damage and nothing half.
func TestDamagedBackupPartial(t *testing.T) {
	src := t.TempDir()
	big := make([]byte, 3<<20)
	rand.New(rand.NewSource(1)).Read(big)
	for f, b := range map[string][]byte{"users.json": []byte("[]"), "secret.key": []byte("k"), "chats/a.json": []byte("{}"), "chats/a.json.bak": []byte("{}"),
		"chats/b.json": []byte("{"), "chats/b.json.bak": []byte("{}"), "projects/p/big.bin": big, "tasks/t/task.json": []byte("{}")} {
		os.MkdirAll(filepath.Dir(filepath.Join(src, f)), 0o700)
		os.WriteFile(filepath.Join(src, f), b, 0o600)
	}
	var buf bytes.Buffer
	if err := WriteBackup(&buf, src, "correct horse", false); err != nil {
		t.Fatal(err)
	}
	whole := t.TempDir()
	if n, err := RestoreBackup(bytes.NewReader(buf.Bytes()), whole, "correct horse"); err != nil || n != 7 {
		t.Fatalf("%d files, %v", n, err)
	}
	if _, err := os.Stat(filepath.Join(whole, "chats", "a.json.bak")); err == nil {
		t.Error("the second copy of a good chat is in the backup")
	}
	readsBack(t, filepath.Join(whole, "chats", "b.json.bak"), "{}") // the only good one

	flipped := bytes.Clone(buf.Bytes())
	flipped[len(flipped)/2] ^= 1
	for name, b := range map[string][]byte{"flipped": flipped, "cut": buf.Bytes()[:buf.Len()/2]} {
		dst := t.TempDir()
		var d *DamagedBackup
		if n, _, err := RestoreStagedChecked(bytes.NewReader(b), dst, "correct horse", nil); n != 0 || !errors.As(err, &d) || d.Files != 5 || d.Last != "chats/b.json.bak" {
			t.Fatalf("%s: %d, %v", name, n, err)
		}
		if es, _ := os.ReadDir(dst); len(es) != 0 {
			t.Fatalf("%s: left %v", name, es)
		}
		n, _, err := RestoreStagedPartial(bytes.NewReader(b), dst, "correct horse", nil)
		if n != 5 || !errors.As(err, &d) {
			t.Fatalf("%s: %d, %v", name, n, err)
		}
		readsBack(t, filepath.Join(dst, "secret.key"), "k")
		if _, err := os.Stat(filepath.Join(dst, "projects", "p", "big.bin")); err == nil {
			t.Errorf("%s: half a file was restored", name)
		}
	}
	if _, _, err := RestoreStagedPartial(bytes.NewReader(buf.Bytes()), t.TempDir(), "wrong horse", nil); err != ErrBadBackup {
		t.Errorf("a wrong passphrase: %v", err)
	}
}

func TestBackupGoesOnWithoutAnUnreadableFile(t *testing.T) {
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "a.json"), []byte("a"), 0o000)
	os.WriteFile(filepath.Join(src, "b.json"), []byte("b"), 0o600)
	if _, err := os.ReadFile(filepath.Join(src, "a.json")); err == nil {
		t.Skip("this account may read everything (testing/damage_drill.py --backup checks it)")
	}
	var buf bytes.Buffer
	var part *IncompleteBackup
	if err := WriteBackup(&buf, src, "correct horse", false); !errors.As(err, &part) || len(part.Files) != 1 || part.Files[0] != "a.json" {
		t.Fatalf("%v", err)
	}
	if n, err := RestoreBackup(&buf, t.TempDir(), "correct horse"); err != nil || n != 1 {
		t.Fatalf("%d, %v", n, err)
	}
}
