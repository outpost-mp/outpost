package main

import (
	"strings"
	"testing"
)

func TestControllerUnitIsConfined(t *testing.T) {
	unixOnly(t)
	u := unitTextWith("controller", "Outpost controller", "root", "", []string{"controller", "--data", "/home/me/outpost data", "--listen", ":8443"},
		unitOpts{Writable: []string{"/backups/50% off", "/home/me/outpost data", "relative", "/srv/b"}})
	for _, want := range []string{unitFormatMark, "NoNewPrivileges=yes", "ProtectSystem=strict", "ProtectHome=read-only", "PrivateTmp=yes",
		"ProtectKernelTunables=yes", "ProtectKernelModules=yes", "ProtectControlGroups=yes", "RestrictSUIDSGID=yes", "LockPersonality=yes",
		"ReadWritePaths=-/mnt -/media\n", `ReadWritePaths="/home/me/outpost data"` + "\n", `ReadWritePaths=-"/backups/50%% off"` + "\n", "ReadWritePaths=-/srv/b\n",
		"InaccessiblePaths=-/etc/shadow", "ExecStartPre=+-/usr/bin/nvidia-modprobe"} {
		if !strings.Contains(u, want) {
			t.Errorf("controller unit lacks %q:\n%s", want, u)
		}
	}
	if strings.Count(u, "outpost data") != 2 || strings.Contains(u, "relative") { // once writable, once in ExecStart
		t.Errorf("the data folder is listed twice or a relative folder got in:\n%s", u)
	}
	// Each of these switches on a device filter that hides the GPU from the built-in node.
	for _, bad := range []string{"PrivateDevices", "DeviceAllow", "ProtectClock", "DevicePolicy"} {
		if strings.Contains(u, bad) {
			t.Errorf("%s would hide the GPU from the built-in node", bad)
		}
	}
	if i, j := strings.Index(u, "[Service]"), strings.Index(u, "ExecStart="); !(i >= 0 && j > i && strings.Index(u, "NoNewPrivileges") < j && strings.Index(u, "NoNewPrivileges") > i) {
		t.Error("hardening must sit in the [Service] section before ExecStart")
	}
}

// The protections only hold against root when root cannot mount, load a module, trace another process or
// become another account: systemd's manual says so for the mount ones. So the capability list is an
// allow-list, and these must never be on it.
func TestControllerUnitDropsTheCapabilitiesThatUndoIt(t *testing.T) {
	var caps string
	for _, l := range strings.Split(controllerHardening, "\n") {
		if v, ok := strings.CutPrefix(l, "CapabilityBoundingSet="); ok {
			caps = v
		}
	}
	if caps == "" || strings.HasPrefix(caps, "~") {
		t.Fatalf("want an allow-list of capabilities, got %q", caps)
	}
	have := map[string]bool{}
	for _, c := range strings.Fields(caps) {
		have[c] = true
	}
	for _, bad := range []string{"CAP_SYS_ADMIN", "CAP_SYS_MODULE", "CAP_SYS_PTRACE", "CAP_SYS_RAWIO", "CAP_SYS_BOOT", "CAP_SETUID", "CAP_SETGID", "CAP_SETPCAP", "CAP_MKNOD", "CAP_NET_ADMIN", "CAP_NET_RAW", "CAP_SYS_CHROOT", "CAP_BPF"} {
		if have[bad] {
			t.Errorf("%s lets a confined root process undo the confinement", bad)
		}
	}
	// CAP_SETFCAP: the kernel asks it of root before a command may start in a user namespace (the exec
	// sandbox's no-network layer). The rest: the controller reads and writes files it does not own.
	for _, need := range []string{"CAP_SETFCAP", "CAP_DAC_OVERRIDE", "CAP_NET_BIND_SERVICE"} {
		if !have[need] {
			t.Errorf("%s is needed", need)
		}
	}
	if !strings.Contains(controllerHardening, "ProtectSystem=strict") {
		t.Error("with anything looser than strict, /var stays writable and root can write a crontab")
	}
}

func TestUnconfinedControllerUnit(t *testing.T) {
	u := unitTextWith("controller", "Outpost controller", "root", "", []string{"controller", "--data", "/d"}, unitOpts{Unconfined: true, Writable: []string{"/x"}})
	for _, bad := range []string{"ProtectSystem", "CapabilityBoundingSet", "ReadWritePaths", unitFormatMark, "ExecStartPre"} {
		if strings.Contains(u, bad) {
			t.Errorf("unconfined unit contains %s:\n%s", bad, u)
		}
	}
	// It is exactly what installers wrote before the confinement, so a later update can still migrate it.
	if _, ok := oldControllerUnitArgs(u); !ok {
		t.Errorf("an unconfined unit must be one the migration recognises:\n%s", u)
	}
}

// A node's commands need real files (project folders, tools), so only the controller is confined.
func TestNodeUnitIsNotConfined(t *testing.T) {
	u := unitText("node", "Outpost node", "alice", "/home/alice", []string{"node", "--data", "/home/alice/.outpost/node"})
	for _, l := range []string{"Delegate=memory pids cpu", "DelegateSubgroup=node", "OOMPolicy=continue"} { // for sealed programs
		if !strings.Contains(u, "\n"+l+"\n") {
			t.Errorf("node unit has no %s", l)
		}
	}
	for _, bad := range []string{"ProtectSystem", "ProtectHome", "NoNewPrivileges", "PrivateTmp", "ReadWritePaths", "CapabilityBoundingSet", "ExecStartPre", unitFormatMark} {
		if strings.Contains(u, bad) {
			t.Errorf("node unit must not contain %s:\n%s", bad, u)
		}
	}
	if !strings.Contains(u, "User=alice") {
		t.Errorf("node unit lost its user:\n%s", u)
	}
}
