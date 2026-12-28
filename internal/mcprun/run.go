// Package mcprun talks to an MCP server that runs as a program (JSON-RPC, one message a line, over its
// standard input and output). The program is assumed to be hostile: only answers to questions that were
// asked get through, everything is limited, and going over a limit ends the run.
package mcprun

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Proc is a started program.
type Proc struct {
	Stdin          *os.File
	Stdout, Stderr io.ReadCloser
	Kill           func()
	Wait           func() int // its exit code
}

// Limits of one run.
const (
	MaxLine    = 2 << 20 // one message, either way
	maxOpen    = 8       // calls waiting for an answer
	maxOther   = 5000    // messages a minute that answer nothing
	writeTime  = 10 * time.Second
	maxErrText = 64 << 10
	lastWords  = 500 * time.Millisecond // how long after the end its error output is still read
)

// Errors that a caller tells apart.
var (
	ErrEnded = errors.New("the program is not running")
	ErrBusy  = errors.New("the program is still busy with earlier calls")
)

// End says how a run ended.
type End struct {
	Reason string // in plain words; "" when it was asked to stop
	Code   int
	Stderr string // the last part of its error output, written by the program
}

// Run is one running program.
type Run struct {
	p     Proc
	idle  time.Duration
	limit time.Duration // for one call

	write sync.Mutex // held while a line goes in

	mu     sync.Mutex
	next   int
	wait   map[int]chan []byte
	why    string
	ended  bool
	timer  *time.Timer
	minute time.Time
	other  int

	errText ring
	done    chan struct{}
	end     End
}

// Start takes over a program. idle is how long it may go without a call, limit how long a call may take.
func Start(p Proc, idle, limit time.Duration) *Run {
	r := &Run{p: p, idle: idle, limit: limit, wait: map[int]chan []byte{}, done: make(chan struct{})}
	r.timer = time.AfterFunc(idle, func() { r.stopIdle() })
	read := make(chan struct{}, 2)
	go func() { r.readOut(); read <- struct{}{} }()
	go func() { _, _ = io.Copy(&r.errText, p.Stderr); read <- struct{}{} }()
	go func() {
		code := p.Wait()
		t := time.After(lastWords)
		for range 2 {
			select {
			case <-read:
			case <-t:
			}
		}
		p.Stdout.Close()
		p.Stderr.Close()
		r.mu.Lock()
		r.ended = true
		r.timer.Stop()
		if r.why == "" {
			r.why = fmt.Sprintf("it ended by itself with code %d", code)
		}
		if r.why == asked {
			r.why = ""
		}
		r.end = End{Reason: r.why, Code: code, Stderr: r.errText.text()}
		r.mu.Unlock()
		close(r.done)
	}()
	return r
}

const (
	asked = "asked"
	deaf  = "it stopped reading its input"
)

// Done is closed when the program has ended.
func (r *Run) Done() <-chan struct{} { return r.done }

// End waits for the end and says how it came.
func (r *Run) End() End {
	<-r.done
	return r.end
}

// Stop ends the run on request.
func (r *Run) Stop() { r.kill(asked) }

// Fail ends the run for a reason, such as a limit of the network gate.
func (r *Run) Fail(reason string) { r.kill(reason) }

func (r *Run) kill(why string) {
	r.mu.Lock()
	if r.why == "" {
		r.why = why
	}
	r.mu.Unlock()
	r.p.Kill()
}

func (r *Run) stopIdle() {
	r.mu.Lock()
	busy := len(r.wait) > 0
	r.mu.Unlock()
	if busy {
		r.timer.Reset(r.idle)
		return
	}
	r.kill(asked)
}

