package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Tests for chat caches that mutation testing (testing/mutate) showed were missing: whose cache goes where, when a
// file may be used again, and what happens when llama-server or the disk does not play along.

// Two chats must never share a slot at the same time, and a chat goes back to its own.
func TestKVPickSlot(t *testing.T) {
	now := time.Now()
	ago := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	a := kvRef(0xa1)
	for _, tc := range []struct {
		name  string
		slots []kvSlot
		ref   *KVRef
		want  int
	}{
		{"its own slot, although another is free", []kvSlot{{}, {owner: a.ID, dirty: true, last: ago(9)}}, a, 1},
		{"its own slot is busy: another one", []kvSlot{{owner: a.ID, busy: true}, {owner: "x", dirty: true}}, a, 1},
		{"everything busy", []kvSlot{{busy: true}, {owner: "x", busy: true}}, a, -1},
		{"a free one before a saved one", []kvSlot{{owner: "x", last: ago(9)}, {last: ago(1)}}, a, 1},
		{"a saved one before one that needs a save", []kvSlot{{owner: "x", dirty: true, last: ago(9)}, {owner: "y", last: ago(1)}}, a, 1},
		{"the one unused longest", []kvSlot{{owner: "x", dirty: true, last: ago(1)}, {owner: "y", dirty: true, last: ago(9)}, {owner: "z", dirty: true, last: ago(5)}}, a, 1},
		{"the one unused longest comes first", []kvSlot{{owner: "x", dirty: true, last: ago(9)}, {owner: "y", dirty: true, last: ago(1)}}, a, 0},
		{"a request outside a chat", []kvSlot{{owner: a.ID, dirty: true, last: ago(9)}, {last: ago(1)}}, nil, 1},
	} {
		if got := (&kvState{slots: tc.slots}).pick(tc.ref); got != tc.want {
			t.Errorf("%s: slot %d, want %d", tc.name, got, tc.want)
		}
	}
}

// A cache only fits the exact model file and settings it was made with. Loaded into another, the model answers
// from numbers that mean something else.
func TestKVCacheFitsOneSetupOnly(t *testing.T) {
	n := storageNode(t)
	path := filepath.Join(n.dataDir, "m.gguf")
	writeBytes(t, path, 100)
	base := ModelLoad{Name: "m", Ctx: 4096}
	rt := &runtimeRecord{}
	rt.ServerPath = "/x/b200/llama-server"
	want := kvModelSig(base, path, rt)
	if kvModelSig(base, path, rt) != want {
		t.Fatal("the same setup has two marks")
	}
	other := *rt
	other.ServerPath = "/x/b300/llama-server"
	got := map[string]string{
		"another llama.cpp build": kvModelSig(base, path, &other),
		"another file":            kvModelSig(base, path+"2", rt),
	}
	for name, change := range map[string]func(*ModelLoad){
		"name":    func(m *ModelLoad) { m.Name = "m2" },
		"context": func(m *ModelLoad) { m.Ctx = 8192 },
		"cache":   func(m *ModelLoad) { m.CacheType = "q8_0" },
		"flash":   func(m *ModelLoad) { m.FlashAttn = "off" },
		"slots":   func(m *ModelLoad) { m.Parallel = 2 },
		"draft":   func(m *ModelLoad) { m.DraftPath = "/d.gguf" },
		"spec":    func(m *ModelLoad) { m.SpecType = "draft-mtp" },
		"split":   func(m *ModelLoad) { m.SplitMode = "tensor" },
		"args":    func(m *ModelLoad) { m.ExtraArgs = []string{"--rope-scale", "2"} },
	} {
		ml := base
		change(&ml)
		got[name] = kvModelSig(ml, path, rt)
	}
	os.Chtimes(path, time.Now(), time.Now().Add(-time.Hour))
	got["the file was replaced by one of the same size"] = kvModelSig(base, path, rt)
	for name, sig := range got {
		if sig == want {
			t.Errorf("%s: the old cache would still be used", name)
		}
	}
}

