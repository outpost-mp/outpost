package store

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// Backup and restore (0.7). A backup is a tar.gz of the controller's state,
// encrypted with a passphrase (AES-256-GCM in 1 MiB chunks, key from PBKDF2),
// because secret.key protects the stored Claude API key. File format:
//
//	"OUTPOSTBK1" | salt(16) | iterations(u32) | chunks of: length(u32) ciphertext
//
// Each chunk's nonce is its counter; its additional data is 1 for the final
// chunk, so a truncated file fails to open.

const (
	backupMagic = "OUTPOSTBK1"
	BackupChunk = 1 << 20
	backupIter  = 300000
)

// What a backup holds. Everything in the data folder is included unless it is
// named here, so a new kind of state (chats, groups, templates, pictures) is
// in the backup the day it is added instead of the day someone remembers this
// list. backupBigDirs are downloads that can be fetched again; they are only
// included on request. backupNever is never worth restoring: copies of the
// program, the built-in node's own folder (models and caches), locks, a deploy key written out while a git command uses it,
// what somebody is bringing over from another app.
var (
	backupBigDirs = []string{"models", "runtime", "runtimes", "releases", "toolchains"}
	backupNever   = []string{"agent", "local-node", "node.lock", "controller.lock", "git-keys", "hermes", "openclaw", "imports"}
)

// backupSkipTop reports top-level files that are leftovers of an interrupted
// write (".settings.json.tmp-123" from WriteFileAtomic) or locks. Inside the
// folders nothing is skipped by name: a project's Cargo.lock is the person's file.
func backupSkipTop(name string) bool {
	if strings.HasPrefix(name, ".") && strings.Contains(name, ".tmp-") {
		return true
	}
	for _, suf := range []string{".part", ".tmp", ".lock"} {
		if strings.HasSuffix(name, suf) {
			return true
		}
	}
	return false
}

// isBackupFile reports a backup or a half-written one. A nightly-backup
// folder set inside the data folder must not be swallowed by the next backup.
func isBackupFile(name string) bool {
	return strings.HasSuffix(name, ".opb") || strings.HasSuffix(name, ".opb.part") || strings.HasSuffix(name, ".opb.failed")
}

// backupItems lists the top-level names of dir that go into a backup, files before folders.
func backupItems(dir string, big bool) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	skip := map[string]bool{}
	for _, n := range backupNever {
		skip[n] = true
	}
	if !big {
		for _, n := range backupBigDirs {
			skip[n] = true
		}
	}
	var out, folders []string
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".restore-") || strings.HasPrefix(e.Name(), ".before-restore-") {
			continue // a restore in progress, or what the last restore moved aside
		}
		if strings.HasPrefix(e.Name(), ".inputs-") {
			continue // a project's files packed for one job (job_pack.go): gone when the job has them
		}
		if skip[e.Name()] || (!e.IsDir() && (backupSkipTop(e.Name()) || isBackupFile(e.Name()))) {
			continue
		}
		if e.IsDir() {
			folders = append(folders, e.Name())
		} else {
			out = append(out, e.Name())
		}
	}
	// The files first: accounts, keys, the certificate, settings and nodes are small, and what comes before the damage in a
	// damaged backup can still be restored.
	return append(out, folders...), nil
}

// BackupItems lists the top-level names of dir that a backup holds (big adds the re-downloadable folders).
func BackupItems(dir string, big bool) ([]string, error) { return backupItems(dir, big) }

type chunkWriter struct {
	w   io.Writer
	gcm cipher.AEAD
	buf []byte
	ctr uint64
}

func (c *chunkWriter) nonce() []byte {
	n := make([]byte, c.gcm.NonceSize())
	binary.BigEndian.PutUint64(n[4:], c.ctr)
	return n
}

func (c *chunkWriter) flush(last bool) error {
	ad := []byte{0}
	if last {
		ad[0] = 1
	}
	ct := c.gcm.Seal(nil, c.nonce(), c.buf, ad)
	c.ctr++
	c.buf = c.buf[:0]
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(len(ct)))
	if _, err := c.w.Write(l[:]); err != nil {
		return err
	}
	_, err := c.w.Write(ct)
	return err
}

func (c *chunkWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		k := min(BackupChunk-len(c.buf), len(p))
		c.buf = append(c.buf, p[:k]...)
		p = p[k:]
		if len(c.buf) == BackupChunk {
			if err := c.flush(false); err != nil {
				return 0, err
			}
		}
	}
	return n, nil
}

func (c *chunkWriter) Close() error { return c.flush(true) }

