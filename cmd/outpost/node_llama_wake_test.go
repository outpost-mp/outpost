package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// PL-3: a model unloaded for idleness is loaded again as it was asked for, not with what the node had
// worked out for the load before (which would then count as the owner's own choice), and the request that
// waits for it is answered before any speed check.
func TestWakeLoadsWhatWasAskedFor(t *testing.T) {
	l, rt, _ := fakeLlamaProc(t)
	n := l.n
	n.vllm = newVLLMMgr(n)
	sent := recordNodeSends(t, n)
	t.Cleanup(func() { l.stop() })

	rt.Build, rt.Variant = "b1", "ubuntu-x64"
	b, _ := json.Marshal(rt)
	os.MkdirAll(n.llamaDir(), 0o755)
	if err := os.WriteFile(filepath.Join(n.llamaDir(), "current.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	n.specHelp = map[string]map[string]bool{rt.ServerPath: {}} // cannot draft yet, so the first load checks nothing
	n.moeHelp = map[string]bool{}
	for _, f := range []string{moeCacheFlag, moeCacheFitFlag, loadModeFlag, "--slot-save-path", "--fit-target", cacheF8} {
		n.moeHelp[rt.ServerPath+"\x00"+f] = false
	}
	dir := filepath.Join(n.modelsDir(), "m1")
	os.MkdirAll(dir, 0o755)
	data := []byte("not a real model")
	os.WriteFile(filepath.Join(dir, "a.gguf"), data, 0o644)
	sum := sha256.Sum256(data)
	mb, _ := json.Marshal(modelManifest{Name: "m1", Files: []ModelFile{{Path: "a.gguf", SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(data))}}})
	os.WriteFile(filepath.Join(dir, "manifest.json"), mb, 0o644)

	ml := ModelLoad{Name: "m1", GPULayers: "0", Ctx: 4096}
	if !l.loadAt(ml, l.beginLoad(ml.Name)) {
		t.Fatal("the first load was replaced")
	}
	if _, ready, _, lastErr := l.status(); !ready {
		t.Fatalf("the first load is not ready: %s", lastErr)
	}
	// What the node adds for a big mixture-of-experts model that does not fit the graphics card.
	l.mu.Lock()
	l.opts.CPUMoe, l.opts.MoECacheFit, l.opts.CacheType = "all", true, "q8_0"
	l.mu.Unlock()
	// From now on a check of drafting is due on the next load.
	n.specHelp[rt.ServerPath][specTypeNgram] = true
	if typ, _ := n.specCandidate(rt, ml, filepath.Join(dir, "a.gguf"), int64(len(data))); typ == "" {
		t.Fatal("test set-up: no speed check is due")
	}

	if _, err := l.unloadNow("test"); err != nil {
		t.Fatal(err)
	}
	l.mu.Lock()
	cold := l.cold
	l.mu.Unlock()
	if cold == nil || cold.CPUMoe != "" || cold.MoECacheFit || cold.CacheType != "" || cold.Ctx != 4096 {
		t.Fatalf("the load kept for waking is not the one asked for: %+v", cold)
	}

	if e := l.wake("m1"); e != nil {
		t.Fatal(e)
	}
	l.mu.Lock()
	opts, checking := l.opts, l.checking
	l.mu.Unlock()
	if opts.CPUMoe != "" || opts.MoECacheFit || opts.CacheType != "" {
		t.Errorf("the woken model kept what the node had added before: %+v", opts)
	}
	if checking != 0 {
		t.Error("a speed check runs while a request waits")
	}
	time.Sleep(300 * time.Millisecond) // a check starts right after the load
	for _, env := range sent() {
		var st OpStatus
		if env.Type == "node.op_status" && json.Unmarshal(env.Body, &st) == nil && st.Op == "model.load" && st.State != "loading" && st.State != "ready" {
			t.Errorf("unexpected status while waking: %+v", st)
		}
	}
}
