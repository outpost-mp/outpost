package main

// Tar archives (.tar, .tar.gz/.tgz, .tar.bz2/.tbz2) and single gzip files (.gz: a log or document compressed on
// its own) are read like a .zip (archiveText in docextract_more.go), with the standard library.

import (
	"archive/tar"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
)

const (
	maxTarEntries = 100_000  // entries walked in one tar
	maxGunzip     = 64 << 20 // one gzip-compressed file, unpacked
)

// maxTarWalk is the bytes of tar stream walked (unpacked) to list an archive: a gzip bomb stops here (a var for tests).
var maxTarWalk int64 = 512 << 20

// archiveKindOf finds the double extensions path.Ext cannot see.
func archiveKindOf(name string) string {
	n := strings.ToLower(name)
	switch {
	case strings.HasSuffix(n, ".tar.gz"):
		return "tgz"
	case strings.HasSuffix(n, ".tar.bz2"):
		return "tbz"
	}
	return ""
}

// countingReader counts the bytes read through it and stops at limit.
type countingReader struct {
	r     io.Reader
	n     int64
	limit int64
}

var errTarWalkLimit = errors.New("walk limit")

func (c *countingReader) Read(p []byte) (int, error) {
	if c.n >= c.limit {
		return 0, errTarWalkLimit
	}
	if int64(len(p)) > c.limit-c.n {
		p = p[:c.limit-c.n]
	}
	k, err := c.r.Read(p)
	c.n += int64(k)
	return k, err
}

// walkTar calls each for every regular file of a tar stream (folders, links and devices are left out) until
// each returns false. entries counts what was walked; walkErr says why it stopped early.
func walkTar(data []byte, kind string, each archiveEach) (entries int, walkErr, err error) {
	var r io.Reader = bytes.NewReader(data)
	switch kind {
	case "tgz":
		z, err := gzip.NewReader(r)
		if err != nil {
			return 0, nil, errors.New("not a gzip-compressed tar archive")
		}
		defer z.Close()
		r = z
	case "tbz":
		r = bzip2.NewReader(r)
	}
	cr := &countingReader{r: r, limit: maxTarWalk}
	tr := tar.NewReader(cr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return entries, nil, nil
		}
		if err != nil {
			return entries, err, nil
		}
		if entries++; entries > maxTarEntries {
			return entries, errTarWalkLimit, nil
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeRegA { // folders, links, devices
			continue
		}
		name := strings.TrimPrefix(h.Name, "./")
		if !each(name, h.Size, func(limit int) ([]byte, bool, error) {
			b, err := io.ReadAll(io.LimitReader(tr, int64(limit)+1))
			if err != nil {
				return nil, false, err
			}
			if len(b) > limit {
				return b[:limit], false, nil
			}
			return b, true, nil
		}) {
			return entries, nil, nil
		}
	}
}

func tarText(data []byte, kind string) (string, int, error) {
	var walkErr, openErr error
	entries := 0
	text, n, err := archiveText("archive", func(each archiveEach) {
		entries, walkErr, openErr = walkTar(data, kind, each)
	})
	if openErr != nil {
		return "", 0, openErr
	}
	if err != nil {
		return "", 0, err
	}
	if walkErr != nil {
		if n == 0 && entries <= 1 {
			return "", 0, errors.New("not a tar archive, or a damaged one")
		}
		if errors.Is(walkErr, errTarWalkLimit) {
			text += "\n(The archive is larger than Outpost walks; the listing stops here.)\n"
		} else {
			text += "\n(The archive is damaged or cut off here; the listing stops.)\n"
		}
	}
	return text, n, nil
}

// gunzipText reads a single gzip-compressed file (.gz) as the file inside: name without ".gz". The file inside
// must be a document or text kind that is not itself compressed or an archive.
func gunzipText(name string, data []byte, maxText int) (string, error) {
	inner := strings.TrimSuffix(path.Base(name), path.Ext(name))
	z, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return "", errors.New("not a gzip file")
	}
	defer z.Close()
	if z.Name != "" && path.Ext(inner) == "" { // "notes.gz" made by gzip -N keeps the original name
		inner = path.Base(z.Name)
	}
	k := docKind(inner)
	if archiveKinds[k] || (k == "" && !isTextFile(inner)) {
		return "", fmt.Errorf("%s holds %s, which is not a document or text file that is read", name, inner)
	}
	body, err := io.ReadAll(io.LimitReader(z, maxGunzip+1))
	if err != nil {
		return "", fmt.Errorf("%s could not be unpacked: %v", name, err)
	}
	cut := ""
	if len(body) > maxGunzip {
		body, cut = body[:maxGunzip], "\n…(cut: the file is longer)"
		if k != "" {
			return "", fmt.Errorf("%s unpacks to more than %d MB", name, maxGunzip>>20)
		}
	}
	text, _, err := extractDocumentMax(inner, body, maxGunzip, maxText)
	if err != nil {
		return "", err
	}
	return "[file " + inner + "]\n" + text + cut, nil
}
