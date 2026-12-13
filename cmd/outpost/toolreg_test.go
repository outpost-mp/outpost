package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func TestUVIsAnAutoInstalledTool(t *testing.T) {
	if got := toolsInCommand("uv venv && uv pip install -r requirements.txt"); len(got) != 1 || got[0] != "uv" {
		t.Fatalf("tools = %v", got)
	}
	if !autoInstallTools["uv"] || installableTools["uv"] == "" || toolSpecFor("uv").name != "uv" {
		t.Fatal("uv is not registered everywhere")
	}
	for p := range uvPins {
		if len(uvPins[p].sha256) != 64 {
			t.Errorf("%s: bad pinned hash", p)
		}
	}
}

func TestUnpackUV(t *testing.T) {
	dir := t.TempDir()
	tgz := filepath.Join(dir, "uv.tar.gz")
	f, _ := os.Create(tgz)
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, n := range []string{"uv-x/uv", "uv-x/uvx"} {
		tw.WriteHeader(&tar.Header{Name: n, Mode: 0o755, Size: 2, Typeflag: tar.TypeReg})
		tw.Write([]byte("ok"))
	}
	tw.Close()
	gz.Close()
	f.Close()
	stage := filepath.Join(dir, "stage")
	if err := unpackUV(tgz, stage); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(stage, "bin", "uv")); err != nil || (unixModes() && st.Mode()&0o111 == 0) {
		t.Fatalf("uv not unpacked executable: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stage, ".x")); err == nil {
		t.Error("temporary folder left behind")
	}
	zp := filepath.Join(dir, "uv.zip")
	zf, _ := os.Create(zp)
	zw := zip.NewWriter(zf)
	w, _ := zw.Create("uv.exe")
	w.Write([]byte("ok"))
	zw.Close()
	zf.Close()
	if err := unpackUV(zp, filepath.Join(dir, "stage2")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "stage2", "bin", "uv.exe")); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "e.zip")
	ef, _ := os.Create(empty)
	ew := zip.NewWriter(ef)
	ew.Create("readme.txt")
	ew.Close()
	ef.Close()
	if unpackUV(empty, filepath.Join(dir, "stage3")) == nil {
		t.Error("an archive without uv must fail")
	}
}
