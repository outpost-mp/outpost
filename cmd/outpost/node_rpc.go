package main

// Pooling: a helper node runs llama.cpp's RPC server (ggml-rpc-server) so a
// main node's llama-server can place part of a model in the helper's RAM/VRAM.
// llama.cpp's RPC protocol has neither authentication nor encryption. Outpost
// keeps ggml-rpc-server on 127.0.0.1 and puts a gatekeeper in front that
// accepts only the main node's source IP (spoofable on a hostile LAN). Nothing
// listens unless the controller has pooling enabled (off by default) and asks
// this node to lend; the listener closes when the pool ends. Trusted LANs only.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

type rpcConfig struct {
	Host    string   `json:"host"`
	Port    int      `json:"port"`
	Allow   []string `json:"allow"`
	Threads int      `json:"threads"`
	TLS     bool     `json:"tls,omitempty"`   // lending through the peer server (see RPCStart)
	Token   string   `json:"token,omitempty"` // the pool's stream token, re-granted after a restart
}

type rpcMgr struct {
	n        *Node
	mu       sync.Mutex
	cmd      *exec.Cmd
	exited   chan struct{} // closed once cmd.Wait returns
	gate     net.Listener  // the gatekeeper in front of the RPC server
	target   string        // the RPC server's loopback address
	endpoint string
	token    string // the TLS pool's stream token, while lending that way
	gen      int

	ops     opQueue                               // rpc.start / rpc.stop / resume, one at a time and in arrival order
	opMu    sync.Mutex                            // a start or a stop runs from beginning to end before the next one
	grant   func(token string, ttl time.Duration) // peerGrantStream; a field so tests can watch it
	tokStop chan struct{}                         // ends the goroutine that renews the token's grant
}

func newRPCMgr(n *Node) *rpcMgr {
	r := &rpcMgr{n: n}
	r.grant = n.peerGrantStream
	return r
}

// errRPCSuperseded says a launch lost to a stop or another start while it was starting.
var errRPCSuperseded = errors.New("lending was stopped or restarted while the RPC server was starting")

// poolRegrantEvery is how often a TLS pool's stream token is granted again, so it never
// runs out while the node still lends (a variable so a test can shorten it).
var poolRegrantEvery = time.Hour

func (n *Node) rpcConfigPath() string { return filepath.Join(n.llamaDir(), "rpc.json") }

func (r *rpcMgr) current() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cmd == nil {
		return ""
	}
	return r.endpoint
}

func isLocalIP(host string) bool {
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	for _, l := range localIPs() {
		if l.Equal(ip) {
			return true
		}
	}
	return false
}

func portFree(host string, port int) bool {
	ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return false
	}
	ln.Close()
	return true
}

