package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestKVContinues(t *testing.T) {
	m := func(role, text string) ChatMessage { return ChatMessage{Role: role, Content: text} }
	base := []ChatMessage{m("system", "s"), m("user", "u1"), m("assistant", "a1"), m("user", "u2")}
	with := func(extra ...ChatMessage) []string {
		return kvMarks(append(append([]ChatMessage(nil), base...), extra...))
	}
	cases := []struct {
		name string
		next []string
		want bool
	}{
		{"the same prompt again (regenerate)", with(), true},
		{"the next turn", with(m("assistant", "a2"), m("user", "u3")), true},
		{"an earlier message of the person edited", kvMarks([]ChatMessage{m("system", "s"), m("user", "u1 edited"), m("assistant", "a1"), m("user", "u2")}), false},
		{"the last message of the person edited", kvMarks([]ChatMessage{m("system", "s"), m("user", "u1"), m("assistant", "a1"), m("user", "u2 edited")}), false},
		{"a message of the person deleted", kvMarks([]ChatMessage{m("system", "s"), m("user", "u1"), m("assistant", "a1")}), false},
		{"the instructions changed", kvMarks([]ChatMessage{m("system", "s2"), m("user", "u1"), m("assistant", "a1"), m("user", "u2")}), false},
		{"empty", nil, false},
	}
	prev := with()
	for _, c := range cases {
		if got := kvContinues(prev, c.next); got != c.want {
			t.Errorf("%s: %v want %v", c.name, got, c.want)
		}
	}
	// A tool loop's working messages may be worded differently in the stored chat afterwards.
	loop := with(m("assistant", "calling a tool"), m("tool", "result"))
	if !kvContinues(loop, with(m("assistant", "final answer"), m("user", "u3"))) {
		t.Error("the model's own turns at the end may differ")
	}
	if kvContinues(with(m("assistant", "a2"), m("user", "secret")), with(m("assistant", "a2"))) {
		t.Error("a removed message of the person must end the cache")
	}
	// Auto-continue's own "continue" message is not in the stored chat afterwards.
	cont := with(m("assistant", "half an answer"), m("user", chatContinueAsk))
	if !kvContinues(cont, with(m("assistant", "the whole answer"), m("user", "u3"))) {
		t.Error("an answer that was continued automatically must keep its cache")
	}
	// The same text in another role is not the same message.
	if kvMarks([]ChatMessage{m("user", "x")})[0][1:] == kvMarks([]ChatMessage{m("assistant", "x")})[0][1:] {
		t.Error("the role is not part of the mark")
	}
}

