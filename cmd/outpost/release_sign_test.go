package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
)

// A signature made by .github/sign-sums.sh (OpenSSL) with a throwaway key:
// the workflow's output must verify with Go's ed25519.
func TestVerifySumsAcceptsTheWorkflowsSignature(t *testing.T) {
	const (
		pub  = "8/seBUDod2ZTPBfMm5vSMn0cNJ+beezXlyemYsBjRVc="
		sig  = "OQewKnVuZ99q6sCZbbEzSGRJF3IqE3wuOVVvryM7ZnebJ21VEeNwi2j7cvNUoGaz6xIPvimvIpYzLxIRn0G/Bg=="
		sums = "abc  outpost-linux-amd64\n"
	)
	if err := verifySums([]byte(sums), []byte(sig+"\n"), pub); err != nil {
		t.Fatal(err)
	}
	if err := verifySums([]byte(sums+"x"), []byte(sig), pub); err == nil {
		t.Fatal("accepted changed checksums")
	}
	for _, bad := range []string{"", "not base64!", base64.StdEncoding.EncodeToString([]byte("short"))} {
		if err := verifySums([]byte(sums), []byte(bad), pub); err == nil {
			t.Fatalf("accepted signature %q", bad)
		}
	}
	if err := verifySums([]byte(sums), []byte(sig), "AAAA"); err == nil {
		t.Fatal("accepted a broken built-in key")
	}
}

func TestSumsSigRequiredOnlyForTheDefaultStableChannel(t *testing.T) {
	old := releaseSigningKey
	defer func() { releaseSigningKey = old }()
	other := updSource{Kind: kindGitHub, Scheme: "https", Host: "github.com", Path: "someone/fork"}
	releaseSigningKey = ""
	if sumsSigRequired(defaultSource(), "") {
		t.Fatal("no key built in: nothing to check")
	}
	releaseSigningKey = "x"
	if !sumsSigRequired(defaultSource(), "") {
		t.Fatal("default repository, stable channel: signature required")
	}
	if sumsSigRequired(other, "") || sumsSigRequired(defaultSource(), "dev") {
		t.Fatal("the owner's own repository and branch builds are not checked")
	}
}

