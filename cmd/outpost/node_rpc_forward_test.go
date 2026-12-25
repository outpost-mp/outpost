package main

import (
	"io"
	"net"
	"testing"
	"time"

	"outpost/transfer"
)

// A fake helper: a peer server whose stream handler echoes, the way the RPC server would answer.
func fakeHelper(t *testing.T, token string) RPCPeer {
	t.Helper()
	return streamHelper(t, token, func(c net.Conn) { defer c.Close(); io.Copy(c, c) })
}

// streamHelper is a helper that does serve with every connection.
func streamHelper(t *testing.T, token string, serve func(net.Conn)) RPCPeer {
	t.Helper()
	cert, fp, err := transfer.LoadOrCreateCert(t.TempDir(), "helper")
	if err != nil {
		t.Fatal(err)
	}
	srv := &transfer.Server{Cert: cert, Resolve: func(string) (string, bool) { return "", false },
		Stream: serve}
	srv.GrantStream(token, time.Hour)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(l)
	t.Cleanup(func() { l.Close() })
	return RPCPeer{Addr: l.Addr().String(), Fingerprint: fp, Token: token}
}

func echoVia(t *testing.T, addr string) error {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.Write([]byte("rpc-bytes")); err != nil {
		return err
	}
	buf := make([]byte, 9)
	_, err = io.ReadFull(c, buf)
	if err == nil && string(buf) != "rpc-bytes" {
		t.Fatalf("got %q", buf)
	}
	return err
}

func TestRPCForwardCarriesBytesOverTLS(t *testing.T) {
	good := fakeHelper(t, "tok")
	fwds, addrs, err := startRPCForwards([]RPCPeer{good})
	if err != nil {
		t.Fatal(err)
	}
	if len(addrs) != 1 || addrs[0][:10] != "127.0.0.1:" {
		t.Fatalf("addrs %v", addrs)
	}
	if err := echoVia(t, addrs[0]); err != nil {
		t.Fatal(err)
	}
	if err := echoVia(t, addrs[0]); err != nil { // llama-server reconnects
		t.Fatal(err)
	}
	stopRPCForwards(fwds)
	if _, err := net.DialTimeout("tcp", addrs[0], 500*time.Millisecond); err == nil {
		t.Fatal("forwarder still listening after stop")
	}
}

func TestRPCForwardRefusesWrongTokenAndCertificate(t *testing.T) {
	h := fakeHelper(t, "tok")
	badTok, badFP := h, h
	badTok.Token = "nope"
	badFP.Fingerprint = otherFingerprint(h.Fingerprint)
	for name, p := range map[string]RPCPeer{"token": badTok, "certificate": badFP} {
		fwds, addrs, err := startRPCForwards([]RPCPeer{p})
		if err != nil {
			t.Fatal(err)
		}
		if err := echoVia(t, addrs[0]); err == nil {
			t.Fatalf("wrong %s carried bytes", name)
		}
		stopRPCForwards(fwds)
	}
}

func TestPoolTLSOK(t *testing.T) {
	new := &Hello{Peer: &PeerInfo{Port: 8444, Fingerprint: "ab", Stream: true}}
	old := &Hello{Peer: &PeerInfo{Port: 8444, Fingerprint: "ab"}}
	if !poolTLSOK(new, new) || poolTLSOK(old, new) || poolTLSOK(new, old) || poolTLSOK(nil, new) || poolTLSOK(new, &Hello{}) {
		t.Fatal("TLS pooling needs both nodes on a peer server that carries streams")
	}
}

func TestModelLoadPooled(t *testing.T) {
	if (ModelLoad{}).pooled() || !(ModelLoad{RPC: []string{"a:1"}}).pooled() || !(ModelLoad{RPCPeers: []RPCPeer{{}}}).pooled() {
		t.Fatal("pooled() must see both plain and TLS helpers")
	}
}

// otherFingerprint changes the first hex digit, so the result never equals fp (a fixed "00" prefix did, one time in 256).
func otherFingerprint(fp string) string {
	if fp[0] == 'a' {
		return "b" + fp[1:]
	}
	return "a" + fp[1:]
}
