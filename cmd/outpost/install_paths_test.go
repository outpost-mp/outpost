package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestInstallDataDirIsAbsolute(t *testing.T) {
	t.Chdir(t.TempDir())
	wd, _ := os.Getwd()
	sep := string(filepath.Separator)
	for given, want := range map[string]string{
		"x/y":                                   filepath.Join(wd, "x", "y"),
		".":                                     wd,
		"":                                      filepath.Join(wd, "usual"),
		wd + sep + "n" + sep:                    filepath.Join(wd, "n"),
		wd + sep + "a" + sep + ".." + sep + "b": filepath.Join(wd, "b"),
	} {
		if got := installDataDir(given, filepath.Join(wd, "usual")); got != want {
			t.Errorf("%q: got %s, want %s", given, got, want)
		}
	}
}

// A unit written with a relative folder was started in /, so that is where such a controller's data is.
func TestKeepInstalledFlagsRelativeData(t *testing.T) {
	unixOnly(t)
	fsf := flag.NewFlagSet("t", flag.ContinueOnError)
	data := fsf.String("data", "/var/lib/outpost/controller", "")
	keepInstalledFlags(fsf, "ExecStart="+installedBinary+" controller --data data/outpost\n")
	if *data != "/data/outpost" {
		t.Errorf("data %q", *data)
	}
}

func TestInstalledNodeIsKept(t *testing.T) {
	unixOnly(t)
	big := filepath.Join(t.TempDir(), "big disk")
	if err := os.Mkdir(big, 0o700); err != nil {
		t.Fatal(err)
	}
	unit := unitText("node", "Outpost node", "anna", "/home/anna", []string{"node", "--data", big})
	if u, d := unitUser(unit), unitNodeData(unit); u != "anna" || d != big {
		t.Errorf("unit: user %q, data %q", u, d)
	}
	if u := unitUser(unitText("node", "", "root", "", []string{"node", "--data", big})); u != "root" {
		t.Errorf("a unit without User= runs as root, got %q", u)
	}
	if d := plistNodeData(launchdDaemonPlist(installedBinary, big+"&co", "/l", "501")); d != big+"&co" {
		t.Errorf("plist: %q", d)
	}
	for name, unit := range map[string]string{
		"no unit":         "",
		"another program": "[Service]\nUser=anna\nExecStart=/opt/start.sh node --data /x\n",
		"a controller's":  "[Service]\nUser=anna\nExecStart=" + installedBinary + " controller --data /x\n",
		"a relative one":  "ExecStart=" + installedBinary + " node --data x/y\n",
	} {
		if d := unitNodeData(unit); d != "" {
			t.Errorf("%s: data %q", name, d)
		}
	}
	if u := unitUser("[Service]\nUser=anna\nExecStart=/opt/start.sh node\n"); u != "" {
		t.Errorf("a unit for another program names %q", u)
	}
	// Edited by hand: more flags, and the = form.
	if d := unitNodeData("ExecStart=" + installedBinary + " node --name x --data=/srv/n/\n"); d != "/srv/n" {
		t.Errorf("edited unit: %q", d)
	}
	if plistNodeData("bplist00") != "" || plistNodeData("") != "" {
		t.Error("a plist that is not text gave a folder")
	}
}

func TestKeptNodeData(t *testing.T) {
	there := t.TempDir()
	gone := filepath.Join(there, "gone")
	for _, c := range []struct {
		name, installed, usual, want string
		fails                        bool
	}{
		{"nothing installed", "", there, "", false},
		{"a folder of its own", there, gone, there, false},
		{"the usual folder", there, there, "", false},
		{"the usual folder, deleted since", gone, gone, "", false},
		{"a disk that is not there", gone, there, "", true},
	} {
		got, err := keptNodeData(c.installed, c.usual)
		if got != c.want || (err != nil) != c.fails {
			t.Errorf("%s: %q, %v", c.name, got, err)
		}
	}
}

// Running the same command again after an install that failed later must not ask the controller to take the code twice.
func TestInstallAgainWithTheSameCode(t *testing.T) {
	asked := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		http.Error(w, "join token is invalid, used or expired", http.StatusForbidden)
	}))
	defer srv.Close()
	code := func(token string) string {
		b, _ := json.Marshal(JoinToken{URL: srv.URL, Fingerprint: certFingerprint(srv.Certificate().Raw), Secret: token})
		return base64.RawURLEncoding.EncodeToString(b)
	}
	was := &NodeConfig{Controller: srv.URL, NodeID: "nd_1", NodeKey: "k", JoinCode: joinCodeHash(code("one"))}
	cfg, joined, err := joinForInstall(code("one"), "n", was)
	if err != nil || joined || cfg != *was || asked != 0 {
		t.Errorf("same code: %+v, joined %v, %v; the controller was asked %d times", cfg, joined, err, asked)
	}
	if _, joined, err := joinForInstall(code("two"), "n", was); err == nil || joined || asked == 0 {
		t.Errorf("another code: joined %v, %v, asked %d times", joined, err, asked)
	}
}

