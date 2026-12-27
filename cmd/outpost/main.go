package main

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"outpost/internal/netguard"

	"outpost/transfer"
)

func usage() {
	usageTo(os.Stderr)
}

func usageTo(w io.Writer) {
	fmt.Fprintf(w, `Outpost %s — self-hosted AI cluster: controller and node agent

Set up as a service that starts at boot (Linux, systemd; run with sudo):
  outpost install controller [--listen :8443] [--data DIR] [--advertise URL, optional]
                             [--allow-write DIR]   (a folder outside the data folder that the service may write, such as a backup folder)
  outpost install node --join TOKEN [--user USER] [--data DIR] [--name NAME]
  outpost install node                  (machine already joined; reuse its config)
  outpost uninstall controller|node     (removes the service, keeps data)
  outpost reset-password [--user NAME]   (set a new password; restarts the service)
  outpost install controller --restore backup.opb    (rebuild a controller from a backup)

Run in the foreground:
  outpost controller [--listen :8443] [--data DIR] [--advertise URL, optional]
  outpost node --join TOKEN [--data DIR] [--name NAME]   (first run)
  outpost node [--data DIR]                              (later runs)

  outpost status | task | saved | nodes | models | projects | ask | exec | ssh | spending | updates | completion | launch
                                        (command line client for a controller; "outpost help task" explains one, "outpost help client" all)
  outpost help [COMMAND]
  outpost version
  outpost tray [--data DIR]              (status icon: pause work, join another controller, quit)
  outpost repin --fingerprint SHA256 [--data DIR]
                                        (node: trust the controller's new TLS certificate)
  outpost repin --controller https://HOST:PORT [--data DIR]
                                        (node: the controller has a new address; the node stays the node it was)
  outpost licenses                      (show the AGPL-3.0 license, source link and third-party notices)
  outpost hwinfo                        (show the CPU, RAM and GPUs this machine reports)
  outpost engine attach --url http://127.0.0.1:8000 [--key-file FILE] [--label NAME] | detach | status
                                        (node: use a model server you run yourself, such as vLLM, instead of llama.cpp)
  outpost doctor [--controller URL] [--fingerprint SHA256] [--data DIR]
                                        (check this machine before or after joining: folder, controller, clock, ports, GPU)
  outpost share mount nfs SERVER:/PATH | smb //SERVER/SHARE --user USER [--name NAME]   (sudo; a model folder on the network)
  outpost share unmount NAME | list
`, Version)
}

func versionString() string {
	return "Outpost " + strings.Split(buildInfo, "|")[1] + " " + runtime.GOOS + "/" + runtime.GOARCH
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	typedCommand(os.Args[1:]) // the node may run a newer version than this program
	logToFileFromEnv()
	netguard.Install() // local-only mode (Settings → Security and tokens): guards http.DefaultTransport
	var err error
	switch os.Args[1] {
	case "controller":
		err = runController(os.Args[2:])
	case "node":
		err = runNode(os.Args[2:])
	case "install":
		err = runInstall(os.Args[2:])
	case "uninstall":
		err = runUninstall(os.Args[2:])
	case "reset-password":
		err = runResetPassword(os.Args[2:])
	case "sandbox-child":
		runSandboxChild(os.Args[2:])
	case "sealed-box":
		err = runSealedBox(strings.Join(os.Args[2:], " ")) // inside the sealed unit of one account's Hermes or OpenClaw (sealed_box.go)
	case "script-child":
		runScriptChild() // chat_script.go: interprets one tool_script script for the controller
	case "browse-driver":
		os.Exit(runBrowseDriver(os.Args[2:]))
	case "pdf-text":
		runPDFText()
	case "tray":
		err = runTray(os.Args[2:])
	case "service":
		err = runService(os.Args[2:])
	case "unit-check": // started by systemd after the controller rewrote its own unit (install_migrate.go)
		err = runUnitCheck(os.Args[2:])
	case "repin":
		err = runRepin(os.Args[2:])
	case "licenses":
		runLicenses()
	case "catalog-json":
		runCatalogJSON()
	case "hwinfo":
		runHWInfo()
	case "engine":
		err = runEngineCmd(os.Args[2:], os.Stdout)
	case "doctor":
		err = runDoctor(os.Args[2:])
	case "share":
		err = runShareCmd(os.Args[2:], os.Stdout)
	case "status", "task", "nodes", "models", "saved", "ask", "exec", "ssh", "spending", "updates", "completion", "projects", "launch":
		os.Exit(runCLI(os.Args[1:], os.Stdout, os.Stderr))
	case "version", "--version", "-v":
		fmt.Println(versionString())
	case "help", "--help", "-h":
		switch {
		case len(os.Args) == 2:
			usageTo(os.Stdout)
		case os.Args[2] == "client":
			cliHelp(os.Stdout, "")
		default:
			os.Exit(runHelp(os.Args[2:], os.Stdout, os.Stderr))
		}
	default:
		fmt.Fprintf(os.Stderr, "error: %q is not an outpost command: outpost help lists them\n", os.Args[1])
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", explainErr(err))
		os.Exit(1)
	}
}

