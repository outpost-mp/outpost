package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

// A model that gives up on exact data ("can't generate an EDID hex string from scratch") should
// bring up the Run code card; refusals about things a program cannot make should not.
func TestExactDataRefusalPhrases(t *testing.T) {
	re := regexp.MustCompile(`(?i)` + exactDataRefusal)
	for _, s := range []string{
		"I'm sorry, but I can't generate an EDID hex string from scratch.",
		"I cannot compute the SHA-256 of that file myself.",
		"I am unable to reliably calculate a CRC32 checksum by hand.",
		"I can't produce the exact bytes for that binary file.",
		"I'm not able to generate a valid base64 string here.",
	} {
		if !re.MatchString(s) {
			t.Errorf("should match: %q", s)
		}
	}
	for _, s := range []string{
		"I can't generate images.",
		"I can't create a poem in that style.",
		"I can't build a website from scratch.",
		"I cannot browse the internet.",
		"You can generate a hash with sha256sum.",
	} {
		if re.MatchString(s) {
			t.Errorf("should not match: %q", s)
		}
	}
	// The Run code offer carries it, so one click turns the tool on.
	d := offerDefFor("run_code")
	if d == nil || !d.phrases.MatchString("I can't generate an EDID hex string from scratch.") {
		t.Fatal("run_code offer does not catch an exact-data refusal")
	}
}

// The base prompt and the run_code text steer exact work to a program instead of a refusal.
func TestExactDataPrompts(t *testing.T) {
	base := chatBase()
	for _, want := range []string{"Exact data", "Never refuse", "Run code"} {
		if !strings.Contains(base, want) {
			t.Errorf("chat base prompt lacks %q", want)
		}
	}
	for _, want := range []string{"hex dumps", "checksums", "EDID", "Never say you cannot generate"} {
		if !strings.Contains(chatRunSystem, want) {
			t.Errorf("chatRunSystem lacks %q", want)
		}
	}
	tool, ok := (&codeRunner{stub: func(string, string) (*ExecOutput, map[string][]byte, error) { return nil, nil, nil }}).tool()
	if !ok || !strings.Contains(tool.Description, "exact data") {
		t.Errorf("run_code description lacks exact data: %q", tool.Description)
	}
}

