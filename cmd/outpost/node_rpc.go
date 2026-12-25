package main

// Pooling: a helper node runs llama.cpp's RPC server (ggml-rpc-server) so a
// main node's llama-server can place part of a model in the helper's RAM/VRAM.
// llama.cpp's RPC protocol has neither authentication nor encryption, so Outpost
// keeps ggml-rpc-server on 127.0.0.1 and lets the main node in only through this
// node's peer server: pinned TLS plus the pool's token (startTLS, serveStream).
// Nothing runs unless the controller has pooling enabled (off by default) and asks
// this node to lend. The older way, an open port that checked the caller's address,
// is gone: a request for it is refused.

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

// rpcPortFree is portFree; a variable so a test can stand in for a port taken just after the look.
var rpcPortFree = portFree

// The RPC server listens on the first free loopback port of these.
const rpcPortBase, rpcPorts = 50152, 148

// rpcFirst is where the look for a free port starts: at the first one, except on a machine that runs several nodes
// (tests give each its own OUTPOST_PEER_PORT), where all of them starting to lend at once would pick the same port.
func rpcFirst() int {
	p, _ := strconv.Atoi(os.Getenv("OUTPOST_PEER_PORT"))
	return max(p, 0) % rpcPorts
}

// rpcSettle is how long a starting RPC server must stay up after its port first answers.
const rpcSettle = 2 * time.Second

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
		msg := advised(fmt.Sprintf(format, a...))
		log.Printf("rpc: %s", msg)
		n.opStatus("rpc", "serve", "failed", 0, 0, msg)
	}
	if err := n.leavingErr(); err != nil {
		fail("%v", err)
		return
	}
	if !rs.TLS {
		// Plain lending (an open port that checked only the caller's address) is gone: no controller
		// since 1.3 asks for it. Refused before anything is stopped, so the node's own model stays.
		fail("this controller asked to lend memory without TLS, which this node no longer does: update the controller")
		return
	}
	rt := n.currentRuntime()
	if rt == nil {
		fail("llama.cpp is not installed on this node yet: loading a model from the Models page installs it")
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
		fail("this llama.cpp build has no RPC server, so this node cannot lend memory: hold another build under Settings → Updates")
		return
	}
	// Lending memory replaces this node's own model.
	n.llama.stop()
	n.vllm.stop()
	n.saveAutoload(nil)
	r.stopInner(false)
	n.rpcCacheFor(rt.Build + "-" + rt.Variant) // no RPC server gets pieces now: stopInner ended the one in use, and one that is just starting again is not reachable yet
	r.mu.Lock()
	wantGen := r.gen
	r.mu.Unlock()

	r.startTLS(bin, rs, wantGen)
}

// launch starts ggml-rpc-server on 127.0.0.1; the peer server's serveStream is its only way in.
// wantGen is the generation the caller started under: when a stop or another start
// moved r.gen meanwhile, the new process is killed and errRPCSuperseded returned,
// so no stray RPC server keeps lending memory.
func (r *rpcMgr) launch(bin string, cfg rpcConfig, restarts, wantGen int) error {
	for try := 1; ; try++ {
		err := r.launchOnce(bin, cfg, restarts, wantGen)
		if !errors.Is(err, errPortTaken) || try == maxPorts {
			return err
		}
		log.Printf("another program took the port chosen for the RPC server; trying another one")
	}
}

