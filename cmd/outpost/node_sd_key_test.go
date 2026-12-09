package main

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSDSupportsKeyFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stand-in")
	}
	dir := t.TempDir()
	mk := func(name, help string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\necho '"+help+"'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if !sdSupportsKeyFile(mk("new", "  --api-key-file <file>  keys, one per line")) {
		t.Error("new build not detected")
	}
	if sdSupportsKeyFile(mk("old", "  --listen-port <port>")) {
		t.Error("old build wrongly detected")
	}
}

func TestSDAuthorize(t *testing.T) {
	m := &sdMgr{}
	req, _ := http.NewRequest("GET", "http://127.0.0.1/x", nil)
	m.authorize(req)
	if req.Header.Get("Authorization") != "" {
		t.Error("header set without a key")
	}
	m.key = "k1"
	m.authorize(req)
	if req.Header.Get("Authorization") != "Bearer k1" {
		t.Errorf("got %q", req.Header.Get("Authorization"))
	}
}
