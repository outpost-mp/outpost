package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSlots stands in for llama-server's slot files: each slot holds a text,
// "save" writes it to the named file, "restore" reads it back. The name is a
// file number, as llama-server gets it; the stand-in runs inside the test, so
// it opens the node's own handle on the same RAM file through /proc/self/fd,
// the way llama-server opens its inherited one.
type fakeSlots struct {
	mu    sync.Mutex
	mem   []*os.File
	slots map[int]string
	calls []string
	busy  map[int]bool  // what GET /slots calls busy
	gate  chan struct{} // when set, a save waits here after writing its file
}

func (f *fakeSlots) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/slots" {
		f.mu.Lock()
		defer f.mu.Unlock()
		var list []map[string]any
		for i := range f.mem {
			list = append(list, map[string]any{"id": i, "is_processing": f.busy[i]})
		}
		json.NewEncoder(w).Encode(list)
		return
	}
	slot, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/slots/"))
	var body struct {
		Filename string `json:"filename"`
	}
	json.NewDecoder(r.Body).Decode(&body)
	action := r.URL.Query().Get("action")
	f.mu.Lock()
	f.calls = append(f.calls, fmt.Sprintf("%s %d", action, slot))
	gate := f.gate
	var err error
	path := ""
	if n, e := strconv.Atoi(body.Filename); e == nil && n-3 >= 0 && n-3 < len(f.mem) {
		path = fmt.Sprintf("%s%d", kvSlotDir, f.mem[n-3].Fd())
	}
	switch action {
	case "save":
		err = os.WriteFile(path, []byte(f.slots[slot]), 0o600) // opens for writing and truncates, as fopen("wb") does
	case "restore":
		var b []byte
		if b, err = os.ReadFile(path); err == nil {
			f.slots[slot] = string(b)
		}
	case "erase":
		f.slots[slot] = ""
	}
	f.mu.Unlock()
	if action == "save" && gate != nil {
		<-gate
	}
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	fmt.Fprint(w, `{"n_saved":5000,"n_restored":5000}`)
}

func (f *fakeSlots) set(slot int, text string) {
	f.mu.Lock()
	f.slots[slot] = text
	f.mu.Unlock()
}

func (f *fakeSlots) get(slot int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.slots[slot]
}

func (f *fakeSlots) called() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, ", ")
}

