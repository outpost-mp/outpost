package main

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"outpost/transfer"
)

// A certificate other apps trust.
//
// The certificate the controller makes for itself is not one an app such as Home Assistant accepts: it
// is no certificate authority, and such apps keep only authorities in their list. So an administrator
// can have the controller make a small authority of its own (ca.crt, ca.key in the data folder) and
// issue its HTTPS certificate from it. The authority's certificate is offered as a download and added
// once to the other app, phone or browser.
//
// What does not change: a node still trusts one exact certificate by its fingerprint (pinnedTLS), never
// the authority, and an issued certificate replaces the one in use through swapCertificateTurn, the
// path a pasted certificate takes, so nodes are handed over the same way. The issued certificate keeps
// the key the controller already has, so the public-key pin in an Add node command stays right.
//
// The authority's key stays on the controller, because renewals need it. To make a copy of it worth
// little, the authority's certificate limits what it may vouch for (name constraints): private network
// addresses, home network names, and the names and addresses given when it was made. A device that
// trusts the authority refuses a certificate from it for any other name.

const (
	caCertFile  = "ca.crt"
	caKeyFile   = "ca.key"
	issuedDays  = 825                 // the longest a certificate may last for Apple devices to accept it
	renewBefore = 60 * 24 * time.Hour // before the 30-day notice (certWarnDays), which then only shows when renewing fails
	renewPause  = 24 * time.Hour      // between two tries
	renewGain   = 30 * 24 * time.Hour // how much later a new certificate must end to be worth a swap
	caMaxNames  = 40
)

// homeSuffixes are names an authority may always vouch for: each one and every name under it.
var homeSuffixes = []string{"localhost", "local", "lan", "home.arpa", "internal"}

// privateRanges are the addresses an authority may always vouch for.
var privateRanges = []string{"127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "100.64.0.0/10", "::1/128", "fc00::/7", "fe80::/10"}

// caMu guards the authority's four files: reading them can put a damaged pair back from its copies, so a
// reader and a writer must not meet halfway. Taken after tlsSwapMu when both are held, and never around
// anything but these files.
var caMu sync.Mutex

type authority struct {
	cert *x509.Certificate
	key  crypto.Signer
}

func (a *authority) pem() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: a.cert.Raw})
}

// readAuthority reads one pair of files. The certificate is written last, so a pair without it is no authority yet.
func readAuthority(crt, key string) (*authority, error) {
	cb, err := os.ReadFile(crt)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	blk, _ := pem.Decode(cb)
	if blk == nil || blk.Type != "CERTIFICATE" {
		return nil, errors.New(filepath.Base(crt) + " is not a certificate")
	}
	x, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		return nil, err
	}
	if !x.IsCA || x.CheckSignature(x.SignatureAlgorithm, x.RawTBSCertificate, x.Signature) != nil {
		return nil, errors.New(filepath.Base(crt) + " is not a certificate authority that Outpost made")
	}
	kb, err := os.ReadFile(key)
	if err != nil {
		return nil, err
	}
	kblk, _ := pem.Decode(kb)
	if kblk == nil {
		return nil, errors.New(filepath.Base(key) + " is not a key")
	}
	k, err := x509.ParsePKCS8PrivateKey(kblk.Bytes)
	if err != nil {
		return nil, err
	}
	signer, ok := k.(crypto.Signer)
	pub, _ := x.PublicKey.(interface{ Equal(crypto.PublicKey) bool })
	if !ok || pub == nil || !pub.Equal(signer.Public()) {
		return nil, errors.New(filepath.Base(key) + " is not the key of " + filepath.Base(crt))
	}
	return &authority{cert: x, key: signer}, nil
}

// loadAuthority returns the controller's authority, nil when none was made. A damaged or half-missing pair
// is put back from its second copy when that one is whole, and the copies are kept the same as a whole pair.
func loadAuthority(dir string) (*authority, error) {
	caMu.Lock()
	defer caMu.Unlock()
	return loadAuthorityHeld(dir)
}

