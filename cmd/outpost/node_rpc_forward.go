package main

// The main node's side of a TLS pool. llama-server's --rpc only speaks plain TCP, so each
// helper gets a loopback listener here; every connection llama-server opens to it is carried
// to the helper's peer server over pinned TLS with the pool's token (transfer.DialStream).
// Nothing but this machine can reach the loopback ports, and nothing on the network reaches
// the helper's RPC server except through its token check.

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"outpost/transfer"
)

type rpcForward struct {
	ln   net.Listener
	peer RPCPeer
	once sync.Once
	cut  atomic.Int64 // unix nanoseconds when the helper's end was lost while llama-server still used it
	used atomic.Bool  // llama-server opened a connection to it
	in   atomic.Bool  // and got more than a greeting: the helper takes part (rpcGreeting)
}

// rpcGreeting is more than a helper's RPC server says in the greeting of a connection (36 bytes), and no more than it has
// said once llama-server has also asked how many devices it has.
const rpcGreeting = 40

// helperAbsent is part of the error of a pooled load whose llama-server runs without one of its helpers. The controller
// reads it (poolBuildFault), also from nodes on another version: do not change it.
const helperAbsent = "is not part of the pool"

// absentHelper is an error when llama-server does not use one of its helpers. llama.cpp only writes a line to its log when
// it cannot reach one at its start, or cannot agree with it, and goes on without. tried: only one that it did try, for a
// server that ended and may not have got that far.
func absentHelper(fwds []*rpcForward, tried bool) error {
	for _, f := range fwds {
		if !f.in.Load() && (f.used.Load() || !tried) {
			return fmt.Errorf("%s %s: llama-server got no answer from it that it could use, and went on without its memory", f.peer.label(), helperAbsent)
		}
	}
	return nil
}

func (p RPCPeer) label() string { return cmp.Or(p.Name, p.Addr) }

// helperPatience is how long helpers are tried before a pooled load fails: one whose RPC server ended needs some seconds
// to start it again.
var helperPatience = 12 * time.Second

// helperUnreached ends the error of a pooled load that ended before it began: the node did not reach a helper, at its
// first look, before it stopped anything. The controller reads it (poolTried): such a pool can be tried again without
// harm to the model that answers in its place. Never add it to an error from after the running model was stopped.
const helperUnreached = "Nothing was stopped for this try"

// reachHelpers makes sure that this node reaches every helper, before llama-server is started and goes on without it.
// It ends early when the load that asks is over.
func (l *llamaMgr) reachHelpers(peers []RPCPeer, over func() bool) error {
	errs := make([]error, len(peers))
	var wg sync.WaitGroup
	for i, p := range peers {
		wg.Go(func() {
			for end := time.Now().Add(helperPatience); ; time.Sleep(time.Second) {
				if errs[i] = reachHelper(p); errs[i] == nil || time.Now().After(end) {
					return
				}
				if over() {
					return
				}
			}
		})
	}
	wg.Wait()
	for i, err := range errs {
		if errors.Is(err, transfer.ErrStreamRefused) { // it was restarted, say, and does not lend to this pool any more
			err = errNotLending
		}
		if errors.Is(err, errNotLending) {
			return fmt.Errorf("%s, which is to lend this model memory, %w: see its logs, then load the model again", peers[i].label(), err)
		}
		if err != nil {
			_, port, _ := net.SplitHostPort(peers[i].Addr)
			return fmt.Errorf("this node cannot reach %s, which is to lend this model memory, on port %s: check that Outpost runs there and that its firewall lets that port in, or take it out of the pool (%s)", peers[i].label(), port, explainErr(err))
		}
	}
	return nil
}

var errNotLending = errors.New("answers, but does not lend its memory now")

// reachHelper opens a connection as llama-server will. The helper's end closes it at once when no RPC server is behind
// it, and otherwise waits for the greeting.
func reachHelper(p RPCPeer) error {
	c, err := transfer.DialStream(p.Addr, p.Fingerprint, p.Token, 10*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	if _, err := c.Read(make([]byte, 1)); err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
		return errNotLending
	}
	return nil
}

// cutHelper names the helper whose connection was lost just now, "" for none. llama.cpp ends the whole server then,
// and says so only with an assertion and a stack trace.
func cutHelper(fwds []*rpcForward) string {
	for _, f := range fwds {
		if at := f.cut.Load(); at != 0 && time.Since(time.Unix(0, at)) < 30*time.Second {
			return f.peer.label()
		}
	}
	return ""
}

// startRPCForwards listens on a free loopback port per helper and returns the forwarders and
// the "host:port" list to give llama-server as --rpc.
func startRPCForwards(peers []RPCPeer) ([]*rpcForward, []string, error) {
	var fwds []*rpcForward
	var addrs []string
	for _, p := range peers {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			stopRPCForwards(fwds)
			return nil, nil, err
		}
		f := &rpcForward{ln: ln, peer: p}
		fwds = append(fwds, f)
		addrs = append(addrs, "127.0.0.1:"+strconv.Itoa(ln.Addr().(*net.TCPAddr).Port))
		go f.serve()
	}
	return fwds, addrs, nil
}

func stopRPCForwards(fwds []*rpcForward) {
	for _, f := range fwds {
		f.once.Do(func() { f.ln.Close() })
	}
}

func (f *rpcForward) serve() {
	for {
		in, err := f.ln.Accept()
		if err != nil {
			return
		}
		go f.pipe(in)
	}
}

// writeFailed tells which side of a copy ended it.
func writeFailed(err error) bool {
	for err != nil { // io.Copy puts a "readfrom" or "writeto" around the error that says it
		if op, ok := err.(*net.OpError); ok && op.Op == "write" {
			return true
		}
		err = errors.Unwrap(err)
	}
	return false
}

func (f *rpcForward) pipe(in net.Conn) {
	defer in.Close()
	f.used.Store(true)
	out, err := transfer.DialStream(f.peer.Addr, f.peer.Fingerprint, f.peer.Token, 10*time.Second)
	if err != nil {
		log.Printf("pooling: cannot reach the helper at %s over TLS: %v", f.peer.Addr, explainErr(err))
		f.cut.Store(time.Now().UnixNano())
		return
	}
	defer out.Close()
	if tc, ok := in.(*net.TCPConn); ok {
		tc.SetNoDelay(true)
	}
	done := make(chan error, 2)
	go func() {
		_, err := io.Copy(out, in)
		if !writeFailed(err) {
			err = nil // llama-server closed its end
		}
		done <- err
	}()
	go func() {
		_, err := io.CopyN(in, out, rpcGreeting)
		if err == nil {
			f.in.Store(true)
			_, err = io.Copy(in, out)
		} else if err == io.EOF {
			err = nil
		}
		if err == nil {
			err = io.EOF
		} else if writeFailed(err) {
			err = nil // llama-server closed its end
		}
		done <- err
	}()
	if err := <-done; err != nil {
		log.Printf("pooling: lost the connection to the helper at %s: %v", f.peer.Addr, explainErr(err))
		f.cut.Store(time.Now().UnixNano()) // before llama-server sees its end close and stops
	}
}
