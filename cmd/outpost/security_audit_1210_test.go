package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A server that sends more than it announced is cut off at the announced size, so it cannot fill the disk.
func TestDownloadStopsAtAnnouncedSize(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 64<<10)
		for i := 0; i < 64; i++ { // 4 MB, no Content-Length
			if _, err := w.Write(buf); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	}))
	defer srv.Close()
	dst := filepath.Join(t.TempDir(), "m.gguf")
	_, err := downloadResumable(context.Background(), srv.Client(), srv.URL, "", dst, 100<<10, func(int64) {})
	if err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatalf("err = %v, want the announced-size refusal", err)
	}
	if st, serr := os.Stat(dst + ".part"); serr == nil && st.Size() > 100<<10 {
		t.Fatalf("%d bytes were written for a file announced as %d", st.Size(), 100<<10)
	}
}

// The name of a file a program returned is made safe before it becomes part of a path.
func TestRunFileName(t *testing.T) {
	for in, want := range map[string]string{
		"chart.png":           "chart.png",
		`a\..\..\users.json`:  "a_.._.._users.json",
		"C:evil.txt":          "C_evil.txt",
		"..":                  "file",
		"":                    "file",
		"my report (v2).csv":  "my report _v2_.csv",
		"naïve.txt":           "naïve.txt",
		"x/y":                 "x_y",
		"line\nbreak\x00.txt": "line_break_.txt",
	} {
		if got := runFileName(in); got != want {
			t.Errorf("runFileName(%q) = %q, want %q", in, got, want)
		}
	}
	if n := len([]rune(runFileName(strings.Repeat("a", 300) + ".png"))); n != 100 {
		t.Errorf("long name kept %d characters", n)
	}
}

// Run code that is on by default only uses nodes that confine programs, even for an admin.
func TestRunCodeAutoOnlyOnConfinedNodes(t *testing.T) {
	c := chatController(t)
	c.liveLocked("n").conn = &nodeConn{}
	c.nodes["n"].ExecEnabled = true
	c.nodes["n"].Hello = &Hello{Shell: shellSh, OS: "windows"}
	c.liveLocked("n").lastSeen = time.Now()
	ch := &Chat{ID: "c1", RunCode: true, RunCodeAuto: true, dir: t.TempDir()}
	if r := c.newCodeRunner(ch, nil); r == nil {
		t.Fatal("no runner at all")
	} else if len(r.langs()) != 0 {
		t.Fatalf("default-on Run code offers an unconfined node: %v", r.langs())
	}
	ch.RunCodeAuto = false // the owner switched it on
	if r := c.newCodeRunner(ch, nil); r == nil || len(r.langs()) == 0 {
		t.Fatalf("Run code chosen by the owner lost its node")
	}
	c.nodes["n"].Hello.SandboxLayers = []string{"env", "landlock-v3"}
	ch.RunCodeAuto = true
	if r := c.newCodeRunner(ch, nil); len(r.langs()) == 0 {
		t.Fatalf("default-on Run code does not use a confined node")
	}
}

// A comparison is read and stopped only by the person who started it.
func TestCompareOwnerOnly(t *testing.T) {
	c := chatController(t)
	s := c.compares()
	stopped := false
	s.m["cmp_1"] = &Compare{ID: "cmp_1", Owner: "u_alice", Prompt: "secret", Created: time.Now(), cancel: func() { stopped = true }}
	call := func(h http.HandlerFunc, method string, u *User) int {
		r := httptest.NewRequest(method, "/api/compare/cmp_1", nil)
		r.SetPathValue("id", "cmp_1")
		c.withUser(r, u)
		rec := httptest.NewRecorder()
		h(rec, r)
		return rec.Code
	}
	bob, alice := &User{ID: "u_bob", Role: roleUser}, &User{ID: "u_alice", Role: roleUser}
	if code := call(c.handleCompareGet, "GET", bob); code != 404 {
		t.Errorf("another person's read: %d, want 404", code)
	}
	if code := call(c.handleCompareStop, "DELETE", bob); code != 404 || stopped {
		t.Errorf("another person's stop: %d stopped=%v", code, stopped)
	}
	if code := call(c.handleCompareGet, "GET", alice); code != 200 {
		t.Errorf("owner's read: %d", code)
	}
	if code := call(c.handleCompareStop, "DELETE", alice); code != 200 || !stopped {
		t.Errorf("owner's stop: %d stopped=%v", code, stopped)
	}
}