// start launches the RPC server (stopping this node's own model first) and
// reports op "rpc" ready with the endpoint in Detail.
func (r *rpcMgr) start(rs RPCStart) {
	r.opMu.Lock()
	defer r.opMu.Unlock()
	n := r.n
	fail := func(format string, a ...any) {
		msg := fmt.Sprintf(format, a...)
		log.Printf("rpc: %s", msg)
		n.opStatus("rpc", "serve", "failed", 0, 0, msg)
	}
	rt := n.currentRuntime()
	if rt == nil {
		fail("llama.cpp is not installed on this node yet")
		return
	}
	dir := filepath.Dir(rt.ServerPath)
	bin := ""
	for _, name := range []string{"ggml-rpc-server", "rpc-server"} {
		if p := filepath.Join(dir, name+exeSuffix(runtime.GOOS)); fileExists(p) {
			bin = p
			break
		}
	}
	if bin == "" {
		fail("this llama.cpp build has no RPC server")
		return
	}
	// Lending memory replaces this node's own model.
	n.llama.stop()
	n.vllm.stop()
	n.saveAutoload(nil)
	r.stopInner(false)
	r.mu.Lock()
	wantGen := r.gen
	r.mu.Unlock()

	if rs.TLS {
		r.startTLS(bin, rs, wantGen)
		return
	}

	bind := rs.Host
	if !isLocalIP(bind) {
		// The controller sees this node through NAT or a proxy, so its address is not ours.
		// Still allow-list only; the port is open to the whole network for as long as the pool lasts.
		bind = "0.0.0.0"
		log.Printf("rpc: %q is not an address of this machine; listening on all interfaces (allow-list still applies)", rs.Host)
	}
	port := rs.Port
	if port == 0 {
		if b, err := os.ReadFile(n.rpcConfigPath()); err == nil {
			var old rpcConfig
			if json.Unmarshal(b, &old) == nil {
				port = old.Port
			}
		}
	}
	if port == 0 || !portFree(bind, port) {
		port = 0
		for p := 50052; p < 50100; p++ {
			if portFree(bind, p) {
				port = p
				break
			}
		}
	}
	if port == 0 {
		fail("no free port for the RPC server")
		return
	}
	threads := rs.Threads
	if threads <= 0 {
		threads = runtime.NumCPU()
	}
	if len(rs.Allow) == 0 {
		fail("no main node given; refusing to open the RPC server to everyone")
		return
	}
	cfg := rpcConfig{Host: rs.Host, Port: port, Allow: rs.Allow, Threads: threads}
	if err := r.launch(bin, bind, cfg, 0, wantGen); err != nil {
		fail("%v", err)
		return
	}
	b, _ := json.Marshal(cfg)
	_ = writeFileAtomic(n.rpcConfigPath(), b, 0o644)
	n.pushHeartbeat()
	n.resendHello()
	n.opStatus("rpc", "serve", "ready", 0, 0, "")
}

// launch starts ggml-rpc-server on 127.0.0.1 and, the first time, the
// gatekeeper on bind:cfg.Port that forwards only connections from cfg.Allow.
// wantGen is the generation the caller started under: when a stop or another start
// moved r.gen meanwhile, the new process is killed and errRPCSuperseded returned,
// so no stray RPC server keeps lending memory.
func (r *rpcMgr) launch(bin, bind string, cfg rpcConfig, restarts, wantGen int) error {
	local := 0
	for p := 50152; p < 50300; p++ {
		if portFree("127.0.0.1", p) {
			local = p
			break
		}
	}
	if local == 0 {
		return fmt.Errorf("no free local port for the RPC server")
	}
	args := []string{"-H", "127.0.0.1", "-p", strconv.Itoa(local), "-t", strconv.Itoa(cfg.Threads), "-c"}
	cmd := exec.Command(bin, args...)
	cmd.Dir = filepath.Dir(bin)
	// The RPC tensor cache lives in Outpost's data folder (self-contained,
	// removed when the node stops lending).
	cmd.Env = append(llamaEnv(filepath.Dir(bin)), "LLAMA_CACHE="+r.n.rpcCacheDir())
	tail := &tailBuf{}
	cmd.Stdout, cmd.Stderr = tail, tail
	cmd.WaitDelay = 5 * time.Second
	r.n.lockEngineNet(cmd) // it only listens, on 127.0.0.1 behind the gatekeeper
	if err := cmd.Start(); err != nil {
		return err
	}
	// Wait until it accepts connections.
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(local))
	ok := false
	for i := 0; i < 50; i++ {
		if c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond); err == nil {
			c.Close()
			ok = true
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !ok {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("RPC server did not start: %s", lastLines(tail.String(), 3))
	}
	endpoint := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	r.mu.Lock()
	gate := r.gate
	r.mu.Unlock()
	opened := false
	if cfg.TLS {
		// No LAN port: the RPC server stays on loopback and serveStream (below) is its only way in.
		if pi := r.n.peerInfo(); pi != nil {
			endpoint = net.JoinHostPort(cfg.Host, strconv.Itoa(pi.Port))
		}
	} else if gate == nil {
		ln, err := net.Listen("tcp", net.JoinHostPort(bind, strconv.Itoa(cfg.Port)))
		if err != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return fmt.Errorf("cannot listen on port %d: %v", cfg.Port, err)
		}
		gate, opened = ln, true
	}
	r.mu.Lock()
	if r.gen != wantGen {
		r.mu.Unlock()
		_ = cmd.Process.Kill()
		_ = cmd.Wait() // the watcher below has not started, so this is the only Wait
		if opened {
			gate.Close()
		}
		return errRPCSuperseded
	}
	r.gate, r.target = gate, addr
	exited := make(chan struct{})
	r.cmd, r.exited, r.endpoint = cmd, exited, endpoint
	r.gen++
	gen := r.gen
	r.mu.Unlock()
	if opened {
		go r.serveGate(gate, cfg.Allow)
	}
	if cfg.TLS {
		log.Printf("lending memory: RPC server on loopback, reached only through the peer server at %s over pinned TLS (%d threads)", endpoint, cfg.Threads)
	} else {
		log.Printf("lending memory: RPC server on %s, open only to %s (%d threads)", endpoint, strings.Join(cfg.Allow, ", "), cfg.Threads)
	}
	go func() {
		err := cmd.Wait()
		close(exited)
		r.mu.Lock()
		mine := r.gen == gen
		if mine {
			r.cmd, r.exited = nil, nil
		}
		r.mu.Unlock()
		if !mine {
			return
		}
		log.Printf("RPC server exited (%v): %s", err, lastLines(tail.String(), 3))
		if restarts < 5 {
			time.Sleep(time.Duration(2+3*restarts) * time.Second)
			// stop() during the wait (the pool ended, or another start took
			// over) bumps gen: do not start lending again behind its back.
			r.mu.Lock()
			stopped := r.gen != gen
			r.mu.Unlock()
			if stopped {
				return
			}
			if e := r.launch(bin, bind, cfg, restarts+1, gen); e != nil && !errors.Is(e, errRPCSuperseded) {
				log.Printf("RPC server restart failed: %v", e)
			}
		}
		r.n.pushHeartbeat()
	}()
	return nil
}

