package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// CC-1: secret.key is created only when it does not exist. A file that is there but unusable is never
// replaced: a new key could read none of the stored secrets.
func TestSecretKeyIsNeverReplaced(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	p := filepath.Join(c.dataDir, "secret.key")
	if err := checkSecretKey(c.dataDir); err != nil {
		t.Fatalf("a first start with no key file: %v", err)
	}
	enc, err := c.encrypt("token")
	if err != nil {
		t.Fatal(err)
	}
	good, _ := os.ReadFile(p)
	if len(good) != 32 {
		t.Fatalf("key file is %d bytes", len(good))
	}
	if s, err := c.decrypt(enc); err != nil || s != "token" {
		t.Fatalf("decrypt %q %v", s, err)
	}

	// Wrong length, such as a hand-restored copy with a newline at the end.
	bad := append(append([]byte{}, good...), '\n')
	os.WriteFile(p, bad, 0o600)
	if _, err := c.decrypt(enc); err == nil || !strings.Contains(err.Error(), p) {
		t.Fatalf("decrypt with a 33-byte key file: %v", err)
	}
	if _, err := c.encrypt("x"); err == nil {
		t.Fatal("encrypt made a value with a damaged key file")
	}
	if err := checkSecretKey(c.dataDir); err == nil || !strings.Contains(err.Error(), p) {
		t.Fatalf("start-up check: %v", err)
	}
	if b, _ := os.ReadFile(p); !bytes.Equal(b, bad) {
		t.Fatal("the damaged key file was changed")
	}

	// A read error that is not "no such file": the path is a folder.
	os.Remove(p)
	os.Mkdir(p, 0o700)
	if _, err := c.decrypt(enc); err == nil || !strings.Contains(err.Error(), p) {
		t.Fatalf("decrypt with an unreadable key file: %v", err)
	}
	if err := checkSecretKey(c.dataDir); err == nil {
		t.Fatal("start-up check passed with an unreadable key file")
	}
	if st, err := os.Stat(p); err != nil || !st.IsDir() {
		t.Fatal("the unreadable key file was replaced")
	}
}

// Two first saves at the same moment end with one key that reads both values.
func TestSecretKeyCreatedOnce(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	encs := make([]string, 8)
	var wg sync.WaitGroup
	for i := range encs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			encs[i], _ = c.encrypt("v")
		}(i)
	}
	wg.Wait()
	for i, e := range encs {
		if s, err := c.decrypt(e); err != nil || s != "v" {
			t.Fatalf("value %d: %q %v", i, s, err)
		}
	}
}

// CC-3: a certificate is made only when there is none. A pair that does not load is left as it is and
// the controller does not start: a new certificate would cut every node off.
func TestLoadOrCreateCertNeverReplacesAPair(t *testing.T) {
	dir := t.TempDir()
	crt, key := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	_, fp, err := loadOrCreateCert(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, fp2, err := loadOrCreateCert(dir); err != nil || fp2 != fp {
		t.Fatalf("second load: %q %v, want %q", fp2, err, fp)
	}
	goodCrt, _ := os.ReadFile(crt)
	goodKey, _ := os.ReadFile(key)

	// A damaged key beside a good certificate.
	os.WriteFile(key, []byte("garbage"), 0o600)
	if _, _, err := loadOrCreateCert(dir); err == nil || !strings.Contains(err.Error(), crt) || !strings.Contains(err.Error(), key) {
		t.Fatalf("damaged key: %v", err)
	}
	if b, _ := os.ReadFile(crt); !bytes.Equal(b, goodCrt) {
		t.Fatal("tls.crt was replaced")
	}
	if b, _ := os.ReadFile(key); string(b) != "garbage" {
		t.Fatal("tls.key was replaced")
	}

	// One file of the two missing.
	os.Remove(key)
	if _, _, err := loadOrCreateCert(dir); err == nil {
		t.Fatal("a certificate without its key was replaced by a new pair")
	}
	if b, _ := os.ReadFile(crt); !bytes.Equal(b, goodCrt) {
		t.Fatal("tls.crt was replaced")
	}
	os.WriteFile(key, goodKey, 0o600)
	os.Remove(crt)
	if _, _, err := loadOrCreateCert(dir); err == nil {
		t.Fatal("a key without its certificate was replaced by a new pair")
	}
	if b, _ := os.ReadFile(key); !bytes.Equal(b, goodKey) {
		t.Fatal("tls.key was replaced")
	}

	// The pair put back loads with the same fingerprint.
	os.WriteFile(crt, goodCrt, 0o644)
	if _, fp3, err := loadOrCreateCert(dir); err != nil || fp3 != fp {
		t.Fatalf("restored pair: %q %v", fp3, err)
	}
}
