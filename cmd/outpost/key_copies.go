package main

// Second copies of the three small files that everything hangs on and that hardly ever change: secret.key (reads every stored
// key and password) and tls.crt with tls.key (every node trusts exactly this certificate). Damaged, they stopped the
// controller until somebody found a backup, and one flipped bit in secret.key was not even noticed: the stored keys
// just no longer worked. The copies lie beside them as .bak with the same rights.

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"

	"outpost/internal/store"
)

// healKeyFiles puts a damaged or missing key file back from its copy and brings the copies up to date. It returns what to say
// about it. It runs before the files are read, and changes nothing it is not sure about.
func healKeyFiles(dir string) []string {
	return append(healSecretKey(dir), healCert(dir)...)
}

func healSecretKey(dir string) []string {
	p := filepath.Join(dir, "secret.key")
	key, err := os.ReadFile(p)
	cp, _ := os.ReadFile(p + ".bak")
	whole := err == nil && len(key) == 32
	secrets := storedSecrets(dir)
	works := whole && (len(secrets) == 0 || opensAny(key, secrets))
	switch {
	case works && len(secrets) == 0 && len(cp) == 32 && !bytes.Equal(key, cp):
		log.Printf("secret.key and secret.key.bak are not the same, and nothing is stored that would tell which is right: both are left as they are")
		return nil
	case works:
		if !bytes.Equal(key, cp) {
			saveCopy(p, key)
		}
		return nil
	case len(cp) == 32 && !bytes.Equal(key, cp) && (len(secrets) == 0 || opensAny(cp, secrets)):
		return putBack("the key for stored passwords", p, cp)
	case whole:
		return []string{"secret.key and the stored keys and passwords (API keys, backup passphrase, connectors) do not fit together, so none of them can be read. Take secret.key from a backup, or enter them again."}
	case errors.Is(err, os.ErrNotExist) && len(secrets) > 0:
		return []string{"secret.key is missing, so the stored keys and passwords (API keys, backup passphrase, connectors) cannot be read. Take it from a backup, or enter them again."}
	}
	return nil // none yet, or damaged with no copy: checkSecretKey says so
}

var encRe = regexp.MustCompile(`_enc":\s*"([A-Za-z0-9+/=]{20,})"`)

// storedSecrets returns some of the encrypted values in the data folder.
func storedSecrets(dir string) [][]byte {
	var out [][]byte
	files, _ := filepath.Glob(filepath.Join(dir, "projects", "*", "project.json"))
	for _, f := range []string{"settings.json", "settings.json.bak", "ssh_servers.json", "http_apis.json", "connectors.json", "messaging.json"} {
		files = append(files, filepath.Join(dir, f))
	}
	for _, f := range files {
		b, _ := os.ReadFile(f)
		for _, m := range encRe.FindAllSubmatch(b, 20) {
			if raw, err := base64.StdEncoding.DecodeString(string(m[1])); err == nil {
				out = append(out, raw)
			}
		}
	}
	return out
}

func opensAny(key []byte, secrets [][]byte) bool {
	blk, err := aes.NewCipher(key)
	if err != nil {
		return false
	}
	gcm, _ := cipher.NewGCM(blk)
	for _, s := range secrets {
		if n := gcm.NonceSize(); len(s) > n {
			if _, err := gcm.Open(nil, s[:n], s[n:], nil); err == nil {
				return true
			}
		}
	}
	return false
}

func healCert(dir string) []string {
	crt, key := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	if certPairOK(crt, key) {
		keepCertCopy(dir)
		return nil
	}
	if _, err := os.Stat(key + ".new"); err == nil || !certPairOK(crt+".bak", key+".bak") {
		return nil // a first start that was cut off, or no copy: loadOrCreateCert knows what to do or say
	}
	var notes []string
	for _, p := range []string{crt, key} {
		cp, _ := os.ReadFile(p + ".bak")
		if b, err := os.ReadFile(p); err != nil || !bytes.Equal(b, cp) {
			notes = append(notes, putBack("the controller's certificate", p, cp)...)
		}
	}
	return notes
}

// certPairOK reports whether the two files are a certificate and its key. A certificate that signed itself, as the one Outpost
// makes, is checked to the last bit: a changed one still loads, and every node would refuse it.
func certPairOK(crt, key string) bool {
	c, err := tls.LoadX509KeyPair(crt, key)
	if err != nil {
		return false
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		return false
	}
	if bytes.Equal(leaf.RawIssuer, leaf.RawSubject) {
		return leaf.CheckSignature(leaf.SignatureAlgorithm, leaf.RawTBSCertificate, leaf.Signature) == nil
	}
	// One issued by an authority whose certificate is in the same file, as the controller's own authority's is
	// (controller_ca.go), can be checked to the last bit too.
	for _, der := range c.Certificate[1:] {
		if up, err := x509.ParseCertificate(der); err == nil && up.IsCA && bytes.Equal(up.RawSubject, leaf.RawIssuer) {
			return leaf.CheckSignatureFrom(up) == nil
		}
	}
	return true
}

// keepCertCopy copies the pair in use. Call it after the pair was replaced, too.
func keepCertCopy(dir string) {
	for _, f := range []string{"tls.crt", "tls.key"} {
		p := filepath.Join(dir, f)
		b, err := os.ReadFile(p)
		if err != nil {
			return
		}
		if cp, err := os.ReadFile(p + ".bak"); err != nil || !bytes.Equal(b, cp) {
			saveCopy(p, b)
		}
	}
}

func saveCopy(p string, b []byte) {
	if err := writeFileAtomic(p+".bak", b, 0o600); err != nil {
		log.Printf("no second copy of %s could be kept: %v", p, explainErr(err))
	}
}

func putBack(what, p string, cp []byte) []string {
	was := "damaged"
	if _, err := os.Lstat(p); errors.Is(err, os.ErrNotExist) {
		was = "missing"
	} else if _, err := store.KeepDamaged(p); err != nil {
		return []string{fmt.Sprintf("%s: %s is damaged and could not be put aside: %s", what, filepath.Base(p), explainErr(err))}
	}
	mode := os.FileMode(0o600)
	if filepath.Ext(p) == ".crt" {
		mode = 0o644
	}
	if err := writeFileAtomic(p, cp, mode); err != nil {
		return []string{fmt.Sprintf("%s: %s was %s and could not be put back from its copy: %s", what, filepath.Base(p), was, explainErr(err))}
	}
	return []string{fmt.Sprintf("%s: %s was %s and was put back from its second copy.", what, filepath.Base(p), was)}
}
