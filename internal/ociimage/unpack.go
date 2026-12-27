package ociimage

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
)

const (
	maxUnpacked = 24 << 30
	maxEntries  = 2_000_000
	maxLinks    = 40 // links followed for one path
)

// Unpack lays the layers over each other in dir, which must be empty. The result is for running with dir as the root
// folder, by an account that owns none of it: every file belongs to whoever unpacks, everyone may read, nothing is
// set-id, and device files are left out.
//
// A layer is an archive from the internet. Links in it are followed the way they would be with dir as the root, and
// every file operation goes through os.Root, so nothing outside dir is touched whatever the archive says.
func Unpack(ctx context.Context, layers []string, dir string, progress func(layer int)) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	u := &unpacker{root: root, room: maxUnpacked, left: maxEntries}
	for i, l := range layers {
		if err := u.layer(ctx, l); err != nil {
			return fmt.Errorf("unpack part %d of %d: %w", i+1, len(layers), err)
		}
		progress(i + 1)
	}
	return nil
}

type unpacker struct {
	root *os.Root
	room int64
	left int
	mine map[string]bool // what this layer wrote
}

func (u *unpacker) layer(ctx context.Context, name string) error {
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	u.mine = map[string]bool{}
	t := tar.NewReader(z)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := t.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if u.left--; u.left < 0 {
			return errors.New("too many files")
		}
		if err := u.entry(h, t); err != nil {
			return fmt.Errorf("%q: %w", h.Name, err)
		}
	}
}

func (u *unpacker) entry(h *tar.Header, r io.Reader) error {
	p := strings.TrimPrefix(path.Clean("/"+h.Name), "/")
	if p == "" {
		return nil
	}
	parent, err := u.dir(path.Dir(p), true)
	if err != nil {
		return err
	}
	base := path.Base(p)
	at := path.Join(parent, base)
	if gone, ok := strings.CutPrefix(base, ".wh."); ok {
		if gone == ".wh..opq" {
			return u.clear(parent)
		}
		if gone == "" || gone == "." || gone == ".." {
			return errors.New("not a name")
		}
		if u.mine[path.Join(parent, gone)] { // it speaks of the layers below
			return nil
		}
		return u.root.RemoveAll(path.Join(parent, gone))
	}
	old, oldErr := u.root.Lstat(at)
	if h.Typeflag == tar.TypeDir {
		if oldErr == nil && !old.IsDir() {
			if old.Mode()&fs.ModeSymlink != 0 { // a folder over a link to a folder: the link stays, as Docker does it
				if _, err := u.dir(p, false); err == nil {
					return nil
				}
			}
			if err := u.root.Remove(at); err != nil {
				return err
			}
			oldErr = fs.ErrNotExist
		}
		if oldErr != nil {
			if err := u.root.Mkdir(at, 0o755); err != nil {
				return err
			}
		}
		u.mine[at] = true
		return u.root.Chmod(at, 0o755)
	}
	if oldErr == nil {
		if err := u.root.RemoveAll(at); err != nil {
			return err
		}
	}
	u.mine[at] = true
	switch h.Typeflag {
	case tar.TypeReg:
		mode := fs.FileMode(0o644)
		if h.FileInfo().Mode()&0o111 != 0 {
			mode = 0o755
		}
		if u.room -= h.Size; u.room < 0 {
			return errors.New("the image is too large when unpacked")
		}
		f, err := u.root.OpenFile(at, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, r)
		if err = errors.Join(err, f.Chmod(mode), f.Close()); err != nil {
			return err
		}
		return u.root.Chtimes(at, h.ModTime, h.ModTime) // Python compares it with its compiled files
	case tar.TypeSymlink:
		if h.Linkname == "" || strings.ContainsRune(h.Linkname, 0) {
			return errors.New("a link to nothing")
		}
		return u.root.Symlink(h.Linkname, at)
	case tar.TypeLink:
		q := strings.TrimPrefix(path.Clean("/"+h.Linkname), "/")
		from, err := u.dir(path.Dir(q), false)
		if err != nil {
			return err
		}
		return u.root.Link(path.Join(from, path.Base(q)), at)
	}
	return nil // devices, pipes: nothing the program needs
}

// clear empties a folder of what the layers below put there.
func (u *unpacker) clear(dir string) error {
	f, err := u.root.Open(dir)
	if err != nil {
		return err
	}
	names, err := f.Readdirnames(-1)
	f.Close()
	if err != nil {
		return err
	}
	for _, n := range names {
		if at := path.Join(dir, n); !u.mine[at] {
			if err := u.root.RemoveAll(at); err != nil {
				return err
			}
		}
	}
	return nil
}

// dir finds the real folder behind p, following links as if root were "/", and makes missing ones when asked.
func (u *unpacker) dir(p string, make bool) (string, error) {
	at, todo, links := ".", strings.Split(p, "/"), 0
	for len(todo) > 0 {
		n := todo[0]
		todo = todo[1:]
		switch n {
		case "", ".":
			continue
		case "..":
			at = path.Dir(at) // "." stays "."
			continue
		}
		next := path.Join(at, n)
		st, err := u.root.Lstat(next)
		if errors.Is(err, fs.ErrNotExist) && make {
			if err := u.root.Mkdir(next, 0o755); err != nil {
				return "", err
			}
			at = next
			continue
		}
		if err != nil {
			return "", err
		}
		if st.Mode()&fs.ModeSymlink != 0 {
			if links++; links > maxLinks {
				return "", errors.New("links that lead in a circle")
			}
			to, err := u.root.Readlink(next)
			if err != nil {
				return "", err
			}
			if strings.HasPrefix(to, "/") {
				at = "."
			}
			todo = append(strings.Split(to, "/"), todo...)
			continue
		}
		if !st.IsDir() {
			return "", fmt.Errorf("%s is not a folder", next)
		}
		at = next
	}
	return at, nil
}
