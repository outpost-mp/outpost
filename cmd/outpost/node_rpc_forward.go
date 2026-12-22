package main

// The main node's side of a TLS pool. llama-server's --rpc only speaks plain TCP, so each
// helper gets a loopback listener here; every connection llama-server opens to it is carried
// to the helper's peer server over pinned TLS with the pool's token (transfer.DialStream).
// Nothing but this machine can reach the loopback ports, and nothing on the network reaches
// the helper's RPC server except through its token check.

import (
	"io"
	"log"
	"net"
	"strconv"
	"sync"
	"time"

	"outpost/transfer"
)

type rpcForward struct {
	ln   net.Listener
	peer RPCPeer
	once sync.Once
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

func (f *rpcForward) pipe(in net.Conn) {
	defer in.Close()
	out, err := transfer.DialStream(f.peer.Addr, f.peer.Fingerprint, f.peer.Token, 10*time.Second)
	if err != nil {
		log.Printf("pooling: cannot reach the helper at %s over TLS: %v", f.peer.Addr, explainErr(err))
		return
	}
	defer out.Close()
	if tc, ok := in.(*net.TCPConn); ok {
		tc.SetNoDelay(true)
	}
	done := make(chan struct{}, 2)
	go func() { io.Copy(out, in); done <- struct{}{} }()
	go func() { io.Copy(in, out); done <- struct{}{} }()
	<-done
}
