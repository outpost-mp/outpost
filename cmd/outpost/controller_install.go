package main

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// One-paste install. The Add node dialog shows a command such as
//
//	curl -fsSk --pinnedpubkey sha256//... 'https://CONTROLLER/install.sh?t=CODE' | sh
//
// The script (Windows: a PowerShell command, psCommand) finds the machine's platform,
// downloads the matching binary from this controller, checks its SHA-256 and
// runs the normal `install node --join CODE`. Everything is served only to a
// holder of an unused, unexpired join code, and only to LAN addresses unless the
// controller was started with --setup-allow-from. The transport is pinned to this
// controller's own certificate (curl --pinnedpubkey, or a fingerprint check in
// PowerShell), so no CA and no -k trust-on-first-use is involved.

// spkiPin is the base64 SHA-256 of the certificate's public key, the format
// curl's --pinnedpubkey wants.
func (c *Controller) spkiPin() string {
	c.mu.Lock()
	cert := c.cert
	c.mu.Unlock()
	if len(cert.Certificate) == 0 {
		return ""
	}
	x, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return ""
	}
	s := sha256.Sum256(x.RawSubjectPublicKeyInfo)
	return base64.StdEncoding.EncodeToString(s[:])
}

// installAuth checks the join code in ?t= and the caller's address. It writes the
// error and returns false when the request must not be served.
func (c *Controller) installAuth(w http.ResponseWriter, r *http.Request) (code string, ok bool) {
	if !c.setupAllowed(clientIP(r)) {
		http.Error(w, "install downloads are limited to local network addresses", http.StatusForbidden)
		return "", false
	}
	code = r.URL.Query().Get("t")
	raw, err := base64.RawURLEncoding.DecodeString(code)
	var jt JoinToken
	if err != nil || json.Unmarshal(raw, &jt) != nil || jt.Secret == "" {
		http.Error(w, "bad install code", http.StatusUnauthorized)
		return "", false
	}
	c.mu.Lock()
	exp, valid := c.tokens[jt.Secret]
	c.mu.Unlock()
	if !valid || time.Now().After(exp) {
		http.Error(w, "this install code has expired or was already used; make a new one in the controller's Add node dialog", http.StatusUnauthorized)
		return "", false
	}
	return code, true
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (c *Controller) handleInstallScript(w http.ResponseWriter, r *http.Request) {
	code, ok := c.installAuth(w, r)
	if !ok {
		return
	}
	base := c.advertise
	pin := c.spkiPin()
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, installShellScript(base, pin, code))
}

func installShellScript(base, pin, code string) string {
	q := url.QueryEscape(code)
	return `#!/bin/sh
# Outpost node installer, served by your own controller.
set -eu
BASE=` + shellQuote(base) + `
PIN=` + shellQuote(pin) + `
CODE=` + shellQuote(code) + `
os=$(uname -s | tr 'A-Z' 'a-z')
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) echo "Unsupported CPU: $(uname -m)" >&2; exit 1 ;;
esac
case "$os" in linux|darwin) ;; *) echo "Unsupported system: $os (Windows uses the PowerShell command)" >&2; exit 1 ;; esac
platform="$os-$arch"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fetch() { curl -fsSk --pinnedpubkey "sha256//$PIN" "$1" -o "$2"; }
echo "Downloading Outpost for $platform from $BASE ..."
fetch "$BASE/install/sha256/$platform?t=` + q + `" "$tmp/sum" || { echo "The controller has no release for $platform. Upload it in Details of the update bar on the Nodes page." >&2; exit 1; }
want=$(cat "$tmp/sum")
fetch "$BASE/install/bin/$platform?t=` + q + `" "$tmp/outpost"
if command -v sha256sum >/dev/null 2>&1; then got=$(sha256sum "$tmp/outpost" | cut -d' ' -f1); else got=$(shasum -a 256 "$tmp/outpost" | cut -d' ' -f1); fi
if [ "$got" != "$want" ]; then echo "Checksum mismatch; not installing." >&2; exit 1; fi
chmod +x "$tmp/outpost"
if [ "$(id -u)" != 0 ]; then
  sudo "$tmp/outpost" install node --join "$CODE"
else
  "$tmp/outpost" install node --join "$CODE"
fi
`
}