// kvNode is a node whose model manager believes a server with parallel slots
// is loaded; the server is a fakeSlots.
func kvNode(t *testing.T, parallel int) (*Node, *fakeSlots) {
	t.Helper()
	if !kvMemSupported() {
		t.Skip("chat caches need Linux")
	}
	n := storageNode(t)
	f := &fakeSlots{slots: map[int]string{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	st := n.kvNew(ModelLoad{Name: "m", Ctx: 4096}, filepath.Join(n.modelsDir(), "m", "a.gguf"), nil, parallel)
	if st == nil {
		t.Fatal("no chat cache state")
	}
	f.mem = st.mem
	t.Cleanup(func() {
		srv.Close() // as in the node, the server has ended before its files are closed: a request it still handles reads them
		n.kvAfterStop(st)
	})
	l := n.llama
	l.srv, l.ready, l.model, l.port, l.kv = fakeChild(), true, "m", port, st
	return n, f
}

func kvRef(b byte) *KVRef {
	return &KVRef{ID: strings.Repeat(fmt.Sprintf("%02x", b), 16), Key: kvTestKey(b)}
}

// turn runs one request of a chat: the slot is taken, the "model" writes text
// to it, and the slot is given back.
func turn(t *testing.T, n *Node, f *fakeSlots, ref *KVRef, text string, tokens int) int {
	t.Helper()
	st, slot := n.llama.kvAcquire(context.Background(), ref)
	if st == nil {
		t.Fatal("no state")
	}
	if slot >= 0 && text != "" {
		f.set(slot, text)
	}
	n.llama.kvRelease(st, slot, &InferenceOutput{PromptTokens: tokens}, promptProgress{})
	return slot
}

// ramLeftovers are the RAM files that still hold a plain cache.
func ramLeftovers(t *testing.T, n *Node) []string {
	t.Helper()
	n.llama.mu.Lock()
	st := n.llama.kv
	n.llama.mu.Unlock()
	var out []string
	if st == nil {
		return nil
	}
	for i, f := range st.mem {
		if info, err := f.Stat(); err == nil && info.Size() > 0 {
			out = append(out, fmt.Sprintf("slot %d: %d bytes", i, info.Size()))
		}
	}
	return out
}

func TestKVSavedWhenAnotherChatTakesTheSlotAndLoadedBack(t *testing.T) {
	n, f := kvNode(t, 1)
	a, b := kvRef(0xa1), kvRef(0xb2)
	secret := "chat A said: the launch code is swordfish " + strings.Repeat("x", 200)
	turn(t, n, f, a, secret, 5000)
	if _, err := os.Stat(n.kvPath(a.ID, false)); err == nil {
		t.Fatal("nothing should be written while the chat still has its slot")
	}
	turn(t, n, f, a, secret, 5200) // the same chat again: no file work at all
	if f.called() != "" {
		t.Fatalf("calls for a chat that kept its slot: %s", f.called())
	}
	turn(t, n, f, b, "chat B text", 5000)
	raw, err := os.ReadFile(n.kvPath(a.ID, false))
	if err != nil {
		t.Fatalf("chat A's cache was not saved when B took the slot: %v (%s)", err, f.called())
	}
	if bytes.Contains(raw, []byte("swordfish")) || bytes.Contains(raw, a.Key) {
		t.Fatal("the file on disk holds the plain cache or the key")
	}
	if st, _ := os.Stat(n.kvPath(a.ID, false)); st.Mode().Perm() != 0o600 {
		t.Errorf("file mode %v", st.Mode().Perm())
	}
	if left := ramLeftovers(t, n); len(left) != 0 {
		t.Fatalf("plain copies left in RAM: %v", left)
	}
	// B's key does not open A's file.
	if _, err := kvOpen(io.Discard, bytes.NewReader(raw), b.Key); err == nil {
		t.Fatal("another chat's key opened the file")
	}
	// A comes back: B is saved, A is loaded onto the slot.
	turn(t, n, f, a, "", 5300)
	if f.get(0) != secret {
		t.Fatalf("chat A's cache was not loaded back: %q (%s)", f.get(0), f.called())
	}
	if _, err := os.Stat(n.kvPath(b.ID, false)); err != nil {
		t.Fatal("chat B's cache was not saved")
	}
	if left := ramLeftovers(t, n); len(left) != 0 {
		t.Fatalf("plain copies left in RAM after a load: %v", left)
	}
	for _, p := range []string{n.kvDir(), n.dataDir} {
		filepath.WalkDir(p, func(path string, d os.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				if b, _ := os.ReadFile(path); bytes.Contains(b, []byte("swordfish")) {
					t.Errorf("plain cache on disk in %s", path)
				}
			}
			return nil
		})
	}
}

func TestKVSmallPromptsAndOtherRequests(t *testing.T) {
	n, f := kvNode(t, 2)
	// Before any chat cache is used, llama-server picks the slot as it always did.
	if slot := turn(t, n, f, nil, "", 100); slot != -1 {
		t.Fatalf("slot %d chosen for a request before chat caches were used", slot)
	}
	a := kvRef(0xa1)
	sa := turn(t, n, f, a, "short chat", 300)
	// A request without a cache (a task, the API) takes the other slot, not the chat's.
	if so := turn(t, n, f, nil, "task", 9000); so == sa || so < 0 {
		t.Fatalf("a request without a cache got slot %d, the chat is on %d", so, sa)
	}
	// Two more chats: the small one is pushed out and is not worth a file.
	turn(t, n, f, kvRef(0xb2), "b", 6000)
	turn(t, n, f, kvRef(0xc3), "c", 6000)
	if _, err := os.Stat(n.kvPath(a.ID, false)); err == nil {
		t.Fatal("a 300 token prompt was saved")
	}
	if got := turn(t, n, f, &KVRef{ID: "../../etc/passwd", Key: kvTestKey(1)}, "", 5000); got < 0 {
		t.Fatal("a request with a bad cache id must still get a slot")
	}
	ents, _ := os.ReadDir(n.kvDir())
	for _, e := range ents {
		if !validKVID(strings.TrimSuffix(e.Name(), ".kv")) && e.Name() != "session" {
			t.Errorf("unexpected file %s", e.Name())
		}
	}
}

func TestKVUnloadSavesAndSessionOnlyIsWiped(t *testing.T) {
	n, f := kvNode(t, 1)
	keep, sess := kvRef(0xa1), kvRef(0xb2)
	sess.Session = true
	turn(t, n, f, keep, "kept chat", 5000)
	turn(t, n, f, sess, "session chat", 5000)
	turn(t, n, f, kvRef(0xc3), "third", 5000) // pushes the session chat out: it is saved, in its own folder
	turn(t, n, f, sess, "session chat", 5000)
	turn(t, n, f, keep, "kept chat", 5000)
	l := n.llama
	l.mu.Lock()
	st, srv := l.kv, l.kvServerLocked()
	l.kv = nil
	l.mu.Unlock()
	hadSession := false
	if ents, _ := os.ReadDir(n.kvSessionDir()); len(ents) > 0 {
		hadSession = true
	}
	n.kvBeforeStop(st, srv)
	n.kvAfterStop(st)
	if !hadSession {
		t.Error("the session-only chat was never saved while the model was loaded")
	}
	if _, err := os.Stat(n.kvPath(keep.ID, false)); err != nil {
		t.Errorf("the kept chat's cache was not saved at unload: %v (%s)", err, f.called())
	}
	if ents, _ := os.ReadDir(n.kvSessionDir()); len(ents) != 0 {
		t.Errorf("session-only caches survived the unload: %v", ents)
	}
	if _, err := st.mem[0].Stat(); err == nil {
		t.Error("the RAM file is still open after the unload")
	}
	// The next load (a new server) loads the kept chat back and has nothing for the session one.
	st2 := n.kvNew(ModelLoad{Name: "m", Ctx: 4096}, filepath.Join(n.modelsDir(), "m", "a.gguf"), nil, 1)
	f.mu.Lock()
	f.mem, f.slots, f.calls = st2.mem, map[int]string{}, nil
	f.mu.Unlock()
	l.mu.Lock()
	l.kv = st2
	l.mu.Unlock()
	slot := turn(t, n, f, keep, "", 5100)
	if f.get(slot) != "kept chat" {
		t.Fatalf("after a reload the kept chat's cache is %q (%s)", f.get(slot), f.called())
	}
	slot = turn(t, n, f, sess, "", 5100)
	if strings.Contains(f.get(slot), "session chat") || strings.Count(f.called(), "restore") != 1 {
		t.Fatalf("a session-only cache came back after an unload: %q (%s)", f.get(slot), f.called())
	}
}

func TestKVNotLoadedIntoAnotherModelOrWithAWrongKey(t *testing.T) {
	n, f := kvNode(t, 1)
	a := kvRef(0xa1)
	turn(t, n, f, a, "made by model m", 5000)
	turn(t, n, f, kvRef(0xb2), "b", 5000)
	if _, err := os.Stat(n.kvPath(a.ID, false)); err != nil {
		t.Fatal(err)
	}
	// The same chat id with another key (it cannot happen through the controller): no load, file deleted.
	bad := &KVRef{ID: a.ID, Key: kvTestKey(0x77)}
	slot := turn(t, n, f, bad, "", 5000)
	if strings.Contains(f.get(slot), "made by model m") {
		t.Fatal("a wrong key loaded the cache")
	}
	if _, err := os.Stat(n.kvPath(a.ID, false)); err == nil {
		t.Fatal("a file that does not open should be deleted")
	}
	// A cache made with other load settings is thrown away, not loaded.
	c := kvRef(0xc3)
	turn(t, n, f, c, "made with ctx 4096", 5000)
	turn(t, n, f, kvRef(0xb2), "b", 5000)
	n.llama.mu.Lock()
	n.llama.kv.sig = "another model file"
	n.llama.mu.Unlock()
	slot = turn(t, n, f, c, "", 5000)
	if strings.Contains(f.get(slot), "ctx 4096") {
		t.Fatal("a cache from other load settings was loaded")
	}
	if _, err := os.Stat(n.kvPath(c.ID, false)); err == nil {
		t.Fatal("a cache from other load settings should be deleted")
	}
}

func kvWaitGone(t *testing.T, path string) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if _, err := os.Stat(path); err != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s was not deleted", path)
}

