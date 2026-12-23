package main

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRequestLogLine(t *testing.T) {
	var got []string // request lines only: another test's goroutine may log at any moment
	old := requestLogf
	requestLogf = func(format string, a ...any) { got = append(got, fmt.Sprintf(format, a...)) }
	defer func() { requestLogf = old }()
	h := logRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/missing":
			http.Error(w, "no", http.StatusNotFound)
		case "/api/slow":
			time.Sleep(requestLogQuick + 10*time.Millisecond)
			w.Write([]byte("ok"))
		default:
			w.Write([]byte("ok"))
		}
	}))
	call := func(method, path string) string {
		got = nil
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, path, nil))
		return strings.Join(got, "\n")
	}
	if got := call("GET", "/api/missing"); !strings.Contains(got, "GET /api/missing 404 ") || !strings.Contains(got, "ms from ") {
		t.Errorf("a failed read must be logged with its status: %q", got)
	}
	if got := call("POST", "/api/chats"); !strings.Contains(got, "POST /api/chats 200 ") {
		t.Errorf("a write must be logged: %q", got)
	}
	if got := call("GET", "/api/slow"); !strings.Contains(got, "GET /api/slow 200 ") {
		t.Errorf("a slow read must be logged: %q", got)
	}
	if got := call("GET", "/api/models"); got != "" {
		t.Errorf("a quick successful read is left out: %q", got)
	}
	if got := call("GET", "/api/state"); got != "" {
		t.Errorf("the polled state route is never logged: %q", got)
	}
	if got := call("GET", "/style.css"); got != "" {
		t.Errorf("static files are not logged: %q", got)
	}
}

func TestRequestLogSkip(t *testing.T) {
	if requestLogSkip("GET", 200, time.Millisecond, true) {
		t.Error("OUTPOST_DEBUG=1 logs everything")
	}
	if !requestLogSkip("GET", 304, time.Millisecond, false) || requestLogSkip("GET", 500, time.Millisecond, false) || requestLogSkip("DELETE", 200, time.Millisecond, false) {
		t.Error("only quick successful reads are skipped")
	}
}

type hijackRecorder struct {
	*httptest.ResponseRecorder
	hijacked bool
}

func (h *hijackRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h.hijacked = true
	return nil, nil, nil
}

// Nodes connect by WebSocket through the logging handler, and answers stream
// through it, so the wrapper must pass Hijack and Flush on.
func TestRequestLogKeepsHijackAndFlush(t *testing.T) {
	rec := &hijackRecorder{ResponseRecorder: httptest.NewRecorder()}
	h := logRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := w.(http.Flusher); !ok {
			t.Error("the writer lost Flush")
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Fatal("the writer lost Hijack")
		}
		hj.Hijack()
	}))
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/node/ws", nil))
	if !rec.hijacked {
		t.Error("Hijack did not reach the real writer")
	}
}