func loadAuthorityHeld(dir string) (*authority, error) {
	crt, key := filepath.Join(dir, caCertFile), filepath.Join(dir, caKeyFile)
	a, err := readAuthority(crt, key)
	if err == nil && a != nil {
		for _, p := range []string{key, crt} { // as keepCertCopy does for the certificate in use
			b, rerr := os.ReadFile(p)
			if rerr != nil {
				break
			}
			if cp, cerr := os.ReadFile(p + ".bak"); cerr != nil || !bytes.Equal(b, cp) {
				saveCopy(p, b)
			}
		}
		return a, nil
	}
	// Damaged, or the certificate is gone (which reads as "none"): the copies decide.
	cp, cpErr := readAuthority(crt+".bak", key+".bak")
	if cpErr != nil || cp == nil {
		return nil, err
	}
	for _, p := range []string{key, crt} {
		b, berr := os.ReadFile(p + ".bak")
		if berr != nil {
			return nil, err // the copy was whole a moment ago and cannot be read now: nothing is put back from it
		}
		if cur, rerr := os.ReadFile(p); rerr != nil || !bytes.Equal(cur, b) {
			for _, note := range putBack("the certificate authority", p, b) {
				log.Print(note)
			}
		}
	}
	return readAuthority(crt, key)
}

// authorityFiles is what is on disk for the authority, to put back when a new one could not be put to use.
type authorityFiles map[string][]byte

func readAuthorityFiles(dir string) (authorityFiles, error) {
	caMu.Lock()
	defer caMu.Unlock()
	out := authorityFiles{}
	for _, f := range []string{caKeyFile, caCertFile, caKeyFile + ".bak", caCertFile + ".bak"} {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err // there and unreadable is not the same as not there: putBack would delete it
		}
		if err == nil {
			out[f] = b
		}
	}
	return out, nil
}

func (old authorityFiles) putBack(dir string) {
	caMu.Lock()
	defer caMu.Unlock()
	for _, f := range []string{caCertFile, caKeyFile, caCertFile + ".bak", caKeyFile + ".bak"} { // the certificate first: without it there is no authority
		p := filepath.Join(dir, f)
		b, had := old[f]
		if !had {
			_ = os.Remove(p)
			continue
		}
		mode := os.FileMode(0o600)
		if strings.HasPrefix(f, caCertFile) {
			mode = 0o644
		}
		if err := writeFileAtomic(p, b, mode); err != nil {
			log.Printf("certificate authority: %s could not be put back: %v", f, explainErr(err))
		}
	}
}