// kvScript puts a server in front of fakeSlots that can refuse, hang up on or ask for a key for slot calls.
func kvScript(t *testing.T, n *Node, f *fakeSlots, h func(action string, w http.ResponseWriter, r *http.Request) bool) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h(r.URL.Query().Get("action"), w, r) {
			return
		}
		f.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	n.llama.mu.Lock()
	n.llama.port, _ = strconv.Atoi(u.Port())
	n.llama.mu.Unlock()
}

func hasFile(p string) bool { _, err := os.Stat(p); return err == nil }

// llama-server runs with a random key (llamaServerEnv): slot calls without it would all be refused.
func TestKVSlotCallsCarryTheServerKey(t *testing.T) {
	n, f := kvNode(t, 1)
	n.llama.key = "sesame"
	kvScript(t, n, f, func(_ string, w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") != "Bearer sesame" {
			http.Error(w, "no key", 401)
			return true
		}
		return false
	})
	a := kvRef(0xa1)
	turn(t, n, f, a, "a", 5000)
	turn(t, n, f, kvRef(0xb2), "b", 5000)
	if !hasFile(n.kvPath(a.ID, false)) {
		t.Fatal("the cache was not saved on a server that asks for its key")
	}
}

func TestKVSaveThatFailsLeavesNothing(t *testing.T) {
	a := kvRef(0xa1)
	for name, h := range map[string]func(string, http.ResponseWriter, *http.Request) bool{
		"refused": func(action string, w http.ResponseWriter, _ *http.Request) bool {
			if action == "save" {
				http.Error(w, "slot is busy", 500)
			}
			return action == "save"
		},
		"wrote nothing": func(action string, w http.ResponseWriter, _ *http.Request) bool {
			if action == "save" {
				io.WriteString(w, `{"n_saved":5000}`)
			}
			return action == "save"
		},
	} {
		n, f := kvNode(t, 1)
		kvScript(t, n, f, h)
		turn(t, n, f, a, "a", 5000)
		turn(t, n, f, kvRef(0xb2), "b", 5000)
		if left := n.kvFiles(); len(left) != 0 || len(ramLeftovers(t, n)) != 0 {
			t.Errorf("%s: files %v, RAM %v", name, left, ramLeftovers(t, n))
		}
		if n.llama.kv.bad[0].Load() {
			t.Errorf("%s: an answered call must not switch caches off for the slot", name)
		}
	}
}

// A cache llama-server refuses to load: the slot is emptied (it may hold part of it) and the file goes, but not when
// the person stopped the request.
func TestKVRestoreRefused(t *testing.T) {
	n, f := kvNode(t, 1)
	a, b := kvRef(0xa1), kvRef(0xb2)
	turn(t, n, f, a, "a", 5000)
	turn(t, n, f, b, "b", 5000)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	stopped := false
	kvScript(t, n, f, func(action string, w http.ResponseWriter, _ *http.Request) bool {
		if action == "restore" {
			if stopped {
				stop()
			}
			f.set(0, "half a cache")
			http.Error(w, "bad file", 400)
		}
		return action == "restore"
	})
	st := n.llama.kv
	stopped = true
	if _, err := n.kvRestore(ctx, st, n.llama.kvServerLocked(), 0, a); err == nil {
		t.Error("no error for a refused load")
	}
	if !hasFile(n.kvPath(a.ID, false)) {
		t.Error("the file was deleted although the request had been stopped")
	}
	stopped = false
	if tokens, err := n.kvRestore(context.Background(), st, n.llama.kvServerLocked(), 0, a); err == nil || tokens != 0 {
		t.Errorf("%d tokens, %v", tokens, err)
	}
	if f.get(0) != "" {
		t.Errorf("the slot still holds %q", f.get(0))
	}
	if hasFile(n.kvPath(a.ID, false)) || len(ramLeftovers(t, n)) != 0 {
		t.Error("the refused file, or its copy in RAM, is still there")
	}
}

