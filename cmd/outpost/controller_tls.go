package main

import (
	"crypto"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// Your own TLS certificate (0.7). Nodes pin the controller by certificate
// fingerprint. A swap saves the new certificate together with a handoff signed
// by the old key (main.go, handoffLeadsTo), starts serving it, and then tells
// every connected node the new fingerprint ("node.repin", acknowledged). A node
// that was offline gets in through the handoff with its old pin and is told the
// new one then; no node needs to be online for a swap. Nodes on a version
// without the handoff that were offline are still re-pinned by hand with
// `outpost repin` (see docs/operations.md).

func (c *Controller) fingerprintNow() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fingerprint
}

// getCertificate serves the current certificate, so a swap needs no restart.
func (c *Controller) getCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cert := c.cert
	return &cert, nil
}

func (c *Controller) pendingRepinPath() string { return filepath.Join(c.dataDir, "tls_repin.json") }

// tlsView describes the certificate in use, for the Settings page.
func (c *Controller) tlsView() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := map[string]any{"fingerprint": c.fingerprint}
	if len(c.cert.Certificate) > 0 {
		if x, err := x509.ParseCertificate(c.cert.Certificate[0]); err == nil {
			v["subject"] = x.Subject.CommonName
			v["issuer"] = x.Issuer.CommonName
			v["self_signed"] = x.Subject.String() == x.Issuer.String()
			v["expires"] = x.NotAfter
			v["names"] = append(append([]string{}, x.DNSNames...), ipStrings(x)...)
		}
	}
	pend := []string{}
	for _, id := range c.readPendingRepin() {
		if n := c.nodes[id]; n != nil {
			pend = append(pend, displayName(n))
		}
	}
	v["needs_repin"] = pend
	return v
}

func ipStrings(x *x509.Certificate) []string {
	var out []string
	for _, ip := range x.IPAddresses {
		out = append(out, ip.String())
	}
	return out
}

func (c *Controller) handleTLSInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, c.tlsViewFor(r))
}

