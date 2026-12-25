package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func find(rs []doctorResult, name string) *doctorResult {
	for i := range rs {
		if rs[i].Name == name {
			return &rs[i]
		}
	}
	return nil
}

func TestDoctorController(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"ok":true}`)) }))
	defer srv.Close()
	sum := sha256.Sum256(srv.Certificate().Raw)
	fp := hex.EncodeToString(sum[:])

	rs := doctorController(context.Background(), doctorOpts{Controller: srv.URL, Fingerprint: fp})
	if r := find(rs, "certificate"); r == nil || r.Level != "ok" {
		t.Fatalf("matching fingerprint: %+v", rs)
	}
	if r := find(rs, "clock"); r == nil || r.Level != "ok" {
		t.Fatalf("clock: %+v", rs)
	}
	rs = doctorController(context.Background(), doctorOpts{Controller: srv.URL, Fingerprint: strings.Repeat("0", 64)})
	if r := find(rs, "certificate"); r == nil || r.Level != "bad" || !strings.Contains(r.Fix, "repin") {
		t.Fatalf("wrong fingerprint should fail with a repin hint: %+v", rs)
	}
}

func TestDoctorControllerUnreachable(t *testing.T) {
	rs := doctorController(context.Background(), doctorOpts{Controller: "https://127.0.0.1:1"})
	if len(rs) != 1 || rs[0].Level != "bad" || !strings.Contains(rs[0].Fix, "firewall") {
		t.Fatalf("%+v", rs)
	}
	if rs := doctorController(context.Background(), doctorOpts{Controller: "not a url"}); rs[0].Level != "bad" {
		t.Fatal("bad URL accepted")
	}
}

func TestDoctorFolder(t *testing.T) {
	rs := doctorFolder(t.TempDir())
	if r := find(rs, "data folder"); r == nil || r.Level != "ok" {
		t.Fatalf("%+v", rs)
	}
	// A folder below a plain file can be created on no system (/proc/nope/x could be on Windows).
	file := filepath.Join(t.TempDir(), "file")
	os.WriteFile(file, []byte("x"), 0o600)
	if rs := doctorFolder(filepath.Join(file, "x")); rs[0].Level != "bad" {
		t.Fatalf("unwritable folder: %+v", rs)
	}
}

// A node accepts a certificate that its own vouches for, so doctor must not call that a failure.
func TestDoctorFollowsACertificateHandoff(t *testing.T) {
	was, now, other := newTestCert(t), newTestCert(t), newTestCert(t)
	served := now.cert
	served.Certificate = append(served.Certificate[:1:1], was.cert.Certificate[0], was.handoffTo(t, now.fp))
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{served}}
	srv.StartTLS()
	defer srv.Close()
	for fp, want := range map[string]string{was.fp: "ok", now.fp: "ok", other.fp: "bad"} {
		if r := find(doctorController(context.Background(), doctorOpts{Controller: srv.URL, Fingerprint: fp}), "certificate"); r == nil || r.Level != want {
			t.Errorf("want %s: %+v", want, r)
		}
	}
}

func TestDoctorSaysThatTheDiskIsFull(t *testing.T) {
	old := diskFreeNow.get()
	f := func(string) uint64 { return 0 } // what the system says once only the blocks kept for root are left
	diskFreeNow.p.Store(&f)
	defer diskFreeNow.p.Store(&old)
	if r := find(doctorFolder(t.TempDir()), "free disk"); r == nil || r.Level != "bad" {
		t.Errorf("%+v", r)
	}
}