// A load that got no answer may still be reading the slot's RAM file: nothing may be written there again.
func TestKVUnfinishedRestoreRetiresTheSlotFile(t *testing.T) {
	n, f := kvNode(t, 1)
	a := kvRef(0xa1)
	turn(t, n, f, a, "a", 5000)
	turn(t, n, f, kvRef(0xb2), "b", 5000)
	kvScript(t, n, f, func(action string, w http.ResponseWriter, _ *http.Request) bool {
		if action == "restore" {
			panic(http.ErrAbortHandler) // the connection breaks
		}
		return false
	})
	st := n.llama.kv
	if _, err := n.kvRestore(context.Background(), st, n.llama.kvServerLocked(), 0, a); !errors.Is(err, errKVUnfinished) {
		t.Fatalf("error %v", err)
	}
	if !st.bad[0].Load() {
		t.Error("the slot's RAM file would be used again")
	}
	if !hasFile(n.kvPath(a.ID, false)) {
		t.Error("the file was deleted although it may be good")
	}
}

// Without room in RAM for the plain copy nothing is saved or loaded, and the file stays for later.
func TestKVNeedsRAMForTheCopy(t *testing.T) {
	n, f := kvNode(t, 1)
	a, b := kvRef(0xa1), kvRef(0xb2)
	turn(t, n, f, a, "a", 5000)
	turn(t, n, f, b, "b", 5000)
	old := kvSpareRAM
	defer func() { kvSpareRAM = old }()
	kvSpareRAM = 1 << 50
	calls := f.called()
	turn(t, n, f, a, "", 5000)
	if f.called() != calls || hasFile(n.kvPath(b.ID, false)) {
		t.Errorf("with no RAM to spare: %s", f.called())
	}
	if !hasFile(n.kvPath(a.ID, false)) {
		t.Error("a's file was deleted because RAM was short")
	}
}

// The disk-full rules: models are removed for a cache only when Settings allow it.
func TestKVMakeRoomOnAFullDisk(t *testing.T) {
	old := modelsDiskFree
	defer func() { modelsDiskFree = old }()
	for _, tc := range []struct {
		name    string
		enabled bool
		free    uint64
		ok      bool
		model   bool // still there afterwards
	}{
		{"room enough", true, 1 << 40, true, true},
		{"full, clean-up on", true, uint64(reclaimHeadroomMin) - 500, true, false},
		{"full, clean-up off", false, uint64(reclaimHeadroomMin) - 500, false, true},
		{"unknown", true, 0, true, true},
	} {
		n := storageNode(t)
		writeStoredModel(t, n, "unused", 2000, true)
		age(t, n, "unused", 48*time.Hour)
		modelsDiskFree = func(string) uint64 { return tc.free }
		err := n.kvMakeRoom(300, &Reclaim{Enabled: tc.enabled, Names: []string{"unused"}}, "")
		if (err == nil) != tc.ok || exist(n, "unused") != tc.model {
			t.Errorf("%s: %v, model there: %v", tc.name, err, exist(n, "unused"))
		}
	}
}

// Removing a chat's file to make room does not lose the chat's cache: it is on a slot, and is saved again.
func TestKVRemovedFileIsSavedAgain(t *testing.T) {
	n, f := kvNode(t, 2)
	a, b := kvRef(0xa1), kvRef(0xb2)
	turn(t, n, f, a, "a", 5000)
	st := n.llama.kv
	i := slices.IndexFunc(st.slots, func(s kvSlot) bool { return s.owner == a.ID })
	turn(t, n, f, b, "b", 5000)
	for j := range st.slots {
		st.slots[j].dirty = false // both saved
	}
	writeKV(t, n, 0xa1, 100, time.Hour)
	if freed := n.kvReclaim(50, ""); freed != 100 {
		t.Fatalf("freed %d", freed)
	}
	if !st.slots[i].dirty || st.slots[1-i].dirty {
		t.Errorf("after a's file went: a needs a save: %v, b: %v", st.slots[i].dirty, st.slots[1-i].dirty)
	}
	if st.slots[i].owner != a.ID || len(st.slots[i].key) == 0 {
		t.Error("the chat lost its slot")
	}
	st.slots[i].dirty = false
	writeKV(t, n, 0xa1, 100, kvMaxAge+time.Hour)
	n.kvSweep()
	if !st.slots[i].dirty {
		t.Error("the same after the monthly clean-up")
	}
}