func TestKVDrop(t *testing.T) {
	n, f := kvNode(t, 1)
	a, b := kvRef(0xa1), kvRef(0xb2)
	turn(t, n, f, a, "a", 5000)
	turn(t, n, f, b, "b", 5000) // a saved, b on the slot
	n.kvDrop(KVDrop{IDs: []string{a.ID, b.ID, "../x"}})
	kvWaitGone(t, n.kvPath(a.ID, false))
	// b was on the slot and is disowned at once: the next chat does not save it.
	turn(t, n, f, kvRef(0xc3), "c", 5000)
	time.Sleep(50 * time.Millisecond)
	if _, err := os.Stat(n.kvPath(b.ID, false)); err == nil {
		t.Fatalf("a dropped chat's cache was saved again (%s)", f.called())
	}
	// Drop everything.
	turn(t, n, f, a, "a", 5000)
	n.kvDrop(KVDrop{All: true})
	for i := 0; i < 200 && len(n.kvFiles()) > 0; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if left := n.kvFiles(); len(left) != 0 {
		t.Fatalf("files left after drop all: %v", left)
	}
}

// A chat is deleted while its cache is being saved: the file must not appear afterwards.
func TestKVDropDuringSave(t *testing.T) {
	n, f := kvNode(t, 1)
	a := kvRef(0xa1)
	turn(t, n, f, a, "a", 5000)
	gate := make(chan struct{})
	f.mu.Lock()
	f.gate = gate
	f.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		turn(t, n, f, kvRef(0xb2), "b", 5000) // pushes a out: the save starts and waits
	}()
	for i := 0; i < 200 && !strings.Contains(f.called(), "save"); i++ {
		time.Sleep(5 * time.Millisecond)
	}
	n.kvDrop(KVDrop{IDs: []string{a.ID}})
	close(gate)
	<-done
	time.Sleep(50 * time.Millisecond)
	if _, err := os.Stat(n.kvPath(a.ID, false)); err == nil {
		t.Fatal("the cache of a chat deleted during its save was written")
	}
	if left := ramLeftovers(t, n); len(left) != 0 {
		t.Fatalf("plain copies left in RAM: %v", left)
	}
}