// certName reports whether s can be a DNS name in a certificate: letters, digits and hyphens in dotted parts.
func certName(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	for _, part := range strings.Split(s, ".") {
		if part == "" || len(part) > 63 || part[0] == '-' || part[len(part)-1] == '-' {
			return false
		}
		for _, r := range part {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

// splitCertNames sorts what a person typed into names and addresses, without doubles.
func splitCertNames(in []string) (dns []string, ips []net.IP, err error) {
	if len(in) > caMaxNames {
		return nil, nil, fmt.Errorf("at most %d names and addresses fit in the certificate", caMaxNames)
	}
	for _, s := range in {
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "" {
			continue
		}
		if ip := net.ParseIP(strings.Trim(s, "[]")); ip != nil {
			if !slices.ContainsFunc(ips, ip.Equal) {
				ips = append(ips, ip)
			}
			continue
		}
		if !certName(s) {
			return nil, nil, fmt.Errorf("%q is not a name or address a certificate can hold: use a host name such as outpost.example.local or an address such as 192.0.2.10, without https:// and without a port", s)
		}
		if !slices.Contains(dns, s) {
			dns = append(dns, s)
		}
	}
	if len(dns)+len(ips) == 0 {
		return nil, nil, errors.New("give at least one name or address that other apps use to reach this controller")
	}
	return dns, ips, nil
}

func privateNets() []*net.IPNet {
	var out []*net.IPNet
	for _, s := range privateRanges {
		_, n, _ := net.ParseCIDR(s)
		out = append(out, n)
	}
	return out
}

// cnHost is a machine name fit for a certificate's common name, which holds 64 characters in all.
func cnHost(host string) string {
	host = strings.ToValidUTF8(host, "?")
	if r := []rune(host); len(r) > 40 {
		host = string(r[:40])
	}
	return host
}

func randSerial() *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return big.NewInt(time.Now().UnixNano())
	}
	return n.Add(n, big.NewInt(1))
}

// nameClash finds a one-word name and a listed name under it, such as nas and media.nas. One authority cannot vouch for
// both: a limit always covers what is under a name, what is shut out wins over what is allowed, and to shut nothing out
// would open the whole ending.
func nameClash(dns []string) (one, longer string) {
	for _, d := range dns {
		if d == "" || strings.Contains(d, ".") || slices.Contains(homeSuffixes, d) {
			continue
		}
		for _, l := range dns {
			if strings.HasSuffix(l, "."+d) {
				return d, l
			}
		}
	}
	return "", ""
}

func errNameClash(one, longer string) error {
	return fmt.Errorf("%s and %s do not fit in one certificate: an authority that vouches for both could vouch for every name that ends in .%s. Take one of the two out of the list", one, longer, one)
}

// newAuthority makes an authority that may vouch for home names, private addresses and the names given.
func newAuthority(host string, dns []string, ips []net.IP, now time.Time) (*authority, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	// Both lists must be there: a certificate that limits only addresses leaves every name allowed.
	// A name limit always covers every name under it too. That is wanted for "local", and for a listed
	// "example.com" it is the person's own domain. But a machine called "dev" or "app" would open a whole public
	// ending (accounts.example.dev), so for a one-word name everything under it is shut out again.
	names := slices.Clone(homeSuffixes)
	var under []string
	if one, longer := nameClash(dns); one != "" {
		return nil, errNameClash(one, longer)
	}
	host1 := strings.ToLower(host)
	if one, _ := nameClash(append([]string{host1}, dns...)); one != "" {
		host1 = "" // nobody listed the machine's own name, and it would shut out one that is listed
	}
	for _, d := range append([]string{host1}, dns...) {
		if !certName(d) {
			continue // a machine name a certificate cannot hold
		}
		if !slices.Contains(names, d) {
			names = append(names, d)
			if !strings.Contains(d, ".") {
				under = append(under, "."+d)
			}
		}
	}
	nets := privateNets()
	for _, ip := range ips {
		if !slices.ContainsFunc(nets, func(n *net.IPNet) bool { return n.Contains(ip) }) {
			bits := 128
			if v4 := ip.To4(); v4 != nil {
				ip, bits = v4, 32
			}
			nets = append(nets, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
		}
	}
	from, to := transfer.CertDates(now)
	tmpl := &x509.Certificate{
		SerialNumber:                randSerial(),
		Subject:                     pkix.Name{CommonName: "Outpost authority " + cnHost(host), Organization: []string{"Outpost"}},
		NotBefore:                   from,
		NotAfter:                    to,
		KeyUsage:                    x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		ExtKeyUsage:                 []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid:       true,
		IsCA:                        true,
		MaxPathLenZero:              true,
		PermittedDNSDomainsCritical: true,
		PermittedDNSDomains:         names,
		ExcludedDNSDomains:          under,
		PermittedIPRanges:           nets,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	x, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &authority{cert: x, key: key}, nil
}

// save writes the key first and the certificate last, then the second copies. Cut off in between, a first
// authority is simply not there yet, and a replaced one is put back from its copies (loadAuthority).
func (a *authority) save(dir string) error {
	caMu.Lock()
	defer caMu.Unlock()
	kb, err := x509.MarshalPKCS8PrivateKey(a.key)
	if err != nil {
		return err
	}
	crt, key := filepath.Join(dir, caCertFile), filepath.Join(dir, caKeyFile)
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb})
	if err := writeFileAtomic(key, keyPEM, 0o600); err != nil {
		return err
	}
	if err := writeFileAtomic(crt, a.pem(), 0o644); err != nil {
		return err
	}
	saveCopy(key, keyPEM)
	saveCopy(crt, a.pem())
	return nil
}

// issuedDates are the dates of a certificate issued now: just under 825 days from start to end, which is
// what Apple devices count, and never past the authority's own end. A clock that is plainly behind
// (transfer.ClockFloor) does not date the certificate into the past.
func issuedDates(a *authority, now time.Time) (from, to time.Time) {
	if now.Before(transfer.ClockFloor) {
		now = transfer.ClockFloor
	}
	from = now.UTC().Add(-time.Hour) // UTC: a day is 24 hours there, whatever the season
	to = from.AddDate(0, 0, issuedDays).Add(-time.Hour)
	if to.After(a.cert.NotAfter) {
		to = a.cert.NotAfter
	}
	return from, to
}

// issue makes the controller's certificate for pub, and refuses names the authority may not vouch for.
func (a *authority) issue(pub crypto.PublicKey, host string, dns []string, ips []net.IP, now time.Time) ([]byte, error) {
	from, to := issuedDates(a, now)
	usage := x509.KeyUsageDigitalSignature
	if _, ok := pub.(*rsa.PublicKey); ok {
		usage |= x509.KeyUsageKeyEncipherment
	}
	tmpl := &x509.Certificate{
		SerialNumber: randSerial(),
		Subject:      pkix.Name{CommonName: "Outpost controller " + cnHost(host)},
		NotBefore:    from,
		NotAfter:     to,
		KeyUsage:     usage,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     dns,
		IPAddresses:  ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, a.cert, pub, a.key)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	roots.AddCert(a.cert)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: from.Add(time.Hour), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
		var inv x509.CertificateInvalidError
		if errors.As(err, &inv) && (inv.Reason == x509.CANotAuthorizedForThisName || inv.Reason == x509.NameConstraintsWithoutSANs) {
			return nil, fmt.Errorf("this authority may not vouch for one of these names or addresses (%s). It is limited to private network addresses, home network names and what was listed when it was made. To add another, make a new authority, and give its file to every app that had the old one", inv.Detail)
		}
		return nil, err
	}
	return der, nil
}