func newBackupWriter(w io.Writer, pass string) (io.WriteCloser, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	key, err := pbkdf2.Key(sha256.New, pass, salt, backupIter, 32)
	if err != nil {
		return nil, err
	}
	blk, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(blk)
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], backupIter)
	if _, err := w.Write(append(append([]byte(backupMagic), salt...), hdr[:]...)); err != nil {
		return nil, err
	}
	return &chunkWriter{w: w, gcm: gcm}, nil
}

type chunkReader struct {
	r    *bufio.Reader
	gcm  cipher.AEAD
	ctr  uint64
	buf  []byte
	last bool
}

// fileWriter remembers a failed write, so that it is not taken for a damaged backup.
type fileWriter struct {
	f   *os.File
	err error
}

func (w *fileWriter) Write(p []byte) (int, error) {
	n, err := w.f.Write(p)
	if err != nil {
		w.err = err
	}
	return n, err
}

var ErrBadBackup = errors.New("wrong passphrase, or the backup is damaged or incomplete: type the passphrase again, then try another copy")

// DamagedBackup is a backup whose passphrase is right and that cannot be read to its end.
type DamagedBackup struct {
	Files int    // whole files before the damage
	Last  string // the last of them
}

func (e *DamagedBackup) Error() string {
	if e.Files == 0 {
		return "the passphrase is right, but the backup is damaged or cut off before the end of its first file: use another copy"
	}
	return fmt.Sprintf("the passphrase is right, but the backup is damaged or cut off after %d files (the last whole one is %s): use another copy", e.Files, e.Last)
}

func (e *DamagedBackup) Is(target error) bool { return target == ErrBadBackup }

// IncompleteBackup is returned with a backup that was written to its end without some files, because they could not be read.
// or are behind a link that leads out of the data folder.
type IncompleteBackup struct{ Files, Links []string }

func (e *IncompleteBackup) Error() string {
	some := func(names []string) string {
		show := strings.Join(names[:min(len(names), 5)], ", ")
		if n := len(names) - 5; n > 0 {
			show += fmt.Sprintf(" and %d more", n)
		}
		return show
	}
	var out []string
	if len(e.Files) > 0 {
		out = append(out, "it was made without what could not be read: "+some(e.Files)+". Check the disk and the permissions in the controller's data folder")
	}
	if len(e.Links) > 0 {
		out = append(out, "it was made without what is behind these links in the controller's data folder: "+some(e.Links)+". A backup does not follow links: move what they point to back into the data folder, or back it up yourself")
	}
	return strings.Join(out, ". Also, ")
}