func defaultDataDir(mode string) string {
	switch runtime.GOOS {
	case "windows":
		if pd := os.Getenv("ProgramData"); pd != "" {
			return filepath.Join(pd, "outpost", mode)
		}
	case "darwin":
		if os.Geteuid() == 0 {
			return filepath.Join("/Library/Application Support/outpost", mode)
		}
	default:
		if os.Geteuid() == 0 || inContainer() { // the image's volume, also with --user
			return filepath.Join("/var/lib/outpost", mode)
		}
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".outpost", mode)
}

// ---- TLS ----

func certFingerprint(der []byte) string {
	s := sha256.Sum256(der)
	return hex.EncodeToString(s[:])
}

// loadOrCreateCert keeps a self-signed ECDSA cert in dir. Nodes pin its SHA-256
// fingerprint, so no CA is needed.
func loadOrCreateCert(dir string) (tls.Certificate, string, error) {
	host, _ := os.Hostname()
	return loadOrCreateCertFor(dir, host)
}

// loadOrCreateCertFor is loadOrCreateCert on a machine with this name.
func loadOrCreateCertFor(dir, host string) (tls.Certificate, string, error) {
	certPath, keyPath := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	newKey := keyPath + ".new"
	c, loadErr := tls.LoadX509KeyPair(certPath, keyPath)
	if loadErr != nil {
		// The first start was cut off between the last two steps below: the certificate is there, its key has not got its name yet.
		if _, err := os.Stat(keyPath); errors.Is(err, os.ErrNotExist) {
			if _, err := tls.LoadX509KeyPair(certPath, newKey); err == nil && os.Rename(newKey, keyPath) == nil {
				c, loadErr = tls.LoadX509KeyPair(certPath, keyPath)
			}
		}
	}
	if loadErr == nil {
		// After a certificate swap the handoff certificates are sent along (see handoffLeadsTo).
		base, _ := splitHandoff(c.Certificate)
		c.Certificate = append(base[:len(base):len(base)], loadHandoff(dir)...)
		return c, certFingerprint(c.Certificate[0]), nil
	}
	// A new certificate is made only when there is none at all. A pair that is there but does not load
	// (damaged, mismatched, half restored) is left alone: replacing it would give the controller a new
	// fingerprint with no handoff, so every node would refuse it until repinned by hand.
	_, crtErr := os.Stat(certPath)
	_, keyErr := os.Stat(keyPath)
	if !errors.Is(crtErr, os.ErrNotExist) || !errors.Is(keyErr, os.ErrNotExist) {
		return tls.Certificate{}, "", fmt.Errorf("the certificate in %s and its key in %s could not be loaded (%v). They are left as they are: restore both from a backup, or delete both, and their .bak copies, to make a new certificate (every node must then be given the new fingerprint with \"outpost repin\")", certPath, keyPath, loadErr)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	from, to := transfer.CertDates(time.Now())
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "Outpost controller " + strings.ToValidUTF8(host, "?")},
		NotBefore:    from,
		NotAfter:     to,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
	}
	if strings.IndexFunc(host, func(r rune) bool { return r > 127 }) < 0 {
		tmpl.DNSNames = append(tmpl.DNSNames, host) // a certificate cannot name "Büro-PC", and nodes go by the fingerprint
	}
	tmpl.IPAddresses = append(tmpl.IPAddresses, localIPs()...)
	tmpl.IPAddresses = append(tmpl.IPAddresses, net.ParseIP("127.0.0.1"))
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	// Each file is on disk before the next step, and the key gets its name last: a crash or a power cut at any point
	// leaves nothing, or a pair that the next start completes. Written plainly, both were empty after a power cut in
	// the first half minute, and the controller never started again.
	if err := writeFileAtomic(newKey, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		return tls.Certificate{}, "", err
	}
	if err := writeFileAtomic(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		os.Remove(newKey) // nothing has pinned it yet
		return tls.Certificate{}, "", err
	}
	if err := renameSynced(newKey, keyPath); err != nil {
		os.Remove(certPath) // a certificate without its key would stop the next start
		os.Remove(newKey)
		return tls.Certificate{}, "", err
	}
	c, err = tls.LoadX509KeyPair(certPath, keyPath)
	return c, certFingerprint(der), err
}

