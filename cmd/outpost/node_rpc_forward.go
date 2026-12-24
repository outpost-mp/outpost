package main

// The main node's side of a TLS pool. llama-server's --rpc only speaks plain TCP, so each
// helper gets a loopback listener here; every connection llama-server opens to it is carried
// to the helper's peer server over pinned TLS with the pool's token (transfer.DialStream).
// Nothing but this machine can reach the loopback ports, and nothing on the network reaches
// the helper's RPC server except through its token check.

import (
	"cmp"
	"errors"
	"io"
	"log"
	"net"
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
}

// cutHelper names the helper whose connection was lost just now, "" for none. llama.cpp ends the whole server then,
// and says so only with an assertion and a stack trace.
func cutHelper(fwds []*rpcForward) string {
	for _, f := range fwds {
		if at := f.cut.Load(); at != 0 && time.Since(time.Unix(0, at)) < 30*time.Second {
			return cmp.Or(f.peer.Name, f.peer.Addr)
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
		_, err := io.Copy(in, out)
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