func TestKVSweepRemovesUnfinishedSaves(t *testing.T) {
	n := storageNode(t)
	put := func(dir, name string, old time.Duration) string {
		p := filepath.Join(dir, name)
		writeBytes(t, p, 10)
		os.Chtimes(p, time.Now(), time.Now().Add(-old))
		return p
	}
	stale, stale2 := put(n.kvDir(), ".tmp-1", 2*time.Hour), put(n.kvSessionDir(), ".tmp-2", 2*time.Hour)
	running, other := put(n.kvDir(), ".tmp-3", time.Minute), put(n.kvDir(), "notes", 2*time.Hour)
	n.kvSweep()
	if hasFile(stale) || hasFile(stale2) {
		t.Error("a save that was cut off is still on the disk")
	}
	if !hasFile(running) || !hasFile(other) {
		t.Error("a save that is running, or another file, was deleted")
	}
	// Anything else in the folder is not a cache and is not counted or deleted as one.
	os.MkdirAll(filepath.Join(n.kvDir(), strings.Repeat("ab", 16)+".kv"), 0o755)
	put(n.kvDir(), "short.kv", 0)
	put(n.kvDir(), strings.Repeat("CD", 16)+".kv", 0) // other letters than the folder: Mac and Windows disks ignore case
	if got := n.kvFiles(); len(got) != 0 {
		t.Errorf("listed as caches: %v", got)
	}
}

// Session-only caches an earlier run left behind (a crash, a power cut) go before the first load.
func TestKVSessionCachesGoAtTheNextStart(t *testing.T) {
	if !kvMemSupported() {
		t.Skip("chat caches need Linux")
	}
	n := storageNode(t)
	left := n.kvPath(kvRef(1).ID, true)
	writeBytes(t, left, 10)
	kept := writeKV(t, n, 2, 10, time.Hour)
	st := n.kvNew(ModelLoad{Name: "m"}, "x", nil, 1)
	defer st.closeMem()
	if hasFile(left) || !hasFile(kept) {
		t.Errorf("session-only cache there: %v, kept one there: %v", hasFile(left), hasFile(kept))
	}
	writeBytes(t, left, 10) // written by this run
	n.kvStartup()
	if !hasFile(left) {
		t.Error("this run's own session-only cache was deleted")
	}
}

// A session-only chat whose save ends after the model unloaded keeps nothing.
func TestKVSessionSaveAfterUnloadIsDropped(t *testing.T) {
	n, f := kvNode(t, 1)
	a := kvRef(0xa1)
	a.Session = true
	turn(t, n, f, a, "a", 5000)
	l := n.llama
	st, srv, slot := l.kv, l.kvServerLocked(), l.kv.slots[0]
	if err := n.kvSave(context.Background(), st, srv, 0, slot); err != nil || !hasFile(n.kvPath(a.ID, true)) {
		t.Fatalf("while the model is loaded: %v", err)
	}
	n.kvWipeSession()
	l.kv = nil
	if err := n.kvSave(context.Background(), st, srv, 0, slot); err == nil || hasFile(n.kvPath(a.ID, true)) {
		t.Errorf("after the unload: %v", err)
	}
}

// What an unload saves: idle chats that changed. Not a slot in use, not one already saved.
func TestKVUnloadSavesOnlyWhatChanged(t *testing.T) {
	n, f := kvNode(t, 5)
	st := n.llama.kv
	st.active = true
	id := func(b byte) string { return kvRef(b).ID }
	st.slots = []kvSlot{
		{owner: id(1), key: kvTestKey(1), dirty: true, tokens: 5000, busy: true},
		{owner: id(2), key: kvTestKey(2), tokens: 5000},
		{dirty: true, tokens: 5000, since: time.Now()},
		{owner: id(4), key: kvTestKey(4), dirty: true, tokens: 10},
		{owner: id(5), key: kvTestKey(5), dirty: true, tokens: 5000, since: time.Now()},
	}
	for i := range st.slots {
		f.set(i, "text")
	}
	n.kvBeforeStop(st, n.llama.kvServerLocked())
	if f.called() != "save 4" {
		t.Errorf("slot calls %q, want only the last slot saved", f.called())
	}
	if !hasFile(n.kvPath(id(5), false)) {
		t.Error("the chat's cache was not saved")
	}
}

