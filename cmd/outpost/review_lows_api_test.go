package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// Low findings of the December 2026 line-by-line review: model APIs, connectors, pictures, command line.

// A picture cancelled while its node is being prepared stays cancelled and is never sent; Retry pressed in that
// moment runs it once the old run has ended, and only once.
func TestCancelledPictureStaysCancelledAndRetries(t *testing.T) {
	c := genController(t)
	var specs []GenSpec
	var mu sync.Mutex
	fakeGenNode(t, c, "n", genTestPNG(t), &specs, &mu, func(GenSpec) *ErrInfo { return nil })
	sent := func() int { mu.Lock(); defer mu.Unlock(); return len(specs) }
	inPrep, goOn := make(chan struct{}, 4), make(chan struct{})
	c.gens.prepStub = func(context.Context, string, *ImageModelDef) error { inPrep <- struct{}{}; <-goOn; return nil } // slow to notice a cancel
	runGenLoop(t, c)
	run := func() *GenRec {
		rec, err := c.newGen(GenRequest{Model: "flux1-schnell-q8", Prompt: "x", Count: 1}, "web")
		if err != nil {
			t.Fatal(err)
		}
		<-inPrep
		c.cancelGen(rec.ID)
		return rec
	}
	rec := run()
	goOn <- struct{}{}
	genSettled(t, c, rec.ID)
	for i := 0; i < 200; i++ {
		c.gens.mu.Lock()
		active := rec.Items[0].active
		c.gens.mu.Unlock()
		if !active {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	c.gens.mu.Lock()
	st := rec.Items[0].Status
	c.gens.mu.Unlock()
	if st != "cancelled" || sent() != 0 {
		t.Fatalf("status %q, %d jobs sent", st, sent())
	}

	rec = run()
	w := httptest.NewRecorder()
	genMux(c).ServeHTTP(w, httptest.NewRequest("POST", "/api/images/"+rec.ID+"/retry", nil))
	goOn <- struct{}{} // the cancelled run ends
	<-inPrep           // and the retry begins
	goOn <- struct{}{}
	waitGen(t, c, rec.ID, "done")
	genSettled(t, c, rec.ID)
	if sent() != 1 {
		t.Fatalf("%d jobs sent for one retry", sent())
	}
}

// Two sign-ins in two tabs keep their own cookies, and a stray return does not clear either.
func TestOAuthCookiesPerSignIn(t *testing.T) {
	a, b := oauthCookieName("one"), oauthCookieName("two")
	if a == b || !strings.HasPrefix(a, oauthCookie+"_") {
		t.Fatalf("%s %s", a, b)
	}
	_, _, mux, _ := oauthFixture(t, true)
	if rec := oauthReturn(mux, "code=x&state=unknown", nil); rec.Code != 400 || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("%d %v", rec.Code, rec.Result().Cookies())
	}
}

func TestSavedChatKeepsAllNewInstructions(t *testing.T) {
	got := v1WithHistory([]ChatMessage{{Role: "system", Content: "old"}, {Role: "user", Content: "u1"}},
		[]ChatMessage{{Role: "system", Content: "a"}, {Role: "user", Content: "u2"}, {Role: "system", Content: "b"}})
	var s []string
	for _, m := range got {
		s = append(s, m.Content)
	}
	if strings.Join(s, " ") != "a b u1 u2" {
		t.Fatalf("%v", s)
	}
}

func TestResponsesToolChoiceNamesAnOfferedTool(t *testing.T) {
	for choice, want := range map[string]string{
		`{"type":"function","name":"list","namespace":"mcp__x"}`: `"mcp__x__list"`,
		`{"type":"function","name":"shell"}`:                     `"shell"`,
		`{"type":"function","name":"gone"}`:                      "",
	} {
		var req respRequest
		if err := json.Unmarshal([]byte(`{"model":"auto","input":"hi","tools":[{"type":"function","name":"shell","parameters":{"type":"object"}},
			{"type":"namespace","name":"mcp__x","tools":[{"type":"function","name":"list","parameters":{"type":"object"}}]}],"tool_choice":`+choice+`}`), &req); err != nil {
			t.Fatal(err)
		}
		spec, _, err := req.spec()
		if err != nil {
			t.Fatal(err)
		}
		if got := string(spec.Params.ToolChoice); (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%s: got %q", choice, got)
		}
	}
}

func TestOllamaToolResultsFindTheirCall(t *testing.T) {
	var req ollamaReq
	if err := json.Unmarshal([]byte(`{"messages":[{"role":"user","content":"go"},
		{"role":"assistant","tool_calls":[{"function":{"name":"a","arguments":{"x":0}}}]},{"role":"user","content":"stop; again"},
		{"role":"assistant","tool_calls":[{"function":{"name":"a","arguments":{"x":1}}},{"function":{"name":"b"}},{"function":{"name":"a","arguments":{"x":2}}}]},
		{"role":"tool","tool_name":"a","content":"1"},{"role":"tool","tool_name":"b","content":"2"},{"role":"tool","content":"3"}]}`), &req); err != nil {
		t.Fatal(err)
	}
	spec, err := req.spec(true)
	if err != nil {
		t.Fatal(err)
	}
	m := spec.Messages[2:] // the first call was never answered
	calls := m[1].ToolCalls
	if m[2].ToolCallID != calls[0].ID || m[3].ToolCallID != calls[1].ID || m[4].ToolCallID != calls[2].ID {
		t.Fatalf("%+v", m)
	}
	if calls[1].Function.Arguments != "{}" {
		t.Fatalf("no arguments became %q", calls[1].Function.Arguments)
	}
}

// Browser apps on an allowed origin may use the picture routes like the other /v1 routes.
func TestImagesAPISendsCORS(t *testing.T) {
	c := genController(t)
	c.settings.APICORSOrigins = []string{"http://localhost:3000"}
	mux := http.NewServeMux()
	c.openAIImageRoutes(mux)
	r := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader("{}"))
	r.Header.Set("Origin", "http://localhost:3000")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Header().Get("Access-Control-Allow-Origin") != "http://localhost:3000" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
}

