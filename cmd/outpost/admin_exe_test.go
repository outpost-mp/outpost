package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestExeUpdateFor(t *testing.T) {
	for _, have := range []string{"1.5.10", "1.5.11", "1.6.0-dev.3"} {
		if u := exeUpdateFor(have, "1.5.10", "linux", "amd64", true); u != nil {
			t.Errorf("installed %s, running 1.5.10: got %+v, want no update", have, u)
		}
	}
	for _, have := range []string{"", "1.5.9", "1.5.10-dev.4"} {
		u := exeUpdateFor(have, "1.5.10", "linux", "amd64", true)
		if u == nil || u.Have != have || !u.Fetches {
			t.Fatalf("installed %q: got %+v", have, u)
		}
		want := "(cd ~ && curl -fsSLO https://github.com/outpost-mp/outpost/releases/download/v1.5.10/outpost-linux-amd64 && " +
			"curl -fsSL https://github.com/outpost-mp/outpost/releases/download/v1.5.10/SHA256SUMS | grep ' outpost-linux-amd64$' | sha256sum -c - && " +
			"sudo install -m 755 outpost-linux-amd64 /usr/local/bin/outpost)"
		if u.Cmd != want {
			t.Errorf("command\n got %s\nwant %s", u.Cmd, want)
		}
	}
	mac := exeUpdateFor("", "1.5.10", "darwin", "arm64", true)
	if !strings.Contains(mac.Cmd, "shasum -a 256 -c -") || !strings.Contains(mac.Cmd, "mkdir -p /usr/local/bin") {
		t.Errorf("Mac command: %s", mac.Cmd)
	}
	own := exeUpdateFor("1.5.9", "1.5.10", "linux", "arm64", false)
	if own.Fetches || strings.Contains(own.Cmd, "github.com") || own.File != "outpost-linux-arm64" {
		t.Errorf("another update source: %+v", own)
	}
}

func TestInstalledVersionIsReadAgainWhenTheProgramChanges(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	p := filepath.Join(t.TempDir(), "outpost")
	var v versionCache
	if got := v.read(p); got != "" {
		t.Fatalf("missing program: %q", got)
	}
	os.WriteFile(p, []byte("not a program"), 0o755)
	if got := v.read(p); got != "" {
		t.Fatalf("not a program: %q", got)
	}
	if err := copyFile(self, p, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := v.read(p); got != Version {
		t.Fatalf("after installing: %q, want %s", got, Version)
	}
	v.version = "kept"
	if got := v.read(p); got != "kept" {
		t.Fatalf("an unchanged program was read again: %q", got)
	}
	os.Chtimes(p, time.Now(), time.Now().Add(time.Hour))
	if got := v.read(p); got != Version {
		t.Fatalf("after a change: %q", got)
	}
}

// The service can write its data folder, so a command that a person runs with sudo must neither be given with the path
// of a copy there nor start one.
func TestAdminCommandsNeverUseTheServicesCopy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no admin commands with sudo")
	}
	c := chatController(t)
	rr := httptest.NewRecorder()
	c.handleShares(rr, httptest.NewRequest("GET", "/api/model-shares", nil))
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"exe":"/usr/local/bin/outpost"`) || strings.Contains(rr.Body.String(), c.dataDir) {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	// Only the services and the tray, which run with the rights of the copy's owner, may switch to a newer copy, and a
	// command typed without sudo (typedCommand; TestRootNeverPassesACommandOn).
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if m := regexp.MustCompile(`(?i)(switchTo\w*|execTo|selectTarget|newestCopy)\(`).FindString(string(src)); m != "" {
		t.Errorf("main.go calls %s: a command would start a copy from the data folder", m)
	}
}
