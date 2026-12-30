package main

import (
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// `install node --data DIR` gave the whole of DIR to the service's account, also when DIR was the root of a shared disk.
func TestInstallLeavesOtherPeoplesFilesAlone(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"node.json", "node.json.bak", "models/m1/model.gguf", "photos/2026/cat.jpg", "letter.txt"} {
		p := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if os.Getuid() != 0 { // no owner can be changed: only what it would leave alone
		if left := chownTree(r, os.Getuid(), os.Getgid()); !slices.Equal(left, []string{"letter.txt", "photos"}) {
			t.Errorf("left alone: %v", left)
		}
		return
	}
	if left := chownTree(r, 12345, 12345); !slices.Equal(left, []string{"letter.txt", "photos"}) {
		t.Errorf("left alone: %v", left)
	}
	for f, want := range map[string]int{"": 12345, "node.json": 12345, "node.json.bak": 12345, "models": 12345, "models/m1/model.gguf": 12345,
		"photos": 0, "photos/2026": 0, "photos/2026/cat.jpg": 0, "letter.txt": 0} {
		if uid := fileUID(t, filepath.Join(dir, f)); uid != want {
			t.Errorf("%q now belongs to %d, want %d", f, uid, want)
		}
	}
}

func TestNodeFolderMustBeANodesOwn(t *testing.T) {
	for name, tc := range map[string]struct {
		files []string // a name that ends in / is a folder
		ok    bool
	}{
		"empty":                          {nil, true},
		"a new disk":                     {[]string{"lost+found/", ".DS_Store", ".Trash-1000/"}, true},
		"a node's":                       {[]string{"node.json", "models/m1/model.gguf", "notes.txt"}, true},
		"a removed node's":               {[]string{"node.json.removed", "models/m1/model.gguf"}, true},
		"an install that did not join":   {[]string{"work/", "models/", "agent/"}, true},
		"a shared disk":                  {[]string{"photos/", "letter.txt"}, false},
		"somebody's models":              {[]string{"models/mine.gguf"}, false},
		"a name that only looks like it": {[]string{"node.jsonl"}, false},
	} {
		dir := t.TempDir()
		for _, f := range tc.files {
			p := filepath.Join(dir, f)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if strings.HasSuffix(f, "/") {
				_ = os.MkdirAll(p, 0o755)
			} else if err := os.WriteFile(p, nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := nodeFolderOK(dir); (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
		if err := nodeFolderOK(dir, dir); err != nil {
			t.Errorf("%s, in the usual place: %v", name, err)
		}
	}
	if err := nodeFolderOK(filepath.Join(t.TempDir(), "new")); err != nil {
		t.Errorf("a folder that is not there yet: %v", err)
	}
}

// D:\outpost\node has the whole of D:\outpost locked on Windows.
func TestLockedFolderMustBeOutposts(t *testing.T) {
	root := filepath.Join(t.TempDir(), "outpost")
	data := filepath.Join(root, "ai")
	if err := lockRootOK(data); err != nil {
		t.Errorf("not there yet: %v", err)
	}
	for _, d := range []string{"ai", "controller", "outpost.exe.old-1"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := lockRootOK(data); err != nil {
		t.Errorf("only Outpost's: %v", err)
	}
	_ = os.Mkdir(filepath.Join(root, "Photos"), 0o755)
	if err := lockRootOK(data); err == nil || !strings.Contains(err.Error(), "Photos") {
		t.Errorf("other things in it: %v", err)
	}
	if err := lockRootOK(filepath.Join(root, "Photos", "node")); err != nil {
		t.Errorf("only the folder itself is locked there: %v", err)
	}
}

// Every name the node's code puts into its data folder is on the installer's list, or a second install with another
// --user would leave it with the old account.
func TestNodeOwnNamesAreComplete(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	re := regexp.MustCompile(`(?:\bdataDir|\*data), "([^"]+)"`)
	found := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || !slices.ContainsFunc([]string{"node", "tray", "toolchain", "update.go", "kvcrypt"}, func(p string) bool { return strings.HasPrefix(f, p) }) {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatchIndex(string(b), -1) {
			if strings.HasSuffix(string(b[:m[0]]), "c.") { // the controller's folder
				continue
			}
			name := string(b[m[2]:m[3]])
			if name == "sd-key-" { // a key file for one start, removed by the node
				continue
			}
			found++
			if !nodeOwnName(name) {
				t.Errorf("%s keeps %s in the node's data folder: add it to nodeOwnDirs or nodeOwnFiles (install_paths.go)", f, name)
			}
		}
	}
	if found < 20 {
		t.Errorf("only %d names found: does the pattern still fit the code?", found)
	}
}

// `install controller --restore` on a machine that has the service went back to the default folder, port and address.
func TestRestoreKeepsTheInstalledFlags(t *testing.T) {
	unixOnly(t)
	unit := unitText("controller", "", "root", "", []string{"controller", "--data", "/srv/outpost", "--listen", ":9443", "--advertise", "https://192.0.2.10:9443"})
	f, _ := readControllerFlags([]string{"--restore", "b.opb"}, unit)
	if f.data != "/srv/outpost" || f.listen != ":9443" || f.advertise != "https://192.0.2.10:9443" || f.restore != "b.opb" {
		t.Errorf("%+v", f)
	}
	if f, _ := readControllerFlags([]string{"--restore", "b.opb", "--data", "/srv/new"}, unit); f.data != "/srv/new" || f.listen != ":9443" {
		t.Errorf("a flag that was given must win: %+v", f)
	}
	if f, def := readControllerFlags([]string{"--restore", "b.opb", "--no-service"}, unit); f.data != def || !f.noService {
		t.Errorf("--no-service must not unpack into the running controller's folder by itself: %+v", f)
	}
}

// A signal that ends the command between the stop and the start of the controller left it stopped. The child gets it
// from the stand-in for systemctl at just that moment.
func TestResetPasswordOutlivesADroppedConnection(t *testing.T) {
	if data := os.Getenv("OUTPOST_RESET_CHILD"); data != "" {
		was := askPassword
		t.Cleanup(func() { askPassword = was })
		askPassword = func(string) string { return "the new password" }
		quiet := ignoreSignals
		t.Cleanup(func() { ignoreSignals = quiet })
		ignoreSignals = signal.Ignore // this process is its own, and the real one is what is tested
		if err := runResetPassword([]string{"--data", data}); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, sig := range []string{"HUP", "TERM", "INT", "PIPE"} {
		onStop := "kill -" + sig + " $PPID; sleep 0.2"
		if sig == "PIPE" { // the program that its output goes through is gone; the kernel sends this one at the next write
			onStop = "sleep 1"
		}
		asked := fakeSystemctl(t, onStop)
		data := t.TempDir()
		c := &Controller{dataDir: data}
		if err := c.setAdminPassword("the old password"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(data, "tls.crt"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestResetPasswordOutlivesADroppedConnection$")
		cmd.Env = append(os.Environ(), "OUTPOST_RESET_CHILD="+data)
		var out []byte
		var err error
		if sig == "PIPE" {
			r, w, perr := os.Pipe()
			if perr != nil {
				t.Fatal(perr)
			}
			cmd.Stdout, cmd.Stderr = w, w
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			w.Close()
			for end := time.Now().Add(20 * time.Second); !strings.Contains(asked(), "stop") && time.Now().Before(end); {
				time.Sleep(5 * time.Millisecond)
			}
			r.Close()
			_ = cmd.Wait() // the test's own last words have nowhere to go either
		} else {
			out, err = cmd.CombinedOutput()
		}
		if err != nil || !strings.Contains(asked(), "start outpost-controller") {
			t.Errorf("SIG%s: %v, systemctl was asked:\n%s%s", sig, err, asked(), out)
		}
	}
}