// stop ends lending. forget also removes the saved config (no autostart).
func (r *rpcMgr) stop(forget bool) {
	r.opMu.Lock()
	defer r.opMu.Unlock()
	r.stopInner(forget)
}

// stopInner is stop for callers that already hold opMu.
func (r *rpcMgr) stopInner(forget bool) {
	r.mu.Lock()
	cmd, exited, gate, tok := r.cmd, r.exited, r.gate, r.token
	r.cmd, r.exited, r.endpoint, r.gate, r.token = nil, nil, "", nil, ""
	if r.tokStop != nil {
		close(r.tokStop)
		r.tokStop = nil
	}
	r.gen++
	r.mu.Unlock()
	if tok != "" {
		r.n.peerRevokeStream(tok)
	}
	if gate != nil {
		gate.Close()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Signal(osInterrupt())
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
		}
		log.Printf("stopped lending memory")
	}
	if forget {
		os.Remove(r.n.rpcConfigPath())
		os.RemoveAll(r.n.rpcCacheDir())
	}
}

// autostartRPC resumes lending after a restart, so the main node reconnects.
func (n *Node) autostartRPC() {
	b, err := os.ReadFile(n.rpcConfigPath())
	if err != nil {
		return
	}
	var cfg rpcConfig
	if json.Unmarshal(b, &cfg) != nil || (cfg.Port == 0 && !cfg.TLS) {
		return
	}
	if cfg.TLS {
		log.Printf("resuming lending memory through the peer server (it was lending before this restart)")
	} else {
		log.Printf("resuming lending memory on port %d (it was lending before this restart)", cfg.Port)
	}
	//lint:ignore S1016 named fields keep this compiling if the saved config and the message ever differ
	n.rpc.start(RPCStart{Host: cfg.Host, Port: cfg.Port, Allow: cfg.Allow, Threads: cfg.Threads, TLS: cfg.TLS, Token: cfg.Token})
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func (n *Node) rpcCacheDir() string { return filepath.Join(n.llamaDir(), "rpc-cache") }

// serveGate accepts connections on the LAN port and forwards only those from
// allowed IPs (the main node) to the RPC server on loopback. llama.cpp's RPC
// server has no authentication of its own.
func (r *rpcMgr) serveGate(ln net.Listener, allow []string) {
	allowed := map[string]bool{"127.0.0.1": true, "::1": true} // same-machine only; not reachable from the LAN
	for _, a := range allow {
		if ip := net.ParseIP(a); ip != nil {
			allowed[ip.String()] = true
		}
	}
	for {
		conn, err := ln.Accept()
		if err != nil {
			return // closed by stop()
		}
		host, _, _ := net.SplitHostPort(conn.RemoteAddr().String())
		ip := net.ParseIP(host)
		if ip == nil || !allowed[ip.String()] {
			log.Printf("rpc gatekeeper: refused connection from %s (only %s may connect)", host, strings.Join(allow, ", "))
			conn.Close()
			continue
		}
		go r.forward(conn)
	}
}

func (r *rpcMgr) forward(in net.Conn) {
	defer in.Close()
	r.mu.Lock()
	target := r.target
	r.mu.Unlock()
	out, err := net.DialTimeout("tcp", target, 5*time.Second)
	if err != nil {
		return
	}
	defer out.Close()
	if tc, ok := in.(*net.TCPConn); ok {
		tc.SetNoDelay(true)
	}
	if tc, ok := out.(*net.TCPConn); ok {
		tc.SetNoDelay(true)
	}
	done := make(chan struct{}, 2)
	go func() { io.Copy(out, in); done <- struct{}{} }()
	go func() { io.Copy(in, out); done <- struct{}{} }()
	<-done
}

// poolTokenTTL is how long a TLS pool's stream token lives; a pool normally ends long before.
const poolTokenTTL = 24 * time.Hour

// startTLS lends memory through the peer server: the RPC server listens on loopback only
// (launch starts it that way) and a main node that presents the pool's token reaches it
// through serveStream. Nothing new listens on the network.
func (r *rpcMgr) startTLS(bin string, rs RPCStart, wantGen int) {
	n := r.n
	fail := func(format string, a ...any) {
		msg := fmt.Sprintf(format, a...)
		log.Printf("rpc: %s", msg)
		n.opStatus("rpc", "serve", "failed", 0, 0, msg)
	}
	for i := 0; i < 50 && n.peerInfo() == nil; i++ { // a restart resumes lending before the peer server is up
		time.Sleep(200 * time.Millisecond)
	}
	if rs.Token == "" || n.peerInfo() == nil {
		fail("this node's peer server is not running, so it cannot lend memory over TLS")
		return
	}
	threads := rs.Threads
	if threads <= 0 {
		threads = runtime.NumCPU()
	}
	cfg := rpcConfig{Host: rs.Host, Threads: threads, TLS: true, Token: rs.Token}
	r.mu.Lock()
	r.token = rs.Token
	r.mu.Unlock()
	if err := r.launch(bin, "", cfg, 0, wantGen); err != nil {
		r.mu.Lock()
		if r.token == rs.Token {
			r.token = ""
		}
		r.mu.Unlock()
		fail("%v", err)
		return
	}
	r.grant(rs.Token, poolTokenTTL)
	r.keepGranted(rs.Token)
	b, _ := json.Marshal(cfg)
	_ = writeFileAtomic(n.rpcConfigPath(), b, 0o600) // holds the token
	n.pushHeartbeat()
	n.resendHello()
	n.opStatus("rpc", "serve", "ready", 0, 0, "")
}

// keepGranted renews the pool's stream token every poolRegrantEvery while this lending
// lasts: a main node that reloads its model a day later must still get in. stop clears
// the token under the same lock first, so a renewal cannot undo the revoke that follows.
func (r *rpcMgr) keepGranted(tok string) {
	stop := make(chan struct{})
	r.mu.Lock()
	if r.tokStop != nil {
		close(r.tokStop)
	}
	r.tokStop = stop
	every := poolRegrantEvery
	r.mu.Unlock()
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				r.mu.Lock()
				if r.token == tok && r.tokStop == stop {
					r.grant(tok, poolTokenTTL)
				}
				r.mu.Unlock()
			}
		}
	}()
}

// serveStream takes a connection that passed the peer server's token check and pipes it to
// the RPC server on loopback.
func (r *rpcMgr) serveStream(in net.Conn) {
	r.forward(in)
}