func (c *Controller) handleInstallPS(w http.ResponseWriter, r *http.Request) {
	code, ok := c.installAuth(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, installPowerShell(c.advertise, c.fingerprintNow(), code))
}

func installPowerShell(base, fp, code string) string {
	q := url.QueryEscape(code)
	return `# Outpost node installer, served by your own controller. Run in an Administrator PowerShell.
$ErrorActionPreference = 'Stop'
$base = '` + base + `'
$fp = '` + fp + `'
$code = '` + code + `'
if (-not ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) { throw 'Open PowerShell as Administrator and paste the command again.' }
$arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' } else { 'amd64' }
$platform = "windows-$arch"
$tmp = Join-Path $env:TEMP ('outpost-install-' + [guid]::NewGuid())
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
  $wc = New-Object System.Net.WebClient
  Write-Host "Downloading Outpost for $platform from $base ..."
  $want = $wc.DownloadString("$base/install/sha256/$platform?t=` + q + `").Trim()
  $exe = Join-Path $tmp 'outpost.exe'
  $wc.DownloadFile("$base/install/bin/$platform?t=` + q + `", $exe)
  $got = (Get-FileHash $exe -Algorithm SHA256).Hash.ToLower()
  if ($got -ne $want) { throw 'Checksum mismatch; not installing.' }
  & $exe install node --join $code
} finally { Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue }
`
}

// psQuote quotes s for a single-quoted PowerShell string.
func psQuote(s string) string {
	// PowerShell also ends a single-quoted string at the curly quotes U+2018 to U+201B.
	for _, q := range []string{"'", "\u2018", "\u2019", "\u201a", "\u201b"} {
		s = strings.ReplaceAll(s, q, q+q)
	}
	return "'" + s + "'"
}

// psFetchType is a small C# helper for psCommand: an HTTPS GET pinned to the
// controller's certificate by SHA-256 fingerprint of the raw certificate (the
// same fingerprint nodes pin). It uses HttpClient, which works on Windows
// PowerShell 5.1 (.NET Framework 4.7.1 or later) and PowerShell 7, where the old
// ServicePointManager callback no longer compiles. It changes no global state.
// Windows PowerShell 5.1 needs System.Net.Http referenced by path; PowerShell 7
// must not be given references, or it drops its defaults.
const psFetchType = `using System;using System.Net.Http;using System.Security.Cryptography;` +
	`public static class OutpostFetch1{public static byte[] Get(string u,string f){bool bad=false;` +
	`var h=new HttpClientHandler();h.SslProtocols=System.Security.Authentication.SslProtocols.Tls12;h.ServerCertificateCustomValidationCallback=(m,c,ch,e)=>{bool ok=c!=null&&BitConverter.ToString(SHA256.Create().ComputeHash(c.RawData)).Replace("-","").ToLower()==f;if(!ok)bad=true;return ok;};` +
	`using(var w=new HttpClient(h)){w.Timeout=TimeSpan.FromMinutes(30);HttpResponseMessage r;` +
	`try{r=w.GetAsync(u).GetAwaiter().GetResult();}catch(HttpRequestException x){if(bad)throw new Exception("The controller certificate does not match this command. Make a new code in the Add node dialog and copy the command again.");throw new Exception("Could not reach the controller: "+x.Message);}` +
	`if(!r.IsSuccessStatusCode)throw new Exception(r.Content.ReadAsStringAsync().GetAwaiter().GetResult().Trim());` +
	`return r.Content.ReadAsByteArrayAsync().GetAwaiter().GetResult();}}}`

