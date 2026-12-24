package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A project whose small files do not fit in the job message goes to the node as one archive, and arrives whole.
func TestManyInputsArePacked(t *testing.T) {
	repo := t.TempDir()
	want := map[string]string{}
	for i := range 60 {
		p := fmt.Sprintf("src/d%d/file %d.txt", i%7, i)
		want[p] = strings.Repeat(fmt.Sprintf("%d\n", i), 100_000)
	}
	want["empty.txt"] = ""
	want["big.bin"] = strings.Repeat("b", maxRepoFileSize+7)
	for p, s := range want {
		os.MkdirAll(filepath.Join(repo, filepath.Dir(p)), 0o755)
		os.WriteFile(filepath.Join(repo, p), []byte(s), 0o644)
	}
	inputs, srcs, skipped := repoJobInputs(repo)
	var inline int64
	for _, f := range inputs {
		if !f.Blob {
			inline += f.Bytes
		}
	}
	if len(inputs) != len(want) || len(skipped) != 0 || inline == 0 || inline > jobInlineMax {
		t.Fatalf("%d inputs, %d bytes inline, skipped %v", len(inputs), inline, skipped)
	}

	c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{
		"new": {ID: "new", KeyHash: hashSecret("node", "k"), Hello: &Hello{Features: nodeFeatures}},
		"old": {ID: "old", KeyHash: hashSecret("node", "k"), Hello: &Hello{Features: []string{"node.ask"}}},
	}}
	fetched := 0
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/jobs/{id}/inputs", func(w http.ResponseWriter, r *http.Request) { fetched++; c.handleServeJobInput(w, r) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	for _, id := range []string{"new", "old"} {
		in, from, done := c.packInputs(context.Background(), id, inputs, srcs)
		if packed := in[0].Extract; packed != (id == "new") {
			t.Fatalf("%s: packed = %v", id, packed)
		}
		fetched = 0
		c.jobs = map[string]*JobRec{"j": {ID: "j", NodeID: id}}
		c.jobBlobs = map[string]map[string]string{"j": from}
		n := &Node{cfg: NodeConfig{Controller: srv.URL, NodeKey: "k"}}
		c.nodes["new"].KeyHash, c.nodes["old"].KeyHash = "", ""
		c.nodes[id].KeyHash = hashSecret("node", "k")
		ws := t.TempDir()
		if e := n.writeInputs(ws, "j", in); e != nil {
			t.Fatalf("%s: %v", id, e)
		}
		got := 0
		filepath.WalkDir(ws, func(p string, d os.DirEntry, err error) error {
			if !d.IsDir() {
				got++
			}
			return err
		})
		for p, s := range want {
			if b, err := os.ReadFile(filepath.Join(ws, p)); err != nil || string(b) != s {
				t.Errorf("%s: %s: %d bytes, %v", id, p, len(b), err)
			}
		}
		if got != len(want) {
			t.Errorf("%s: %d files in the workspace, want %d", id, got, len(want))
		}
		if id == "new" && fetched != 2 {
			t.Errorf("%d downloads, want the archive and the big file", fetched)
		}
		done()
		if left, _ := filepath.Glob(filepath.Join(c.dataDir, ".inputs-*")); len(left) != 0 {
			t.Errorf("left behind: %v", left)
		}
	}
	os.MkdirAll(filepath.Join(c.dataDir, ".inputs-old"), 0o700)
	c.dropOldPacks()
	if left, _ := filepath.Glob(filepath.Join(c.dataDir, ".inputs-*")); len(left) != 0 {
		t.Errorf("left after a restart: %v", left)
	}
	// Few files, or a stopped task: as they were.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if in, _, _ := c.packInputs(ctx, "new", inputs, srcs); in[0].Extract || len(in) != len(inputs) {
		t.Error("packed for a stopped task")
	}
	if left, _ := filepath.Glob(filepath.Join(c.dataDir, ".inputs-*")); len(left) != 0 {
		t.Errorf("left behind by a stopped task: %v", left)
	}
}

func TestUnpackInputsRefuses(t *testing.T) {
	pack := func(hs ...tar.Header) string {
		p := filepath.Join(t.TempDir(), "p")
		f, _ := os.Create(p)
		zw := gzip.NewWriter(f)
		tw := tar.NewWriter(zw)
		for _, h := range hs {
			if err := tw.WriteHeader(&h); err != nil {
				t.Fatal(err)
			}
			tw.Write(make([]byte, h.Size))
		}
		tw.Close()
		zw.Close()
		f.Close()
		return p
	}
	for name, p := range map[string]string{
		"outside":   pack(tar.Header{Typeflag: tar.TypeReg, Name: "../x", Size: 1}),
		"absolute":  pack(tar.Header{Typeflag: tar.TypeReg, Name: "/x", Size: 1}),
		"a link":    pack(tar.Header{Typeflag: tar.TypeSymlink, Name: "x", Linkname: "/etc"}),
		"too large": pack(tar.Header{Typeflag: tar.TypeReg, Name: "a", Size: 600}, tar.Header{Typeflag: tar.TypeReg, Name: "b", Size: 600}),
	} {
		ws := filepath.Join(t.TempDir(), "ws")
		os.Mkdir(ws, 0o700)
		if _, e := unpackInputs(ws, p, 1000); e == nil {
			t.Errorf("%s: unpacked", name)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(ws), "x")); err == nil {
			t.Errorf("%s: wrote outside the workspace", name)
		}
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s: the archive was kept", name)
		}
	}
}
