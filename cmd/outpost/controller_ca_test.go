package main

import (
	"bytes"
	"crypto"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The controller's own certificate authority (controller_ca.go): what it may vouch for, that issuing
// and renewing hand nodes over like a pasted certificate, and that its files can break without
// stopping anything.

func testAuthority(t *testing.T, names ...string) (*authority, []string, []net.IP) {
	t.Helper()
	dns, ips, err := splitCertNames(append([]string{"127.0.0.1"}, names...))
	if err != nil {
		t.Fatal(err)
	}
	a, err := newAuthority("outpost", dns, ips, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return a, dns, ips
}

func TestAuthorityIsLimited(t *testing.T) {
	a, _, _ := testAuthority(t, "outpost.example.com", "203.0.113.7")
	if !a.cert.PermittedDNSDomainsCritical || len(a.cert.PermittedDNSDomains) == 0 || len(a.cert.PermittedIPRanges) == 0 {
		t.Fatal("the authority must limit names and addresses both: with only one list the other kind is unlimited")
	}
	if !a.cert.MaxPathLenZero || !a.cert.IsCA {
		t.Fatal("the authority must not be able to make further authorities")
	}
	leafKey := newTestCert(t).cert.PrivateKey.(crypto.Signer)
	issue := func(names ...string) error {
		dns, ips, err := splitCertNames(names)
		if err != nil {
			t.Fatal(err)
		}
		_, err = a.issue(leafKey.Public(), "outpost", dns, ips, time.Now())
		return err
	}
	for _, ok := range [][]string{
		{"192.168.1.20", "outpost.local", "outpost", "localhost", "127.0.0.1"},
		{"10.1.2.3", "172.16.0.9", "100.64.0.1", "fd00::1", "nas.lan", "ha.home.arpa", "box.internal"},
		{"outpost.example.com", "203.0.113.7"}, // listed when it was made
	} {
		if err := issue(ok...); err != nil {
			t.Errorf("%v must be allowed: %v", ok, err)
		}
	}
	for _, bad := range [][]string{
		{"bank.example.com"}, {"192.168.1.20", "example.com"}, {"8.8.8.8"}, {"203.0.113.8"}, {"2001:db8::1"},
		{"other.example.com"}, {"evil-outpost.example.org"},
	} {
		err := issue(bad...)
		if err == nil {
			t.Errorf("%v must be refused", bad)
		} else if !strings.Contains(err.Error(), "make a new authority") {
			t.Errorf("%v: the refusal should say what to do: %v", bad, err)
		}
	}
}

func TestSplitCertNames(t *testing.T) {
	dns, ips, err := splitCertNames([]string{" Outpost.Local ", "192.0.2.10", "[fd00::1]", "outpost.local", "", "192.0.2.10"})
	if err != nil || len(dns) != 1 || dns[0] != "outpost.local" || len(ips) != 2 {
		t.Fatalf("%v %v %v", dns, ips, err)
	}
	for _, bad := range []string{"https://outpost.local", "outpost.local:8443", "*.local", "a b", "büro", "-x.local", strings.Repeat("a", 64) + ".local"} {
		if _, _, err := splitCertNames([]string{bad}); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
	if _, _, err := splitCertNames(nil); err == nil {
		t.Error("no names must be refused")
	}
	if _, _, err := splitCertNames(make([]string, caMaxNames+1)); err == nil {
		t.Error("too many names must be refused")
	}
}

// Other programs enforce the limits too: OpenSSL is what Home Assistant, curl, Python and Node use.
func TestOpenSSLEnforcesAuthorityLimits(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("no openssl on this machine")
	}
	a, dns, ips := testAuthority(t, "outpost.local", "192.168.1.20")
	key := newTestCert(t).cert.PrivateKey.(crypto.Signer)
	good, err := a.issue(key.Public(), "outpost", dns, ips, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// A certificate the authority's own code refuses to make, made anyway as a thief with the key would.
	evil := *a
	evil.cert = func() *x509.Certificate {
		c := *a.cert
		c.PermittedDNSDomains, c.PermittedIPRanges = nil, nil
		return &c
	}()
	bad, err := evil.issue(key.Public(), "outpost", []string{"bank.example.com"}, []net.IP{net.ParseIP("8.8.8.8")}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name string, der []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ca := write("ca.crt", a.cert.Raw)
	if out, err := exec.Command("openssl", "verify", "-x509_strict", "-purpose", "sslserver", "-CAfile", ca, write("good.crt", good)).CombinedOutput(); err != nil {
		t.Fatalf("openssl refuses a certificate inside the limits: %s", out)
	}
	out, err := exec.Command("openssl", "verify", "-purpose", "sslserver", "-CAfile", ca, write("bad.crt", bad)).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "permitted subtree violation") {
		t.Fatalf("openssl must refuse a certificate outside the limits: %s", out)
	}
}

func issueNow(t *testing.T, c *Controller, names ...string) {
	t.Helper()
	if code, msg := c.issueFromAuthority(names, false, time.Now()); code != 200 {
		t.Fatalf("issue: %d %s", code, msg)
	}
}

func authorityPool(t *testing.T, c *Controller) *x509.CertPool {
	t.Helper()
	a, err := loadAuthority(c.dataDir)
	if err != nil || a == nil {
		t.Fatalf("no authority: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(a.cert)
	return pool
}

func TestIssuedCertificateHandsNodesOverAndKeepsTheKey(t *testing.T) {
	c, oldFP, addr := tlsTestController(t)
	pin := c.spkiPin()
	issueNow(t, c, "127.0.0.1", "localhost", "outpost.local")

	newFP := c.fingerprintNow()
	if newFP == oldFP {
		t.Fatal("nothing was issued")
	}
	if c.spkiPin() != pin {
		t.Fatal("the public key changed: an Add node command copied before would stop working")
	}
	if err := dialPinned(t, addr, pinnedTLS(oldFP)); err != nil {
		t.Fatalf("a node with the old pin must get in through the handoff: %v", err)
	}
	if err := dialPinned(t, addr, pinnedTLS(newFP)); err != nil {
		t.Fatalf("new pin: %v", err)
	}
	if err := dialPinned(t, addr, pinnedTLS(strings.Repeat("ab", 32))); err == nil {
		t.Fatal("an unrelated pin was accepted")
	}
	// A node never trusts the authority: its certificate is no pin.
	a, _ := loadAuthority(c.dataDir)
	if err := dialPinned(t, addr, pinnedTLS(certFingerprint(a.cert.Raw))); err == nil {
		t.Fatal("a pin of the authority's certificate let a node in")
	}
	// An app that checks the usual way and holds only the authority's file.
	pool := authorityPool(t, c)
	for _, name := range []string{"localhost", "127.0.0.1", "outpost.local"} {
		if err := dialPinned(t, addr, &tls.Config{RootCAs: pool, ServerName: name}); err != nil {
			t.Errorf("%s with the authority's file: %v", name, err)
		}
	}
	if err := dialPinned(t, addr, &tls.Config{RootCAs: pool, ServerName: "other.local"}); err == nil {
		t.Error("a name the certificate does not hold was accepted")
	}
	// A restart, and an older Outpost, load what was saved as it is.
	_, fp, err := loadOrCreateCert(c.dataDir)
	if err != nil || fp != newFP {
		t.Fatalf("reload: %v %s", err, fp)
	}
	v := c.authorityView()
	if v["in_use"] != true || v["present"] != true {
		t.Fatalf("view: %v", v)
	}
	// The same names again, the same authority: a new certificate, nothing to redo in the other app.
	issueNow(t, c, "127.0.0.1", "localhost")
	if err := dialPinned(t, addr, &tls.Config{RootCAs: pool, ServerName: "localhost"}); err != nil {
		t.Fatalf("after issuing again the first download must still be right: %v", err)
	}
	if err := dialPinned(t, addr, pinnedTLS(oldFP)); err != nil {
		t.Fatalf("two certificates back: %v", err)
	}
}

func TestIssueRefusesANameOutsideTheLimitsAndKeepsEverything(t *testing.T) {
	c, _, _ := tlsTestController(t)
	issueNow(t, c, "127.0.0.1", "outpost.local")
	fp := c.fingerprintNow()
	before, _ := os.ReadFile(filepath.Join(c.dataDir, caCertFile))
	code, msg := c.issueFromAuthority([]string{"127.0.0.1", "outpost.example.com"}, false, time.Now())
	if code != 400 || !strings.Contains(msg, "make a new authority") {
		t.Fatalf("%d %s", code, msg)
	}
	after, _ := os.ReadFile(filepath.Join(c.dataDir, caCertFile))
	if c.fingerprintNow() != fp || !bytes.Equal(before, after) {
		t.Fatal("a refused name changed the certificate or the authority")
	}
	// A new authority takes the name.
	if code, msg := c.issueFromAuthority([]string{"127.0.0.1", "outpost.example.com"}, true, time.Now()); code != 200 {
		t.Fatalf("%d %s", code, msg)
	}
	after, _ = os.ReadFile(filepath.Join(c.dataDir, caCertFile))
	if bytes.Equal(before, after) {
		t.Fatal("no new authority was made")
	}
}

func TestIssuedCertificateIsRenewed(t *testing.T) {
	c, oldFP, addr := tlsTestController(t)
	now := time.Now()
	if c.renewIssued(now.Add(800 * 24 * time.Hour)) {
		t.Fatal("a certificate the controller made for itself is not renewed: there is no authority")
	}
	issueNow(t, c, "127.0.0.1", "localhost")
	first := c.fingerprintNow()
	pin := c.spkiPin()
	leaf, _ := x509.ParseCertificate(c.cert.Certificate[0])
	if d := leaf.NotAfter.Sub(leaf.NotBefore); d > issuedDays*24*time.Hour || d < (issuedDays-1)*24*time.Hour {
		t.Fatalf("an issued certificate lasts %v", d)
	}
	if c.renewIssued(now) || c.renewIssued(leaf.NotAfter.Add(-renewBefore-24*time.Hour)) {
		t.Fatal("renewed too early")
	}
	due := leaf.NotAfter.Add(-renewBefore + time.Hour)
	if !c.renewIssued(due) {
		t.Fatal("not renewed when due")
	}
	second := c.fingerprintNow()
	next, _ := x509.ParseCertificate(c.cert.Certificate[0])
	if second == first || c.spkiPin() != pin || !next.NotAfter.After(leaf.NotAfter.Add(700*24*time.Hour)) {
		t.Fatal("the renewal did not make a later certificate for the same key")
	}
	if strings.Join(certNames(next), ",") != strings.Join(certNames(leaf), ",") {
		t.Fatalf("names changed at renewal: %v", certNames(next))
	}
	if c.renewIssued(due.Add(time.Hour)) {
		t.Fatal("renewed twice")
	}
	for _, p := range []string{oldFP, first, second} {
		if err := dialPinned(t, addr, pinnedTLS(p)); err != nil {
			t.Errorf("pin %s: %v", p[:8], err)
		}
	}
	if !strings.Contains(auditText(c), "certificate renewed") {
		t.Error("the renewal is not in audit.log")
	}
	// A pasted certificate ends the renewals: it is the administrator's own again.
	swapTo(t, c, newTestCert(t))
	if c.renewIssued(due.Add(900 * 24 * time.Hour)) {
		t.Fatal("a pasted certificate was replaced by a renewal")
	}
	if c.authorityView()["in_use"] == true {
		t.Fatal("the view still says the authority's certificate is in use")
	}
}

func TestAuthorityFilesCanBreak(t *testing.T) {
	c, _, _ := tlsTestController(t)
	issueNow(t, c, "127.0.0.1")
	fp := c.fingerprintNow()
	crt, key := filepath.Join(c.dataDir, caCertFile), filepath.Join(c.dataDir, caKeyFile)
	good, _ := os.ReadFile(crt)

	// One file damaged: the second copies put the pair back.
	if err := os.WriteFile(key, []byte("not a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if a, err := loadAuthority(c.dataDir); err != nil || a == nil {
		t.Fatalf("not put back from the copy: %v", err)
	}
	// A new authority cut off after its key was written: the old pair comes back.
	other, _, _ := testAuthority(t)
	otherDir := t.TempDir()
	if err := other.save(otherDir); err != nil {
		t.Fatal(err)
	}
	ob, _ := os.ReadFile(filepath.Join(otherDir, caKeyFile))
	os.WriteFile(key, ob, 0o600)
	if a, err := loadAuthority(c.dataDir); err != nil || a == nil || !bytes.Equal(a.pem(), good) {
		t.Fatalf("the old authority did not come back: %v", err)
	}
	// Everything damaged: the controller starts and serves as before, and says what to do.
	for _, p := range []string{crt, key, crt + ".bak", key + ".bak"} {
		os.WriteFile(p, []byte("junk"), 0o600)
	}
	if _, got, err := loadOrCreateCert(c.dataDir); err != nil || got != fp {
		t.Fatalf("the controller's certificate must not depend on the authority's files: %v", err)
	}
	if v := c.authorityView(); v["damaged"] == nil || v["present"] == true {
		t.Fatalf("view: %v", v)
	}
	if c.renewIssued(time.Now().Add(800 * 24 * time.Hour)) {
		t.Fatal("renewed without an authority")
	}
	if code, msg := c.issueFromAuthority([]string{"127.0.0.1"}, false, time.Now()); code != 409 || !strings.Contains(msg, "Make a new authority") {
		t.Fatalf("%d %s", code, msg)
	}
	if code, msg := c.issueFromAuthority([]string{"127.0.0.1"}, true, time.Now()); code != 200 {
		t.Fatalf("a new authority: %d %s", code, msg)
	}
	// A first authority cut off before its certificate was written is no authority.
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, caKeyFile), ob, 0o600)
	if a, err := loadAuthority(dir); a != nil || err != nil {
		t.Fatalf("%v %v", a, err)
	}
}

func TestAuthorityRoutes(t *testing.T) {
	c, oldFP, _ := tlsTestController(t)
	w := httptest.NewRecorder()
	c.handleAuthorityCert(w, httptest.NewRequest("GET", "/api/tls/authority.crt", nil))
	if w.Code != 404 {
		t.Fatalf("no authority yet: %d", w.Code)
	}
	w = httptest.NewRecorder()
	c.handleAuthority(w, httptest.NewRequest("POST", "/api/tls/authority", strings.NewReader(`{"names":[]}`)))
	if w.Code != 400 || c.fingerprintNow() != oldFP {
		t.Fatalf("no names: %d", w.Code)
	}
	w = httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/tls/authority", strings.NewReader(`{"names":["127.0.0.1","outpost.local"]}`))
	r.Host = "outpost.local:8443"
	c.handleAuthority(w, r)
	var v struct {
		Fingerprint string
		Suggested   []string
		Authority   struct {
			Present, InUse bool `json:"-"`
			Fingerprint    string
			Limits         []string
		}
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil || v.Fingerprint == oldFP || len(v.Authority.Limits) == 0 || v.Authority.Fingerprint == "" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if len(v.Suggested) == 0 || v.Suggested[0] != "outpost.local" {
		t.Fatalf("the address in the browser should be suggested first: %v", v.Suggested)
	}
	w = httptest.NewRecorder()
	c.handleAuthorityCert(w, httptest.NewRequest("GET", "/api/tls/authority.crt", nil))
	blk, _ := pem.Decode(w.Body.Bytes())
	if w.Code != 200 || blk == nil || certFingerprint(blk.Bytes) != v.Authority.Fingerprint || bytes.Contains(w.Body.Bytes(), []byte("PRIVATE")) {
		t.Fatalf("download: %d", w.Code)
	}
	if !strings.Contains(auditText(c), "certificate issued") {
		t.Error("issuing is not in audit.log")
	}
	// Who may: making an authority is the administrator's, the download is anyone's who is signed in.
	if scopeRule("POST /api/tls/authority").kind != scopeAdmin {
		t.Error("POST /api/tls/authority must be for administrators only")
	}
	if !userAny["GET /api/tls/authority.crt"] {
		t.Error("the download should be open to every account")
	}
}

func TestLaunchRoots(t *testing.T) {
	c, _, _ := tlsTestController(t)
	self, _ := x509.ParseCertificate(c.cert.Certificate[0])
	if got, issuer := launchRoots([]*x509.Certificate{self}); len(got) != 1 || got[0] != self || issuer != "" {
		t.Fatal("a certificate that signed itself is its own root")
	}
	issueNow(t, c, "127.0.0.1")
	var chain []*x509.Certificate
	for _, der := range c.cert.Certificate {
		x, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		chain = append(chain, x)
	}
	if len(chain) != 4 { // the issued one, the authority, the old one and its handoff
		t.Fatalf("served chain: %d", len(chain))
	}
	got, issuer := launchRoots(chain)
	if len(got) != 2 || !got[0].IsCA || got[1] != chain[0] || issuer != "" {
		t.Fatalf("a tool must be given the authority first, and never the handoff certificates: %d %q", len(got), issuer)
	}
	// An authority that was not sent along: the tool gets what there is, and the person is told.
	if got, issuer := launchRoots(chain[:1]); len(got) != 1 || !strings.HasPrefix(issuer, "Outpost authority") {
		t.Fatalf("%d %q", len(got), issuer)
	}
	// Something that only claims to be the issuer is not taken.
	fake, _, _ := testAuthority(t)
	fake.cert.RawSubject = chain[1].RawSubject
	if got, _ := launchRoots([]*x509.Certificate{chain[0], fake.cert}); len(got) != 1 {
		t.Fatal("a certificate that did not sign the controller's became a root")
	}
}
