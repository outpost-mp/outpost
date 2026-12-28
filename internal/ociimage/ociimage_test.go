package ociimage

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type ent struct {
	name, body, link string
	kind             byte
	mode             int64
}

func layer(t *testing.T, ents ...ent) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	w := tar.NewWriter(z)
	for _, e := range ents {
		if e.kind == 0 {
			e.kind = tar.TypeReg
		}
		if e.mode == 0 {
			e.mode = 0o644
		}
		if err := w.WriteHeader(&tar.Header{Name: e.name, Typeflag: e.kind, Linkname: e.link, Mode: e.mode, Size: int64(len(e.body))}); err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(w, e.body)
	}
	w.Close()
	z.Close()
	return buf.Bytes()
}

func unpack(t *testing.T, layers ...[]byte) (string, error) {
	t.Helper()
	top := t.TempDir()
	dir := filepath.Join(top, "root")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var names []string
	for i, l := range layers {
		n := filepath.Join(top, fmt.Sprint("layer", i))
		if err := os.WriteFile(n, l, 0o600); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	return dir, Unpack(context.Background(), names, dir, func(int) {})
}

func TestUnpackLaysLayersOverEachOther(t *testing.T) {
	dir, err := unpack(t,
		layer(t, ent{name: "usr/", kind: tar.TypeDir, mode: 0o700}, ent{name: "usr/bin/a", body: "one", mode: 0o4755}, ent{name: "usr/old/x", body: "x"}, ent{name: "usr/gone", body: "x"},
			ent{name: "bin", kind: tar.TypeSymlink, link: "usr/bin"}, ent{name: "dev/null", kind: tar.TypeChar}, ent{name: "usr/f", body: "f"}),
		layer(t, ent{name: "usr/.wh.gone"}, ent{name: "usr/old/new", body: "n"}, ent{name: "usr/old/.wh..wh..opq"}, ent{name: "bin/b", body: "two"},
			ent{name: "bin/", kind: tar.TypeDir}, ent{name: "/usr/hard", kind: tar.TypeLink, link: "bin/a"}, ent{name: "usr/f/", kind: tar.TypeDir}, ent{name: "usr/again", body: "1"}, ent{name: "usr/.wh.again"}))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"usr/bin/a": "one", "usr/bin/b": "two", "usr/hard": "one", "usr/old/new": "n", "usr/again": "1"} {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != want {
			t.Errorf("%s: %q %v", name, b, err)
		}
	}
	for _, name := range []string{"usr/gone", "usr/old/x", "dev/null"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			t.Errorf("%s is there", name)
		}
	}
	unix := runtime.GOOS != "windows" // which has no such modes
	if st, _ := os.Stat(filepath.Join(dir, "usr/bin/a")); unix && st.Mode() != 0o755 {
		t.Errorf("mode %v: set-id must go, run must stay", st.Mode())
	}
	if st, _ := os.Stat(filepath.Join(dir, "usr")); unix && st.Mode().Perm() != 0o755 {
		t.Errorf("a folder others cannot read: %v", st.Mode())
	}
	if st, _ := os.Stat(filepath.Join(dir, "usr/f")); !st.IsDir() {
		t.Error("the folder did not replace the file")
	}
}

func TestUnpackStaysInItsFolder(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Dir(secret)
	for name, l := range map[string][]ent{
		"dots":          {{name: "../../evil", body: "x"}},
		"absolute link": {{name: "l", kind: tar.TypeSymlink, link: out}, {name: "l/evil", body: "x"}},
		"dotted link":   {{name: "l", kind: tar.TypeSymlink, link: "../../../../../../../../../.." + out}, {name: "l/evil", body: "x"}},
		"over a link":   {{name: "l", kind: tar.TypeSymlink, link: secret}, {name: "l", body: "x"}},
		"hard link":     {{name: "l", kind: tar.TypeLink, link: secret}},
		"hard by link":  {{name: "d", kind: tar.TypeSymlink, link: out}, {name: "l", kind: tar.TypeLink, link: "d/secret"}, {name: "l", body: "x"}},
		"whiteout":      {{name: "d", kind: tar.TypeSymlink, link: out}, {name: "d/.wh.secret"}},
		"whiteout dots": {{name: "d/.wh..."}},
		"opaque":        {{name: "d", kind: tar.TypeSymlink, link: out}, {name: "d/.wh..wh..opq"}},
	} {
		_, _ = unpack(t, layer(t, l...)) // an error is fine, a touch outside is not
		if b, err := os.ReadFile(secret); err != nil || string(b) != "s" {
			t.Fatalf("%s: the file outside is now %q %v", name, b, err)
		}
		if ents, _ := os.ReadDir(out); len(ents) != 1 {
			t.Fatalf("%s: something was written outside", name)
		}
	}
	if _, err := unpack(t, layer(t, ent{name: "a", kind: tar.TypeSymlink, link: "b"}, ent{name: "b", kind: tar.TypeSymlink, link: "a"}, ent{name: "a/x", body: "x"})); err == nil {
		t.Error("links in a circle")
	}
}

