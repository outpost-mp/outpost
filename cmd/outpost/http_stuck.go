package main

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"time"
)

// A reader that stops reading. The controller's web server has no time limit for writing an answer, because a model
// file, a download or a stream of text may honestly take hours. Without any limit an answer to a reader that is still
// connected but has stopped reading (a node whose own disk hangs in the middle of a model copy, a download paused in a
// browser, a tab the system has frozen) was written for good: its handler never returned, and what the handler held
// stayed held. For a file sent to a node that is the count a controller update waits for ("1 file being sent to
// nodes"), so the update waited until somebody pressed Restart now and the automatic install skipped every night.
//
// dropStuckReaders gives every piece of an answer a limit of its own instead: when one piece could not be handed to
// the connection for respStuck, the write fails, the handler sees the error and returns, and the server closes the
// connection (HTTP/2: the stream). The limit is only set while a piece is being written, so an answer that is quiet
// for hours between two pieces is left alone. On HTTP/2 that limit only helps while the connection itself still takes
// bytes (a paused download stops one stream); for a connection that takes nothing, limitStuckWrites sets the same
// limit on the connection.
//
// The limit is long on purpose. A write that waits for a full connection goes on only when a good part of what the
// system keeps for that connection has gone out, which can be more than a megabyte, not when 64 KB have: with a
// minute and a half a reader at 10 KB/s that never stopped was cut. With ten minutes the slowest reader that is kept
// is at a few KB/s in the worst case.

// respStuck is how long one piece of an answer may make no way to its reader.
var respStuck = 10 * time.Minute

// respPiece is the most that is written under one limit.
const respPiece = 64 << 10

// limitStuckWrites sets the limit for an HTTP/2 connection that takes no bytes at all (a browser that is frozen as a
// whole). It counts from when bytes wait to be written and starts again whenever some were.
func limitStuckWrites(srv *http.Server) {
	if srv.HTTP2 == nil {
		srv.HTTP2 = &http.HTTP2Config{}
	}
	srv.HTTP2.WriteByteTimeout = respStuck
}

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

// errBodyQuiet is what reading a request's body ends with when its sender stopped sending (untilQuiet).
var errBodyQuiet = errors.New("nothing more of the file arrived for 2 minutes: check the connection, then upload the file again")

// untilQuiet is a request's body whose reading ends when nothing of it arrives for uploadIdleFor. It is the other direction of
// dropStuckReaders, for uploads that a controller restart waits for: a browser that stops sending and stays connected
// would otherwise count as a transfer for good. The limit is only set while the body is read, so a slow disk does not
// count, and any bytes that arrive start it again.
func untilQuiet(w http.ResponseWriter, body io.ReadCloser) io.ReadCloser {
	return &movingBody{ReadCloser: body, rc: http.NewResponseController(w)}
}

type movingBody struct {
	io.ReadCloser
	rc *http.ResponseController
}

func (b *movingBody) Read(p []byte) (int, error) {
	_ = b.rc.SetReadDeadline(time.Now().Add(uploadIdleFor))
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return n, errBodyQuiet // the limit stays: the server would wait for the rest of the body before it answers
	}
	_ = b.rc.SetReadDeadline(time.Time{})
	return n, err
}