func writeKV(t *testing.T, n *Node, b byte, size int, old time.Duration) string {
	t.Helper()
	p := n.kvPath(kvRef(b).ID, false)
	writeBytes(t, p, size)
	when := time.Now().Add(-old)
	os.Chtimes(p, when, when)
	return p
}

// The owner's rule: stored models that are not in use go before chat caches,
// and when caches must go, the oldest go first.
func TestKVCleanupOrderForAModelCopy(t *testing.T) {
	n := storageNode(t)
	writeStoredModel(t, n, "unused", 1000, true)
	writeStoredModel(t, n, "loaded", 1000, true)
	age(t, n, "unused", 48*time.Hour)
	n.llama.model, n.llama.srv = "loaded", fakeChild()
	oldest := writeKV(t, n, 1, 400, 72*time.Hour)
	middle := writeKV(t, n, 2, 400, 24*time.Hour)
	newest := writeKV(t, n, 3, 400, time.Hour)
	used := n.measureStorage().Total
	if u := n.measureStorage(); u.ChatCaches != 1200 {
		t.Fatalf("chat caches measured as %d", u.ChatCaches)
	}
	n.applySettings(NodeSettings{StorageLimit: used + 200})
	rp := &Reclaim{Names: []string{"unused", "loaded"}}
	// 1000 more needs 800 freed: the unused model covers it, no cache is touched.
	if err := n.makeRoom(1000, "incoming", rp); err != nil {
		t.Fatal(err)
	}
	if exist(n, "unused") || len(n.kvFiles()) != 3 {
		t.Fatalf("the unused model must go before any cache: model there=%v caches=%d", exist(n, "unused"), len(n.kvFiles()))
	}
	// Now no model is left to remove: 500 more than fits, so the two oldest caches go.
	used = n.measureStorage().Total
	n.applySettings(NodeSettings{StorageLimit: used})
	if err := n.makeRoom(500, "incoming2", rp); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{oldest: false, middle: false, newest: true} {
		if _, err := os.Stat(p); (err == nil) != want {
			t.Errorf("%s exists=%v want %v", filepath.Base(p), err == nil, want)
		}
	}
	if !exist(n, "loaded") {
		t.Error("the loaded model was removed")
	}
	// "Refuse" keeps every model but still gives up caches for a model.
	n.applySettings(NodeSettings{StorageLimit: n.measureStorage().Total, StorageFull: "refuse"})
	if err := n.makeRoom(300, "incoming3", rp); err != nil {
		t.Fatalf("a cache stopped a model from being stored: %v", err)
	}
	if _, err := os.Stat(newest); err == nil {
		t.Error("the last cache should have made room")
	}
	n.applySettings(NodeSettings{StorageLimit: n.measureStorage().Total, StorageFull: "refuse"})
	if err := n.makeRoom(300, "incoming4", rp); err == nil {
		t.Error("nothing left to remove: this must be refused")
	}
}

