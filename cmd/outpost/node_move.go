package main

// The node's side of a controller that moves (controller_move.go): joining again without becoming a new node,
// following a new address written by `outpost repin --controller`, and remembering which start of the controller
// it last talked to.

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// joinedBefore is the config of the node in dir when there is a whole one, for doJoin: with it a second join at the
// same controller keeps the node's identity. read is how the caller reads files there (an installer reads as root
// through the folder it has open).
func joinedBefore(read func(name string) ([]byte, error)) *NodeConfig {
	for _, name := range []string{"node.json", "node.json.bak"} {
		b, err := read(name)
		var cfg NodeConfig
		if err == nil && parseNodeConfig(b, &cfg) == nil {
			return &cfg
		}
	}
	return nil
}

func joinedBeforeIn(dir string) *NodeConfig {
	return joinedBefore(func(name string) ([]byte, error) { return os.ReadFile(filepath.Join(dir, name)) })
}

func joinCodeHash(code string) string { return hashSecret("join", strings.TrimSpace(code)) }

// joinedWith reports whether was came from this very join code. A code works once, so joining with it again could only
// be refused, and the start command that carries it would then never start the node again.
func joinedWith(was *NodeConfig, code string) bool {
	return was != nil && was.JoinCode != "" && was.JoinCode == joinCodeHash(code)
}

// followAddress takes the controller's address from node.json again before a connection is made, as pin() takes
// the fingerprint, so `outpost repin --controller` needs no restart. Only the address: another id or key in the
// file belongs to another join, which a restart picks up.
func (n *Node) followAddress() {
	cfg, _, err := readNodeConfig(filepath.Join(n.dataDir, "node.json"))
	n.fpMu.Lock()
	defer n.fpMu.Unlock()
	if err != nil || n.otherCfg != nil || cfg.NodeID != n.cfg.NodeID || cfg.NodeKey != n.cfg.NodeKey || cfg.Controller == n.cfg.Controller {
		return
	}
	log.Printf("the controller's address in node.json changed from %s to %s; connecting there", n.cfg.Controller, cfg.Controller)
	n.cfg.Controller = cfg.Controller
}

// watchAddress ends a working connection when node.json names another address for the controller, so the node goes
// where `outpost repin --controller` sent it while it is connected to the old place. It looks at the file's date
// every few seconds and reads it only when that changed.
func (n *Node) watchAddress(done <-chan struct{}, hangUp func()) {
	p := filepath.Join(n.dataDir, "node.json")
	var seen time.Time // nothing seen yet: the first look reads the file, in case it changed while this connection was made
	t := time.NewTicker(addressWatch.get())
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
		}
		fi, err := os.Stat(p)
		if err != nil || fi.ModTime().Equal(seen) {
			continue
		}
		seen = fi.ModTime()
		cfg, _, err := readNodeConfig(p)
		cur := n.config()
		if err == nil && cfg.NodeID == cur.NodeID && cfg.NodeKey == cur.NodeKey && cfg.Controller != cur.Controller {
			log.Printf("node.json names another address for the controller (%s); leaving %s", cfg.Controller, cur.Controller)
			hangUp()
			return
		}
	}
}

var addressWatch = swappableOf(5 * time.Second)

// ---- the controller start last seen ----

func (n *Node) linePath() string { return filepath.Join(n.dataDir, "controller-line") }

// sawLine is the controller start this node was last welcomed by, for the hello. It is kept with the node's id, so
// what was seen as an earlier node (before a join that made a new one) is not said.
func (n *Node) sawLine() string {
	b, err := os.ReadFile(n.linePath())
	id, line, ok := strings.Cut(strings.TrimSpace(string(b)), " ")
	if err != nil || !ok || id != n.config().NodeID || len(line) > 64 {
		return ""
	}
	return line
}

func (n *Node) keepLine(line string) {
	if line == "" || len(line) > 64 || strings.ContainsAny(line, " \n") || n.sawLine() == line {
		return
	}
	if err := writeFileAtomic(n.linePath(), []byte(n.config().NodeID+" "+line+"\n"), 0o600); err != nil {
		log.Printf("could not note the controller's start: %v", explainErr(err))
	}
}

// ---- outpost repin --controller ----

// controllerAddress brings what a person typed into the form node.json holds: https://host:port, nothing after it.
func controllerAddress(s string) (string, error) {
	s = strings.TrimSpace(s)
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	s = strings.TrimRight(s, "/")
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.Path != "" || u.RawQuery != "" || u.User != nil {
		return "", errors.New("--controller must be the controller's address, like https://192.0.2.10:8443")
	}
	return "https://" + u.Host, nil
}

// checkController makes one TLS handshake with the controller at addr and holds its certificate against the pin. It
// sends nothing else, so no key reaches a machine that is not the controller.
func checkController(addr, pin string) error {
	u, err := url.Parse(addr)
	if err != nil {
		return err
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), "443")
	}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp", host, pinnedTLS(pin))
	if err != nil {
		return err
	}
	return conn.Close()
}

// repinController is `outpost repin --controller URL`: the node's new address for the controller, saved only when the
// controller answers there with the certificate the node trusts.
func repinController(cfg *NodeConfig, addr string) error {
	addr, err := controllerAddress(addr)
	if err != nil {
		return err
	}
	if err := checkController(addr, cfg.Fingerprint); err != nil {
		if strings.Contains(err.Error(), "fingerprint mismatch") {
			return fmt.Errorf("%s answers with another certificate than the one this node trusts, so nothing was changed. If the controller's certificate was replaced, give the new fingerprint too (it is in the controller's Settings): outpost repin --controller %s --fingerprint FINGERPRINT", addr, addr)
		}
		return fmt.Errorf("no controller answered at %s, so nothing was changed (%s). Start the controller first and check the address and port", addr, explainErr(err))
	}
	cfg.Controller = addr
	return nil
}