func TestUnreadableConnectorsFileIsKept(t *testing.T) {
	c := chatController(t)
	if err := os.WriteFile(c.connectorsPath(), []byte(`[{"id":"a"`), 0o600); err != nil {
		t.Fatal(err)
	}
	if c.connByID("a") != nil {
		t.Fatal("half a file was read")
	}
	if b, err := os.ReadFile(c.connectorsPath() + ".bad"); err != nil || string(b) != `[{"id":"a"` {
		t.Fatalf("%q %v", b, err)
	}
}

func TestLogKeepsLinesOfTheSameMoment(t *testing.T) {
	now := time.Now()
	evs := []TaskEvent{{Time: now, Text: "x"}, {Time: now, Text: "y"}}
	_, last := newEvents(evs, nil)
	got, _ := newEvents(append(evs, TaskEvent{Time: now, Text: "z"}), last)
	if len(got) != 1 || got[0].Text != "z" {
		t.Fatalf("%+v", got)
	}
}

// "auto" may be answered by any loaded node, so its context is the smallest one.
func TestAutoContextIsTheSmallest(t *testing.T) {
	c := chatController(t)
	c.liveLocked("n").conn, c.liveLocked("n2").conn = &nodeConn{}, &nodeConn{}
	c.nodes["n2"] = &NodeRec{ID: "n2", Name: "n2", Hello: c.nodes["n"].Hello}
	for id, ctx := range map[string]int{"n": 131072, "n2": 16384} {
		c.liveLocked(id).hb = &Heartbeat{LoadedModel: "m-" + id, InferenceRdy: true}
		c.nodes[id].LoadPrefs = &ModelLoad{Ctx: ctx}
	}
	w := httptest.NewRecorder()
	c.handleV1Models(w, httptest.NewRequest("GET", "/v1/models", nil))
	var out struct {
		Data []struct {
			ID  string `json:"id"`
			Ctx int    `json:"context_length"`
		}
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	for _, m := range out.Data {
		if m.ID == "auto" {
			if m.Ctx != 16384 {
				t.Fatalf("auto: %d", m.Ctx)
			}
			return
		}
	}
	t.Fatalf("no auto in %s ", w.Body)
}