func TestKVMakeRoomForACache(t *testing.T) {
	n := storageNode(t)
	writeStoredModel(t, n, "unused", 1000, true)
	age(t, n, "unused", 48*time.Hour)
	oldest := writeKV(t, n, 1, 400, 72*time.Hour)
	mine := writeKV(t, n, 2, 400, 100*time.Hour) // the chat being saved: never removed for itself
	newest := writeKV(t, n, 3, 400, time.Hour)
	n.applySettings(NodeSettings{StorageLimit: n.measureStorage().Total})
	rp := &Reclaim{Names: []string{"unused"}}
	if err := n.kvMakeRoom(600, rp, kvRef(2).ID); err != nil {
		t.Fatal(err)
	}
	if exist(n, "unused") || len(n.kvFiles()) != 3 {
		t.Fatal("the unused model must go first")
	}
	n.applySettings(NodeSettings{StorageLimit: n.measureStorage().Total})
	if err := n.kvMakeRoom(300, rp, kvRef(2).ID); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{oldest: false, mine: true, newest: true} {
		if _, err := os.Stat(p); (err == nil) != want {
			t.Errorf("%s exists=%v want %v", filepath.Base(p), err == nil, want)
		}
	}
	// Not enough even with everything removed: nothing is deleted.
	n.applySettings(NodeSettings{StorageLimit: n.measureStorage().Total})
	if err := n.kvMakeRoom(5000, rp, kvRef(2).ID); err == nil {
		t.Fatal("expected no room")
	}
	if len(n.kvFiles()) != 2 {
		t.Fatal("files were deleted although the cache could not fit anyway")
	}
	// "Refuse" on the node's limit: no model is removed for a cache.
	writeStoredModel(t, n, "other", 1000, true)
	n.applySettings(NodeSettings{StorageLimit: n.measureStorage().Total, StorageFull: "refuse"})
	if err := n.kvMakeRoom(300, &Reclaim{Enabled: true, Names: []string{"other"}}, kvRef(2).ID); err != nil {
		t.Fatal(err)
	}
	if !exist(n, "other") {
		t.Fatal("a model was removed for a cache on a node set to refuse")
	}
}

func TestKVSweepRemovesOldCaches(t *testing.T) {
	n := storageNode(t)
	old := writeKV(t, n, 1, 10, kvMaxAge+time.Hour)
	fresh := writeKV(t, n, 2, 10, time.Hour)
	n.kvSweep()
	if _, err := os.Stat(old); err == nil {
		t.Error("a cache older than the limit was kept")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("a recent cache was removed")
	}
}

func TestKVOffForPooledVisionAndOwnArgs(t *testing.T) {
	if !kvMemSupported() {
		t.Skip("chat caches need Linux")
	}
	n := storageNode(t)
	for name, ml := range map[string]ModelLoad{
		"pooled":    {Name: "m", RPC: []string{"192.0.2.1:1"}},
		"vision":    {Name: "m", MMProj: "p.gguf"},
		"own args":  {Name: "m", ExtraArgs: []string{"--slot-save-path", "/tmp/x"}},
		"own slots": {Name: "m", ExtraArgs: []string{"-np", "2"}},
	} {
		if n.kvNew(ml, "x", nil, 1) != nil {
			t.Errorf("%s: chat caches should be off", name)
		}
	}
	for name, ml := range map[string]ModelLoad{"plain": {Name: "m"}} {
		st := n.kvNew(ml, "x", nil, 3)
		if st == nil || len(st.mem) != 3 {
			t.Fatalf("%s: chat caches should be on with one RAM file per slot", name)
		}
		st.closeMem()
	}
}

// The whole node path: a chat's request names its slot to llama-server, the
// key and cache id are never sent to it, and the token count of the answer
// decides whether the cache is worth a file.
func TestKVChatCallUsesTheSlot(t *testing.T) {
	n, f := kvNode(t, 1)
	var mu sync.Mutex
	var bodies []string
	chat := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/slots/") {
			f.ServeHTTP(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
		f.set(0, "state after: "+string(b))
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":6000,\"completion_tokens\":5}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	srv := httptest.NewServer(chat)
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	n.llama.port, _ = strconv.Atoi(u.Port())
	ask := func(ref *KVRef, text string) {
		t.Helper()
		out, e := n.llama.chatT(context.Background(), InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: text}}, KV: ref}, func(bool, string) {}, nil, nil)
		if e != nil || out == nil || out.Text != "hi" {
			t.Fatalf("chat: %+v %+v", out, e)
		}
	}
	ask(nil, "before any cache") // llama-server chooses the slot, as before the feature
	a, b := kvRef(0xa1), kvRef(0xb2)
	ask(a, "from chat A")
	ask(b, "from chat B")
	ask(a, "chat A again")
	mu.Lock()
	defer mu.Unlock()
	if strings.Contains(bodies[0], "id_slot") {
		t.Errorf("a slot was named before chat caches were used: %s", bodies[0])
	}
	for i, body := range bodies[1:] {
		if !strings.Contains(body, `"id_slot":0`) {
			t.Errorf("request %d names no slot: %s", i+1, body)
		}
		keyJSON, _ := json.Marshal(a.Key)
		if strings.Contains(body, a.ID) || strings.Contains(body, string(keyJSON)) || strings.Contains(body, `"kv"`) {
			t.Errorf("request %d carries the cache id or key to llama-server: %s", i+1, body)
		}
	}
	if got := f.called(); got != "save 0, save 0, restore 0" {
		t.Errorf("slot calls: %s", got)
	}
	if !strings.Contains(f.get(0), "chat A again") {
		t.Errorf("slot after the last request: %q", f.get(0))
	}
}

