package main

// A project's files on their way to the node that runs its tests, build or commands. A few small files travel inside
// the job message itself. Everything past jobInlineMax goes beside it, over HTTPS: big files one by one, and the small
// ones together in one compressed archive, because one message with a whole big project in it was cut off by the time
// limit for sending (30 s) or the largest message a node reads (256 MB), and took the node's connection down with it.
// A node that cannot unpack the archive yet fetches the small files one by one too: slower, but it works.

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path"
	"path/filepath"
	"slices"
)

const (
	jobInlineMax   = 8 << 20 // small files sent inside the job message, together
	jobPackMin     = 16      // fewer files than this are not worth an archive
	featInputsPack = "inputs.pack"
	jobPackName    = ".outpost-inputs.tar.gz"
)

// packInputs replaces the small files the node would fetch one by one with one archive of them. done removes it again.
// When nothing is worth packing, or packing fails, the inputs come back as they were.
func (c *Controller) packInputs(ctx context.Context, nodeID string, inputs []FileEntry, srcs map[string]string) (_ []FileEntry, _ map[string]string, done func()) {
	small := func(f FileEntry) bool { return f.Blob && f.Bytes <= maxRepoFileSize && srcs[f.Path] != "" }
	n := 0
	for _, f := range inputs {
		if small(f) {
			n++
		}
		if f.Path == jobPackName {
			return inputs, srcs, func() {}
		}
	}
	c.mu.Lock()
	rec := c.nodes[nodeID]
	can := rec != nil && rec.Hello != nil && slices.Contains(rec.Hello.Features, featInputsPack)
	c.mu.Unlock()
	if !can || n < jobPackMin {
		return inputs, srcs, func() {}
	}
	tmp, err := os.MkdirTemp(c.dataDir, ".inputs-")
	if err != nil {
		log.Printf("jobs: the project's files are sent one by one: %v", explainErr(err))
		return inputs, srcs, func() {}
	}
	pack := FileEntry{Path: jobPackName, Mode: "0644", Blob: true, Extract: true}
	file := filepath.Join(tmp, "inputs.tar.gz")
	rest, from := []FileEntry{pack}, map[string]string{jobPackName: file}
	var in []FileEntry
	for _, f := range inputs {
		if small(f) {
			in = append(in, f)
			continue
		}
		rest = append(rest, f)
		if p := srcs[f.Path]; p != "" {
			from[f.Path] = p
		}
	}
	err = writePack(ctx, file, in, srcs)
	if err == nil {
		rest[0].SHA256, err = hashFile(file)
	}
	if err == nil {
		var st os.FileInfo
		if st, err = os.Stat(file); err == nil {
			rest[0].Bytes = st.Size()
		}
	}
	if err != nil {
		os.RemoveAll(tmp)
		if ctx.Err() == nil {
			log.Printf("jobs: the project's files are sent one by one: %v", explainErr(err))
		}
		return inputs, srcs, func() {}
	}
	return rest, from, func() { os.RemoveAll(tmp) }
}

func writePack(ctx context.Context, file string, files []FileEntry, srcs map[string]string) error {
	out, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	zw, _ := gzip.NewWriterLevel(out, gzip.BestSpeed)
	tw := tar.NewWriter(zw)
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		data, err := os.ReadFile(srcs[f.Path])
		if errors.Is(err, os.ErrNotExist) {
			continue // deleted meanwhile
		}
		if err != nil {
			return err
		}
		mode := int64(0o644)
		if f.Mode == execMode {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: f.Path, Size: int64(len(data)), Mode: mode}); err != nil {
			return err
		}
		if _, err := tw.Write(data); err != nil {
			return err
		}
	}
	return errors.Join(tw.Close(), zw.Close(), out.Close())
}

// unpackInputs puts the files of an archive from packInputs into the job's workspace, and removes the archive. limit is how many bytes they may be together.
func unpackInputs(dir, file string, limit int64) (int64, *ErrInfo) {
	f, err := os.Open(file)
	if err != nil {
		return 0, errf("disk_full", true, "%v", err)
	}
	defer os.Remove(file)
	defer f.Close()
	bad := func(err error) *ErrInfo {
		return errf("bad_request", true, "the project's files arrived damaged: %v: try again", err)
	}
	zr, err := gzip.NewReader(f)
	if err != nil {
		return 0, bad(err)
	}
	var total int64
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return total, nil
		}
		if err != nil {
			return total, bad(err)
		}
		if h.Typeflag != tar.TypeReg || path.Clean(h.Name) != h.Name {
			return total, bad(fmt.Errorf("unexpected entry %q", h.Name))
		}
		if h.Size > limit-total {
			return total, errf("too_large", false, "the input files are larger than %d bytes together: remove big files from the project or task", int64(maxJobFiles))
		}
		total += h.Size
		p, err := safeJoin(dir, h.Name)
		if err != nil {
			return total, err.(*ErrInfo)
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return total, errf("disk_full", true, "%v", err)
		}
		out, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return total, errf("disk_full", true, "%v", err)
		}
		_, err = io.Copy(out, tr)
		if cerr := out.Close(); err == nil && cerr != nil {
			return total, errf("disk_full", true, "%v", cerr)
		}
		if err != nil {
			var pe *os.PathError
			if errors.As(err, &pe) {
				return total, errf("disk_full", true, "%v", err)
			}
			return total, bad(err)
		}
		if h.Mode == 0o755 { // and no other bits
			if err := os.Chmod(p, 0o755); err != nil {
				return total, errf("disk_full", true, "%v", err)
			}
		}
	}
}

// dropOldPacks removes the archives that a crash or a power cut left behind.
func (c *Controller) dropOldPacks() {
	old, _ := filepath.Glob(filepath.Join(c.dataDir, ".inputs-*"))
	for _, d := range old {
		os.RemoveAll(d)
	}
}
