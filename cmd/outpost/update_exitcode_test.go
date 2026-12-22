package main

import "testing"

// UP-1: "quit" and "relaunch" must be different codes wherever a launcher reads them, and the codes
// that older launchers and installed systemd units already know must not move.
func TestQuitAndRelaunchExitCodesDiffer(t *testing.T) {
	if relaunchExitCode != 75 {
		t.Fatalf("relaunchExitCode is %d: launchers from earlier releases only restart their child on 75", relaunchExitCode)
	}
	if exitQuit != 75 {
		t.Fatalf("exitQuit is %d: installed systemd units name 75 in RestartPreventExitStatus", exitQuit)
	}
	if exitQuitService != 76 {
		t.Fatalf("exitQuitService is %d: the Windows service from earlier releases stops on 76", exitQuitService)
	}
	for _, tc := range []struct {
		goos           string
		child, service bool
		want           int
	}{
		{"windows", true, false, 76},  // per-user launcher: 75 would restart the node
		{"windows", true, true, 76},   // the service
		{"windows", false, false, 75}, // no launcher: the process just ends
		{"linux", false, false, 75},   // systemd: RestartPreventExitStatus
		{"linux", true, false, 75},    // a stray OUTPOST_CHILD must not change what systemd sees
		{"darwin", false, false, 75},
	} {
		got := quitExitCode(tc.goos, tc.child, tc.service)
		if got != tc.want {
			t.Errorf("quitExitCode(%s, child %v, service %v) = %d, want %d", tc.goos, tc.child, tc.service, got, tc.want)
		}
		if tc.goos == "windows" && tc.child && childExitAction(got) != "quit" {
			t.Errorf("a Windows launcher would %q on the quit code %d", childExitAction(got), got)
		}
	}
	if a := childExitAction(relaunchExitCode); a != "relaunch" {
		t.Errorf("relaunch code: %q", a)
	}
	if a := childExitAction(1); a != "fail" {
		t.Errorf("exit 1: %q", a)
	}
	if a := childExitAction(0); a != "done" {
		t.Errorf("exit 0: %q", a)
	}
}