// The plain copy of a cache must have no name on any file system: llama-server
// is pointed at its own open files, never at a folder such as /dev/shm (which
// the commands a node runs for tasks and chats may read and write) or /run
// (which a node service running as an ordinary account cannot write).
func TestKVPlainCopyHasNoPath(t *testing.T) {
	if !kvMemSupported() {
		t.Skip("chat caches need Linux")
	}
	if kvSlotDir != "/proc/self/fd/" {
		t.Fatalf("slot folder is %q", kvSlotDir)
	}
	f, err := kvMemFile()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	link, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", f.Fd()))
	if err != nil || !strings.HasPrefix(link, "/memfd:") {
		t.Fatalf("the RAM file is %q (%v), not an anonymous memory file", link, err)
	}
	if kvSlotFile(0) != "3" || kvSlotFile(2) != "5" {
		t.Error("llama-server's first extra file is number 3")
	}
}

// An unload saves caches without ever removing a stored model: the model that
// is about to load is not protected at that moment.
func TestKVUnloadNeverRemovesModels(t *testing.T) {
	n, f := kvNode(t, 1)
	writeStoredModel(t, n, "next", 1000, true)
	age(t, n, "next", 48*time.Hour)
	a := kvRef(0xa1)
	a.Reclaim = &Reclaim{Enabled: true, Names: []string{"next"}}
	turn(t, n, f, a, strings.Repeat("big cache ", 100), 5000)
	n.applySettings(NodeSettings{StorageLimit: n.measureStorage().Total})
	l := n.llama
	l.mu.Lock()
	st, srv := l.kv, l.kvServerLocked()
	l.kv, l.srv, l.model = nil, nil, ""
	l.mu.Unlock()
	n.kvBeforeStop(st, srv)
	if !exist(n, "next") {
		t.Fatal("saving a cache at unload removed the model that was about to load")
	}
	if _, err := os.Stat(n.kvPath(a.ID, false)); err == nil {
		t.Fatal("there was no room: the cache should not have been kept")
	}
}

// A request that is still saving or loading a cache counts as busy, so nothing unloads the model under it.
func TestKVBusyWhileSaving(t *testing.T) {
	n, f := kvNode(t, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/slots/") {
			f.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":6000,\"completion_tokens\":5}}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	n.llama.port, _ = strconv.Atoi(u.Port())
	turn(t, n, f, kvRef(0xa1), "a", 5000)
	gate := make(chan struct{})
	f.mu.Lock()
	f.gate = gate
	f.mu.Unlock()
	done := make(chan struct{})
	go func() {
		n.llama.chatT(context.Background(), InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "b"}}, KV: kvRef(0xb2)}, func(bool, string) {}, nil, nil)
		close(done)
	}()
	for i := 0; i < 200 && !strings.Contains(f.called(), "save"); i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if _, _, busy, _ := n.llama.status(); busy != 1 {
		t.Errorf("busy is %d while a cache is being saved for a request", busy)
	}
	if _, err := n.llama.unloadNow("test"); err != errUnloadBusy {
		t.Errorf("unload during a save: %v", err)
	}
	close(gate)
	<-done
	if _, _, busy, _ := n.llama.status(); busy != 0 {
		t.Errorf("busy is %d after the request", busy)
	}
}

// A file that the node cannot unpack right now (no room in RAM) is kept; one llama-server refuses is deleted.
func TestKVFileKeptOnLocalTrouble(t *testing.T) {
	n, f := kvNode(t, 1)
	a := kvRef(0xa1)
	turn(t, n, f, a, "a", 5000)
	turn(t, n, f, kvRef(0xb2), "b", 5000)
	n.llama.mu.Lock()
	st := n.llama.kv
	n.llama.mu.Unlock()
	closed, _ := kvMemFile()
	closed.Close() // as if an unload had closed the RAM file
	if _, err := n.kvOpenTo(closed, st, a); err == nil {
		t.Fatal("expected an error")
	}
	if _, err := os.Stat(n.kvPath(a.ID, false)); err != nil {
		t.Fatal("the sealed file was deleted because of a local problem")
	}
}

