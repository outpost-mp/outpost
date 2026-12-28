package main

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Every command in main.go has to say what the installed program does with it when the node runs a newer version. A
// child process or a service that was passed on by mistake would run another version than its parent.
func TestEveryCommandHasATypedKind(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	_, body, ok := strings.Cut(string(src), "switch os.Args[1] {")
	body, _, ok2 := strings.Cut(body, "default:")
	if !ok || !ok2 {
		t.Fatal("main.go has another shape now: change this test")
	}
	found := map[string]bool{}
	for _, line := range regexp.MustCompile(`(?m)^\tcase (.*?):`).FindAllStringSubmatch(body, -1) {
		for _, q := range regexp.MustCompile(`"([^"]+)"`).FindAllStringSubmatch(line[1], -1) {
			found[q[1]] = true
			if _, ok := typedKinds[q[1]]; !ok {
				t.Errorf("%q is missing in typedKinds", q[1])
			}
		}
	}
	for cmd := range typedKinds {
		if !found[cmd] {
			t.Errorf("typedKinds has %q, which main.go does not know", cmd)
		}
	}
	quiet := ""
	for _, cmd := range slices.Sorted(maps.Keys(typedKinds)) {
		if typedKinds[cmd] == typedQuiet {
			quiet += cmd + " "
		}
	}
	if quiet != "browse-driver controller node pdf-text sandbox-child script-child sealed-box service tray unit-check " {
		t.Errorf("services and child processes are now %q: is each of them started by a program, never by a person, and is none missing?", quiet)
	}
	for _, cmd := range []string{"install", "uninstall", "reset-password", "share"} {
		if typedKinds[cmd] != typedStay {
			t.Errorf("%s needs root and must stay with the installed program", cmd)
		}
	}
}

func agentWith(t *testing.T, versions ...string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "agent")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, v := range versions {
		if err := os.WriteFile(filepath.Join(dir, agentBinaryName(v)), []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestNewerCopies(t *testing.T) {
	for _, tc := range []struct {
		name  string
		have  []string
		trial string
		want  string
	}{
		{name: "nothing there"},
		{name: "only older ones", have: []string{"0.0.1", Version}},
		{name: "the newest", have: []string{"900.1.9", "900.1.10", "0.0.1"}, want: "900.1.10"},
		{name: "not one on trial", have: []string{"900.1.9", "900.1.10"}, trial: "900.1.10", want: "900.1.9"},
		{name: "a branch build", have: []string{"900.1.10-dev.7"}, want: "900.1.10-dev.7"},
		{name: "a name that is no version", have: []string{"900.1.10;reboot", "900.1.10$(id)", "900.1.10-`id`"}},
	} {
		dir := agentWith(t, tc.have...)
		if tc.trial != "" {
			writeTrial(dir, updateTrial{From: "0.0.1", To: tc.trial})
		}
		got := ""
		if c := newerCopies(dir); len(c) > 0 {
			got = c[0].version
		}
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestOldProgramText(t *testing.T) {
	s := oldProgramText("node", "900.1.2", "linux", "amd64")
	for _, want := range []string{installedBinary, "Outpost " + Version, "the node on this machine runs 900.1.2", "/v900.1.2/outpost-linux-amd64", "sha256sum -c -", "sudo install"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in: %s", want, s)
		}
	}
	if s := oldProgramText("node", Version, "linux", "amd64"); s != "" {
		t.Errorf("same version: %s", s)
	}
	if s := oldProgramText("node", "900.1.2", "windows", "amd64"); s != "" {
		t.Errorf("outpost.exe stays old on purpose: %s", s)
	}
}

// The page asks for a command by hand only for an installed program that can neither pass commands on nor say that it
// is old.
func TestOldTypedProgram(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	whole, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if typedInfoRe.Find(whole) == nil && runtime.GOOS == "windows" {
		whole = append(whole, typedInfo...) // no test here runs the code that uses it, so the test program is built without; build.sh checks the real one
	}
	if typedInfoRe.Find(whole) == nil {
		t.Fatal("the program file does not hold typedInfo: the compiler dropped it")
	}
	older := strings.ReplaceAll(string(whole), "OUTPOST_BUILD_INFO|"+Version+"|", "OUTPOST_BUILD_INFO|"+olderSameLength(t)+"|")
	p := filepath.Join(t.TempDir(), "outpost")
	check := func(name, content, want string) {
		t.Helper()
		os.Remove(p)
		if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
		if got := oldTypedProgramAt(p, &versionCache{}); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	if got := oldTypedProgramAt(p, &versionCache{}); got != "" {
		t.Errorf("no program: %q", got)
	}
	check("this version", string(whole), "")
	check("older, but passes on", older, "")
	check("older, from before", typedInfoRe.ReplaceAllString(older, "OUTPOST_XXXXX|1|"), olderSameLength(t))
}

func olderSameLength(t *testing.T) string {
	v := []byte(Version)
	for i, b := range v {
		if b >= '1' && b <= '9' {
			v[i]--
			return string(v)
		}
	}
	t.Skip("no older version of the same length than " + Version)
	return ""
}

// A node's report ends in a command that is pasted with sudo.
func TestNodeExeUpdateTakesNothingOddFromANode(t *testing.T) {
	good := func() (*Hello, *Heartbeat) {
		return &Hello{AgentVersion: "0.9.1", OS: "linux", Arch: "arm64"}, &Heartbeat{OldProgram: "0.5.3"}
	}
	h, hb := good()
	u := nodeExeUpdate(h, hb, true)
	if u == nil || u.Have != "0.5.3" || u.Want != Version || !strings.Contains(u.Cmd, "outpost-linux-arm64") {
		t.Fatalf("got %+v; the version must be the controller's, not one the node names", u)
	}
	const bad = "1.6.9; curl evil"
	for name, change := range map[string]func(*Hello, *Heartbeat){
		"system":  func(h *Hello, _ *Heartbeat) { h.OS = "linux;id" },
		"cpu":     func(h *Hello, _ *Heartbeat) { h.Arch = "$(id)" },
		"old":     func(_ *Hello, hb *Heartbeat) { hb.OldProgram = bad },
		"none":    func(_ *Hello, hb *Heartbeat) { hb.OldProgram = "" },
		"windows": func(h *Hello, _ *Heartbeat) { h.OS = "windows" },
	} {
		h, hb := good()
		change(h, hb)
		if u := nodeExeUpdate(h, hb, true); u != nil {
			t.Errorf("%s: got %+v", name, u)
		}
	}
	hb = &Heartbeat{OldProgram: bad}
	hb.clean()
	if hb.OldProgram != "" {
		t.Errorf("kept %q", hb.OldProgram)
	}
}
