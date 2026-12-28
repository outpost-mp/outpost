package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func linkedZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for n, body := range files {
		f, err := w.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(body))
	}
	link := &zip.FileHeader{Name: "repo/link.txt"}
	link.SetMode(0o777 | os.ModeSymlink)
	f, err := w.CreateHeader(link)
	if err != nil {
		t.Fatal(err)
	}
	f.Write([]byte("/etc/passwd"))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestReadArtifactArchive(t *testing.T) {
	dir := t.TempDir()
	long := strings.Repeat("filler line\n", 3000)
	raw := linkedZip(t, map[string]string{
		"repo/a.go":        "package a\nvar password = \"hunter2\"\n",
		"repo/sub/b.go":    long + "password := os.Getenv(\"P\")\n",
		"../escape.txt":    "password outside\n",
		"repo/bad\nname.x": "x",
	})
	if err := os.WriteFile(filepath.Join(dir, "code.zip"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	pr := &projectReads{arts: dir}
	call := func(args string) string {
		return pr.run(toolCall{Name: "read_artifact", Args: args}, 4000)
	}
	listing := call(`{"path":"code.zip"}`)
	for _, want := range []string{"4 files", "repo/a.go", "repo/a.go", "repo/sub/b.go", "repo/bad?name.x"} {
		if !strings.Contains(listing, want) {
			t.Errorf("listing lacks %q:\n%s", want, listing)
		}
	}
	if strings.Contains(listing, "link.txt") {
		t.Error("a link is listed")
	}
	if got := call(`{"path":"code.zip","entry":"repo/a.go"}`); !strings.Contains(got, "hunter2") {
		t.Errorf("entry: %s", got)
	}
	if got := call(`{"path":"code.zip/repo/a.go","start_line":2,"end_line":2}`); !strings.HasPrefix(got, "var password") {
		t.Errorf("path inside the archive: %q", got)
	}
	got := call(`{"path":"code.zip","search":"password"}`)
	for _, want := range []string{"repo/a.go:2:", "repo/sub/b.go:3001:", "../escape.txt:1:"} {
		if !strings.Contains(got, want) {
			t.Errorf("search lacks %q:\n%s", want, got)
		}
	}
	if got := call(`{"path":"code.zip","search":"password","entry":"repo/sub"}`); strings.Contains(got, "a.go") || !strings.Contains(got, "b.go:3001") {
		t.Errorf("search in a folder: %s", got)
	}
	for _, bad := range []string{`"repo/link.txt"`, `"nope"`, `"../../etc/passwd"`} {
		if got := call(`{"path":"code.zip","entry":` + bad + `}`); !strings.HasPrefix(got, "error: ") {
			t.Errorf("%s: %s", bad, got)
		}
	}
	if list := pr.run(toolCall{Name: "list_artifacts", Args: `{}`}, 4000); !strings.Contains(list, "read_artifact opens it") {
		t.Errorf("list_artifacts: %s", list)
	}
	if err := os.WriteFile(filepath.Join(dir, "broken.zip"), raw[:40], 0o600); err != nil {
		t.Fatal(err)
	}
	if got := call(`{"path":"broken.zip"}`); !strings.HasPrefix(got, "error: ") {
		t.Errorf("broken: %s", got)
	}

	// The same through a .tar.gz.
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: "./src/main.py", Mode: 0o644, Size: 9, Typeflag: tar.TypeReg})
	tw.Write([]byte("secret=1\n"))
	tw.WriteHeader(&tar.Header{Name: "src/l", Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink})
	tw.Close()
	gz.Close()
	if err := os.WriteFile(filepath.Join(dir, "s.tar.gz"), b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := call(`{"path":"s.tar.gz","search":"secret"}`); !strings.Contains(got, "src/main.py:1:") {
		t.Errorf("tar search: %s", got)
	}
	if got := call(`{"path":"s.tar.gz","entry":"src/main.py"}`); !strings.Contains(got, "secret=1") {
		t.Errorf("tar entry: %s", got)
	}
}

func TestRunCodeOfferSaysWhere(t *testing.T) {
	d := offerDefFor("run_code")
	if !strings.Contains(d.how, "＋") || !strings.Contains(d.how, "Allow commands") {
		t.Fatal(d.how)
	}
	for _, s := range []string{
		"However, **run_code is switched off** for this project, so I can't unzip the file directly.",
		"**Enable run_code** and I'll unzip it.",
		"Turn on Run code in the ＋ menu.",
	} {
		if !d.phrases.MatchString(strings.NewReplacer("**", "").Replace(s)) {
			t.Errorf("no card for %q", s)
		}
	}
}

// Names past the first page are reached, odd names open, files without a known extension are searched and
// one search opens only so many documents.
func TestReadArchiveLargeAndOddNames(t *testing.T) {
	files := map[string]string{"./odd/go.mod": "module needle\n", "long.js": strings.Repeat("x", 5000) + "needle"}
	for i := range 2500 {
		files[fmt.Sprintf("f/%04d.txt", i)] = "hay"
	}
	for i := range maxArchiveDocs + 5 {
		files[fmt.Sprintf("d/%02d.docx", i)] = "not a real document"
	}
	raw := linkedZip(t, files)
	listing := readArchive("a.zip", raw, "f", "", 2400, 0, 4000)
	if !strings.Contains(listing, "2500 files") || strings.Count(listing, "f/") != 101 || strings.Contains(listing, "more:") {
		t.Errorf("last page: %s", listing)
	}
	page := readArchive("a.zip", raw, "f", "", 0, 0, 2000)
	if !strings.Contains(page, "more: start_line ") || len(page) > 2000 {
		t.Errorf("first page: %d %s", len(page), page)
	}
	if got := readArchive("a.zip", raw, "odd/go.mod", "", 0, 0, 4000); !strings.Contains(got, "needle") {
		t.Errorf("odd name: %s", got)
	}
	got := readArchive("a.zip", raw, "", "needle", 0, 0, 4000)
	for _, want := range []string{"odd/go.mod:1:", "long.js:1: …", "needle", "25 files were not searched"} {
		if !strings.Contains(got, want) {
			t.Errorf("search lacks %q: %s", want, got)
		}
	}
}