// psCommand is the paste for an Administrator PowerShell. It is written so that
// it does not look like a ClickFix attack to browser add-ons such as uBlock
// Origin, whose clipboard filter flags commands that start "powershell" with
// -ExecutionPolicy Bypass, -NoProfile or -WindowStyle Hidden, or that use iex,
// Invoke-Expression, DownloadString or Invoke-WebRequest (the test
// TestInstallCommandsNotClickFix holds those shapes). That is also what it does:
// it runs no downloaded script text at all. It downloads, over a pinned
// connection, the expected SHA-256 of outpost.exe and then the exe, checks the
// hash and runs the exe's own installer. Everything is inside & { } so the
// user's session keeps no variables, only the small OutpostFetch1 type (bump
// the number whenever psFetchType changes, so an open session does not reuse an
// older definition).
func psCommand(base, fp, code string) string {
	return `& { $ErrorActionPreference='Stop'; ` +
		`if (-not ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) { throw 'Open PowerShell as Administrator and paste the command again.' }; ` +
		`Add-Type -AssemblyName System.Net.Http; ` +
		`if (-not ('OutpostFetch1' -as [type])) { $r=@{}; if ($PSVersionTable.PSEdition -ne 'Core') { $r.ReferencedAssemblies=[Net.Http.HttpClient].Assembly.Location }; try { Add-Type @r -TypeDefinition '` + psFetchType + `' } catch { throw 'This PC needs .NET Framework 4.7.1 or later (or PowerShell 7) for this command. Use Other ways in the Add node dialog to download Outpost instead.' } }; ` +
		`$f=` + psQuote(strings.ToLower(fp)) + `; $b=` + psQuote(base) + `; $t=` + psQuote(code) + `; $q=[uri]::EscapeDataString($t); ` +
		`$exe=Join-Path $env:TEMP ('outpost-'+[guid]::NewGuid()+'.exe'); ` +
		`try { Write-Host 'Downloading Outpost from this controller ...'; ` +
		`$want=[Text.Encoding]::UTF8.GetString([OutpostFetch1]::Get("$b/install/sha256/windows-amd64?t=$q",$f)).Trim(); ` +
		`[IO.File]::WriteAllBytes($exe,[OutpostFetch1]::Get("$b/install/bin/windows-amd64?t=$q",$f)); ` +
		`if ((Get-FileHash $exe -Algorithm SHA256).Hash -ne $want) { throw 'Checksum mismatch; not installing.' }; ` +
		`& $exe install node --join $t } ` +
		`finally { Remove-Item $exe -Force -ErrorAction SilentlyContinue } }`
}

// The old Windows one-liner (powershell -ExecutionPolicy Bypass ... iex
// DownloadString install.ps1) matched those filters; /install.ps1 is still
// served so a copy made before the update works for its last hour, and for
// people who prefer to read the script first.

func (c *Controller) handleInstallSum(w http.ResponseWriter, r *http.Request) {
	if _, ok := c.installAuth(w, r); !ok {
		return
	}
	p := r.PathValue("platform")
	rel, _ := c.addNodeBuild(p)
	if rel == nil {
		http.Error(w, "no release uploaded for "+p, http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	fmt.Fprint(w, rel.SHA256)
}

func (c *Controller) handleInstallBin(w http.ResponseWriter, r *http.Request) {
	if _, ok := c.installAuth(w, r); !ok {
		return
	}
	p := r.PathValue("platform")
	rel, path := c.addNodeBuild(p)
	if rel == nil {
		http.Error(w, "no release uploaded for "+p, http.StatusNotFound)
		return
	}
	name := "outpost-" + p // the name the Add node dialog's commands expect
	if strings.HasPrefix(p, "windows-") {
		name += ".exe"
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	http.ServeFile(w, r, path)
}

func (c *Controller) installRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /install.sh", c.handleInstallScript)
	mux.HandleFunc("GET /install.ps1", c.handleInstallPS)
	mux.HandleFunc("GET /install/sha256/{platform}", c.handleInstallSum)
	mux.HandleFunc("GET /install/bin/{platform}", c.handleInstallBin)
}

// installCommands are the pasteable one-liners for the Add node dialog.
func (c *Controller) installCommands(code string) map[string]string {
	base := c.advertise
	return map[string]string{
		"curl_unix": "curl -fsSk --pinnedpubkey 'sha256//" + c.spkiPin() + "' '" + base + "/install.sh?t=" + url.QueryEscape(code) + "' | sh",
		"curl_win":  psCommand(base, c.fingerprintNow(), code),
	}
}

// releasePlatforms lists the platforms that have an uploaded binary, so the
// dialog can say which one-paste commands will work.
func (c *Controller) releasePlatforms() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, 0, len(c.releases))
	for p := range c.releases {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func encodeJoinToken(url, fp, secret string) string {
	b, _ := json.Marshal(JoinToken{URL: url, Fingerprint: fp, Secret: secret})
	return base64.RawURLEncoding.EncodeToString(b)
}
