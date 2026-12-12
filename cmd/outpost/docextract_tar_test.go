package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"io"
	"strings"
	"testing"
	"time"
)

type tarFile struct {
	name string
	body []byte
	typ  byte
}

func testTar(files []tarFile) []byte {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, f := range files {
		typ := f.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Name: f.name, Typeflag: typ, Mode: 0o644, Size: int64(len(f.body))}
		if typ != tar.TypeReg {
			h.Size = 0
			h.Linkname = "x"
		}
		tw.WriteHeader(h)
		if typ == tar.TypeReg {
			tw.Write(f.body)
		}
	}
	tw.Close()
	return b.Bytes()
}

func gz(data []byte, name string) []byte {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	z.Name = name
	z.Write(data)
	z.Close()
	return b.Bytes()
}

func TestTarText(t *testing.T) {
	files := []tarFile{
		{name: "./app/README.md", body: []byte("# App\nThe deploy port is 7311.\n")},
		{name: "app/docs/spec.pdf", body: testPDF("The spec says retries are capped at 9")},
		{name: "app/bin/tool", body: []byte{0x7f, 'E', 'L', 'F', 0, 1}},
		{name: "app/link", typ: tar.TypeSymlink},
		{name: "app/inner.zip", body: testZip(map[string]string{"x.txt": "nested zip text"})},
		{name: "app/.git/config", body: []byte("secret git config")},
	}
	raw := testTar(files)
	for _, c := range []struct {
		name string
		data []byte
	}{{"src.tar", raw}, {"src.tar.gz", gz(raw, "")}, {"src.tgz", gz(raw, "")}} {
		text, info, err := extractDocument(c.name, c.data)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if info.Pages != 6-1 { // the symlink is not a file
			t.Fatalf("%s: %d files\n%s", c.name, info.Pages, text)
		}
		for _, want := range []string{"[contents]", "app/README.md (", "[file app/README.md]", "port is 7311", "[file app/docs/spec.pdf]", "capped at 9", "app/inner.zip ("} {
			if !strings.Contains(text, want) {
				t.Fatalf("%s lacks %q:\n%s", c.name, want, text)
			}
		}
		for _, not := range []string{"nested zip text", "secret git config", "ELF"} {
			if strings.Contains(text, not) {
				t.Fatalf("%s read %q:\n%s", c.name, not, text)
			}
		}
	}
	bz, _ := base64.StdEncoding.DecodeString("QlpoOTFBWSZTWRwRqVYAAHpbgMqQQAP/ABAAenHeUAgIIAB0ISbU0BkyNPUDRggySDI9TRoAA0D6KhhBAbKQQRZ0jRCl05AIQBLU0WN6s4hQC5ACB2CBmVNHp1U3csBbm6DSByLY9FEjhj9KSVToljGVROhVeIiAfi7kinChIDgjUqw=")
	if text, _, err := extractDocument("src.tar.bz2", bz); err != nil || !strings.Contains(text, "otter-55") {
		t.Fatalf("bz2: %v %q", err, text)
	}
	// Damaged: not a tar at all, and a tar cut in the middle of a file.
	if _, _, err := extractDocument("x.tar", []byte("hello, this is not a tar file at all")); err == nil {
		t.Fatal("not a tar was read")
	}
	if _, _, err := extractDocument("x.tgz", []byte("nope")); err == nil {
		t.Fatal("not a gzip was read")
	}
	// A tar cut inside its second header ends there (Go's reader sees the end); the first file is still read.
	if text, _, err := extractDocument("cut.tar", raw[:700]); err != nil || !strings.Contains(text, "port is 7311") {
		t.Fatalf("cut: %v %q", err, text)
	}
}

// A gzip bomb (gigabytes of zeros in one big entry) is walked only to maxTarWalk.
func TestTarBomb(t *testing.T) {
	var b bytes.Buffer
	z, _ := gzip.NewWriterLevel(&b, gzip.BestCompression)
	tw := tar.NewWriter(z)
	defer func(old int64) { maxTarWalk = old }(maxTarWalk)
	maxTarWalk = 16 << 20
	size := int64(256 << 20)
	tw.WriteHeader(&tar.Header{Name: "zeros.bin", Typeflag: tar.TypeReg, Mode: 0o644, Size: size})
	zeros := make([]byte, 1<<20)
	for i := int64(0); i < size>>20; i++ {
		tw.Write(zeros)
	}
	tw.WriteHeader(&tar.Header{Name: "after.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 2})
	tw.Write([]byte("hi"))
	tw.Close()
	z.Close()
	start := time.Now()
	text, _, err := extractDocument("bomb.tgz", b.Bytes())
	if err != nil || !strings.Contains(text, "larger than Outpost walks") || strings.Contains(text, "after.txt") {
		t.Fatalf("%v %q", err, text)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v", d)
	}
}

func TestGunzipText(t *testing.T) {
	text, info, err := extractDocument("server.log.gz", gz([]byte("10:00 ERROR disk full on /srv/spool\n"), ""))
	if err != nil || info.Kind != "gz" || !strings.Contains(text, "[file server.log]") || !strings.Contains(text, "/srv/spool") {
		t.Fatalf("%v %+v %q", err, info, text)
	}
	if text, _, err := extractDocument("report.pdf.gz", gz(testPDF("Gzipped PDF says 31 boxes"), "")); err != nil || !strings.Contains(text, "31 boxes") {
		t.Fatalf("pdf.gz: %v %q", err, text)
	}
	// gzip -N keeps the original name in the header.
	if text, _, err := extractDocument("notes.gz", gz([]byte("named inside"), "notes.txt")); err != nil || !strings.Contains(text, "named inside") {
		t.Fatalf("named: %v %q", err, text)
	}
	for name, data := range map[string][]byte{
		"tool.gz":      gz([]byte{0x7f, 'E', 'L', 'F'}, ""),
		"inner.zip.gz": gz(testZip(map[string]string{"a.txt": "a"}), ""),
		"twice.txt.gz": []byte("not gzip"),
	} {
		if _, _, err := extractDocument(name, data); err == nil {
			t.Fatalf("%s was read", name)
		}
	}
	// A big text file is cut, not refused.
	big := strings.Repeat("line of log text\n", (maxGunzip/17)+1000)
	if text, _, err := extractDocumentMax("big.log.gz", gz([]byte(big), ""), maxDocBytes, maxDocText); err != nil || !strings.Contains(text, "cut") {
		t.Fatalf("big: %v %.100q", err, text)
	}
	_ = io.Discard
}

func FuzzTar(f *testing.F) {
	f.Add(testTar([]tarFile{{name: "a.txt", body: []byte("hello")}}))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _, _ = extractDocument("f.tar", data)
		_, _, _ = extractDocument("f.tgz", data)
		_, _, _ = extractDocument("f.txt.gz", data)
	})
}