// allows reports whether the authority may vouch for a name or address, by the limits in its certificate.
func (a *authority) allows(name string) bool {
	if ip := net.ParseIP(name); ip != nil {
		return slices.ContainsFunc(a.cert.PermittedIPRanges, func(n *net.IPNet) bool { return n.Contains(ip) })
	}
	under := func(d string) bool { return strings.HasSuffix(name, "."+strings.TrimPrefix(d, ".")) }
	return slices.ContainsFunc(a.cert.PermittedDNSDomains, func(d string) bool { return name == d || under(d) }) &&
		!slices.ContainsFunc(a.cert.ExcludedDNSDomains, under)
}

// issuedBy reports whether the certificate in use was issued by a.
func issuedBy(a *authority, leafDER []byte) *x509.Certificate {
	if a == nil {
		return nil
	}
	leaf, err := x509.ParseCertificate(leafDER)
	if err != nil || leaf.CheckSignatureFrom(a.cert) != nil {
		return nil
	}
	return leaf
}

func certNames(x *x509.Certificate) []string {
	return append(append([]string{}, x.DNSNames...), ipStrings(x)...)
}

// suggestedNames is what the certificate should name when nobody has chosen yet: what the certificate in use
// names, this machine's name and addresses, and the address the administrator's browser used. What an authority made
// earlier may not vouch for is left out: one such name (the machine was renamed, a container got a new one, a pasted
// certificate was for a public domain) had the whole list refused. Those are returned as leftOut.
func (c *Controller) suggestedNames(reqHost string, a *authority) (names, leftOut []string) {
	c.mu.Lock()
	cert := c.cert
	c.mu.Unlock()
	add := func(s string) {
		s = strings.ToLower(strings.Trim(s, "[]"))
		if net.ParseIP(s) == nil && !certName(s) {
			return
		}
		to := &names
		if a != nil && !a.allows(s) {
			to = &leftOut
		}
		if !slices.Contains(*to, s) {
			*to = append(*to, s)
		}
	}
	if h, _, err := net.SplitHostPort(reqHost); err == nil {
		reqHost = h
	}
	add(reqHost)
	if host, err := os.Hostname(); err == nil {
		add(host)
	}
	if len(cert.Certificate) > 0 {
		if x, err := x509.ParseCertificate(cert.Certificate[0]); err == nil {
			for _, n := range certNames(x) {
				add(n)
			}
		}
	}
	for _, ip := range localIPs() {
		add(ip.String())
	}
	add("localhost")
	add("127.0.0.1")
	if len(names) > caMaxNames {
		names = names[:caMaxNames]
	}
	return names, leftOut
}

// renewalDue reports whether leaf, issued by a, should be issued again now: it ends within renewBefore, and a
// new one would end clearly later. Without the second half an authority near its own end, which caps every
// certificate it issues, would have the certificate swapped at every look.
func renewalDue(a *authority, leaf *x509.Certificate, now time.Time) bool {
	if leaf.NotAfter.Sub(now) > renewBefore {
		return false
	}
	_, to := issuedDates(a, now)
	return to.Sub(leaf.NotAfter) >= renewGain
}