// launchOnce is one try of launch; errPortTaken when the server ended because another program has its port.
func (r *rpcMgr) launchOnce(bin string, cfg rpcConfig, restarts, wantGen int) error {
	local := 0
	for i := range rpcPorts {
		p := rpcPortBase + (rpcFirst()+i)%rpcPorts
		if rpcPortFree("127.0.0.1", p) {
			local = p
			break
		}
	}
	if local == 0 {
		return fmt.Errorf("no free local port for the RPC server: restart Outpost on this node, then load the model again")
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
	r.n.lockEngineNet(cmd) // it only listens, on 127.0.0.1 behind the peer server
	if err := cmd.Start(); err != nil {
		return err
	}
	// The only Wait for this process (exec.Cmd.Wait may be called once): everything below, and
	// stop(), waits on exited instead.
	exited := make(chan struct{})
	var waitErr error
	go func() { waitErr = cmd.Wait(); close(exited) }()
	kill := func() { _ = cmd.Process.Kill(); <-exited }
	// Wait until it accepts connections.
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(local))
	ok, gone := false, false
	for i := 0; i < 50 && !ok && !gone; i++ {
		if c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond); err == nil {
			c.Close()
			ok = true
			break
		}
		select {
		case <-exited:
			gone = true
		case <-time.After(200 * time.Millisecond):
		}
	}
	if ok {
		// An answer on the port is not enough: another program on this machine may have taken the
		// port after portFree looked. The RPC server gives up when it cannot have its port, so it
		// must still be running rpcSettle after the port answered. (A server that needs longer than
		// that to reach its port is not caught here; the watcher below then drops the target.)
		select {
		case <-exited:
			gone = true
		case <-time.After(rpcSettle):
		}
	}
	if !ok || gone {
		kill()
		if gone && strings.Contains(tail.String(), portTakenRPC) {
			return fmt.Errorf("%w chosen for the RPC server (%s)", errPortTaken, lastLines(tail.String(), 3))
		}
		if gone {
			return fmt.Errorf("RPC server stopped while starting (%v): %s", waitErr, lastLines(tail.String(), 3))
		}
		return fmt.Errorf("RPC server did not start: %s", lastLines(tail.String(), 3))
	}
	// No LAN port: the RPC server stays on loopback and serveStream (below) is its only way in.
	endpoint := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	if pi := r.n.peerInfo(); pi != nil {
		endpoint = net.JoinHostPort(cfg.Host, strconv.Itoa(pi.Port))
	}
	r.mu.Lock()
	if r.gen != wantGen {
		r.mu.Unlock()
		kill()
		return errRPCSuperseded
	}
	if err := r.n.leavingErr(); err != nil { // also for a server that is started again after it ended by itself
		r.mu.Unlock()
		kill()
		return err
	}
	r.target = addr
	r.cmd, r.exited, r.endpoint = cmd, exited, endpoint
	r.gen++
	gen := r.gen
	r.mu.Unlock()
	up := time.Now()
	log.Printf("lending memory: RPC server on loopback, reached only through the peer server at %s over pinned TLS (%d threads)", endpoint, cfg.Threads)
	go func() {
		<-exited
		err := waitErr
		r.mu.Lock()
		mine := r.gen == gen
		if mine {
			r.cmd, r.exited = nil, nil
			r.target = "" // nothing of ours listens there now: pool streams are refused until the restart
		}
		r.mu.Unlock()
		if !mine {
			return
		}
		log.Printf("RPC server exited (%v): %s", err, lastLines(tail.String(), 3))
		r.n.noteCrash(fmt.Sprintf("memory lending: the RPC server exited (%v): %s", err, lastLines(tail.String(), 3)))
		if restarts := crashesBefore(restarts, time.Since(up)); restarts < 5 {
			time.Sleep(time.Duration(2+3*restarts) * time.Second)
			// stop() during the wait (the pool ended, or another start took
			// over) bumps gen: do not start lending again behind its back.
			r.mu.Lock()
			stopped := r.gen != gen
			r.mu.Unlock()
			if stopped {
				return
			}
			if e := r.launch(bin, cfg, restarts+1, gen); e != nil && !errors.Is(e, errRPCSuperseded) {
				log.Printf("the RPC server did not start again, so this node lends no memory now: %v", e)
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
	cmd, exited, tok := r.cmd, r.exited, r.token
	r.cmd, r.exited, r.endpoint, r.target, r.token = nil, nil, "", "", ""
	if r.tokStop != nil {
		close(r.tokStop)
		r.tokStop = nil
	}
	r.gen++
	r.mu.Unlock()
	if tok != "" {
		r.n.peerRevokeStream(tok)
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
		r.n.storageChanged()
	}
}

// autostartRPC resumes lending after a restart, so the main node reconnects.
func (n *Node) autostartRPC() {
	b, err := os.ReadFile(n.rpcConfigPath())
	if err != nil {
		return
	}
	var cfg rpcConfig
	if json.Unmarshal(b, &cfg) != nil {
		return
	}
	if !cfg.TLS {
		// Saved by a version that lent memory on an open port; that kind of lending is gone.
		log.Printf("not resuming lending memory: it was set up without TLS by an older version; start the pool again from the controller")
		os.Remove(n.rpcConfigPath())
		return
	}
	log.Printf("resuming lending memory through the peer server (it was lending before this restart)")
	n.rpc.start(RPCStart{Host: cfg.Host, Threads: cfg.Threads, TLS: cfg.TLS, Token: cfg.Token})
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func (n *Node) rpcCacheDir() string { return filepath.Join(n.llamaDir(), "rpc-cache") }

// rpcCacheBuildFile, in the pooling cache, names the llama.cpp build whose RPC server filled it.
const rpcCacheBuildFile = ".outpost-build"

// rpcCacheFor makes the pooling cache ready for an RPC server of build (build and variant). The
// cache holds pieces of models the main node sent, kept so the next load of the same model need
// not send them again. llama.cpp never removes any, so a pool kept for months collects pieces of
// models it no longer runs (and some builds stored what they computed, too). A change of build is
// the moment to clean up: the cache is emptied when another build than the one that filled it
// starts, and when nothing says which build that was. The pieces are named by their content, so
// they would still fit: the price is that the next pooled load sends the helper's share once more.
func (n *Node) rpcCacheFor(build string) {
	dir := n.rpcCacheDir()
	note := filepath.Join(dir, rpcCacheBuildFile)
	was, err := os.ReadFile(note)
	if err == nil && strings.TrimSpace(string(was)) == build {
		return
	}
	if ents, _ := os.ReadDir(dir); len(ents) > 0 {
		if err := os.RemoveAll(dir); err != nil {
			log.Printf("the pooling cache of an earlier llama.cpp build could not be removed: %v", explainErr(err))
			return // no note: the next start tries again
		}
		log.Printf("removed the pooling cache: it was filled by another llama.cpp build (%s), and this one is %s", firstNonEmpty(strings.TrimSpace(string(was)), "not noted"), build)
		n.storageChanged()
	}
	if err := os.MkdirAll(dir, 0o755); err == nil {
		_ = writeFileAtomic(note, []byte(build+"\n"), 0o644)
	}
}

func (r *rpcMgr) forward(in net.Conn) {
	defer in.Close()
	r.mu.Lock()
	target := r.target
	r.mu.Unlock()
	if target == "" {
		return
	}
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
		msg := advised(fmt.Sprintf(format, a...))
		log.Printf("rpc: %s", msg)
		n.opStatus("rpc", "serve", "failed", 0, 0, msg)
	}
	for i := 0; i < 50 && n.peerInfo() == nil; i++ { // a restart resumes lending before the peer server is up
		time.Sleep(200 * time.Millisecond)
	}
	if rs.Token == "" || n.peerInfo() == nil {
		fail("this node's peer server is not running, so it cannot lend memory: check that port 8444 is free there and restart Outpost on it")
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
	if err := r.launch(bin, cfg, 0, wantGen); err != nil {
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
