package main

// The built-in node: an optional node that runs on the controller's own
// machine, so a single computer can load a model and run tasks with no other
// machine in the cluster. It is the same node code as any other node, run as a
// child process of the controller (this binary with `node --local`), and it
// joins over loopback with a key the controller creates itself, so no join
// token is needed. It is off by default (Settings → Nodes).
//
// The child's lifetime is tied to the controller: the controller keeps its
// stdin open, and the child quits when that closes (any exit, crash or exec of
// the controller). While the setting is on, the controller restarts the child
// if it exits.

import (
	"context"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// localNodeReserve is the RAM the built-in node leaves for the controller and
// the machine itself when it reports its memory, so model fit checks do not
// plan a model that would starve the controller.
const localNodeReserve = 2 << 30

// localNodeRAM is the memory the built-in node advertises: total minus the
// reserve, but never less than half of the total.
func localNodeRAM(total uint64) uint64 {
	if total > 2*localNodeReserve {
		return total - localNodeReserve
	}
	return total / 2
}

type localNodeMgr struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
	cmd    *exec.Cmd
	stdin  io.WriteCloser
}

func (c *Controller) localNodeDir() string { return filepath.Join(c.dataDir, "local-node") }

// localNodeURL is the address the built-in node uses to reach this controller:
// loopback on the listen port, or the listen host when it is a specific address.
func localNodeURL(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil || port == "" {
		port = "8443"
		host = ""
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "https://" + net.JoinHostPort(host, port)
}

// ensureLocalNodeRec finds or creates the built-in node's record, gives it a
// fresh key and writes the node's config, so the child can connect.
func (c *Controller) ensureLocalNodeRec() (string, error) {
	key := randHex(32)
	c.mu.Lock()
	var rec *NodeRec
	for _, n := range c.nodes {
		if n.Local {
			rec = n
			break
		}
	}
	if rec == nil {
		host, _ := os.Hostname()
		rec = &NodeRec{ID: newID("nd"), Added: time.Now(), Name: strings.TrimSpace(host + " (controller)"), Local: true}
		c.nodes[rec.ID] = rec
	}
	rec.KeyHash = hashSecret("node", key)
	id := rec.ID
	c.saveNodesLocked()
	listen := c.listen
	fp := c.fingerprint
	c.mu.Unlock()
	dir := c.localNodeDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	cfg := NodeConfig{Controller: localNodeURL(listen), Fingerprint: fp, NodeID: id, NodeKey: key}
	return id, writeNodeConfig(filepath.Join(dir, "node.json"), cfg)
}

// startLocalNode starts supervising the built-in node. Safe to call twice.
func (c *Controller) startLocalNode() {
	c.mu.Lock()
	if c.localNode == nil {
		c.localNode = &localNodeMgr{}
	}
	m := c.localNode
	c.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel, m.done = cancel, make(chan struct{})
	go c.superviseLocalNode(ctx, m, m.done)
}

// stopLocalNode stops the built-in node's process and waits for it to exit.
func (c *Controller) stopLocalNode() {
	c.mu.Lock()
	m := c.localNode
	c.mu.Unlock()
	if m == nil {
		return
	}
	m.mu.Lock()
	cancel, done := m.cancel, m.done
	m.cancel, m.done = nil, nil
	m.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
	}
}

// restartLocalNode asks the supervisor to start the child again.
func (c *Controller) restartLocalNode() {
	c.mu.Lock()
	m := c.localNode
	c.mu.Unlock()
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.stdin != nil {
		_ = m.stdin.Close() // the child exits cleanly; the supervisor starts it again
	}
	m.mu.Unlock()
}

func (c *Controller) superviseLocalNode(ctx context.Context, m *localNodeMgr, done chan struct{}) {
	defer close(done)
	exe, err := os.Executable()
	if err != nil {
		log.Printf("built-in node: cannot find this program: %v", err)
		return
	}
	backoff := time.Second
	for ctx.Err() == nil && c.localNodeOn() {
		if _, err := c.ensureLocalNodeRec(); err != nil {
			log.Printf("built-in node: %v", err)
		} else {
			started := time.Now()
			c.runLocalNodeOnce(ctx, m, exe)
			if time.Since(started) > time.Minute {
				backoff = time.Second
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < time.Minute {
			backoff *= 2
		}
	}
}

func (c *Controller) runLocalNodeOnce(ctx context.Context, m *localNodeMgr, exe string) {
	dir := c.localNodeDir()
	cmd := exec.Command(exe, "node", "--local", "--data", dir)
	cmd.Env = append(os.Environ(), "OUTPOST_LOG_FILE="+filepath.Join(dir, "node.log"), "OUTPOST_CHILD=")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		log.Printf("built-in node: %v", err)
		return
	}
	if err := cmd.Start(); err != nil {
		log.Printf("built-in node: could not start: %v", err)
		return
	}
	log.Printf("built-in node started (pid %d)", cmd.Process.Pid)
	m.mu.Lock()
	m.cmd, m.stdin = cmd, stdin
	m.mu.Unlock()
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }() // the only Wait
	select {
	case <-exited:
		log.Printf("built-in node exited; restarting")
	case <-ctx.Done():
		_ = stdin.Close() // asks the node to stop its model and quit
		select {
		case <-exited:
		case <-time.After(15 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
		}
	}
	m.mu.Lock()
	m.cmd, m.stdin = nil, nil
	m.mu.Unlock()
}

// localNodeWatchStdin is run by `node --local`: when the controller's end of
// stdin closes, the node stops its model and exits.
func (n *Node) localNodeWatchStdin() {
	_, _ = io.Copy(io.Discard, os.Stdin)
	log.Printf("controller closed the pipe; built-in node stopping")
	n.cancelAll()
	n.llama.stop()
	n.sd.stop()
	n.embed.stop()
	n.speech.stop()
	n.rerank.stop()
	n.rpc.stop(true)
	os.Exit(0)
}

func (c *Controller) localNodeOn() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.settings.LocalNode
}