const errNotDue = "not due" // issueFromAuthority's answer to a renewal that found nothing to renew

// issueFromAuthority issues the controller's certificate from its authority and starts serving it. names
// empty means the names of the certificate in use. fresh makes a new authority first, as does having none.
// renewal is the timer's call: it issues only if the certificate in use, looked at again once it is this
// call's turn, still comes from the authority and is still due. A certificate pasted meanwhile is left alone.
func (c *Controller) issueFromAuthority(names []string, fresh, renewal bool, now time.Time) (int, string) {
	tlsSwapMu.Lock()
	defer tlsSwapMu.Unlock()
	c.mu.Lock()
	cur := c.cert
	c.mu.Unlock()
	signer, ok := cur.PrivateKey.(crypto.Signer)
	if !ok || len(cur.Certificate) == 0 {
		return 500, "the certificate in use has no key this controller can issue for"
	}
	a, err := loadAuthority(c.dataDir)
	if renewal {
		if err != nil || a == nil {
			return 409, errNotDue
		}
		if leaf := issuedBy(a, cur.Certificate[0]); leaf == nil || !renewalDue(a, leaf, now) {
			return 409, errNotDue
		}
		names, fresh = nil, false
	}
	if len(names) == 0 {
		x, err := x509.ParseCertificate(cur.Certificate[0])
		if err != nil {
			return 500, err.Error()
		}
		names = certNames(x)
	}
	dns, ips, nerr := splitCertNames(names)
	if nerr != nil {
		return 400, nerr.Error()
	}
	host, _ := os.Hostname()
	if err != nil && !fresh {
		return 409, "the certificate authority's files are damaged (" + explainErr(err) + "). Make a new authority, and give its file to every app that had the old one"
	}
	made := a == nil || fresh
	if made {
		if one, longer := nameClash(dns); one != "" {
			return 400, errNameClash(one, longer).Error()
		}
		if a, err = newAuthority(host, dns, ips, now); err != nil {
			return 500, err.Error()
		}
	}
	der, err := a.issue(signer.Public(), host, dns, ips, now)
	if err != nil {
		return 400, err.Error()
	}
	keyPEM, err := os.ReadFile(filepath.Join(c.dataDir, "tls.key"))
	if err != nil {
		return 500, "reading the certificate's key: " + explainErr(err)
	}
	chain := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), a.pem()...)
	if _, err := tls.X509KeyPair(chain, keyPEM); err != nil {
		return 500, "the key on disk is not the key of the certificate in use (" + err.Error() + "): nothing was changed"
	}
	if !made {
		return c.swapCertificateTurn(chain, keyPEM)
	}
	// Saved only now, when the certificate could be issued: a refused name leaves the old authority in place.
	// And put back if the certificate cannot be put to use, or the authority on disk would not be the one
	// that issued what is served.
	old, err := readAuthorityFiles(c.dataDir)
	if err != nil {
		return 500, "reading the certificate authority's files: " + explainErr(err)
	}
	if err := a.save(c.dataDir); err != nil {
		old.putBack(c.dataDir)
		return 500, "saving the certificate authority: " + explainErr(err)
	}
	code, msg := c.swapCertificateTurn(chain, keyPEM)
	if code != 200 {
		old.putBack(c.dataDir)
	}
	return code, msg
}

// renewIssued issues the next certificate when the one in use came from the authority and is due
// (renewalDue). It reports whether it did.
func (c *Controller) renewIssued(now time.Time) bool {
	c.mu.Lock()
	cur := c.cert
	last := c.caRenewTried
	c.mu.Unlock()
	if len(cur.Certificate) == 0 || (!last.IsZero() && now.Sub(last) < renewPause && now.After(last)) {
		return false
	}
	a, err := loadAuthority(c.dataDir)
	if err != nil || a == nil {
		return false
	}
	leaf := issuedBy(a, cur.Certificate[0])
	if leaf == nil || !renewalDue(a, leaf, now) {
		return false
	}
	c.mu.Lock()
	c.caRenewTried = now
	c.mu.Unlock()
	if code, msg := c.issueFromAuthority(nil, false, true, now); code != 200 {
		if msg != errNotDue { // the certificate was replaced while this waited its turn
			log.Printf("certificate: the one in use ends on %s and could not be renewed: %s", leaf.NotAfter.Format("2 January 2006"), msg)
		}
		return false
	}
	log.Printf("certificate: renewed from the controller's own authority; nodes are handed over as after a replaced certificate")
	c.auditAs("", "Outpost", "", "certificate renewed", "issued again from the controller's own authority, fingerprint "+c.fingerprintNow())
	return true
}