func (c *Controller) handleSetTLS(w http.ResponseWriter, r *http.Request) {
	var req struct{ Cert, Key string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	if code, msg := c.swapCertificate([]byte(req.Cert), []byte(req.Key)); code != 200 {
		writeJSON(w, code, map[string]string{"error": msg})
		return
	}
	writeJSON(w, 200, c.tlsViewFor(r))
}

// swapCertificate starts serving the certificate chain and key given in PEM, and returns 200, or a
// status and what went wrong. A pasted certificate and one issued by the controller's own authority
// (controller_ca.go) both come through here, so nodes are handed over the same way.
func (c *Controller) swapCertificate(certPEM, keyPEM []byte) (int, string) {
	tlsSwapMu.Lock()
	defer tlsSwapMu.Unlock()
	return c.swapCertificateTurn(certPEM, keyPEM)
}

// swapCertificateTurn is swapCertificate for a caller whose turn it is: it holds tlsSwapMu (not c.mu).
func (c *Controller) swapCertificateTurn(certPEM, keyPEM []byte) (int, string) {
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return 400, "the certificate and key do not match or are not PEM: " + err.Error()
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return 400, err.Error()
	}
	if time.Now().After(leaf.NotAfter) {
		return 400, "that certificate expired on " + leaf.NotAfter.Format("2 January 2006") + " (this machine's clock says " + time.Now().Format("2 January 2006") + ")"
	}
	newFP := certFingerprint(cert.Certificate[0])
	if newFP == c.fingerprintNow() {
		return 200, ""
	}

	c.mu.Lock()
	old := c.cert
	var ids []string
	for id := range c.nodes {
		ids = append(ids, id)
	}
	c.mu.Unlock()

	// 1. The handoff: the old key vouches for the new certificate, so a node that is offline now, or
	// that loses its connection during the swap, still gets in with its old pin (handoffLeadsTo).
	var extras [][]byte
	if base, prev := splitHandoff(old.Certificate); len(ids) > 0 && len(base) > 0 {
		signer, ok := old.PrivateKey.(crypto.Signer)
		var h []byte
		if ok {
			h, err = makeHandoff(base[0], signer, newFP)
		}
		if !ok || err != nil {
			log.Printf("certificate swap: no handoff could be signed (%v); nodes that are offline will need `outpost repin`", explainErr(err))
		} else {
			extras = append(append(append(extras, prev...), base[0]), h)
			if over := len(extras) - 2*maxHandoffs; over > 0 {
				extras = extras[over:]
			}
		}
	}
	var handoffPEM []byte
	for _, der := range extras {
		handoffPEM = append(handoffPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}

	// 2. Save everything, then switch. Saved first and told second: a node never holds a pin for a
	// certificate the controller is not serving yet, whatever fails or crashes in between.
	tlsStateMu.Lock()
	hp := handoffPath(c.dataDir)
	oldHandoff, oldHandoffErr := os.ReadFile(hp)
	putBackHandoff := func() {
		if oldHandoffErr == nil {
			_ = writeFileAtomic(hp, oldHandoff, 0o644)
		} else {
			_ = os.Remove(hp)
		}
	}
	if extras != nil {
		err = writeFileAtomic(hp, handoffPEM, 0o644)
	} else {
		err = nil
		_ = os.Remove(hp)
	}
	crt, key := filepath.Join(c.dataDir, "tls.crt"), filepath.Join(c.dataDir, "tls.key")
	// The old pair is kept in memory so a failed second write cannot leave a
	// certificate on disk that does not match its key (the controller would not
	// start again). Reading may fail on a first swap from a generated pair; then
	// there is nothing to put back.
	oldCrt, oldCrtErr := os.ReadFile(crt)
	if err == nil {
		if err = writeFileAtomic(crt, certPEM, 0o644); err == nil {
			if err = writeFileAtomic(key, keyPEM, 0o600); err != nil && oldCrtErr == nil {
				_ = writeFileAtomic(crt, oldCrt, 0o644)
			}
		}
	}
	if err != nil {
		putBackHandoff()
		tlsStateMu.Unlock()
		return 500, "saving the certificate: " + err.Error()
	}
	keepCertCopy(c.dataDir) // key_copies.go
	// Every node is waiting for its new pin until it confirms; written before the switch so a crash
	// right after it still leaves the list (and the handoff) for the nodes to come back to.
	// Collected anew: a node may have joined since the look above, and awaitRepin saw no handoff served yet.
	c.mu.Lock()
	ids = ids[:0]
	for id := range c.nodes {
		ids = append(ids, id)
	}
	c.mu.Unlock()
	c.writePendingRepin(ids)
	cert.Certificate = append(cert.Certificate[:len(cert.Certificate):len(cert.Certificate)], extras...)
	c.mu.Lock()
	c.cert, c.fingerprint = cert, newFP
	conns := map[string]*nodeConn{}
	for id, lv := range c.lives {
		nc := lv.conn
		if nc == nil {
			continue
		}
		conns[id] = nc
	}
	c.repinAcks = map[string]string{}
	c.mu.Unlock()
	tlsStateMu.Unlock()

	// 3. Tell connected nodes the new pin and wait for each to confirm.
	for id, nc := range conns {
		if err := nc.send("node.repin", map[string]string{"fingerprint": newFP}); err != nil {
			delete(conns, id)
		}
	}
	deadline := time.Now().Add(repinAckWait)
	for len(conns) > 0 && time.Now().Before(deadline) {
		c.mu.Lock()
		done := true
		for id := range conns {
			if c.repinAcks[id] != newFP {
				done = false
			}
		}
		c.mu.Unlock()
		if done {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	c.mu.Lock()
	var acked []string
	for id, fp := range c.repinAcks {
		if fp == newFP {
			acked = append(acked, id)
		}
	}
	c.mu.Unlock()
	c.repinDone(acked...)
	return 200, ""
}

// Package level because a swap is rare and one controller runs per process. Order: tlsSwapMu,
// then tlsStateMu, then c.mu; neither is ever taken while c.mu is held.
var (
	tlsSwapMu  sync.Mutex // one certificate swap at a time
	tlsStateMu sync.Mutex // the waiting list, the handoff file and the served chain change together

	repinAckWait = 10 * time.Second // how long a node gets to confirm its new pin
	repinSettle  = 2 * time.Second  // a node that just connected reads its welcome before anything else
)

func (c *Controller) readPendingRepin() []string {
	var ids []string
	if b, err := os.ReadFile(c.pendingRepinPath()); err == nil {
		_ = json.Unmarshal(b, &ids)
	}
	return ids
}

func (c *Controller) writePendingRepin(ids []string) {
	if ids == nil {
		ids = []string{}
	}
	b, _ := json.Marshal(ids)
	_ = writeFileAtomic(c.pendingRepinPath(), b, 0o600)
}

// awaitRepin puts a node that joins while a handoff is served on the waiting list. Its code may be from before the
// swap: then it saved the old pin, and would be locked out once the last other node has confirmed and the handoff ends.
func (c *Controller) awaitRepin(nodeID string) {
	tlsStateMu.Lock()
	defer tlsStateMu.Unlock()
	c.mu.Lock()
	_, extras := splitHandoff(c.cert.Certificate)
	c.mu.Unlock()
	if len(extras) == 0 {
		return
	}
	if _, err := os.ReadFile(c.pendingRepinPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return // there and not readable now: writing it would drop the nodes on it
	}
	if ids := c.readPendingRepin(); !slices.Contains(ids, nodeID) {
		c.writePendingRepin(append(ids, nodeID))
	}
}

// repinDone takes nodes that saved the new pin (or no longer exist) off the waiting list. When nobody
// is waiting any more, the handoff has done its job: it is deleted and no longer sent.
func (c *Controller) repinDone(nodeIDs ...string) {
	tlsStateMu.Lock()
	defer tlsStateMu.Unlock()
	if _, err := os.Stat(c.pendingRepinPath()); err == nil {
		if _, err := os.ReadFile(c.pendingRepinPath()); err != nil {
			return // the list is there and cannot be read now: not the same as empty, or the nodes on it lose their way back
		}
	}
	ids := c.readPendingRepin()
	c.mu.Lock()
	var keep []string
	for _, id := range ids {
		if c.nodes[id] != nil && !slices.Contains(nodeIDs, id) {
			keep = append(keep, id)
		}
	}
	c.mu.Unlock()
	if len(keep) != len(ids) {
		c.writePendingRepin(keep)
	}
	if len(keep) > 0 {
		return
	}
	_ = os.Remove(handoffPath(c.dataDir))
	c.mu.Lock()
	if base, extras := splitHandoff(c.cert.Certificate); len(extras) > 0 {
		c.cert.Certificate = base[:len(base):len(base)]
		log.Printf("certificate swap: every node has the new pin; the handoff is no longer sent")
	}
	c.mu.Unlock()
}

// clearRepin runs when a node connects. A node on the waiting list got in either because someone ran
// `outpost repin` on it or through the handoff with its old pin, so it is told the pin to save now
// and leaves the list when it confirms.
func (c *Controller) clearRepin(nodeID string) {
	if !slices.Contains(c.readPendingRepin(), nodeID) {
		return
	}
	c.mu.Lock()
	nc := c.peekLiveLocked(nodeID).conn
	c.mu.Unlock()
	if nc == nil || nc.conn == nil {
		c.repinDone(nodeID)
		return
	}
	go c.repinReconnected(nodeID, nc)
}

func (c *Controller) repinReconnected(nodeID string, nc *nodeConn) {
	time.Sleep(repinSettle)
	c.mu.Lock()
	fp := c.fingerprint
	if c.repinAcks == nil {
		c.repinAcks = map[string]string{}
	}
	acked := c.repinAcks[nodeID] == fp
	c.mu.Unlock()
	if !acked {
		if err := nc.send("node.repin", map[string]string{"fingerprint": fp}); err != nil {
			return // it is gone again; the next connection tries again
		}
	}
	for deadline := time.Now().Add(repinAckWait); !acked && time.Now().Before(deadline); {
		time.Sleep(100 * time.Millisecond)
		c.mu.Lock()
		acked = c.repinAcks[nodeID] == fp
		c.mu.Unlock()
	}
	if !acked {
		log.Printf("node %s did not confirm the new certificate pin; it stays on the list until it does", nodeID)
		return
	}
	log.Printf("node %s saved the new certificate pin", nodeID)
	c.repinDone(nodeID)
}
