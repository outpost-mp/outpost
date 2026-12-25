package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

func installTestController(t *testing.T) (*Controller, string) {
	c := authTestController(t)
	cert, fp, err := loadOrCreateCert(c.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	c.cert, c.fingerprint = cert, fp
	c.advertise = "https://192.0.2.10:8443"
	c.joinCodes = map[string]joinCode{"sekrit": {Expires: time.Now().Add(time.Hour)}}
	c.releases = map[string]*Release{}
	body := []byte("#!/bin/true\n")
	c.releases["linux-amd64"] = &Release{Platform: "linux-amd64", SHA256: "abc123", Version: Version}
	if err := os.MkdirAll(c.releasesDir()+"/linux-amd64", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.releasePath("linux-amd64"), body, 0o755); err != nil {
		t.Fatal(err)
	}
	return c, c.installCommands(mustToken(c, "sekrit"))["curl_unix"]
}

func mustToken(c *Controller, secret string) string {
	return encodeJoinToken(c.advertise, c.fingerprint, secret)
}

func installGet(c *Controller, path, remote string) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	c.installRoutes(mux)
	r := httptest.NewRequest("GET", path, nil)
	r.RemoteAddr = remote + ":5000"
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func TestInstallEndpoints(t *testing.T) {
	c, cmd := installTestController(t)
	if !strings.Contains(cmd, "--pinnedpubkey 'sha256//") || !strings.HasSuffix(cmd, "| sh") {
		t.Fatalf("bad command: %s", cmd)
	}
	tok := mustToken(c, "sekrit")
	w := installGet(c, "/install.sh?t="+tok, "192.168.1.50")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "install node --join") {
		t.Fatalf("script: %d %s", w.Code, w.Body.String())
	}
	if w := installGet(c, "/install/sha256/linux-amd64?t="+tok, "192.168.1.50"); w.Code != 200 || w.Body.String() != "abc123" {
		t.Fatalf("sum: %d %s", w.Code, w.Body.String())
	}
	if w := installGet(c, "/install/bin/linux-amd64?t="+tok, "192.168.1.50"); w.Code != 200 || !strings.HasPrefix(w.Body.String(), "#!") {
		t.Fatalf("bin: %d", w.Code)
	}
	missing := "darwin-arm64"
	if missing == thisPlatform() {
		missing = "darwin-amd64" // the controller hands out its own program for its own platform
	}
	if w := installGet(c, "/install/bin/"+missing+"?t="+tok, "192.168.1.50"); w.Code != 404 {
		t.Fatalf("missing release should 404, got %d", w.Code)
	}
	if w := installGet(c, "/install.ps1?t="+tok, "192.168.1.50"); w.Code != 200 || !strings.HasSuffix(strings.TrimSpace(w.Body.String()), psCommand(c.advertise, c.fingerprintNow(), tok)) {
		t.Fatalf("ps1: %d", w.Code)
	}
	// Wrong code, public address, and expired code are refused.
	if w := installGet(c, "/install.sh?t="+mustToken(c, "other"), "192.168.1.50"); w.Code != 401 {
		t.Fatalf("wrong code: %d", w.Code)
	}
	if w := installGet(c, "/install.sh?t="+tok, "203.0.113.9"); w.Code != 403 {
		t.Fatalf("public address: %d", w.Code)
	}
	c.joinCodes["sekrit"] = joinCode{Expires: time.Now().Add(-time.Minute)}
	if w := installGet(c, "/install.sh?t="+tok, "192.168.1.50"); w.Code != 401 {
		t.Fatalf("expired: %d", w.Code)
	}
	c.joinCodes["sekrit"] = joinCode{Expires: time.Now().Add(time.Minute), Used: time.Now()}
	if w := installGet(c, "/install.sh?t="+tok, "192.168.1.50"); w.Code != 401 {
		t.Fatalf("used: %d", w.Code)
	}
}

// clickFixShapes are the command shapes that ClickFix clipboard filters flag
// (uBlock Origin's prevent-clipboard-write rule in uAssets
// filters/filters-general.txt, checked 2026-12-13, plus a margin). Copying a
// command that matches one makes uBlock Origin block the copy and warn "potential
// ClickFix attack", so the Add node commands must match none of them.
var clickFixShapes = []string{
	`(?m)(^|\\)powershell(\.exe)?\b`, // the filter's PowerShell rules all need the command to start with it
	`(?m)^cmd(\.exe)? `,
	`\biex\b`, `Invoke-Expression`, `Invoke-WebRequest`, `-UseBasicParsing`, `\birm\b`,
	`-e(xecution)?p(olicy)? (b(ypass)?|u(nrestricted)?)\b`, `-w(indowStyle)? h(idden)?\b`, `-NoP\b`, `-enc\b`,
	`base64 -d`, `(?m)^curl -s\b`, `(?m)^wget `, `\bmshta\b`, `\bcertutil\b`, `(?m)^\$url\b`,
	`\| *(bash|zsh)\b`,
}

func TestInstallCommandsNotClickFix(t *testing.T) {
	c, _ := installTestController(t)
	cmds := c.installCommands(mustToken(c, "sekrit"))
	if len(cmds) < 2 {
		t.Fatalf("want both commands, got %v", cmds)
	}
	for name, cmd := range cmds {
		for _, shape := range clickFixShapes {
			if regexp.MustCompile(`(?i)` + shape).MatchString(cmd) {
				t.Errorf("%s matches ClickFix filter shape %q:\n%s", name, shape, cmd)
			}
		}
	}
	// The old one-liner must still be caught by the list, or the list has gone stale.
	old := `powershell -NoProfile -ExecutionPolicy Bypass -Command "iex ((New-Object Net.WebClient).DownloadString('https://192.0.2.1:8443/install.ps1?t=x'))"`
	if !regexp.MustCompile(`(?i)` + clickFixShapes[0]).MatchString(old) {
		t.Fatal("shape list no longer catches the old command")
	}
}

func TestPSCommandPinsAndChecks(t *testing.T) {
	cmd := psCommand("https://192.0.2.1:8443", "ABCDEF", "co'de")
	for _, want := range []string{
		`$f='abcdef'`, // lower case, as the C# side compares
		`$b='https://192.0.2.1:8443'`,
		`$t='co''de'`, // single quotes doubled for PowerShell
		`/install/sha256/windows-amd64?t=$q`,
		`/install/bin/windows-amd64?t=$q`,
		`Get-FileHash $exe -Algorithm SHA256`,
		`install node --join $t`,
		`ServerCertificateCustomValidationCallback`,
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("command lacks %q:\n%s", want, cmd)
		}
	}
	if strings.Contains(psFetchType, "'") {
		t.Error("psFetchType sits in a single-quoted PowerShell string and must not contain a single quote")
	}
	if got := psQuote("a'b\u2019c"); got != "'a''b\u2019\u2019c'" {
		t.Errorf("psQuote = %s", got)
	}
	if strings.Contains(cmd, "\n") {
		t.Error("command must be one line")
	}
}
