package main

import (
	"context"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// holdConn keeps the controller's end of a stand-in node open until the other end closes. Waiting for the
// request's context instead never ends: net/http does not cancel it after the connection was taken over.
func holdConn(conn *websocket.Conn) {
	conn.SetReadLimit(-1)
	for {
		if _, _, err := conn.Read(context.Background()); err != nil {
			return
		}
	}
}

// runGenLoop runs the picture dispatcher for one test and stops it when the test ends.
func runGenLoop(t *testing.T, c *Controller) {
	stop, done := make(chan struct{}), make(chan struct{})
	go func() { defer close(done); c.genLoop(stop) }()
	t.Cleanup(func() {
		close(stop)
		<-done
		// A picture says "done" just before its record is written, into the folder that is removed next. A test may also
		// leave a picture that never ends, so this does not wait for ever.
		saved := make(chan struct{})
		go func() { c.gens.making.Wait(); close(saved) }()
		select {
		case <-saved:
		case <-time.After(2 * time.Second):
		}
	})
}

// waitChan receives from ch, or fails the test by name instead of hanging until the package times out.
func waitChan[T any](t *testing.T, ch <-chan T, what string) (v T) {
	t.Helper()
	select {
	case v = <-ch:
	case <-time.After(20 * time.Second):
		t.Fatal("timed out waiting for " + what)
	}
	return v
}
