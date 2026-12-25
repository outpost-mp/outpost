package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// everyAPI is one request per outside API that needs a chat model, NAME standing for the model, with the status it gives when busy.
var everyAPI = []struct {
	path, body string
	busy       int
}{
	{"/v1/chat/completions", `{"model":"NAME","messages":[{"role":"user","content":"hi"}]}`, 503},
	{"/v1/chat/completions", `{"model":"NAME","stream":true,"messages":[{"role":"user","content":"hi"}]}`, 503},
	{"/v1/responses", `{"model":"NAME","input":"hi"}`, 503},
	{"/v1/messages", `{"model":"NAME","max_tokens":20,"messages":[{"role":"user","content":"hi"}]}`, 529},
	{"/anthropic/v1/messages", `{"model":"NAME","max_tokens":20,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, 529},
	{"/ollama/api/chat", `{"model":"NAME","messages":[{"role":"user","content":"hi"}]}`, 503},
	{"/ollama/api/generate", `{"model":"NAME","prompt":"hi","stream":false}`, 503},
}

func TestBusyAnswersSayWhenToRetry(t *testing.T) {
	for name, tc := range map[string]struct {
		model  string
		change func(c *Controller)
		code   int // 0: the API's own busy status
		want   string
	}{
		"every node busy":      {"auto", func(c *Controller) { c.liveLocked("n").reserved = 1 }, 0, "5"},
		"the model's own busy": {"m", func(c *Controller) { c.liveLocked("n").reserved = 1 }, 0, "5"},
		"another model's node": {byNameModel, func(c *Controller) { c.liveLocked("n").reserved = 1 }, 0, "15"},
		"just switched":        {byNameModel, func(c *Controller) { c.chatSw.noteSwitch("n") }, 0, "60"},
		"being added":          {byNameModel, func(c *Controller) { c.models[byNameModel].Status = "downloading" }, 0, "60"},
		"coming back": {"m", func(c *Controller) { // restarting: its model is not there yet when the wait is over
			c.nodes["n"].LoadPrefs = &ModelLoad{Name: "m"}
			c.liveLocked("n").restarts = time.Now()
			c.liveLocked("n").hb = &Heartbeat{}
		}, 0, "30"},
		"nobody has it": {"nope", func(c *Controller) {}, 404, ""},
		"nobody online": {"auto", func(c *Controller) { c.liveLocked("n").conn = nil }, 0, ""},
	} {
		apis := everyAPI
		if tc.model != byNameModel && tc.code == 0 {
			apis = apis[3:4] // these wait in line first; the header goes out in the same place
		}
		for _, api := range apis {
			t.Run(name+api.path, func(t *testing.T) {
				c, m, _ := byNameMux(t)
				c.mu.Lock()
				tc.change(c)
				c.mu.Unlock()
				code := tc.code
				if code == 0 {
					code = api.busy
				}
				rec := send(m, "POST", api.path, strings.ReplaceAll(api.body, "NAME", tc.model), tokHdr)
				if got := rec.Header().Get("Retry-After"); rec.Code != code || got != tc.want {
					t.Errorf("%d, Retry-After %q; want %d, %q: %s", rec.Code, got, code, tc.want, rec.Body)
				}
			})
		}
	}
}

// A failed load is reported at once: an app told to wait would keep the reason from the person.
func TestFailedLoadSaysNoRetryTime(t *testing.T) {
	c, m, _ := byNameMux(t)
	c.loadStub = func(context.Context, *chatLoadPlan) error { return errNodeAway }
	for _, api := range everyAPI {
		rec := send(m, "POST", api.path, strings.ReplaceAll(api.body, "NAME", byNameModel), tokHdr)
		if got := rec.Header().Get("Retry-After"); rec.Code < 500 || got != "" {
			t.Errorf("%s: %d, Retry-After %q", api.path, rec.Code, got)
		}
	}
}

func TestOllamaPreloadSaysWhenToRetry(t *testing.T) {
	c, m, _ := byNameMux(t)
	c.liveLocked("n").reserved = 1
	rec := send(m, "POST", "/ollama/api/generate", `{"model":"`+byNameModel+`"}`, tokHdr)
	if rec.Code != 503 || rec.Header().Get("Retry-After") != "15" {
		t.Errorf("%d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
}

func TestRestingNodesSayWhenEmbeddingsWork(t *testing.T) {
	c, m, _ := byNameMux(t)
	c.mu.Lock()
	libModel(c, "nomic-embed-text-v1.5-q8", false)
	c.nodes["n"].Hello.Runtime = &RuntimeInfo{}
	addNode(c, "n2", "")
	c.liveLocked("n").cooldown = time.Now().Add(50 * time.Second)
	c.liveLocked("n2").cooldown = time.Now().Add(20 * time.Second)
	c.mu.Unlock()
	for _, path := range []string{"/v1/embeddings", "/ollama/api/embed"} {
		rec := send(m, "POST", path, `{"model":"nomic-embed-text-v1.5-q8","input":"hi"}`, tokHdr)
		if got := rec.Header().Get("Retry-After"); rec.Code != 503 || got != "20" {
			t.Errorf("%s: %d, Retry-After %q: %s", path, rec.Code, got, rec.Body)
		}
	}
}

func TestRetryIn(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want time.Duration
	}{
		{errors.New("broken"), 0},
		{fmt.Errorf("outer: %w", &askAgainErr{errNoNodeOnline, retrySoon}), retrySoon},
		{&askAgainErr{errNoNodeOnline, time.Hour}, retryMost},
		{&loadErr{code: 503, again: 9 * time.Minute}, retryMost},
		{&loadErr{code: 502, err: errNodeAway}, 0},
		{fmt.Errorf("%w: Outpost restarted there", errNodeAway), retrySoon},
	} {
		if got := retryIn(tc.err); got != tc.want {
			t.Errorf("%v: %s, want %s", tc.err, got, tc.want)
		}
	}
}

// A web page's library may only read the header when the answer allows it.
func TestRetryTimeIsReadableByWebPages(t *testing.T) {
	c, m, _ := byNameMux(t)
	c.settings.APICORSOrigins = []string{"https://app.example.local"}
	rec := send(m, http.MethodPost, "/v1/chat/completions", everyAPI[0].body, map[string]string{"Authorization": "Bearer tok", "Origin": "https://app.example.local"})
	if got := rec.Header().Get("Access-Control-Expose-Headers"); got != "Retry-After" {
		t.Errorf("exposed: %q", got)
	}
}