// How the node learns its reading speed, and what a request does to its slot.
func TestKVReleaseLearnsSpeedAndMarksTheSlot(t *testing.T) {
	n, _ := kvNode(t, 1)
	l, st := n.llama, n.llama.kv
	l.kvRelease(st, -1, nil, promptProgress{Processed: 1100, Cache: 100, TimeMs: 2000})
	if st.speed != 500 {
		t.Errorf("speed %v, want 500 tokens a second", st.speed)
	}
	for _, p := range []promptProgress{{Processed: 150, TimeMs: 1}, {Processed: 5000, Cache: 4900, TimeMs: 1}, {Processed: 5000}} {
		l.kvRelease(st, -1, nil, p)
		if st.speed != 500 {
			t.Errorf("%+v changed the speed to %v", p, st.speed)
		}
	}
	st.loose = 0
	a := kvRef(0xa1)
	st.slots[0] = kvSlot{owner: a.ID, key: a.Key, tokens: 4000, busy: true}
	l.kvRelease(st, 0, nil, promptProgress{}) // cut off part way
	if s := st.slots[0]; s.busy || !s.dirty || s.tokens != 4000 {
		t.Errorf("after a stopped answer: %+v", s)
	}
	st.slots[0].dirty = false
	l.kvRelease(st, 0, &InferenceOutput{PromptTokens: 4000, OutputTokens: 300}, promptProgress{})
	if s := st.slots[0]; !s.dirty || s.tokens != 4300 {
		t.Errorf("after an answer: %+v", s)
	}
	st.slots[0] = kvSlot{busy: true}
	l.kvRelease(st, 0, &InferenceOutput{PromptTokens: 9000}, promptProgress{})
	if s := st.slots[0]; s.busy || s.dirty || s.tokens != 0 {
		t.Errorf("a slot nobody owns: %+v", s)
	}
	l.kvRelease(nil, -1, nil, promptProgress{}) // the server was gone before the request began
	old := st
	l.kv = nil
	old.slots[0].busy = true
	l.kvRelease(old, 0, nil, promptProgress{})
	if !old.slots[0].busy {
		t.Error("a server that is gone was changed")
	}
}

func TestKVWorthLimits(t *testing.T) {
	for _, tc := range []struct {
		speed  float64
		tokens int
		want   bool
	}{{0, kvUnknownSpeed, true}, {0, kvUnknownSpeed - 1, false}, {1, kvMinTokens, true}, {1, kvMinTokens - 1, false}, {200, 1000, true}, {201, 1000, false}} {
		if got := (&kvState{speed: tc.speed}).worth(tc.tokens); got != tc.want {
			t.Errorf("%d tokens at %v a second: %v", tc.tokens, tc.speed, got)
		}
	}
}