// linkedAway reports a link (on Windows also a junction or a mounted drive) that leads out of dir. What a link inside
// dir points to is in the backup under its own name.
func linkedAway(dir, p string, d fs.DirEntry) bool {
	if d.Type()&fs.ModeSymlink == 0 {
		return d.Type()&fs.ModeIrregular != 0
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return true
	}
	to, err := filepath.EvalSymlinks(p)
	if err != nil {
		return true // its disk may be missing right now
	}
	rel, err := filepath.Rel(root, to)
	return err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (c *chunkReader) Read(p []byte) (int, error) {
	for len(c.buf) == 0 {
		if c.last {
			return 0, io.EOF
		}
		var l [4]byte
		if _, err := io.ReadFull(c.r, l[:]); err != nil {
			return 0, ErrBadBackup
		}
		n := binary.BigEndian.Uint32(l[:])
		if n > BackupChunk+64 {
			return 0, ErrBadBackup
		}
		ct := make([]byte, n)
		if _, err := io.ReadFull(c.r, ct); err != nil {
			return 0, ErrBadBackup
		}
		nonce := make([]byte, c.gcm.NonceSize())
		binary.BigEndian.PutUint64(nonce[4:], c.ctr)
		pt, err := c.gcm.Open(nil, nonce, ct, []byte{0})
		if err != nil {
			// maybe the final chunk
			if pt, err = c.gcm.Open(nil, nonce, ct, []byte{1}); err != nil {
				return 0, ErrBadBackup
			}
			c.last = true
		}
		c.ctr++
		c.buf = pt
	}
	n := copy(p, c.buf)
	c.buf = c.buf[n:]
	return n, nil
}

func newBackupReader(r io.Reader, pass string) (*chunkReader, error) {
	br := bufio.NewReader(r)
	hdr := make([]byte, len(backupMagic)+16+4)
	if _, err := io.ReadFull(br, hdr); err != nil || string(hdr[:len(backupMagic)]) != backupMagic {
		return nil, errors.New("this is not an Outpost backup: pick a file made under Settings → Storage and backup")
	}
	salt := hdr[len(backupMagic) : len(backupMagic)+16]
	iter := int(binary.BigEndian.Uint32(hdr[len(backupMagic)+16:]))
	if iter < 1000 || iter > 5_000_000 {
		return nil, errors.New("this backup has a header this version cannot read: use the Outpost version that made it, or a newer one")
	}
	key, err := pbkdf2.Key(sha256.New, pass, salt, iter, 32)
	if err != nil {
		return nil, err
	}
	blk, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(blk)
	return &chunkReader{r: br, gcm: gcm}, nil
}

// bad says what is wrong with a backup that cannot be read further: only a first chunk that does not open can be the passphrase.
func (c *chunkReader) bad(files int, last string) error {
	if c.ctr == 0 {
		return ErrBadBackup
	}
	return &DamagedBackup{Files: files, Last: last}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// spareCopy reports the second copy of a chat whose first is whole: chats can be most of a backup, and twice of each is no use.
func spareCopy(top, p string) bool {
	main, ok := strings.CutSuffix(p, ".bak")
	if top != "chats" || !ok || !strings.HasSuffix(main, ".json") {
		return false
	}
	b, err := os.ReadFile(main)
	return err == nil && json.Valid(b)
}

// addBackupFile adds the file at p (under dir) to the archive. The file is
// opened before its header is written, so one that vanished since the walk
// listed it (a chat or task deleted meanwhile, a temp file renamed away) is
// skipped instead of failing the backup after a header with no content. bad reports a file that is there and
// could not be read: one of those must not be the end of all backups.
func addBackupFile(tw *tar.Writer, dir, p string) (bad bool, err error) {
	f, err := os.Open(p)
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist), nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return true, nil
	}
	if !info.Mode().IsRegular() {
		return false, nil
	}
	in := &fileReader{f: f}
	head := bufio.NewReader(io.LimitReader(in, info.Size()))
	if _, _ = head.Peek(1); in.err != nil {
		return true, nil // not even its start: leave it out, rather than put zeros in its place
	}
	name, _ := filepath.Rel(dir, p)
	// Only whether its owner may run it is kept of a file's permissions: a project's scripts must come back as
	// programs, or git sees every one of them as changed after a restore.
	h := &tar.Header{Name: filepath.ToSlash(name), Mode: 0o600 | int64(info.Mode().Perm()&0o100), Size: info.Size(), ModTime: info.ModTime()}
	if err := tw.WriteHeader(h); err != nil {
		return false, err
	}
	// Exactly Size bytes: a file that grows while it is read (audit.log,
	// a chat being answered) must not fail the whole backup with
	// "write too long", and one that shrinks is padded so the archive
	// stays readable.
	n, err := io.Copy(tw, head)
	if (err == nil || err == in.err) && n < h.Size {
		_, err = io.CopyN(tw, zeroReader{}, h.Size-n)
	}
	return in.err != nil, err
}

// fileReader remembers a failed read, so that it is not taken for a failed write of the backup.
type fileReader struct {
	f   *os.File
	err error
}

func (r *fileReader) Read(p []byte) (int, error) {
	n, err := r.f.Read(p)
	if err != nil && err != io.EOF {
		r.err = err
	}
	return n, err
}

