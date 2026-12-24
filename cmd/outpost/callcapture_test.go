package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCallCapturesAreOffByDefault(t *testing.T) {
	c := stubController(t, "", "", "")
	c.settings = defaultSettings()
	c.recordCapture(chatCtx(), "n", "Chat", InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "secret"}}}, &InferenceOutput{Text: "hi"}, nil)
	if len(c.captures.list) != 0 {
		t.Fatal("a call was kept with the switch off")
	}
	if c.settingsView()["keep_calls"] != 0 {
		t.Fatal("keep_calls is not 0 on a fresh controller")
	}
}

func TestCallCapturesKeepTextDropKeysAndPictures(t *testing.T) {
	c := stubController(t, "", "", "")
	c.settings.KeepCalls = 10
	ctx, ids := withCaptureIDs(context.Background(), "")
	spec := InferenceSpec{Messages: []ChatMessage{{Role: "system", Content: "be brief"}, {Role: "user", Content: "what is this", Images: []string{"data:image/png;base64," + strings.Repeat("A", 4096)}}},
		KV: &KVRef{ID: "kv-1", Key: []byte("secret-key")}}
	c.recordCapture(ctx, "n", "Chat", spec, &InferenceOutput{Text: "a cat", Model: "m"}, nil)
	if len(spec.Messages[1].Images[0]) < 4096 {
		t.Fatal("the caller's picture was changed")
	}
	got := ids.list()
	if len(got) != 1 {
		t.Fatalf("ids %v", got)
	}
	rr := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/calls/"+got[0], nil)
	req.SetPathValue("id", got[0])
	c.handleCapture(rr, req)
	body := rr.Body.String()
	if rr.Code != 200 || !strings.Contains(body, "be brief") || !strings.Contains(body, "a cat") || !strings.Contains(body, "not kept") {
		t.Fatalf("%d %s", rr.Code, body)
	}
	if strings.Contains(body, "c2VjcmV0LWtleQ") || strings.Contains(body, "kv-1") || strings.Contains(body, "AAAA") {
		t.Fatalf("the cache key or the picture data was kept: %s", body)
	}
}

func TestCallCapturesRingLifeAndOff(t *testing.T) {
	c := stubController(t, "", "", "")
	c.settings.KeepCalls = 10
	for i := 0; i < 15; i++ {
		c.recordCapture(chatCtx(), "n", "Chat", InferenceSpec{}, nil, errors.New("boom"))
	}
	if len(c.captures.list) != 10 {
		t.Fatalf("ring holds %d", len(c.captures.list))
	}
	c.captures.list[0].At = time.Now().Add(-captureLife - time.Minute)
	rr := httptest.NewRecorder()
	c.handleCaptures(rr, httptest.NewRequest("GET", "/api/calls", nil))
	var v struct {
		Calls []map[string]any `json:"calls"`
	}
	json.Unmarshal(rr.Body.Bytes(), &v)
	if len(v.Calls) != 9 || v.Calls[0]["error"] != "boom" {
		t.Fatalf("after one expired: %d calls", len(v.Calls))
	}
	if strings.Contains(rr.Body.String(), "request") {
		t.Fatal("the list carries the text")
	}
	// Turning the switch off drops everything at once.
	save := func(body string) int {
		rec := httptest.NewRecorder()
		c.handleSaveSettings(rec, httptest.NewRequest("POST", "/", strings.NewReader(body)))
		return rec.Code
	}
	if save(`{"keep_calls":7}`) != 400 {
		t.Fatal("an odd ring size was accepted")
	}
	if save(`{"keep_calls":0}`) != 200 || len(c.captures.list) != 0 || c.settings.KeepCalls != 0 {
		t.Fatalf("off kept %d", len(c.captures.list))
	}
}

func TestCallCapturesCutVeryLongText(t *testing.T) {
	c := stubController(t, "", "", "")
	c.settings.KeepCalls = 10
	big := strings.Repeat("x", captureMaxBytes)
	c.recordCapture(chatCtx(), "n", "Chat", InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: big}}}, &InferenceOutput{Text: big}, nil)
	cp := c.captures.list[0]
	if !cp.Cut || len(cp.Request)+len(cp.Reply.Text) > captureMaxBytes+200 || !json.Valid(cp.Request) {
		t.Fatalf("cut %v, %d bytes", cp.Cut, len(cp.Request)+len(cp.Reply.Text))
	}
}

func TestCallCaptureRoutesAreAdminOnly(t *testing.T) {
	for _, p := range []string{"GET /api/calls", "GET /api/calls/{id}"} {
		if userAny[p] || scopeRule(p).kind != scopeAdmin {
			t.Errorf("%s must be admins only", p)
		}
	}
}

func TestImportNeverTurnsOnCallCaptures(t *testing.T) {
	c := stubController(t, "", "", "")
	next := Settings{KeepCalls: 50, ClaudeModel: "claude-sonnet-5-5", DefaultCapUSD: 2}
	c.cleanImportedSettingsLocked(&next, Settings{})
	if next.KeepCalls != 0 {
		t.Fatal("an imported file turned captures on")
	}
}

func chatCtx() context.Context { ctx, _ := withCaptureIDs(context.Background(), ""); return ctx }

func TestCallCapturesKeepOnlyChatAnswers(t *testing.T) {
	c := stubController(t, "", "", "")
	c.settings.KeepCalls = 10
	c.recordCapture(context.Background(), "n", "Task step", InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "task text"}}}, &InferenceOutput{Text: "x"}, nil)
	if len(c.captures.list) != 0 {
		t.Fatal("a call with no marker (not a chat answer) was kept")
	}
}

func TestCallCapturesKeepRoomForTheReply(t *testing.T) {
	c := stubController(t, "", "", "")
	c.settings.KeepCalls = 10
	big := strings.Repeat("x", 2*captureMaxBytes)
	c.recordCapture(chatCtx(), "n", "Chat", InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: big}}}, &InferenceOutput{Text: "the answer"}, nil)
	if r := c.captures.list[0].Reply; r == nil || r.Text != "the answer" {
		t.Fatalf("reply lost after a long request: %+v", r)
	}
}
