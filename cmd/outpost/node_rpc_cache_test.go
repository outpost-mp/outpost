package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A helper's RPC server keeps the pieces of models it was sent under rpc-cache. Pieces written by
// one llama.cpp build are of no use to another (and a long-lived pool collects them), so the cache
// is emptied when lending starts on another build than the one that filled it.
func TestRPCCacheIsClearedWhenTheBuildChanges(t *testing.T) {
	n := &Node{dataDir: t.TempDir()}
	piece := filepath.Join(n.rpcCacheDir(), "rpc", "0123abcd")
	fill := func() {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(piece), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(piece, []byte("tensor"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	has := func() bool { _, err := os.Stat(piece); return err == nil }

	// A cache with no note of its build (left by an older Outpost) is not trusted.
	fill()
	n.rpcCacheFor("b100-linux-x64-cpu")
	if has() {
		t.Fatal("a cache that does not say which build filled it was kept")
	}
	// The same build again keeps what it cached: that is the cache's whole use.
	fill()
	n.rpcCacheFor("b100-linux-x64-cpu")
	if !has() {
		t.Fatal("the cache was cleared although the build is the same")
	}
	// Another build, or the same build of another variant, starts empty.
	n.rpcCacheFor("b200-linux-x64-cpu")
	if has() {
		t.Fatal("pieces cached by build b100 were kept for build b200")
	}
	fill()
	n.rpcCacheFor("b200-linux-x64-vulkan")
	if has() {
		t.Fatal("pieces cached by the cpu variant were kept for the vulkan one")
	}
	// The note survives, so the next start on this build keeps the cache.
	fill()
	n.rpcCacheFor("b200-linux-x64-vulkan")
	if !has() {
		t.Fatal("the cache was cleared on the second start of the same build")
	}
}

// The pooling cache has its own figure: it is not a runtime, and months of pooling could hide
// gigabytes of it under "Toolchains, llama.cpp".
func TestStorageCountsThePoolingCacheByItself(t *testing.T) {
	n := &Node{dataDir: t.TempDir()}
	write := func(p string, size int) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(n.llamaDir(), "b100-linux-x64-cpu", "llama-server"), 1000)
	write(filepath.Join(n.rpcCacheDir(), "rpc", "0123abcd"), 5000)
	u := n.measureStorage()
	if u.PoolCache != 5000 {
		t.Fatalf("pooling cache = %d bytes, want 5000", u.PoolCache)
	}
	if u.Runtimes != 1000 {
		t.Fatalf("runtimes = %d bytes, want 1000 (the pooling cache is counted by itself)", u.Runtimes)
	}
	if u.Total != 6000 {
		t.Fatalf("total = %d bytes, want 6000", u.Total)
	}
}