// kvController has one node that offers chat caches; drops sent to it are collected. drops(n) waits until n
// have arrived, and a moment longer for any that should not be there.
func kvController(t *testing.T) (*Controller, func(want ...int) []KVDrop) {
	t.Helper()
	c := chatController(t)
	c.nodes["n"].Hello = &Hello{Features: []string{kvFeatureName}}
	c.nodes["old"] = &NodeRec{ID: "old", Name: "old", Hello: &Hello{}}
	var mu sync.Mutex
	var drops []KVDrop
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		c.mu.Lock()
		c.liveLocked("n").conn = &nodeConn{conn: conn}
		c.mu.Unlock()
		holdConn(conn)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			_, b, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var env Envelope
			json.Unmarshal(b, &env)
			if env.Type == "kv.drop" {
				var d KVDrop
				json.Unmarshal(env.Body, &d)
				mu.Lock()
				drops = append(drops, d)
				mu.Unlock()
			}
		}
	}()
	for i := 0; i < 200; i++ {
		c.mu.Lock()
		ok := c.peekLiveLocked("n").conn != nil
		c.mu.Unlock()
		if ok {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	return c, func(want ...int) []KVDrop {
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			mu.Lock()
			n := len(drops)
			mu.Unlock()
			if len(want) == 0 || n >= want[0] {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		defer mu.Unlock()
		return append([]KVDrop(nil), drops...)
	}
}

// Web search for a small model adds the results to the person's last message
// for one request; the chat stores the message without them. That must not
// end the cache (it did on the lab, every turn), while an edit still must.
func TestKVSearchResultsKeepTheCache(t *testing.T) {
	c, drops := kvController(t)
	c.chats["c1"] = &Chat{ID: "c1"}
	sys, u1 := ChatMessage{Role: "system", Content: "s"}, ChatMessage{Role: "user", Content: "what is new"}
	asked := u1
	asked.addOwn("\n\n---\nWeb search results: a, b, c")
	if asked.own != len(u1.Content) || !strings.HasPrefix(asked.Content, u1.Content) {
		t.Fatalf("addOwn: %+v", asked)
	}
	s1 := c.withChatKV("c1", "n", InferenceSpec{Messages: []ChatMessage{sys, asked}})
	// The memory question rides on that very prompt.
	memq := ChatMessage{Role: "user", Content: memorySuggestSystem + "\n\nKnown facts:", own: -1}
	side := c.withChatKVSide("c1", "n", InferenceSpec{Messages: []ChatMessage{sys, asked, {Role: "assistant", Content: "a1"}, memq}})
	if side.KV == nil || side.KV.ID != s1.KV.ID {
		t.Fatal("the memory question must use the chat's cache")
	}
	// Next turn: the stored message has no results; new results ride on the new question.
	u2 := ChatMessage{Role: "user", Content: "and then"}
	u2.addOwn("\n\n---\nWeb search results: d")
	s2 := c.withChatKV("c1", "n", InferenceSpec{Messages: []ChatMessage{sys, u1, {Role: "assistant", Content: "a1"}, u2}})
	if s2.KV == nil || s2.KV.ID != s1.KV.ID {
		t.Fatal("search results added to a message ended the chat's cache")
	}
	if d := drops(0); len(d) != 0 {
		t.Fatalf("drops without a reason: %+v", d)
	}
	// A memory question that does not continue the chat runs without a cache and drops nothing.
	if got := c.withChatKVSide("c1", "n", InferenceSpec{Messages: []ChatMessage{{Role: "system", Content: "other"}, memq}}); got.KV != nil {
		t.Error("a side request that does not continue the chat got its cache")
	}
	if got := c.withChatKVSide("c2", "n", InferenceSpec{Messages: []ChatMessage{sys, memq}}); got.KV != nil {
		t.Error("a side request made a cache for a chat that has none")
	}
	if s := c.withChatKV("c1", "n", InferenceSpec{Messages: []ChatMessage{sys, u1, {Role: "assistant", Content: "a1"}, u2}}); s.KV == nil || s.KV.ID != s1.KV.ID || len(drops(0)) != 0 {
		t.Fatal("a side request ended the chat's cache")
	}
	// The person edits the question that had results: that ends it.
	edited := ChatMessage{Role: "user", Content: "and then?"}
	edited.addOwn("\n\n---\nWeb search results: d")
	s3 := c.withChatKV("c1", "n", InferenceSpec{Messages: []ChatMessage{sys, u1, {Role: "assistant", Content: "a1"}, edited}})
	if s3.KV == nil || s3.KV.ID == s1.KV.ID || len(drops(1)) != 1 {
		t.Fatal("an edited question kept its cache")
	}
	// Marks: the person's part alone decides, in place.
	plain, added := kvMarks([]ChatMessage{sys, u1}), kvMarks([]ChatMessage{sys, asked})
	if !kvContinues(added, plain) || kvOwnPart(added[1]) != kvOwnPart(plain[1]) || added[1] == plain[1] {
		t.Error("marks of a message with and without the addition")
	}
	if kvContinues(added, kvMarks([]ChatMessage{sys})) || kvContinues(added, kvMarks([]ChatMessage{sys, {Role: "assistant", Content: "what is new"}})) {
		t.Error("the person's message must still be there, in place and in its role")
	}
	// Text put in front (a search brief, a project's state) and behind, together.
	both := u1
	both.addOwn("\n\nfiles")
	both = withSearchBrief([]ChatMessage{both}, "brief")[0]
	if p, added := both.ownPart(); p != u1.Content || !added {
		t.Fatalf("own part %q", p)
	}
	front := withSearchBrief([]ChatMessage{u1}, "brief")[0]
	front.addOwn(" tail")
	if p, _ := front.ownPart(); p != u1.Content {
		t.Fatalf("own part %q", p)
	}
	if !kvContinues(kvMarks([]ChatMessage{sys, both}), plain) || !kvContinues(kvMarks([]ChatMessage{sys, front}), plain) {
		t.Error("text in front of the person's message ended the cache")
	}
	if kvContinues(kvMarks([]ChatMessage{sys, both}), kvMarks([]ChatMessage{sys, {Role: "user", Content: "what is old"}})) {
		t.Error("an edit under a brief kept the cache")
	}
	// Text the person typed after their own part's end is theirs only if it is in the stored message.
	if kvContinues(kvMarks([]ChatMessage{sys, {Role: "user", Content: "what is new, and my secret"}}), plain) {
		t.Error("a shortened message of the person kept the cache")
	}
}

func TestChatKVKeysAndRotation(t *testing.T) {
	c, drops := kvController(t)
	c.chats["c1"], c.chats["c2"] = &Chat{ID: "c1"}, &Chat{ID: "c2"}
	msgs := []ChatMessage{{Role: "system", Content: "s"}, {Role: "user", Content: "my password is hunter2"}}
	s1 := c.withChatKV("c1", "n", InferenceSpec{Messages: msgs})
	if s1.KV == nil || !validKVID(s1.KV.ID) || len(s1.KV.Key) != kvKeyLen || s1.KV.Session || s1.KV.Reclaim == nil {
		t.Fatalf("first request: %+v", s1.KV)
	}
	// The same chat continues: same id and key. Another chat: its own.
	next := append(append([]ChatMessage(nil), msgs...), ChatMessage{Role: "assistant", Content: "ok"}, ChatMessage{Role: "user", Content: "more"})
	s2 := c.withChatKV("c1", "n", InferenceSpec{Messages: next})
	if s2.KV == nil || s2.KV.ID != s1.KV.ID || !bytes.Equal(s2.KV.Key, s1.KV.Key) {
		t.Fatal("a continuing chat must keep its cache")
	}
	o := c.withChatKV("c2", "n", InferenceSpec{Messages: msgs})
	if o.KV == nil || o.KV.ID == s1.KV.ID || bytes.Equal(o.KV.Key, s1.KV.Key) {
		t.Fatal("two chats share a cache id or key")
	}
	if d := drops(0); len(d) != 0 {
		t.Fatalf("drops without a reason: %+v", d)
	}
	// The person edits the message with the password out: new id and key, and the nodes delete the old file.
	edited := []ChatMessage{{Role: "system", Content: "s"}, {Role: "user", Content: "hello"}}
	s3 := c.withChatKV("c1", "n", InferenceSpec{Messages: edited})
	if s3.KV == nil || s3.KV.ID == s1.KV.ID || bytes.Equal(s3.KV.Key, s1.KV.Key) {
		t.Fatal("an edited chat kept its old cache")
	}
	if d := drops(1); len(d) != 1 || len(d[0].IDs) != 1 || d[0].IDs[0] != s1.KV.ID {
		t.Fatalf("the old cache was not dropped: %+v", d)
	}
	// Nothing for: a node without the feature, a chat that does not exist, a request with an image.
	if c.withChatKV("c1", "old", InferenceSpec{Messages: edited}).KV != nil {
		t.Error("a node without the feature got a key")
	}
	if c.withChatKV("nope", "n", InferenceSpec{Messages: edited}).KV != nil || c.withChatKV("", "n", InferenceSpec{Messages: edited}).KV != nil {
		t.Error("a request outside a chat got a key")
	}
	img := []ChatMessage{{Role: "user", Content: "look", Images: []string{"data:image/png;base64,AAAA"}}}
	if c.withChatKV("c2", "n", InferenceSpec{Messages: img}).KV != nil {
		t.Error("a request with an image got a key")
	}
	// A key someone put on a request from outside is never passed on.
	if got := c.withChatKV("nope", "n", InferenceSpec{Messages: edited, KV: &KVRef{ID: s1.KV.ID, Key: s1.KV.Key}}); got.KV != nil {
		t.Error("a key from the caller was passed on")
	}

	// The keys file: owner-only, survives a restart, and holds no chat text.
	st, err := os.Stat(c.kvKeysPath())
	if err != nil || (unixModes() && st.Mode().Perm() != 0o600) {
		t.Fatalf("keys file: %v %v", err, st)
	}
	raw, _ := os.ReadFile(c.kvKeysPath())
	if bytes.Contains(raw, []byte("hunter2")) || bytes.Contains(raw, []byte("hello")) {
		t.Error("the keys file holds chat text")
	}
	c.kvMu.Lock()
	c.kvRecs = nil
	c.kvMu.Unlock()
	if s4 := c.withChatKV("c1", "n", InferenceSpec{Messages: edited}); s4.KV == nil || s4.KV.ID != s3.KV.ID {
		t.Error("the key did not survive a controller restart")
	}

	// Deleting the chat deletes its key and has the nodes delete the file.
	c.removeChat("c1")
	c.kvMu.Lock()
	_, there := c.kvRecs["c1"]
	c.kvMu.Unlock()
	if there {
		t.Fatal("a deleted chat's key is still kept")
	}
	if raw, _ := os.ReadFile(c.kvKeysPath()); bytes.Contains(raw, []byte(s3.KV.ID)) {
		t.Fatal("a deleted chat's key is still in the keys file")
	}
	d := drops(2)
	if len(d) == 0 {
		t.Fatal("the deleted chat's cache was not dropped")
	}
	if last := d[len(d)-1]; len(last.IDs) != 1 || last.IDs[0] != s3.KV.ID {
		t.Fatalf("the deleted chat's cache was not dropped: %+v", d)
	}
	// A chat removed some other way is noticed by the hourly check.
	c.chatMu.Lock()
	delete(c.chats, "c2")
	c.chatMu.Unlock()
	c.kvReconcile()
	c.kvMu.Lock()
	left := len(c.kvRecs)
	c.kvMu.Unlock()
	if left != 0 {
		t.Fatalf("%d keys left for chats that are gone", left)
	}
}

func TestChatKVSetting(t *testing.T) {
	c, drops := kvController(t)
	c.chats["c1"] = &Chat{ID: "c1"}
	msgs := []ChatMessage{{Role: "user", Content: "hi"}}
	c.settings.KVCache = kvModeSession
	s := c.withChatKV("c1", "n", InferenceSpec{Messages: msgs})
	if s.KV == nil || !s.KV.Session {
		t.Fatalf("session only: %+v", s.KV)
	}
	// Changing the setting through the API forgets every key and has the nodes delete every file.
	save := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c.handleSaveSettings(rec, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
		return rec
	}
	if rec := save(`{"kv_cache":"forever"}`); rec.Code != 400 {
		t.Fatalf("a bad value was accepted: %d", rec.Code)
	}
	if rec := save(`{"kv_cache":"off"}`); rec.Code != 200 {
		t.Fatalf("off: %d %s", rec.Code, rec.Body)
	}
	d := drops(1)
	if len(d) == 0 || !d[len(d)-1].All {
		t.Fatalf("no drop-all after the setting changed: %+v", d)
	}
	if c.withChatKV("c1", "n", InferenceSpec{Messages: msgs}).KV != nil {
		t.Error("off still sends a key")
	}
	if rec := save(`{"kv_cache":"keep"}`); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	time.Sleep(50 * time.Millisecond)
	s2 := c.withChatKV("c1", "n", InferenceSpec{Messages: msgs})
	if s2.KV == nil || s2.KV.Session || s2.KV.ID == s.KV.ID {
		t.Fatalf("back on: %+v", s2.KV)
	}
	if c.settingsView()["kv_cache"] != kvModeKeep {
		t.Errorf("settings view: %v", c.settingsView()["kv_cache"])
	}
}

// The chat a browser reads never carries the key, and a chat's requests carry it end to end.
func TestChatKVEndToEnd(t *testing.T) {
	c := chatController(t)
	c.nodes["n"].Hello = &Hello{Features: []string{kvFeatureName}}
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	m := mux2(c)
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("POST", "/api/chats", strings.NewReader(`{"text":"hello there"}`)))
	var created struct{ ID string }
	json.Unmarshal(rec.Body.Bytes(), &created)
	if c.getChat(created.ID) == nil {
		t.Fatalf("the chat was not made: %d %s", rec.Code, rec.Body)
	}
	for i := 0; i < 300; i++ {
		ch := c.getChat(created.ID)
		ch.mu.Lock()
		done := ch.Busy == "" && len(ch.Messages) == 2
		ch.mu.Unlock()
		if done {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	var ref *KVRef
	for _, s := range specs {
		if s.KV != nil {
			ref = s.KV
		}
	}
	mu.Unlock()
	if ref == nil {
		t.Fatal("the chat's request carried no cache key")
	}
	ch := c.getChat(created.ID)
	ch.mu.Lock()
	b, _ := json.Marshal(ch)
	ch.mu.Unlock()
	keyJSON, _ := json.Marshal(ref.Key)
	if bytes.Contains(b, keyJSON[1:len(keyJSON)-1]) || bytes.Contains(b, []byte(ref.ID)) {
		t.Fatal("the chat's own record carries its cache key or id")
	}
}