// The mechanism itself, with a real child process: a program that inherits the
// RAM files can write and read them under /proc/self/fd, as llama-server is
// told to, and the node sees what it wrote through its own handle.
func TestKVChildUsesInheritedRAMFiles(t *testing.T) {
	if !kvMemSupported() {
		t.Skip("chat caches need Linux")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	a, _ := kvMemFile()
	b, _ := kvMemFile()
	defer a.Close()
	defer b.Close()
	io.NewOffsetWriter(b, 0).Write([]byte("from the node"))
	cmd := exec.Command("sh", "-c", "printf 'old longer content' > "+kvSlotDir+kvSlotFile(0)+" && printf 'from the child' > "+kvSlotDir+kvSlotFile(0)+" && cat "+kvSlotDir+kvSlotFile(1))
	cmd.ExtraFiles = []*os.File{a, b}
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != "from the node" {
		t.Fatalf("child read %q, %v", out, err)
	}
	info, _ := a.Stat()
	got, _ := io.ReadAll(io.NewSectionReader(a, 0, info.Size()))
	if string(got) != "from the child" {
		t.Fatalf("node read %q from the file the child wrote", got)
	}
	if a.Truncate(0) != nil {
		t.Fatal("truncate")
	}
}

// A save that llama-server does not answer in time may still be writing the
// slot's RAM file. Nothing else may use that file afterwards: the next chat's
// cache must not be written into it (two chats' data in one file).
func TestKVUnfinishedSaveRetiresTheSlotFile(t *testing.T) {
	old := kvCallTimeout
	defer func() { kvCallTimeout = old }()
	n, f := kvNode(t, 1)
	a, b := kvRef(0xa1), kvRef(0xb2)
	turn(t, n, f, a, "a", 5000)
	turn(t, n, f, b, "b", 5000) // a is saved to a file
	gate := make(chan struct{})
	f.mu.Lock()
	f.gate = gate
	f.mu.Unlock()
	kvCallTimeout = 150 * time.Millisecond // only for the call that hangs: the ordinary saves may be slow
	turn(t, n, f, a, "", 5000)             // b's save hangs past the timeout; a must not be loaded into the same RAM file
	kvCallTimeout = old
	close(gate)
	f.mu.Lock()
	f.gate = nil
	f.mu.Unlock()
	if strings.Contains(f.called(), "restore") {
		t.Fatalf("a restore used the RAM file of a save that had not finished: %s", f.called())
	}
	n.llama.mu.Lock()
	st := n.llama.kv
	n.llama.mu.Unlock()
	if !st.bad[0].Load() {
		t.Fatal("the slot's RAM file should be retired")
	}
	calls := f.called()
	turn(t, n, f, b, "b", 5000)
	turn(t, n, f, a, "a", 5000)
	if f.called() != calls {
		t.Fatalf("slot file used again after an unfinished save: %s", f.called())
	}
	if _, err := os.Stat(n.kvPath(b.ID, false)); err == nil {
		t.Fatal("a cache from an unfinished save was kept")
	}
}

// Stopping a request does not cut a save short: llama-server would go on writing regardless.
func TestKVSaveOutlivesACancelledRequest(t *testing.T) {
	n, f := kvNode(t, 1)
	a := kvRef(0xa1)
	turn(t, n, f, a, "kept", 5000)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	st, slot := n.llama.kvAcquire(ctx, kvRef(0xb2))
	n.llama.kvRelease(st, slot, nil, promptProgress{})
	if _, err := os.Stat(n.kvPath(a.ID, false)); err != nil {
		t.Fatalf("the save was cut short by a stopped request: %v (%s)", err, f.called())
	}
	if st.bad[0].Load() || len(ramLeftovers(t, n)) != 0 {
		t.Fatal("slot file retired or RAM left over after a normal save")
	}
}

// An unload does not wait for a llama-server that no longer answers: the save before the stop ends with the
// unload's own budget, not with the minutes a save may take while the model stays loaded.
func TestKVUnloadDoesNotWaitForAHungServer(t *testing.T) {
	old := kvStopBudget
	kvStopBudget = 300 * time.Millisecond
	defer func() { kvStopBudget = old }()
	n, f := kvNode(t, 1)
	a := kvRef(0xa1)
	turn(t, n, f, a, "kept", 5000)
	gate := make(chan struct{})
	defer close(gate)
	f.mu.Lock()
	f.gate = gate // the save never answers
	f.mu.Unlock()
	l := n.llama
	l.mu.Lock()
	st, srv := l.kv, l.kvServerLocked()
	l.kv = nil
	l.mu.Unlock()
	start := time.Now()
	n.kvBeforeStop(st, srv)
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("the unload waited %s for a server that did not answer", d.Round(time.Millisecond))
	}
	if _, err := os.Stat(n.kvPath(a.ID, false)); err == nil {
		t.Fatal("a cache from a save that never finished was kept")
	}
}

func TestKVWhyOffNamesTheReason(t *testing.T) {
	n := storageNode(t)
	for _, c := range []struct {
		ml   ModelLoad
		want string
	}{
		{ModelLoad{Name: "m", MMProj: "p.gguf"}, "image projector"},
		{ModelLoad{Name: "m", ExtraArgs: []string{"-np", "2"}}, "extra arguments"},
	} {
		got := n.kvWhyOff(c.ml, nil)
		if !kvMemSupported() {
			if !strings.Contains(got, "on Linux") {
				t.Fatalf("off this system: %q", got)
			}
			continue
		}
		if !strings.Contains(got, c.want) {
			t.Errorf("%+v: %q", c.ml, got)
		}
	}
	if kvMemSupported() && n.kvWhyOff(ModelLoad{Name: "m"}, nil) != "" {
		t.Error("a plain load must have chat caches")
	}
}