// registry serves one image the way Docker Hub does: sign-in with a token, a list for several processors.
type registry struct {
	*httptest.Server
	blobs map[string][]byte
	cut   atomic.Bool // the next layer stops in the middle
	bad   atomic.Bool // layers hold something else than they should
	asked atomic.Int64
}

func digest(b []byte) string { s := sha256.Sum256(b); return "sha256:" + hex.EncodeToString(s[:]) }

func newRegistry(t *testing.T, layers ...[]byte) *registry {
	r := &registry{blobs: map[string][]byte{}}
	put := func(b []byte) string { r.blobs[digest(b)] = b; return digest(b) }
	conf := []byte(`{"created":"2026-12-24T19:42:46Z","config":{"Env":["A=b"]}}`)
	var ls []string
	for _, l := range layers {
		ls = append(ls, fmt.Sprintf(`{"mediaType":"application/vnd.oci.image.layer.v1.tar+gzip","digest":%q,"size":%d}`, put(l), len(l)))
	}
	man := put(fmt.Appendf(nil, `{"config":{"digest":%q,"size":%d},"layers":[%s]}`, put(conf), len(conf), strings.Join(ls, ",")))
	r.blobs["stable"] = fmt.Appendf(nil, `{"manifests":[{"digest":"sha256:%064d","size":2,"platform":{"os":"linux","architecture":"arm64"}},{"digest":%q,"size":9,"platform":{"os":"linux","architecture":"amd64"}}]}`, 0, man)
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path == "/token" {
			_, _ = io.WriteString(w, `{"token":"t"}`)
			return
		}
		if q.Header.Get("Authorization") != "Bearer t" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+r.URL+`/token",service="s"`)
			w.WriteHeader(401)
			return
		}
		ref := q.URL.Path[strings.LastIndex(q.URL.Path, "/")+1:]
		b, ok := r.blobs[ref]
		if !ok {
			w.WriteHeader(404)
			return
		}
		if strings.Contains(q.URL.Path, "/blobs/") && bytes.HasPrefix(b, []byte{0x1f, 0x8b}) {
			if r.bad.Load() {
				b = append([]byte(nil), b...)
				b[len(b)-1] ^= 1
			}
			var from int
			if _, err := fmt.Sscanf(q.Header.Get("Range"), "bytes=%d-", &from); err == nil {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, len(b)-1, len(b)))
				w.WriteHeader(206)
				b = b[from:]
			}
			r.asked.Add(int64(len(b)))
			if r.cut.Swap(false) {
				_, _ = w.Write(b[:len(b)/2])
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			}
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(r.Close)
	return r
}

func TestFetchResumesAndChecks(t *testing.T) {
	defer func(d time.Duration) { retryWait = d }(retryWait)
	retryWait = time.Millisecond
	l := layer(t, ent{name: "a", body: strings.Repeat("some text ", 100)})
	reg := newRegistry(t, l)
	r := &Repo{Base: reg.URL, Name: "x/y", Client: http.DefaultClient}
	im, err := r.Resolve(t.Context(), "stable", "amd64")
	if err != nil {
		t.Fatal(err)
	}
	if len(im.Env) != 1 || im.Size() != int64(len(l)) || im.Built.Year() != 2026 {
		t.Fatalf("%+v", im)
	}
	if _, err := r.Resolve(t.Context(), "stable", "riscv64"); err == nil {
		t.Error("an image for another processor")
	}
	dir := t.TempDir()
	reg.cut.Store(true)
	var last int64
	fetch := func() error {
		names, err := r.Fetch(t.Context(), im, dir, func(n int64) { last = n })
		if err == nil {
			if b, _ := os.ReadFile(names[0]); !bytes.Equal(b, l) {
				t.Error("another file than was asked for")
			}
		}
		return err
	}
	for i := 0; ; i++ { // a cut is retried by itself or by asking again
		if err := fetch(); err == nil {
			break
		} else if i > 3 {
			t.Fatal(err)
		}
	}
	if n := reg.asked.Load(); n >= 2*int64(len(l)) || last != int64(len(l)) {
		t.Errorf("sent %d bytes for a layer of %d (told %d)", n, len(l), last)
	}
	reg.bad.Store(true)
	dir = t.TempDir()
	if err := fetch(); err == nil {
		t.Error("a layer with other contents passed")
	}
}