// signedStub is ghStub with a choice of signature: "good", "bad" (signed by
// another key), or "" for none.
func signedStub(t *testing.T, priv ed25519.PrivateKey, kind string) *httptest.Server {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin, _ := relabelTestBinary(exe)
	sum := sha256.Sum256(bin)
	name := releaseFileName(thisPlatform())
	sums := []byte(hex.EncodeToString(sum[:]) + "  " + name + "\n")
	sigAsset := ""
	mux := http.NewServeMux()
	var srv *httptest.Server
	switch kind {
	case "bad":
		_, priv, _ = ed25519.GenerateKey(nil)
		fallthrough
	case "good":
		sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, sums))
		mux.HandleFunc("/dl/SHA256SUMS.sig", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(sig)) })
		sigAsset = `,{"name":"SHA256SUMS.sig","browser_download_url":"%[1]s/dl/SHA256SUMS.sig"}`
	}
	mux.HandleFunc("/repos/"+ghDefaultRepo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"tag_name":"v99.0.0","assets":[{"name":"SHA256SUMS","browser_download_url":"%[1]s/dl/SHA256SUMS"},{"name":%[2]q,"browser_download_url":"%[1]s/dl/bin"}`+sigAsset+`]}`, srv.URL, name)
	})
	mux.HandleFunc("/dl/SHA256SUMS", func(w http.ResponseWriter, r *http.Request) { w.Write(sums) })
	mux.HandleFunc("/dl/bin", func(w http.ResponseWriter, r *http.Request) { w.Write(bin) })
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestCheckGitHubWantsASignedRelease(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses the test binary as an ELF")
	}
	pub, priv, _ := ed25519.GenerateKey(nil)
	old := releaseSigningKey
	releaseSigningKey = base64.StdEncoding.EncodeToString(pub)
	defer func() { releaseSigningKey = old }()
	for _, tc := range []struct{ kind, wantErr string }{
		{"", "has no SHA256SUMS.sig"},
		{"bad", "does not match SHA256SUMS"},
		{"good", ""},
	} {
		srv := signedStub(t, priv, tc.kind)
		t.Setenv("OUTPOST_GITHUB_API", srv.URL)
		c := &Controller{dataDir: t.TempDir(), releases: map[string]*Release{}, nodes: map[string]*NodeRec{}}
		_, err := c.checkGitHub(context.Background())
		if tc.wantErr == "" {
			if err != nil || c.releases[thisPlatform()] == nil {
				t.Fatalf("signed release refused: %v", err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Fatalf("signature %q: err = %v, want %q", tc.kind, err, tc.wantErr)
		}
		if len(c.releases) != 0 {
			t.Fatalf("signature %q: stored an unverified release", tc.kind)
		}
	}
}

// Compatible llama.cpp builds must be listed in the release's signed SHA256SUMS.
func TestCompatBuildNeedsSignedChecksums(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	old := releaseSigningKey
	releaseSigningKey = base64.StdEncoding.EncodeToString(pub)
	defer func() { releaseSigningKey = old }()
	const name = "llama-b1-bin-ubuntu22-arm64.tar.gz"
	archive := "archive bytes"
	h := sha256.Sum256([]byte(archive))
	sum := hex.EncodeToString(h[:])
	sums := sum + "  " + name + "\n"
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(sums)))
	files := map[string]string{"SHA256SUMS": sums, "SHA256SUMS.sig": sig}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v, ok := files[strings.TrimPrefix(r.URL.Path, "/"+ghDefaultRepo+"/releases/download/llama-compat-b1/")]; ok {
			fmt.Fprint(w, v)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	mk := func(withSig bool) []ghRelease {
		base := srv.URL + "/" + ghDefaultRepo + "/releases/download/llama-compat-b1/"
		as := []struct {
			Name   string `json:"name"`
			Size   int64  `json:"size"`
			URL    string `json:"browser_download_url"`
			Digest string `json:"digest"`
		}{{Name: name, URL: base + name}, {Name: "SHA256SUMS", URL: base + "SHA256SUMS"}}
		if withSig {
			as = append(as, as[1])
			as[2].Name = "SHA256SUMS.sig"
			as[2].URL = base + "SHA256SUMS.sig"
		}
		return []ghRelease{{TagName: "b1", Assets: as}}
	}
	ctx := context.Background()
	if err := verifyCompatSigned(ctx, mk(true), "linux-arm64-cpu-compat", "b1", name, sum); err != nil {
		t.Fatalf("a signed build was refused: %v", err)
	}
	if err := verifyCompatSigned(ctx, mk(false), "linux-arm64-cpu-compat", "b1", name, sum); err == nil {
		t.Fatal("a build without SHA256SUMS.sig was accepted")
	}
	if err := verifyCompatSigned(ctx, mk(true), "linux-arm64-cpu-compat", "b1", name, "00"+sum[2:]); err == nil {
		t.Fatal("a changed archive was accepted")
	}
	files["SHA256SUMS"] = sums + "x\n" // signature no longer matches
	if err := verifyCompatSigned(ctx, mk(true), "linux-arm64-cpu-compat", "b1", name, sum); err == nil {
		t.Fatal("changed checksums were accepted")
	}
	// Upstream builds and another repository are not checked.
	if err := verifyCompatSigned(ctx, mk(false), "linux-arm64-cpu", "b1", name, sum); err != nil {
		t.Fatalf("an upstream build was checked: %v", err)
	}
	t.Setenv("OUTPOST_COMPAT_REPO", "someone/fork")
	if err := verifyCompatSigned(ctx, mk(false), "linux-arm64-cpu-compat", "b1", name, sum); err != nil {
		t.Fatalf("a chosen compat repository was checked: %v", err)
	}
}