// The service runs outpost.exe as SYSTEM, so it must lie in the folder that is locked.
func TestWindowsExeIsInTheLockedFolder(t *testing.T) {
	for data, want := range map[string]string{
		"/ProgramData/outpost/node": "/ProgramData/outpost",
		"/d/Outpost/node":           "/d/Outpost",
		"/d/ai/node":                "/d/ai/node",
		"/node":                     "/node",
		"/outpost":                  "/outpost", // never the whole drive
	} {
		data, want = filepath.FromSlash(data), filepath.FromSlash(want)
		if got := lockRoot(data); got != want {
			t.Errorf("%s: locked %s, want %s", data, got, want)
		}
		if got := filepath.Dir(windowsExe(data)); got != want {
			t.Errorf("%s: the program is in %s, want %s", data, got, want)
		}
	}
}

func TestLauncherForOldAndNewInstalls(t *testing.T) {
	data := filepath.Join(t.TempDir(), "ai", "node")
	os.MkdirAll(data, 0o700)
	if got := launcherFor(data, "self"); got != "self" {
		t.Errorf("nothing installed: %s", got)
	}
	for _, exe := range []string{oldWindowsExe(data), windowsExe(data)} { // an old install goes on; the new place comes first
		os.WriteFile(exe, nil, 0o755)
		if got := launcherFor(data, "self"); got != exe {
			t.Errorf("got %s, want %s", got, exe)
		}
	}
}

func TestWinQuote(t *testing.T) {
	for in, want := range map[string]string{
		`C:\ProgramData\outpost\node`: `"C:\ProgramData\outpost\node"`,
		`D:\`:                         `"D:\\"`,
		`D:\a b\`:                     `"D:\a b\\"`,
		`a\"b`:                        `"a\\\"b"`,
		``:                            `""`,
	} {
		if got := winQuote(in); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
	if got, want := serviceCommand(`C:\o\outpost.exe`, `D:\`), `"C:\o\outpost.exe" service --data "D:\\"`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	if got, want := trayCommand(`C:\o\outpost.exe`, `D:\`, true), `"C:\o\outpost.exe" tray --data "D:\\" --service`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestPutProgram(t *testing.T) {
	boom := errors.New("in use")
	for _, c := range []struct {
		name string
		fail int // which rename is refused; 0 none
		want string
	}{
		{"goes in place", 0, "new"},
		{"the old one cannot be moved", 1, "old"},
		{"the new one cannot go in place", 2, "old"},
	} {
		dir := t.TempDir()
		self, exe := filepath.Join(dir, "download"), filepath.Join(dir, "outpost.exe")
		left := filepath.Join(dir, "outpost.old-1.exe")
		os.WriteFile(self, []byte("new"), 0o755)
		os.WriteFile(exe, []byte("old"), 0o755)
		os.WriteFile(left, nil, 0o755)
		n := 0
		var asides []string
		err := putProgram(self, exe, func(from, to string) error {
			if n++; n == c.fail {
				return boom
			}
			if from == exe {
				asides = append(asides, to)
			}
			return os.Rename(from, to)
		})
		if (err != nil) != (c.fail > 0) || (err != nil && !errors.Is(err, boom)) {
			t.Errorf("%s: %v", c.name, err)
		}
		if b, _ := os.ReadFile(exe); string(b) != c.want {
			t.Errorf("%s: outpost.exe is %q", c.name, b)
		}
		var names []string
		es, _ := os.ReadDir(dir)
		for _, e := range es {
			names = append(names, e.Name())
		}
		if !slices.Equal(names, []string{"download", "outpost.exe"}) {
			t.Errorf("%s: left behind %v", c.name, names)
		}
		for _, a := range asides { // a tray that still runs from it: the service's own clean-up must know the name
			if m, _ := filepath.Match(filepath.Join(dir, "outpost.old-*.exe"), a); !m {
				t.Errorf("%s: set aside as %s", c.name, a)
			}
		}
	}
}

func TestFailedInstallStartsTheNodeAgain(t *testing.T) {
	boom := errors.New("disk full")
	started := 0
	again := func() error { started++; return nil }
	if err := orRestart(func() error { return nil }, again); err != nil || started != 0 {
		t.Errorf("a good install: %v, started %d times", err, started)
	}
	if err := orRestart(func() error { return boom }, again); !errors.Is(err, boom) || started != 1 {
		t.Errorf("a failed install: %v, started %d times", err, started)
	}
	err := orRestart(func() error { return boom }, func() error { return errors.New("no rights") })
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "no rights") {
		t.Errorf("both failed: %v", err)
	}
}

func TestTrayOf(t *testing.T) {
	unixOnly(t) // the folders are written the Linux way
	const usual = "/pd/outpost/node"
	for _, c := range []struct {
		cmd           []string
		own, everyone bool
	}{
		{[]string{"o", "tray", "--data", "/d/n"}, true, true},
		{[]string{"o", "tray", "--data", "/d/n", "--service"}, false, true},
		{[]string{"o", "tray", "--data", "/D/N/", "open"}, true, true},
		{[]string{"o", "tray", "--data", `/d/n" --service`}, true, true}, // the quoting of older installs
		{[]string{"o", "tray"}, false, false},
		{[]string{"o", "tray", "--data", "/other"}, false, false},
		{[]string{"o", "node", "--data", "/d/n"}, false, false},
		{[]string{"o", "uninstall", "node"}, false, false},
		{[]string{"o"}, false, false},
	} {
		if got := trayOf(c.cmd, "/d/n", usual, false); got != c.own {
			t.Errorf("%q: %v", c.cmd, got)
		}
		if got := trayOf(c.cmd, "/d/n", usual, true); got != c.everyone {
			t.Errorf("%q, all: %v", c.cmd, got)
		}
	}
	if !trayOf([]string{"o", "tray"}, usual, usual, false) {
		t.Error("a tray without --data is the usual folder's")
	}
}

