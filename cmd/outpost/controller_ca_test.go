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
	"slices"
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
	if code, msg := c.issueFromAuthority(names, false, false, time.Now()); code != 200 {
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
	code, msg := c.issueFromAuthority([]string{"127.0.0.1", "outpost.example.com"}, false, false, time.Now())
	if code != 400 || !strings.Contains(msg, "make a new authority") {
		t.Fatalf("%d %s", code, msg)
	}
	after, _ := os.ReadFile(filepath.Join(c.dataDir, caCertFile))
	if c.fingerprintNow() != fp || !bytes.Equal(before, after) {
		t.Fatal("a refused name changed the certificate or the authority")
	}
	// A new authority takes the name.
	if code, msg := c.issueFromAuthority([]string{"127.0.0.1", "outpost.example.com"}, true, false, time.Now()); code != 200 {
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
	if code, msg := c.issueFromAuthority([]string{"127.0.0.1"}, false, false, time.Now()); code != 409 || !strings.Contains(msg, "Make a new authority") {
		t.Fatalf("%d %s", code, msg)
	}
	if code, msg := c.issueFromAuthority([]string{"127.0.0.1"}, true, false, time.Now()); code != 200 {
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
			Present     bool
			InUse       bool `json:"in_use"`
			Fingerprint string
			Limits      []string
		}
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil || v.Fingerprint == oldFP || !v.Authority.Present || !v.Authority.InUse || len(v.Authority.Limits) == 0 || v.Authority.Fingerprint == "" {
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

// Findings of the review of this change (2026-12-27), each with the sequence that went wrong.

// A machine called like a public ending ("dev", "app") must not open that whole ending.
func TestOneWordNameCoversOnlyItself(t *testing.T) {
	dns, ips, _ := splitCertNames([]string{"127.0.0.1", "nas", "example.org"})
	a, err := newAuthority("dev", dns, ips, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	key := newTestCert(t).cert.PrivateKey.(crypto.Signer)
	for _, ok := range []string{"dev", "nas", "example.org", "box.example.org", "dev.local"} {
		if _, err := a.issue(key.Public(), "dev", []string{ok}, nil, time.Now()); err != nil {
			t.Errorf("%s must be allowed: %v", ok, err)
		}
	}
	for _, bad := range []string{"accounts.example.dev", "x.dev", "x.nas", "example.com"} {
		if _, err := a.issue(key.Public(), "dev", []string{bad}, nil, time.Now()); err == nil {
			t.Errorf("%s must be refused", bad)
		}
	}
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Log("no openssl on this machine: its reading of the limits was not checked")
		return
	}
	// What a thief with the key could make, as OpenSSL reads it.
	evil := *a
	evil.cert = func() *x509.Certificate {
		c := *a.cert
		c.PermittedDNSDomains, c.ExcludedDNSDomains, c.PermittedIPRanges = nil, nil, nil
		return &c
	}()
	dir := t.TempDir()
	write := func(name string, der []byte) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
		return p
	}
	ca := write("ca.crt", a.cert.Raw)
	for name, want := range map[string]bool{"dev": true, "accounts.example.dev": false, "x.dev": false} {
		der, err := evil.issue(key.Public(), "dev", []string{name}, nil, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		// No -verify_hostname: the openssl that macOS ships (LibreSSL) has no such option and only prints its usage.
		// The certificate holds this one name, so the limits are what decide.
		out, err := exec.Command("openssl", "verify", "-x509_strict", "-purpose", "sslserver", "-CAfile", ca, write("c.crt", der)).CombinedOutput()
		if (err == nil) != want {
			t.Errorf("openssl on %s: accepted %v, want %v: %s", name, err == nil, want, out)
		}
		// Refused must mean refused by the limits: a usage error fails too.
		if !want && !bytes.Contains(out, []byte("subtree violation")) {
			t.Errorf("openssl on %s: not refused for the name limits: %s", name, out)
		}
	}
}

// A renewal that waited its turn behind a pasted certificate must leave that certificate alone.
func TestRenewalDoesNotReplaceAPastedCertificate(t *testing.T) {
	c, _, _ := tlsTestController(t)
	issueNow(t, c, "127.0.0.1", "localhost")
	leaf, _ := x509.ParseCertificate(c.cert.Certificate[0])
	due := leaf.NotAfter.Add(-renewBefore + time.Hour)
	pasted := newTestCert(t)
	swapTo(t, c, pasted) // what happened while the renewal waited for tlsSwapMu
	if code, msg := c.issueFromAuthority(nil, false, true, due); code == 200 || msg != errNotDue {
		t.Fatalf("%d %s", code, msg)
	}
	if c.fingerprintNow() != pasted.fp {
		t.Fatal("the pasted certificate was replaced")
	}
}

// An authority near its own end caps what it issues: no swap a day for a certificate that ends no later.
func TestNoRenewalWithoutGain(t *testing.T) {
	c, _, _ := tlsTestController(t)
	issueNow(t, c, "127.0.0.1")
	a, _ := loadAuthority(c.dataDir)
	n := 0
	for day := 70; day > 0; day-- {
		if c.renewIssued(a.cert.NotAfter.Add(-time.Duration(day) * 24 * time.Hour)) {
			n++
		}
	}
	if n > 1 {
		t.Fatalf("%d swaps in the authority's last 70 days", n)
	}
	// A clock far behind makes no swap either.
	if c.renewIssued(time.Unix(0, 0)) {
		t.Fatal("renewed at a clock of 1970")
	}
}

func TestAuthorityCertificateGoneComesBackFromItsCopy(t *testing.T) {
	c, _, _ := tlsTestController(t)
	issueNow(t, c, "127.0.0.1")
	crt := filepath.Join(c.dataDir, caCertFile)
	good, _ := os.ReadFile(crt)
	os.Remove(crt)
	if a, err := loadAuthority(c.dataDir); err != nil || a == nil || !bytes.Equal(a.pem(), good) {
		t.Fatalf("not put back: %v", err)
	}
	// A copy that fell behind is made the same again.
	os.WriteFile(crt+".bak", []byte("old"), 0o600)
	loadAuthority(c.dataDir)
	if cp, _ := os.ReadFile(crt + ".bak"); !bytes.Equal(cp, good) {
		t.Fatal("the second copy was not refreshed")
	}
}

// Reading must not undo a save that is under way: the files are read and repaired under one lock.
func TestAuthorityReadersDoNotUndoANewAuthority(t *testing.T) {
	c, _, _ := tlsTestController(t)
	issueNow(t, c, "127.0.0.1")
	for round := 0; round < 20; round++ {
		stop := make(chan struct{})
		done := make(chan struct{})
		for i := 0; i < 4; i++ {
			go func() {
				for {
					select {
					case <-stop:
						done <- struct{}{}
						return
					default:
						c.authorityView()
					}
				}
			}()
		}
		if code, msg := c.issueFromAuthority([]string{"127.0.0.1"}, true, false, time.Now()); code != 200 {
			t.Fatalf("%d %s", code, msg)
		}
		close(stop)
		for i := 0; i < 4; i++ {
			<-done
		}
		a, err := loadAuthority(c.dataDir)
		if err != nil || issuedBy(a, c.cert.Certificate[0]) == nil {
			t.Fatalf("round %d: the authority on disk did not issue the certificate in use (%v)", round, err)
		}
		if left, _ := filepath.Glob(filepath.Join(c.dataDir, "ca.*damaged*")); len(left) > 0 {
			t.Fatalf("round %d: a whole file was put aside as damaged: %v", round, left)
		}
	}
}

// A new authority whose certificate cannot be put to use must not stay: the old one issued what is served.
func TestFailedSwapKeepsTheOldAuthority(t *testing.T) {
	// The swap is made to fail with a key on disk that is not the one in use (an unwritable file stops nobody who runs as root).
	c, _, _ := tlsTestController(t)
	issueNow(t, c, "127.0.0.1")
	fp := c.fingerprintNow()
	before, _ := os.ReadFile(filepath.Join(c.dataDir, caCertFile))
	other := newTestCert(t)
	os.WriteFile(filepath.Join(c.dataDir, "tls.key"), other.key, 0o600)
	if code, _ := c.issueFromAuthority([]string{"127.0.0.1"}, true, false, time.Now()); code == 200 {
		t.Fatal("issued for a key that is not on disk")
	}
	after, _ := os.ReadFile(filepath.Join(c.dataDir, caCertFile))
	if !bytes.Equal(before, after) || c.fingerprintNow() != fp {
		t.Fatal("the old authority or certificate did not stay")
	}
	old, _ := readAuthorityFiles(c.dataDir)
	fresh, _, _ := testAuthority(t)
	fresh.save(c.dataDir)
	old.putBack(c.dataDir)
	if a, err := loadAuthority(c.dataDir); err != nil || !bytes.Equal(a.pem(), before) {
		t.Fatalf("putBack did not bring the old authority back: %v", err)
	}
}

// A changed bit in an issued certificate must not be copied over its good second copy at the next start.
func TestIssuedCertificateIsCheckedToTheLastBit(t *testing.T) {
	c, _, _ := tlsTestController(t)
	issueNow(t, c, "127.0.0.1")
	crt, key := filepath.Join(c.dataDir, "tls.crt"), filepath.Join(c.dataDir, "tls.key")
	if !certPairOK(crt, key) {
		t.Fatal("a whole issued certificate is refused")
	}
	b, _ := os.ReadFile(crt)
	blk, _ := pem.Decode(b)
	blk.Bytes[len(blk.Bytes)-40] ^= 1 // inside the signature
	rest := b[bytes.Index(b, []byte("-----END CERTIFICATE-----"))+len("-----END CERTIFICATE-----\n"):]
	os.WriteFile(crt, append(pem.EncodeToMemory(blk), rest...), 0o644)
	if certPairOK(crt, key) {
		t.Fatal("a damaged issued certificate passes")
	}
	healCert(c.dataDir)
	if !certPairOK(crt, key) {
		t.Fatal("not put back from its second copy")
	}
}

// Every name Settings suggests for an authority made earlier must be one it may vouch for, or the button beside them is refused.
func TestSuggestedNamesAreOnesTheAuthorityMayVouchFor(t *testing.T) {
	c, _, _ := tlsTestController(t)
	a, err := newAuthority("oldname", []string{"outpost.example.com", "dev"}, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"oldname": true, "x.oldname": false, "dev": true, "accounts.dev": false, "newname": false,
		"outpost.example.com": true, "example.com": false, "box.local": true, "192.168.1.2": true, "203.0.113.9": false, "fd00::2": true} {
		if got := a.allows(name); got != want {
			t.Errorf("allows(%s) = %v", name, got)
		}
		dns, ips, _ := splitCertNames([]string{name})
		if _, err := a.issue(newTestCert(t).cert.PrivateKey.(crypto.Signer).Public(), "h", dns, ips, time.Now()); (err == nil) != want {
			t.Errorf("%s: allows says %v, issuing says %v", name, want, err)
		}
	}
	if err := a.save(c.dataDir); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "https://chat.example.org:8443/api/tls", nil)
	v := c.tlsViewFor(r)
	names := v["suggested"].([]string)
	if left, _ := v["left_out"].([]string); !slices.Contains(left, "chat.example.org") {
		t.Errorf("the address in use is left out without a word: %v", left)
	}
	if code, msg := c.issueFromAuthority(names, false, false, time.Now()); code != 200 {
		t.Fatalf("the suggested names %v are refused: %s", names, msg)
	}
}

// On a machine called "nas", a certificate for media.nas was refused: everything under the machine's own name is shut out.
func TestNameUnderTheMachinesOwnName(t *testing.T) {
	a, err := newAuthority("nas", []string{"media.nas"}, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	key := newTestCert(t).cert.PrivateKey.(crypto.Signer)
	if _, err := a.issue(key.Public(), "nas", []string{"media.nas"}, nil, time.Now()); err != nil {
		t.Errorf("the listed name: %v", err)
	}
	for _, bad := range []string{"nas", "other.nas"} {
		if _, err := a.issue(key.Public(), "nas", []string{bad}, nil, time.Now()); err == nil {
			t.Errorf("%s: only the listed name may be opened", bad)
		}
	}
	// Both listed do not fit in one authority. That is said, instead of the advice to make a new one, and nothing changes.
	c, _, _ := tlsTestController(t)
	fp := c.fingerprintNow()
	code, msg := c.issueFromAuthority([]string{"nas", "media.nas"}, true, false, time.Now())
	if code != 400 || !strings.Contains(msg, "nas and media.nas do not fit") || c.fingerprintNow() != fp {
		t.Errorf("%d %s", code, msg)
	}
	if _, err := newAuthority("box", []string{"local", "nas.local", "x.nas"}, nil, time.Now()); err != nil {
		t.Errorf("home endings are open anyway: %v", err)
	}
}