// Call sends one JSON-RPC message. For a request it waits for the answer and returns it with the id the
// caller gave; for a notification it returns nil.
func (r *Run) Call(ctx context.Context, msg []byte) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(msg, &m); err != nil || m["method"] == nil {
		return nil, errors.New("not a message")
	}
	id, asks := m["id"]
	r.mu.Lock()
	if r.ended || r.why != "" {
		r.mu.Unlock()
		return nil, ErrEnded
	}
	if len(r.wait) >= maxOpen {
		r.mu.Unlock()
		return nil, ErrBusy
	}
	r.timer.Reset(r.idle)
	var n int
	var got chan []byte
	if asks {
		// Its own number, which the caller never sees: an answer cannot be guessed ahead or given twice.
		r.next++
		n, got = r.next, make(chan []byte, 1)
		r.wait[n] = got
		m["id"], _ = json.Marshal(n)
	}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.wait, n)
		r.mu.Unlock()
	}()
	line, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	if err := r.send(line); err != nil {
		return nil, err
	}
	if !asks {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, r.limit)
	defer cancel()
	select {
	case b := <-got:
		var a map[string]json.RawMessage
		if err := json.Unmarshal(b, &a); err != nil {
			return nil, err
		}
		a["id"] = id
		return json.Marshal(a)
	case <-r.done:
		return nil, ErrEnded
	case <-ctx.Done():
		note, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": map[string]any{"requestId": n}})
		_ = r.send(note)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("no answer after %d seconds", int(r.limit.Seconds()))
		}
		return nil, ctx.Err()
	}
}

// send writes one line. A program that does not read is ended: half a line would garble the next one.
func (r *Run) send(line []byte) error {
	if len(line) > MaxLine {
		return errors.New("the call is larger than 2 MB")
	}
	r.write.Lock()
	defer r.write.Unlock()
	if r.p.Stdin.SetWriteDeadline(time.Now().Add(writeTime)) != nil { // Windows has none for a pipe: ending the program ends the write
		defer time.AfterFunc(writeTime, func() { r.kill(deaf) }).Stop()
	}
	if _, err := r.p.Stdin.Write(append(line, '\n')); err != nil {
		if errors.Is(err, os.ErrDeadlineExceeded) {
			r.kill(deaf)
		}
		return ErrEnded
	}
	return nil
}

func (r *Run) readOut() {
	in := bufio.NewReaderSize(r.p.Stdout, 64<<10)
	var line []byte
	for {
		part, err := in.ReadSlice('\n')
		line = append(line, part...)
		if len(line) > MaxLine {
			r.kill("it sent a message larger than 2 MB")
			return
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if len(bytes.TrimSpace(line)) > 0 {
			if !r.take(line) {
				r.kill("it sent a flood of messages")
				return
			}
		}
		line = nil // take may keep it
		if err != nil {
			return
		}
	}
}

// take handles one line of the program; false when it has sent too much.
func (r *Run) take(line []byte) bool {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method *string         `json:"method"`
	}
	ok := json.Unmarshal(line, &m) == nil
	r.mu.Lock()
	if ok && m.Method == nil {
		var n int
		if json.Unmarshal(m.ID, &n) == nil {
			if c := r.wait[n]; c != nil {
				delete(r.wait, n)
				r.mu.Unlock()
				c <- line
				return true
			}
		}
	}
	// Not an answer that anyone waits for: a log line in the wrong place, a notification, a question.
	if now := time.Now(); now.Sub(r.minute) > time.Minute {
		r.minute, r.other = now, 0
	}
	r.other++
	over := r.other > maxOther
	r.mu.Unlock()
	if over {
		return false
	}
	if ok && m.Method != nil && len(m.ID) > 0 && len(m.ID) < 200 && string(m.ID) != "null" {
		a := map[string]any{"jsonrpc": "2.0", "id": m.ID}
		if *m.Method == "ping" {
			a["result"] = struct{}{}
		} else { // it may not ask the person, the model or the node for anything
			a["error"] = map[string]any{"code": -32601, "message": "not supported"}
		}
		if b, err := json.Marshal(a); err == nil {
			_ = r.send(b)
		}
	}
	return true
}

// ring keeps the last maxErrText bytes.
type ring struct {
	mu sync.Mutex
	b  []byte
}

func (g *ring) Write(p []byte) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.b = append(g.b, p...)
	if n := len(g.b) - maxErrText; n > 0 {
		g.b = append(g.b[:0], g.b[n:]...)
	}
	return len(p), nil
}

// text is what is kept, without control characters that could redraw a terminal or a page.
func (g *ring) text() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < ' ' || r == 0x7f || r >= 0x80 && r < 0xa0 || r == utf8.RuneError || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 {
			return -1
		}
		return r
	}, string(g.b))
}