func TestKVOffForAnOldLlamaBuild(t *testing.T) {
	if !kvMemSupported() {
		t.Skip("chat caches need Linux")
	}
	n := storageNode(t)
	rt := func(help string) *runtimeRecord {
		p := filepath.Join(t.TempDir(), "llama-server")
		if err := os.WriteFile(p, []byte("#!/bin/sh\necho '"+help+"'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		r := &runtimeRecord{}
		r.ServerPath = p
		return r
	}
	if why := n.kvWhyOff(ModelLoad{Name: "m"}, rt("--port N")); !strings.Contains(why, "no --slot-save-path") {
		t.Errorf("a build without the option: %q", why)
	}
	if why := n.kvWhyOff(ModelLoad{Name: "m"}, rt("--slot-save-path PATH")); why != "" {
		t.Errorf("a build with it: %q", why)
	}
}

// failAfter is a disk that is full after n bytes.
type failAfter struct{ n int }

func (w *failAfter) Write(p []byte) (int, error) {
	if len(p) > w.n {
		n := w.n
		w.n = 0
		return n, errors.New("no space left on device")
	}
	w.n -= len(p)
	return len(p), nil
}

// A full disk is an error wherever it hits: a cache cut short must not count as saved.
func TestKVSealReportsAFullDisk(t *testing.T) {
	plain := bytes.Repeat([]byte("cache "), kvPiece/2) // three pieces
	var whole bytes.Buffer
	if err := kvSeal(&whole, bytes.NewReader(plain), kvTestKey(1), kvHeader{Model: "m"}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{0, 100, kvPiece / 2, kvPiece + 10, 2 * kvPiece, whole.Len() - 1} {
		if err := kvSeal(&failAfter{n}, bytes.NewReader(plain), kvTestKey(1), kvHeader{Model: "m"}); err == nil {
			t.Errorf("full after %d of %d bytes: no error", n, whole.Len())
		}
		if _, err := kvOpen(&failAfter{n}, bytes.NewReader(whole.Bytes()), kvTestKey(1)); n < len(plain) && err == nil {
			t.Errorf("no RAM after %d of %d bytes: no error", n, len(plain))
		}
	}
	if err := kvSeal(io.Discard, io.MultiReader(strings.NewReader("x"), &brokenReader{err: errors.New("read error")}), kvTestKey(1), kvHeader{}); err == nil {
		t.Error("the RAM copy could not be read to its end: no error")
	}
	if err := kvSeal(io.Discard, strings.NewReader("x"), []byte("short"), kvHeader{}); err == nil {
		t.Error("a key of the wrong length was used")
	}
	if err := kvSeal(io.Discard, strings.NewReader("x"), kvTestKey(1), kvHeader{Model: strings.Repeat("m", kvHeaderMax)}); err == nil {
		t.Error("a header that kvOpen would refuse was written")
	}
}

// ---------- the controller's side: keys ----------

// A keys file that cannot be read costs every cache, and the nodes are told to delete what nobody can open.
func TestKVKeysFileDamaged(t *testing.T) {
	for name, damage := range map[string]func(p string) error{
		"not JSON": func(p string) error { return os.WriteFile(p, []byte(`{"c1":{"id`), 0o600) },
		"cannot be read": func(p string) error {
			if err := os.Remove(p); err != nil {
				return err
			}
			return os.Mkdir(p, 0o700)
		},
	} {
		c, drops := kvController(t)
		t.Cleanup(func() { forgetUnsaved(c.dataDir) }) // the folder in the way of the file keeps its save waiting
		c.chats["c1"] = &Chat{ID: "c1"}
		msgs := []ChatMessage{{Role: "user", Content: "hi"}}
		first := c.withChatKV("c1", "n", InferenceSpec{Messages: msgs}).KV
		if err := damage(c.kvKeysPath()); err != nil {
			t.Fatal(err)
		}
		c.kvRecs = nil // the controller starts again
		if side := c.withChatKVSide("c1", "n", InferenceSpec{Messages: msgs}).KV; side != nil {
			t.Errorf("%s: a side question made a cache", name)
		}
		second := c.withChatKV("c1", "n", InferenceSpec{Messages: msgs}).KV
		if second == nil || second.ID == first.ID || bytes.Equal(second.Key, first.Key) {
			t.Fatalf("%s: %+v after %+v", name, second, first)
		}
		if d := drops(1); len(d) != 1 || !d[0].All {
			t.Errorf("%s: the nodes were told %+v, want one drop of everything", name, d)
		}
	}
}

// A question on the side (memory) uses the chat's cache when it continues it, and never replaces it.
func TestKVSideQuestions(t *testing.T) {
	c, drops := kvController(t)
	c.chats["c1"] = &Chat{ID: "c1"}
	u := func(s string) ChatMessage { return ChatMessage{Role: "user", Content: s} }
	if c.withChatKVSide("c1", "n", InferenceSpec{Messages: []ChatMessage{u("hi")}}).KV != nil {
		t.Error("a side question started a cache for a chat that has none")
	}
	main := c.withChatKV("c1", "n", InferenceSpec{Messages: []ChatMessage{u("hi")}}).KV
	if s := c.withChatKVSide("c1", "n", InferenceSpec{Messages: []ChatMessage{u("something else")}}).KV; s != nil {
		t.Error("a side question with another prompt took the chat's cache")
	}
	if s := c.withChatKVSide("c1", "n", InferenceSpec{Messages: []ChatMessage{u("hi"), {Role: "assistant", Content: "yes"}, {Role: "user", Content: "remember?", own: -1}}}).KV; s == nil || s.ID != main.ID {
		t.Errorf("a side question that continues the chat: %+v", s)
	}
	if again := c.withChatKV("c1", "n", InferenceSpec{Messages: []ChatMessage{u("hi"), {Role: "assistant", Content: "yes"}, u("more")}}).KV; again == nil || again.ID != main.ID {
		t.Error("the chat lost its cache to a side question")
	}
	if d := drops(); len(d) != 0 {
		t.Errorf("drops: %+v", d)
	}
	// A node that answers with another engine has no slots to save.
	c.mu.Lock()
	c.nodes["n"].Hello.Attach = &AttachInfo{}
	attached := c.engineLocked("n")
	c.mu.Unlock()
	if attached && c.withChatKV("c1", "n", InferenceSpec{Messages: []ChatMessage{u("hi")}}).KV != nil {
		t.Error("an attached server was sent a cache key")
	}
}

// Everything that changes what the model reads changes the mark, so an old cache is never taken for the new prompt.
func TestKVMarksCoverTheWholeMessage(t *testing.T) {
	base := ChatMessage{Role: "tool", Content: "42", ToolCallID: "c1"}
	seen := map[string]string{}
	for name, m := range map[string]ChatMessage{
		"as it was":       base,
		"content":         {Role: "tool", Content: "43", ToolCallID: "c1"},
		"which call":      {Role: "tool", Content: "42", ToolCallID: "c2"},
		"role":            {Role: "assistant", Content: "42", ToolCallID: "c1"},
		"an image":        {Role: "tool", Content: "42", ToolCallID: "c1", Images: []string{"data:a"}},
		"another image":   {Role: "tool", Content: "42", ToolCallID: "c1", Images: []string{"data:b"}},
		"a tool call":     {Role: "tool", Content: "42", ToolCallID: "c1", ToolCalls: []WireToolCall{{ID: "x"}}},
		"other tool call": {Role: "tool", Content: "42", ToolCallID: "c1", ToolCalls: []WireToolCall{{ID: "y"}}},
		"moved border":    {Role: "tool", Content: "42c", ToolCallID: "1"},
	} {
		mark := kvMarks([]ChatMessage{m})[0]
		if was, dup := seen[mark]; dup {
			t.Errorf("%q and %q have the same mark", name, was)
		}
		seen[mark] = name
	}
	a, u := "a"+strings.Repeat("0", kvMarkLen), "o"+strings.Repeat("1", kvMarkLen)
	for _, bad := range [][2][]string{
		{{a, ""}, {a, "x"}},   // a mark from a damaged file
		{{u, "o"}, {u, "o1"}}, // the same, without a hash
		{{a, u}, {a, "a" + u[1:]}},
		{{a, u}, {a, ""}},
	} {
		if kvContinues(bad[0], bad[1]) {
			t.Errorf("%q continues %q", bad[1], bad[0])
		}
	}
}

func TestKVReconcileWhenOff(t *testing.T) {
	c, drops := kvController(t)
	c.chats["c1"] = &Chat{ID: "c1"}
	c.withChatKV("c1", "n", InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "hi"}}})
	c.kvReconcile()
	if len(drops()) != 0 || len(c.kvRecs) != 1 {
		t.Fatal("a chat that exists lost its key")
	}
	c.settings.KVCache = kvModeOff // while a request was under way
	c.kvRecs = nil
	c.kvReconcile()
	if d := drops(1); len(d) != 1 || !d[0].All {
		t.Errorf("told the nodes %+v, want one drop of everything", d)
	}
	c.kvReconcile()
	if d := drops(); len(d) != 1 {
		t.Errorf("told the nodes again with nothing left: %+v", d)
	}
	if b, _ := os.ReadFile(c.kvKeysPath()); strings.Contains(string(b), "key") {
		t.Errorf("keys left in the file: %s", b)
	}
	// Dropping works for a node the controller has just forgotten or that has not said hello.
	c.liveLocked("ghost").conn, c.liveLocked("new").conn = &nodeConn{}, &nodeConn{}
	c.nodes["new"] = &NodeRec{ID: "new"}
	if got := c.kvNodes(); len(got) != 1 {
		t.Errorf("%d nodes with chat caches, want 1", len(got))
	}
}
