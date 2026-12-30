package main

import (
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeSystemctl puts a systemctl on PATH that says the controller service runs, writes down what it is asked, and runs
// onStop (shell) when the service is stopped or restarted.
func fakeSystemctl(t *testing.T, onStop string) (asked func() string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the controller is a service on Linux only")
	}
	dir := t.TempDir()
	logf := filepath.Join(dir, "asked")
	script := "#!/bin/sh\necho \"$*\" >> '" + logf + "'\ncase \"$1\" in stop|restart) " + onStop + " ;; esac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return func() string { b, _ := os.ReadFile(logf); return string(b) }
}

// `install controller --restore FILE --force` stops the running controller first. A wrong passphrase or a damaged
// backup changes nothing, so the controller must run again afterwards.
func TestFailedRestoreStartsTheControllerAgain(t *testing.T) {
	asked := fakeSystemctl(t, ":")
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "settings.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "b.opb")
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeBackup(f, src, "the right one", false); err != nil {
		t.Fatal(err)
	}
	f.Close()
	t.Setenv("OUTPOST_BACKUP_PASSPHRASE", "the wrong one")
	for _, noService := range []bool{false, true} {
		before := len(asked())
		if err := runRestore(file, src, true, noService, false); err == nil {
			t.Fatal("restored with the wrong passphrase")
		}
		if got := asked()[before:]; !strings.Contains(got, "stop outpost-controller\nstart outpost-controller") {
			t.Errorf("--no-service=%v: the controller was stopped and stays so; systemctl was asked:\n%s", noService, got)
		}
	}
}

// A controller that is stopping still answers for a while and may save an account (somebody signs in). What it saves
// then must not put the old password back.
func TestResetPasswordOutlivesTheControllersLastSave(t *testing.T) {
	for _, name := range []string{"", "Ann"} {
		data := t.TempDir()
		c := &Controller{dataDir: data}
		if err := c.setAdminPassword("the old password"); err != nil {
			t.Fatal(err)
		}
		c.users = append(c.users, &User{ID: "u1", Name: "Ann", Role: roleUser})
		if err := c.setUserPassword("Ann", "the old password"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(data, "tls.crt"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		old := filepath.Join(t.TempDir(), "users.json")
		if err := copyFile(c.usersPath(), old, 0o600); err != nil {
			t.Fatal(err)
		}
		asked := fakeSystemctl(t, "cp '"+old+"' '"+c.usersPath()+"'")
		was := askPassword
		askPassword = func(string) string { return "the new password" }
		args := []string{"--data", data}
		if name != "" {
			args = append(args, "--user", name)
		}
		err := runResetPassword(args)
		askPassword = was
		if err != nil {
			t.Fatal(err)
		}
		c = &Controller{dataDir: data}
		if err := c.loadAdmin(false); err != nil {
			t.Fatal(err)
		}
		if c.authenticate(name, "the new password") == nil {
			t.Errorf("user %q: the new password does not work after the restart; systemctl was asked:\n%s", name, asked())
		}
		if !strings.Contains(asked(), "start outpost-controller") {
			t.Errorf("the controller was not started again: %s", asked())
		}
	}
}

// With a full disk nothing is stored, and the command must say so instead of "Password changed".
func TestResetPasswordOnAFullDiskSaysSo(t *testing.T) {
	asked := fakeSystemctl(t, ":")
	for _, name := range []string{"", "admin"} {
		c := diskFullController(t)
		if err := c.setAdminPassword("the old password"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(c.dataDir, "tls.crt"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		was, repair, before := askPassword, func() {}, len(asked())
		askPassword = func(prompt string) string {
			if prompt == "Repeat it: " {
				repair = breakDisk(t, c)
			}
			return "the new password"
		}
		err := runResetPassword([]string{"--data", c.dataDir, "--user", name})
		askPassword = was
		repair()
		if err == nil {
			t.Errorf("user %q: said the password was changed, on a disk that takes nothing", name)
		}
		if strings.Contains(asked()[before:], "stop") {
			t.Errorf("stopped the controller for nothing: %s", asked())
		}
	}
}

// Clearing the password is refused with several accounts, and the controller is not stopped for that.
func TestRefusedPasswordResetStopsNothing(t *testing.T) {
	data := t.TempDir()
	c := &Controller{dataDir: data}
	if err := c.setAdminPassword("the old password"); err != nil {
		t.Fatal(err)
	}
	c.users = append(c.users, &User{ID: "u1", Name: "Ann", Role: roleUser})
	if err := c.setUserPassword("Ann", "the old password"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "tls.crt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	asked := fakeSystemctl(t, ":")
	if err := runResetPassword([]string{"--data", data, "--clear"}); err != errOtherUsers {
		t.Fatalf("%v", err)
	}
	if strings.Contains(asked(), "stop") {
		t.Errorf("the controller was stopped: %s", asked())
	}
}

// The same for a restore: a dropped connection after the controller was stopped must not end the command there.
func TestRestoreOutlivesADroppedConnection(t *testing.T) {
	if data := os.Getenv("OUTPOST_RESTORE_CHILD"); data != "" {
		quiet := ignoreSignals
		t.Cleanup(func() { ignoreSignals = quiet })
		ignoreSignals = signal.Ignore // this process is its own, and the real one is what is tested
		if err := runRestore(filepath.Join(data, "missing-key.opb"), data, true, true, false); err != nil {
			t.Fatal(err)
		}
		return
	}
	asked := fakeSystemctl(t, "kill -HUP $PPID; sleep 0.2")
	data := t.TempDir()
	if err := os.WriteFile(filepath.Join(data, "settings.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(data, "missing-key.opb"))
	if err != nil {
		t.Fatal(err)
	}
	if err := writeBackup(f, t.TempDir(), "a passphrase", false); err != nil {
		t.Fatal(err)
	}
	f.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestRestoreOutlivesADroppedConnection$")
	cmd.Env = append(os.Environ(), "OUTPOST_RESTORE_CHILD="+data, "OUTPOST_BACKUP_PASSPHRASE=a passphrase")
	out, _ := cmd.CombinedOutput() // an empty backup may be refused; what counts is that the controller runs again
	if !strings.Contains(asked(), "start outpost-controller") {
		t.Errorf("systemctl was asked:\n%s%s", asked(), out)
	}
}
