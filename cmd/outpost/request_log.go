package main

import (
	"bufio"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// The request log: one line per API call, written when the call ends, with its
// status and how long it took, so a bug report can be read from it:
//
//	POST /api/chats/c1/send 200 1840ms from 192.0.2.7:51234
//
// Quick successful reads (a GET that answered 2xx or 304 in under requestLogQuick)
// are left out, because the pages make many of them; OUTPOST_DEBUG=1 logs those
// too. The constantly polled state and job routes are never logged.

const requestLogQuick = 50 * time.Millisecond

// requestLogged reports whether path is one of the API surfaces worth a log line.
func requestLogged(method, path string) bool {
	if strings.HasPrefix(path, "/api/state") || strings.HasPrefix(path, "/api/jobs/") && method == "GET" {
		return false // polled constantly
	}
	return strings.HasPrefix(path, "/api/") || strings.HasPrefix(path, "/v1/") || strings.HasPrefix(path, "/anthropic/") || strings.HasPrefix(path, "/ollama/")
}

// requestLogSkip: a finished call that is not worth a line.
func requestLogSkip(method string, status int, took time.Duration, debug bool) bool {
	if debug || method != "GET" || took >= requestLogQuick {
		return false
	}
	return status < 300 || status == http.StatusNotModified
}

// statusWriter remembers the status code. It passes Flush and Hijack through
// (answers are streamed, and nodes connect by WebSocket through this handler).
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("this connection cannot be taken over")
	}
	if w.status == 0 {
		w.status = http.StatusSwitchingProtocols
	}
	return hj.Hijack()
}

// Unwrap lets http.ResponseController reach the real writer (deadlines).
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// loggedPath is the path as logged: an invite link's token signs its person in until it is used, and this log is
// requestLogf writes one request line. Tests replace it.
var requestLogf = log.Printf

// what people paste into bug reports.
func loggedPath(path string) string {
	if strings.HasPrefix(path, "/api/invite/") {
		return "/api/invite/(hidden)"
	}
	return path
}

func logRequests(h http.Handler) http.Handler {
	debug := os.Getenv("OUTPOST_DEBUG") == "1"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !requestLogged(r.Method, r.URL.Path) {
			h.ServeHTTP(w, r)
			return
		}
		sw := &statusWriter{ResponseWriter: w}
		start := time.Now()
		defer func() {
			took := time.Since(start)
			status := sw.status
			if status == 0 {
				status = http.StatusOK // the handler wrote nothing
			}
			if !requestLogSkip(r.Method, status, took, debug) {
				requestLogf("%s %s %d %dms from %s", r.Method, loggedPath(r.URL.Path), status, took.Milliseconds(), r.RemoteAddr)
			}
		}()
		h.ServeHTTP(sw, r)
	})
}