func (c *Controller) caRenewLoop() {
	time.Sleep(time.Minute)
	for {
		c.renewIssued(time.Now())
		time.Sleep(time.Hour)
	}
}

// authorityView describes the authority for the Settings page.
func (c *Controller) authorityView() map[string]any {
	a, err := loadAuthority(c.dataDir)
	v := map[string]any{"present": a != nil}
	if err != nil {
		v["damaged"] = explainErr(err)
	}
	if a == nil {
		return v
	}
	v["present"] = true
	v["fingerprint"] = certFingerprint(a.cert.Raw)
	v["subject"] = a.cert.Subject.CommonName
	v["expires"] = a.cert.NotAfter
	limits := slices.Clone(a.cert.PermittedDNSDomains)
	for _, n := range a.cert.PermittedIPRanges {
		limits = append(limits, n.String())
	}
	v["limits"] = limits
	if time.Until(a.cert.NotAfter) < renewBefore+renewGain {
		v["ending"] = true // too near its end to issue a certificate worth having: a new authority is due
	}
	c.mu.Lock()
	cur := c.cert
	c.mu.Unlock()
	if len(cur.Certificate) > 0 {
		if leaf := issuedBy(a, cur.Certificate[0]); leaf != nil {
			v["in_use"] = true
			// An address this machine has now and the certificate does not name: an app that uses it is refused.
			// One the authority may not vouch for is not named here: adding it, as the page then says, would be refused.
			var missing []string
			for _, ip := range localIPs() {
				if !slices.ContainsFunc(leaf.IPAddresses, ip.Equal) && a.allows(ip.String()) {
					missing = append(missing, ip.String())
				}
			}
			if len(missing) > 0 {
				v["missing"] = missing
			}
		}
	}
	return v
}

// tlsViewFor is tlsView with the authority and the names to suggest, for the Settings page and the wizard.
func (c *Controller) tlsViewFor(r *http.Request) map[string]any {
	v := c.tlsView()
	v["authority"] = c.authorityView()
	a, _ := loadAuthority(c.dataDir)
	names, leftOut := c.suggestedNames(r.Host, a)
	v["suggested"] = names
	if len(leftOut) > 0 {
		v["left_out"] = leftOut
	}
	return v
}

// handleAuthority makes the authority if there is none (or a new one when asked), issues the controller's
// certificate for the names given and starts serving it.
func (c *Controller) handleAuthority(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Names []string `json:"names"`
		Fresh bool     `json:"fresh"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	if len(req.Names) == 0 {
		writeJSON(w, 400, map[string]string{"error": "give at least one name or address that other apps use to reach this controller"})
		return
	}
	if code, msg := c.issueFromAuthority(req.Names, req.Fresh, false, time.Now()); code != 200 {
		writeJSON(w, code, map[string]string{"error": msg})
		return
	}
	what := "certificate issued"
	if req.Fresh {
		what = "certificate authority made anew"
	}
	c.audit(r, what, "from the controller's own authority, for "+strings.Join(req.Names, ", "))
	writeJSON(w, 200, c.tlsViewFor(r))
}

// handleAuthorityCert is the download of the authority's certificate. It holds nothing secret.
func (c *Controller) handleAuthorityCert(w http.ResponseWriter, r *http.Request) {
	a, err := loadAuthority(c.dataDir)
	if err != nil || a == nil {
		writeJSON(w, 404, map[string]string{"error": "this controller has no certificate authority: an administrator makes one under Settings, Security and tokens, HTTPS certificate"})
		return
	}
	w.Header().Set("Content-Type", "application/x-pem-file")
	w.Header().Set("Content-Disposition", `attachment; filename="outpost-ca.crt"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(a.pem())
}
