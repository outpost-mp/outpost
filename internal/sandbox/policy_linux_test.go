//go:build linux

package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// F-3: the policy went as one argument, which Linux limits to 128 KiB, so a command that starts without the sandbox did
// not start in it ("argument list too long").
func TestLongCommandsStartInTheSandbox(t *testing.T) {
	html := strings.Repeat("<p>&</p>", 3900)
	words := make([]string, 20)
	for i := range words {
		words[i] = strings.Repeat("w", 10000)
	}
	for _, mode := range []string{Basic, Strict} {
		for name, c := range map[string]struct {
			argv []string
			want string
		}{
			"a page in a here-document": {[]string{"sh", "-c", "cat > page.html <<'EOF'\n" + html + "\nEOF\nwc -c < page.html"}, "31201\n"},
			"one long argument":         {[]string{"sh", "-c", "printf %s \"$1\" | wc -c", "sh", strings.Repeat("x", 100000)}, "100000\n"},
			"many arguments":            {append([]string{"sh", "-c", "printf %s \"$@\" | wc -c", "sh"}, words...), "200000\n"},
		} {
			r, _ := runSandboxed(t, mode, ExecSpec{Argv: c.argv})
			if r.err != nil {
				t.Skipf("%s: %v", mode, r.err)
			}
			if r.exit != 0 || strings.TrimSpace(r.stdout) != strings.TrimSpace(c.want) {
				t.Errorf("%s, %s: exit %d, stdout %q, stderr %.300q", mode, name, r.exit, r.stdout, r.stderr)
			}
		}
	}
}

// The command gets stdin, stdout and stderr, and neither the policy nor any other open file.
func TestSandboxedCommandInheritsNoOpenFile(t *testing.T) {
	// GitHub's runner leaves pipes open in everything it starts, this test and its commands included: those are not ours.
	theirs := map[string]bool{"end": true}
	fds, _ := os.ReadDir("/proc/self/fd")
	for _, fd := range fds {
		if to, err := os.Readlink("/proc/self/fd/" + fd.Name()); err == nil {
			theirs[to] = true
		}
	}
	for _, mode := range []string{Basic, Strict} {
		// The shell's own list: a program such as ls would add the folder it reads.
		r, _ := runSandboxed(t, mode, ExecSpec{Argv: []string{"sh", "-c", "for f in /proc/$$/fd/*; do n=${f##*/}; [ $n -gt 2 ] && [ -e $f ] && readlink $f; done; echo end"}})
		if r.err != nil {
			t.Skipf("%s: %v", mode, r.err)
		}
		got := strings.Fields(r.stdout)
		if len(got) == 0 || got[len(got)-1] != "end" || slices.ContainsFunc(got, func(f string) bool { return !theirs[f] }) {
			t.Errorf("%s: open in the command: %q %q", mode, r.stdout, r.stderr)
		}
	}
}

// Nobody can change a policy once it is written, and starting a command leaves no copy open in the node.
func TestPolicyFileIsSealedAndClosed(t *testing.T) {
	f, err := policyFile(&Policy{Argv: []string{"true"}})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt([]byte("x"), 0); err == nil {
		t.Error("a written policy could be changed")
	}
	if err := f.Truncate(1); err == nil {
		t.Error("a written policy could be cut")
	}
	if _, err := unix.FcntlInt(f.Fd(), unix.F_ADD_SEALS, 0); err == nil {
		t.Error("the seals can still be changed")
	}

	dir := t.TempDir()
	cmd := exec.Command("true")
	cmd.Dir = dir
	if err := Wrap(cmd, Build(Input{Mode: Basic, Dir: dir, CacheDir: t.TempDir(), Argv: []string{"true"}})); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	Attach(cmd, Basic, 0)(false)
	if _, err := cmd.ExtraFiles[0].Stat(); err == nil {
		t.Error("the node still holds the policy")
	}
	if err := cmd.Wait(); err != nil {
		t.Error(err)
	}
}

// F-5: a JDK's or PHP's settings are in /etc, reached by links from /usr; without them compiling and PHP's tests fail.
func TestSystemSettingsWithoutSecrets(t *testing.T) {
	all := append(append([]string{}, sandboxSystemRO...), sandboxSystemROGlobs...)
	shown := func(p string) bool {
		for _, g := range all {
			for q := p; q != "/"; q = filepath.Dir(q) {
				if ok, _ := filepath.Match(g, q); ok {
					return true
				}
			}
		}
		return false
	}
	for p, want := range map[string]bool{
		"/etc/java-8-openjdk/security/java.security": true, "/etc/java-11-openjdk/x": true, "/etc/java-25-openjdk/x": true,
		"/etc/php/8.3/cli/php.ini": true, "/etc/php/8.3/cli/conf.d/20-curl.ini": true, "/etc/php/8.3/mods-available/curl.ini": true,
		"/etc/maven/m2.conf": true, "/etc/R/Renviron": true,
		"/etc/maven/settings.xml": false, "/etc/php/8.3/fpm/pool.d/www.conf": false, "/etc/php/8.3/apache2/php.ini": false,
		"/etc/R/Renviron.site": false, "/etc/R/Rprofile.site": false, "/etc/shadow": false,
	} {
		if shown(p) != want {
			t.Errorf("%s: shown %v, want %v", p, !want, want)
		}
	}
	ini, _ := filepath.Glob("/etc/php/*/cli/php.ini")
	if _, err := exec.LookPath("php"); err != nil || len(ini) == 0 {
		t.Log("no PHP with settings in /etc/php here: that part was not run")
		return
	}
	r, _ := runSandboxed(t, Basic, ExecSpec{Argv: []string{"php", "--ini"}})
	if r.err != nil {
		t.Skip(r.err)
	}
	if !strings.Contains(r.stdout, "/etc/php/") || strings.Contains(r.stdout, "Loaded Configuration File:         (none)") {
		t.Errorf("php found no settings: %q %q", r.stdout, r.stderr)
	}
}