// WriteBackup writes the encrypted archive of dir to w. An *IncompleteBackup error means that it is written and good, except
// for the files named there.
func WriteBackup(w io.Writer, dir, pass string, big bool) error {
	ew, err := newBackupWriter(w, pass)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(ew)
	tw := tar.NewWriter(gz)
	var unread, links []string
	add := func(rel string) error {
		return filepath.WalkDir(filepath.Join(dir, rel), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					r, _ := filepath.Rel(dir, p)
					unread = append(unread, filepath.ToSlash(r))
				}
				return nil
			}
			if linkedAway(dir, p, d) {
				r, _ := filepath.Rel(dir, p)
				links = append(links, filepath.ToSlash(r))
				return nil
			}
			if !d.Type().IsRegular() || isBackupFile(d.Name()) || spareCopy(rel, p) {
				return nil
			}
			bad, err := addBackupFile(tw, dir, p)
			if bad {
				r, _ := filepath.Rel(dir, p)
				unread = append(unread, filepath.ToSlash(r))
			}
			return err
		})
	}
	items, err := backupItems(dir, big)
	if err != nil {
		return err
	}
	for _, it := range items {
		if err := add(it); err != nil {
			return err
		}
	}
	if !big {
		// The model files are left out, but each model's small record (which repository, which files, how it is
		// stored) goes in, so a restored controller still lists its models and can fetch them again.
		if subs, err := os.ReadDir(filepath.Join(dir, "models")); err == nil {
			for _, d := range subs {
				if d.IsDir() {
					if err := add(filepath.Join("models", d.Name(), "model.json")); err != nil {
						return err
					}
				}
			}
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if err := ew.Close(); err != nil {
		return err
	}
	if len(unread)+len(links) > 0 {
		return &IncompleteBackup{Files: unread, Links: links}
	}
	return nil
}

// RestoreBackup unpacks an archive into dir, refusing paths outside it. With a *DamagedBackup error the files before the damage are there.
func RestoreBackup(r io.Reader, dir, pass string) (int, error) {
	dr, err := newBackupReader(r, pass)
	if err != nil {
		return 0, err
	}
	gz, err := gzip.NewReader(dr)
	if err != nil {
		return 0, dr.bad(0, "")
	}
	tr := tar.NewReader(gz)
	n, last := 0, ""
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return n, dr.bad(n, last)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		clean := filepath.Clean(filepath.FromSlash(h.Name))
		// IsAbs alone lets two kinds of path pass on Windows: "/x", which has no drive, and "C:../x", whose ".." is
		// counted from inside the drive's name and climbs out of dir.
		if filepath.IsAbs(clean) || filepath.VolumeName(clean) != "" || strings.HasPrefix(clean, string(filepath.Separator)) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return n, fmt.Errorf("unsafe path in backup: %s", h.Name)
		}
		// What no backup holds (backupNever) is not taken from a file that claims to be one: the controller
		// starts programs from there. In any spelling of capitals, for disks that do not tell them apart.
		// Windows drops dots and blanks at the end of a name, and reads what follows a colon as a part of the same file.
		top, _, _ := strings.Cut(clean, string(filepath.Separator))
		if runtime.GOOS == "windows" {
			top, _, _ = strings.Cut(top, ":")
			if strings.Contains(top, "~") { // may be the short name of such a folder (LOCAL-~1); Outpost has no such name of its own
				continue
			}
		}
		if slices.ContainsFunc(backupNever, func(n string) bool { return strings.EqualFold(n, strings.TrimRight(top, ". ")) }) {
			continue
		}
		dst := filepath.Join(dir, clean)
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return n, err
		}
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600|os.FileMode(h.Mode&0o100))
		if err != nil {
			return n, err
		}
		out := &fileWriter{f: f}
		_, err = io.Copy(out, tr)
		if cerr := f.Close(); out.err == nil {
			out.err = cerr
		}
		if out.err != nil {
			return n, out.err // this machine's disk, not the backup
		}
		if err != nil {
			os.Remove(dst) // the start of a file is worse than none
			return n, dr.bad(n, last)
		}
		n, last = n+1, h.Name
	}
	// Drain so the final-chunk check runs: a truncated file must not pass.
	if _, err := io.Copy(io.Discard, dr); err != nil {
		return n, dr.bad(n, last)
	}
	return n, nil
}

// VerifyBackup decrypts and reads a whole backup without writing anything,
// returning how many files it holds. A wrong passphrase, a cut-off file or a
// damaged chunk fails the same way a restore would.
func VerifyBackup(path, pass string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	dr, err := newBackupReader(f, pass)
	if err != nil {
		return 0, err
	}
	gz, err := gzip.NewReader(dr)
	if err != nil {
		return 0, dr.bad(0, "")
	}
	tr := tar.NewReader(gz)
	n, last := 0, ""
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return n, dr.bad(n, last)
		}
		if _, err := io.Copy(io.Discard, tr); err != nil {
			return n, dr.bad(n, last)
		}
		if h.Typeflag == tar.TypeReg {
			n, last = n+1, h.Name
		}
	}
	if _, err := io.Copy(io.Discard, dr); err != nil {
		return n, dr.bad(n, last)
	}
	return n, nil
}

// ReadBackupEntry returns the start (up to 4 KB) of one file at the top of a backup, reading no further than to it.
func ReadBackupEntry(path, pass, name string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	dr, err := newBackupReader(f, pass)
	if err != nil {
		return nil, err
	}
	gz, err := gzip.NewReader(dr)
	if err != nil {
		return nil, dr.bad(0, "")
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil, os.ErrNotExist
		}
		if err != nil {
			return nil, dr.bad(0, "")
		}
		if h.Name == name && h.Typeflag == tar.TypeReg {
			return io.ReadAll(io.LimitReader(tr, 4096))
		}
	}
}