// pinnedTLS trusts exactly one certificate, identified by fingerprint, or a certificate that the
// pinned one handed over to (handoffLeadsTo).
func pinnedTLS(fingerprint string) *tls.Config {
	want := strings.ToLower(fingerprint)
	return &tls.Config{
		InsecureSkipVerify: true, // replaced by the pin check below
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("the server showed no certificate: check that the address is an Outpost controller")
			}
			if certFingerprint(raw[0]) != want && !handoffLeadsTo(want, raw) {
				return fmt.Errorf("controller certificate fingerprint mismatch (got %s); if you replaced the controller's certificate, run: outpost repin --fingerprint %s", certFingerprint(raw[0]), certFingerprint(raw[0]))
			}
			return nil
		},
		MinVersion: tls.VersionTLS12,
	}
}

// ---- Certificate handoff ----
//
// A node pins the controller's certificate by fingerprint. When the certificate is replaced, a node
// that was offline would be locked out until someone ran `outpost repin` on it. So at a swap the
// controller signs a small certificate with the OLD key whose common name is handoffPrefix plus the
// NEW fingerprint, and sends the old certificate and that handoff after its normal chain, until every
// node has saved the new pin. A client that pins the old certificate checks the old certificate by
// its fingerprint, the handoff by the old certificate's key, and the served certificate by the
// fingerprint the handoff names. Only the holder of the pinned key can make a handoff, and that
// holder could already answer as the controller, so the pin is not weakened. Browsers and other
// clients ignore the extra certificates.

const (
	handoffPrefix = "outpost-handoff:"
	maxHandoffs   = 4 // swaps kept, so a node may miss up to this many in a row
)

func handoffPath(dir string) string { return filepath.Join(dir, "tls_handoff.pem") }

// handoffTarget is the fingerprint a handoff certificate names, or "" when c is not one.
func handoffTarget(c *x509.Certificate) string {
	fp, ok := strings.CutPrefix(c.Subject.CommonName, handoffPrefix)
	if !ok || len(fp) != 64 {
		return ""
	}
	return fp
}

// makeHandoff signs "the certificate with fingerprint newFP replaces me" with the old certificate's key.
func makeHandoff(oldDER []byte, oldKey crypto.Signer, newFP string) ([]byte, error) {
	old, err := x509.ParseCertificate(oldDER)
	if err != nil {
		return nil, err
	}
	from, to := transfer.CertDates(time.Now())
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: handoffPrefix + strings.ToLower(newFP)},
		NotBefore:    from,
		NotAfter:     to,
	}
	return x509.CreateCertificate(rand.Reader, tmpl, old, oldKey.Public(), oldKey)
}

// handoffLeadsTo reports whether the certificates sent after the server's own (raw[1:]) prove that
// the certificate pinned as want handed over, in one or more steps, to the one being served (raw[0]).
func handoffLeadsTo(want string, raw [][]byte) bool {
	if len(raw) < 3 || len(raw) > 32 {
		return false
	}
	leaf := certFingerprint(raw[0])
	byFP := map[string]*x509.Certificate{}
	var handoffs []*x509.Certificate
	for _, der := range raw[1:] {
		c, err := x509.ParseCertificate(der)
		if err != nil {
			continue
		}
		if handoffTarget(c) != "" {
			handoffs = append(handoffs, c)
		} else {
			byFP[certFingerprint(der)] = c
		}
	}
	seen := map[string]bool{}
	todo := []string{want}
	for len(todo) > 0 {
		cur := todo[0]
		todo = todo[1:]
		old := byFP[cur] // trusted because its fingerprint is the pin, or was named by a checked handoff
		if seen[cur] || old == nil {
			continue
		}
		seen[cur] = true
		for _, h := range handoffs {
			if old.CheckSignature(h.SignatureAlgorithm, h.RawTBSCertificate, h.Signature) != nil {
				continue
			}
			next := handoffTarget(h)
			if next == leaf {
				return true
			}
			todo = append(todo, next)
		}
	}
	return false
}

// splitHandoff separates a served chain into the certificate's own chain and the handoff material
// after it (pairs of an old certificate and the handoff it signed).
func splitHandoff(chain [][]byte) (base, extras [][]byte) {
	for i := 2; i < len(chain); i++ {
		if c, err := x509.ParseCertificate(chain[i]); err == nil && handoffTarget(c) != "" {
			return chain[:i-1], chain[i-1:]
		}
	}
	return chain, nil
}

// loadHandoff reads the handoff material saved by the last swap, if any is still being served.
func loadHandoff(dir string) [][]byte {
	b, err := os.ReadFile(handoffPath(dir))
	if err != nil {
		return nil
	}
	var out [][]byte
	for {
		var blk *pem.Block
		if blk, b = pem.Decode(b); blk == nil {
			break
		}
		if blk.Type == "CERTIFICATE" {
			out = append(out, blk.Bytes)
		}
	}
	if len(out)%2 != 0 || len(out) > 2*maxHandoffs {
		return nil // not something a swap wrote
	}
	return out
}

func localIPs() []net.IP {
	var out []net.IP
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
				out = append(out, ipn.IP)
			}
		}
	}
	return out
}
