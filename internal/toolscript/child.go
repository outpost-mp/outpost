package toolscript

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime/debug"
	"strings"
	"time"
)

// A script runs in a process of its own: the caller's binary started again as the child (Serve), talking
// JSON lines over its stdin and stdout. The child holds only the interpreter. Every tool call comes back
// to the parent, which runs it and sends the text. So the worst a script can do is use up its own
// process, and that process is ended by its own watchdog, by the parent's timer, or when the answer is
// cancelled.

type childRequest struct {
	Src    string `json:"src"`
	Tools  []Tool `json:"tools"`
	Limits Limits `json:"limits"`
}

// childMsg is one line from the child: a tool call to run, or the end of the script.
type childMsg struct {
	Call *Call   `json:"call,omitempty"`
	Done *Result `json:"done,omitempty"`
}

type childReply struct {
	Text string `json:"text"`
	Stop bool   `json:"stop,omitempty"`
}

const (
	// maxChildBytes is how much the parent reads from one child in all: the printed text, and the
	// arguments of every call.
	maxChildBytes = 8 << 20
	// childSlack is how long past MaxCompute the parent waits before it ends a silent child: the child's
	// own watchdog should have acted well before.
	childSlack = 5 * time.Second
)

// Serve is the child's side: it reads one request from in, runs the script, and writes the calls and the
// result to out. It returns the process's exit code.
func Serve(in io.Reader, out io.Writer) int {
	r := bufio.NewReaderSize(in, 64<<10)
	dec := json.NewDecoder(r)
	enc := json.NewEncoder(out)
	var req childRequest
	if err := dec.Decode(&req); err != nil {
		return 2
	}
	debug.SetMemoryLimit(req.Limits.withDefaults().MaxHeapGrowth) // collect harder well before the watchdog's limits
	call := func(_ context.Context, name, args string) (string, bool) {
		if err := enc.Encode(childMsg{Call: &Call{Name: name, Args: args}}); err != nil {
			os.Exit(2) // the parent is gone
		}
		var rep childReply
		if err := dec.Decode(&rep); err != nil {
			os.Exit(2)
		}
		return rep.Text, rep.Stop
	}
	res := run(context.Background(), req.Src, req.Tools, call, req.Limits, os.Exit)
	res.Calls = nil // the parent kept its own list
	if err := enc.Encode(childMsg{Done: &res}); err != nil {
		return 2
	}
	return 0
}

// RunChild is Run in a child process. argv starts the child: a program and arguments that end up in
// Serve with the process's stdin and stdout. The calls in the result are the parent's own record.
func RunChild(ctx context.Context, argv []string, src string, tools []Tool, call CallFunc, lim Limits) (res Result) {
	lim = lim.withDefaults()
	fail := func(msg string) Result {
		res.Err = msg
		return res
	}
	if len(argv) == 0 {
		return fail("Error: scripts cannot be run here.")
	}
	src = Unfence(src)
	if len(src) > lim.MaxSource { // before a process is started for it
		return fail(fmt.Sprintf("the script is too long (%d characters, at most %d). Write a shorter one.", len(src), lim.MaxSource))
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = childEnv()
	cmd.Dir = os.TempDir() // not the controller's folder: the child has no use for any
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fail("Error: the script could not be started.")
	}
	// Not StdoutPipe: Wait closes that one when the child exits, and the last line may not be read yet.
	stdout, childOut, err := os.Pipe()
	if err != nil {
		return fail("Error: the script could not be started.")
	}
	defer stdout.Close()
	cmd.Stdout = childOut
	err = cmd.Start()
	_ = childOut.Close()
	if err != nil {
		return fail("Error: the script could not be started.")
	}
	exited := make(chan struct{})
	code := 0
	go func() { // the only Wait
		err := cmd.Wait()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		close(exited)
	}()
	quit := make(chan struct{})
	defer func() {
		close(quit)
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		<-exited
	}()

	msgs := make(chan childMsg)
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		dec := json.NewDecoder(io.LimitReader(stdout, maxChildBytes))
		for {
			var m childMsg
			if dec.Decode(&m) != nil {
				return
			}
			select {
			case msgs <- m:
			case <-quit:
				return
			}
		}
	}()
	// send writes one line to the child. A child that does not read would hold the write for good, so
	// the child is ended when the answer is cancelled or the write takes childSlack.
	enc := json.NewEncoder(stdin)
	send := func(v any) error {
		kill := func() { _ = cmd.Process.Kill() }
		stop := context.AfterFunc(ctx, kill)
		t := time.AfterFunc(childSlack, kill)
		err := enc.Encode(v)
		stop()
		t.Stop()
		return err
	}
	if err := send(childRequest{Src: src, Tools: tools, Limits: lim}); err != nil {
		if ctx.Err() != nil {
			return fail("stopped")
		}
		// It started, and ended or stopped reading before it had the request: the loop below says how it ended, as
		// it does for a child that ends a moment later.
		_ = cmd.Process.Kill()
	}

	timer := time.NewTimer(lim.MaxCompute + childSlack)
	defer timer.Stop()
	for {
		waitFrom := time.Now()
		var m childMsg
		select {
		case m = <-msgs:
		case <-gone:
			res.Compute += time.Since(waitFrom)
			select {
			case <-exited:
			case <-time.After(time.Second):
				_ = cmd.Process.Kill()
				<-exited
			}
			switch code {
			case exitTooLong:
				return fail(errTooLong)
			case exitTooBig:
				return fail(errTooBig)
			}
			return fail("Error: the script stopped without a result. Write a simpler one, or call the tools one at a time.")
		case <-timer.C:
			res.Compute += time.Since(waitFrom)
			return fail(errTooLong)
		case <-ctx.Done():
			return fail("stopped")
		}
		res.Compute += time.Since(waitFrom)
		switch {
		case m.Done != nil:
			d := *m.Done
			res.Output, res.Cut = clipBytes(d.Output, lim.MaxOutput), d.Cut
			if !res.Stopped { // a stop is the parent's word, whatever the child says of it
				res.Err = clipBytes(d.Err, 4000)
			}
			return res
		case m.Call != nil:
			if res.Stopped { // told to stop, and it asked for another call: it gets none
				return res
			}
			if len(res.Calls) >= lim.MaxCalls { // the child checks this too; it is not trusted to
				return fail(fmt.Sprintf("Error: a script may make at most %d tool calls", lim.MaxCalls))
			}
			res.Calls = append(res.Calls, *m.Call)
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			text, stop := call(ctx, m.Call.Name, m.Call.Args)
			if ctx.Err() != nil {
				return fail("stopped")
			}
			if stop {
				res.Stopped, res.Err = true, text
			}
			if err := send(childReply{Text: text, Stop: stop}); err != nil {
				if ctx.Err() != nil {
					return fail("stopped")
				}
				if res.Stopped {
					return res
				}
				return fail("Error: the script stopped without a result.")
			}
			left := lim.MaxCompute - res.Compute
			if left < 0 {
				left = 0
			}
			timer.Reset(left + childSlack)
		default:
			return fail("Error: the script stopped without a result.")
		}
	}
}

func clipBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

// childEnv: the child needs nothing from the parent's environment, which can hold keys. Windows programs
// want SystemRoot to start at all.
func childEnv() []string {
	env := []string{}
	for _, k := range []string{"SystemRoot", "SYSTEMROOT"} {
		if v := os.Getenv(k); v != "" {
			return append(env, k+"="+v)
		}
	}
	return env
}