// A save makes the next request wait, so a cache is kept only when reading the
// chat again would cost several times the save (lab run 115: a GPU node saved
// seven caches at 3 to 4 seconds each and loaded none).
func TestKVWorthWeighsTheSave(t *testing.T) {
	st := &kvState{speed: 500} // tokens a second
	if !st.worth(5000) {
		t.Fatal("10 s to read again and no save seen yet: keep")
	}
	st.saveNs.Store(int64(700 * time.Microsecond)) // 3.5 s for 5000 tokens
	if st.worth(5000) {
		t.Fatal("10 s to read again against a 3.5 s save: not worth it")
	}
	if !strings.Contains(st.whyNot(5000), "saving them takes about 3.5s") {
		t.Fatalf("reason: %s", st.whyNot(5000))
	}
	st.speed = 80 // a CPU node: over a minute to read again
	if !st.worth(5000) {
		t.Fatal("62 s to read again against a 3.5 s save: keep")
	}
	st.saveNs.Store(0)
	st.speed = 2000
	if st.worth(5000) || !strings.Contains(st.whyNot(5000), "kept from 5s") {
		t.Fatal("under 5 s to read again is never kept")
	}
}

// Stop pressed while the chat's cache is being prepared: nothing of the chat is on the slot, so its next message must
// load the file that is there.
func TestKVStoppedWhilePreparingLoadsNextTime(t *testing.T) {
	n, f := kvNode(t, 1)
	a, b := kvRef(0xa1), kvRef(0xb2)
	turn(t, n, f, a, "chat A text", 5000)
	turn(t, n, f, b, "chat B text", 5000) // A is saved, B holds the slot
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	st, slot := n.llama.kvAcquire(ctx, a)
	if st == nil {
		t.Fatal("no state")
	}
	n.llama.kvRelease(st, slot, nil, promptProgress{}) // the request ends without running
	if _, err := os.Stat(n.kvPath(a.ID, false)); err != nil {
		t.Fatalf("chat A's file is gone: %v", err)
	}
	turn(t, n, f, a, "", 5100)
	if got := f.get(0); got != "chat A text" {
		t.Errorf("the slot holds %q, chat A's cache was not loaded (%s)", got, f.called())
	}
}

// One slow save must not end the keeping of caches for as long as the model runs.
func TestKVSlowSaveIsMeasuredAgain(t *testing.T) {
	st := &kvState{speed: 500}
	st.saveNs.Store(int64(5 * time.Second / 8000)) // 5 s for 8,000 tokens that are read again in 16 s
	if st.worth(8000) {
		t.Fatal("the fixture should be refused")
	}
	kept := 0
	for range 2 * (kvSlowTries + 1) {
		if st.keepNow(8000) {
			kept++
		}
	}
	if kept != 2 {
		t.Errorf("kept %d of %d, want one in %d to measure again", kept, 2*(kvSlowTries+1), kvSlowTries+1)
	}
	for range 3 * kvSlowTries {
		if st.keepNow(500) || st.keepNow(2000) { // too small, or read again in 4 s
			t.Fatal("kept a cache that is worth no file")
		}
	}
	st.saveNs.Store(int64(time.Second / 8000))
	if !st.keepNow(8000) {
		t.Error("a quick save again, and still refused")
	}
}

// Stop in the middle of a first answer, or an answer cut off while it was still thinking, reports no token counts. The chat
// has been read all the same, and its cache is worth keeping when another chat takes the slot.
func TestKVKeepsAChatThatWasStoppedWhileItAnswered(t *testing.T) {
	for name, out := range map[string]*InferenceOutput{"stopped": nil, "thinking cut off": {FinishReason: "think_limit"}} {
		t.Run(name, func(t *testing.T) {
			n, f := kvNode(t, 1)
			a := kvRef(0xa1)
			st, slot := n.llama.kvAcquire(context.Background(), a)
			f.set(slot, "a long document")
			n.llama.kvRelease(st, slot, out, promptProgress{Total: 9000, Processed: 9000, TimeMs: 60000})
			turn(t, n, f, kvRef(0xb2), "b", 5000)
			if _, err := os.Stat(n.kvPath(a.ID, false)); err != nil {
				t.Errorf("the chat has to be read from the start again: %v (%s)", err, f.called())
			}
		})
	}
}
