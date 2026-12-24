package main

import (
	"bufio"
	"errors"
	"net"
	"net/http"
	"time"
)

// A reader that stops reading. The controller's web server has no time limit for writing an answer, because a model
// file, a download or a stream of text may honestly take hours. Without any limit an answer to a reader that is still
// connected but has stopped reading (a node whose own disk hangs in the middle of a model copy, a download paused in a
// browser, a tab the system has frozen) was written for good: its handler never returned, and what the handler held
// stayed held. For a file sent to a node that is the count a controller update waits for ("1 file being sent to
// nodes"), so the update waited until somebody pressed Restart now and the automatic install skipped every night.
//
// dropStuckReaders gives every piece of an answer a limit of its own instead: when not one piece could be handed to
// the connection for respStuck, the write fails, the handler sees the error and returns, and the server closes the
// connection. A slow reader is not cut: 64 KB in a minute and a half is enough. The limit is only set while a piece is
// being written, so an answer that is quiet for hours between two pieces is left alone.

// respStuck is how long one piece of an answer may make no way to its reader.
var respStuck = defaultStuck

// respPiece is the most that is written under one limit.
const respPiece = 64 << 10

type patientWriter struct {
	http.ResponseWriter
	rc *http.ResponseController
}

func dropStuckReaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(&patientWriter{ResponseWriter: w, rc: http.NewResponseController(w)}, r)
	})
}

func (w *patientWriter) Write(b []byte) (n int, err error) {
	defer w.rc.SetWriteDeadline(time.Time{})
	for {
		p := b
		if len(p) > respPiece {
			p = p[:respPiece]
		}
		_ = w.rc.SetWriteDeadline(time.Now().Add(respStuck))
		k, err := w.ResponseWriter.Write(p)
		n += k
		if b = b[k:]; err != nil || len(b) == 0 {
			return n, err
		}
	}
}

func (w *patientWriter) Flush() {
	_ = w.rc.SetWriteDeadline(time.Now().Add(respStuck))
	_ = w.rc.Flush()
	_ = w.rc.SetWriteDeadline(time.Time{})
}

// Hijack hands the connection over (nodes and live pages connect by WebSocket through this handler). Writes on a
// connection that was taken over have their own limit (writeMoving).
func (w *patientWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("this connection cannot be taken over")
	}
	return hj.Hijack()
}

// Unwrap lets http.ResponseController reach the real writer.
func (w *patientWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