// New chats start with Run code off. Once the person switches it on, their later chats start with it on.
// Switching it off in a chat changes that chat only; the preference (Settings) turns the default off. An
// explicit run_code in the request decides for that chat only.
func TestRunCodeDefaultFollowsLastChoice(t *testing.T) {
	old := chatWait
	chatWait = 50 * time.Millisecond // no node answers: the started answer gives up quickly
	defer func() { chatWait = old }()
	c := chatController(t)
	c.conns["n"] = &nodeConn{}
	c.nodes["n"].ExecEnabled = true
	c.nodes["n"].OpenExec = true
	c.chatRoutes(http.NewServeMux())
	m := mux2(c)
	m.HandleFunc("POST /api/chats/{id}/runcode", c.handleChatRunCode)
	do := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec
	}
	newChat := func(body string) *Chat {
		rec := do("POST", "/api/chats", body)
		if rec.Code != 200 {
			t.Fatalf("new chat %s: %d %s", body, rec.Code, rec.Body)
		}
		var out struct {
			ID string `json:"id"`
		}
		json.Unmarshal(rec.Body.Bytes(), &out)
		ch := c.getChat(out.ID)
		if ch == nil {
			t.Fatalf("no chat for %s", rec.Body)
		}
		for i := 0; i < 200; i++ { // let the started answer finish before the temp dir goes
			ch.mu.Lock()
			busy := ch.Busy
			ch.mu.Unlock()
			if busy == "" {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		return ch
	}
	stateOf := func(ch *Chat) (bool, bool) {
		ch.mu.Lock()
		defer ch.mu.Unlock()
		return ch.RunCode, ch.RunCodeAuto
	}
	if on, auto := stateOf(newChat(`{"text":"hi"}`)); on || auto {
		t.Fatalf("first chat: on=%v auto=%v, want off", on, auto)
	}
	if on, auto := stateOf(newChat(`{"text":"hi","run_code":true}`)); !on || auto {
		t.Fatalf("explicit on: on=%v auto=%v", on, auto)
	}
	if on, _ := stateOf(newChat(`{"text":"hi"}`)); on {
		t.Fatal("run_code in one request changed the default")
	}
	ch := newChat(`{"text":"hi"}`)
	if rec := do("POST", "/api/chats/"+ch.ID+"/runcode", `{"on":true}`); rec.Code != 200 {
		t.Fatalf("toggle %d", rec.Code)
	}
	if on, auto := stateOf(ch); !on || auto {
		t.Fatalf("after turning on: on=%v auto=%v", on, auto)
	}
	if on, auto := stateOf(newChat(`{"text":"hi"}`)); !on || auto {
		t.Fatalf("chat after switching it on: on=%v auto=%v, want on by choice", on, auto)
	}
	if on, _ := stateOf(newChat(`{"text":"hi","run_code":false}`)); on {
		t.Fatal("explicit off ignored")
	}
	if rec := do("POST", "/api/chats/"+ch.ID+"/runcode", `{"on":false}`); rec.Code != 200 {
		t.Fatalf("toggle %d", rec.Code)
	}
	if on, _ := stateOf(ch); on {
		t.Fatal("the chat did not switch off")
	}
	if on, _ := stateOf(newChat(`{"text":"hi"}`)); !on {
		t.Fatal("switching one chat off changed the default: the next chat starts off")
	}
	// Only the preference turns the default off again.
	m.HandleFunc("POST /api/me/prefs", c.handlePrefs)
	if rec := do("POST", "/api/me/prefs", `{"run_code":false}`); rec.Code != 200 || c.runCodeDefault("") {
		t.Fatalf("prefs run_code off: %d %s", rec.Code, rec.Body)
	}
	if on, _ := stateOf(newChat(`{"text":"hi"}`)); on {
		t.Fatal("chat after the default was turned off starts on")
	}
	// The preference route also turns it on (Settings, and the switch on a chat that is not created yet).
	if rec := do("POST", "/api/me/prefs", `{"run_code":true}`); rec.Code != 200 || !c.runCodeDefault("") {
		t.Fatalf("prefs run_code: %d %s", rec.Code, rec.Body)
	}
}

// With Run code on by default, a missing node or a small model says nothing under the answer; when the
// owner switched it on, the note stays.
func TestRunCodeAutoIsQuiet(t *testing.T) {
	c := chatController(t)
	for _, tc := range []struct {
		auto bool
		want bool // a note is shown
	}{{true, false}, {false, true}} {
		ch := &Chat{ID: "q", RunCode: true, RunCodeAuto: tc.auto, dir: c.chatsDir()}
		run := c.newCodeRunner(ch, nil)
		_, note, ran, _ := c.answerWithRun(context.Background(), nil, "qwen3-8b", nil, 8192, 1024, run)
		if ran || (note != "") != tc.want {
			t.Errorf("auto=%v: note=%q ran=%v", tc.auto, note, ran)
		}
	}
}

// After the answer holds text from the web, programs only run on a node whose sandbox confines files.
func TestRunCodeOutsideTextNeedsConfinedNode(t *testing.T) {
	c := chatController(t)
	c.nodes["plain"] = &NodeRec{ID: "plain"}
	c.nodes["land"] = &NodeRec{ID: "land", Hello: &Hello{SandboxLayers: []string{"landlock"}}}
	got := c.confinedNodes([]string{"plain", "land", "missing"})
	if len(got) != 1 || got[0] != "land" {
		t.Fatalf("confinedNodes = %v", got)
	}
}

// An earlier turn that read outside text still marks the chat, so run_code stays on confined nodes.
func TestRunCodeOutsideMarkFromHistory(t *testing.T) {
	ch := &Chat{ID: "o", Messages: []ChatMsg{{ID: "m1", Role: "user", Text: "read this", Outside: true}, {ID: "m2", Role: "assistant", Text: "ok"}, {ID: "m3", Role: "user", Text: "now run something"}}}
	if !chatOutside(ch) {
		t.Fatal("an outside-marked turn within the last turns should count")
	}
	if chatOutside(&Chat{ID: "p", Messages: []ChatMsg{{ID: "m1", Role: "user", Text: "hi"}}}) {
		t.Fatal("a plain chat is not outside")
	}
}