func TestMkdirForGivesOnlyNewFolders(t *testing.T) {
	home := t.TempDir()
	lib := filepath.Join(home, "Library")
	os.Mkdir(lib, 0o700)
	var given []string
	chown := func(d string) error { given = append(given, d); return nil }
	hr, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	defer hr.Close()
	dir := filepath.Join("Library", "Logs", "Outpost")
	for range 2 { // the second time there is nothing new
		if err := mkdirFor(hr, dir, chown); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(given, []string{dir, filepath.Join("Library", "Logs")}) {
		t.Errorf("given away: %v", given)
	}
}

func TestRemoveTrayAutostart(t *testing.T) {
	skipNoSymlinks(t)
	home, outside := t.TempDir(), t.TempDir()
	files := []string{trayAutostartFile, trayMenuFile, trayIconFile}
	for _, f := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(home, f)), 0o755)
		os.WriteFile(filepath.Join(home, f), nil, 0o644)
	}
	if !removeTrayAutostart(home) {
		t.Error("nothing was removed")
	}
	for _, f := range files {
		if fileExists(filepath.Join(home, f)) {
			t.Errorf("%s stayed", f)
		}
	}
	if removeTrayAutostart(home) {
		t.Error("a second time there is nothing to remove")
	}
	// The account points the folder at one outside its home: root removes nothing there.
	victim := filepath.Join(outside, filepath.Base(trayAutostartFile))
	os.WriteFile(victim, nil, 0o644)
	os.RemoveAll(filepath.Join(home, ".config"))
	os.Mkdir(filepath.Join(home, ".config"), 0o755)
	if err := os.Symlink(outside, filepath.Join(home, ".config", "autostart")); err != nil {
		t.Fatal(err)
	}
	if removeTrayAutostart(home) || !fileExists(victim) {
		t.Error("followed a link out of the home folder")
	}
}

// Each of these was written into the unit as it is: "the service is running", said the installer, and it ended at every start,
// or no node could use the join codes.
func TestInstallRefusesFlagsTheControllerCannotRunWith(t *testing.T) {
	for _, l := range []string{"8443", "localhost", ":99999", "192.0.2.10", ""} {
		if checkControllerFlags(l, "", nil) == nil {
			t.Errorf("--listen %q was taken", l)
		}
	}
	for _, a := range []string{"192.0.2.10:8443", "controller.example.local", "https://"} {
		if checkControllerFlags(":8443", a, nil) == nil {
			t.Errorf("--advertise %q was taken", a)
		}
	}
	if checkControllerFlags(":8443", "", []string{"backups"}) == nil || checkControllerFlags(":8443", "", []string{"/etc"}) == nil {
		t.Error("--allow-write took a folder it must not")
	}
	unixOnly(t) // the folder is written the Linux way
	for _, l := range []string{":8443", "0.0.0.0:443", "[::]:8443", "192.0.2.10:8443", "localhost:https"} {
		if err := checkControllerFlags(l, "https://192.0.2.10:8443", []string{"/srv/backups"}); err != nil {
			t.Error(err)
		}
	}
}
