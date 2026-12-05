package main

import (
	"strings"
	"testing"
)

func TestControllerUnitIsConfined(t *testing.T) {
	u := unitText("controller", "Outpost controller", "root", "", []string{"controller", "--data", "/home/me/outpost data", "--listen", ":8443"})
	for _, want := range []string{"NoNewPrivileges=yes", "ProtectSystem=full", "ProtectHome=read-only", "PrivateTmp=yes",
		"ProtectKernelTunables=yes", "ProtectControlGroups=yes", "RestrictSUIDSGID=yes", "LockPersonality=yes",
		`ReadWritePaths="/home/me/outpost data"`} {
		if !strings.Contains(u, want) {
			t.Errorf("controller unit lacks %q:\n%s", want, u)
		}
	}
	// The built-in node needs the GPU, so devices stay visible.
	if strings.Contains(u, "PrivateDevices") || strings.Contains(u, "ProtectKernelModules") {
		t.Error("PrivateDevices would hide the GPU from the built-in node")
	}
	if i, j := strings.Index(u, "[Service]"), strings.Index(u, "ExecStart="); !(i >= 0 && j > i && strings.Index(u, "NoNewPrivileges") < j) {
		t.Error("hardening must sit in the [Service] section before ExecStart")
	}
}

// A node's commands need real files (project folders, tools), so only the controller is confined.
func TestNodeUnitIsNotConfined(t *testing.T) {
	u := unitText("node", "Outpost node", "alice", "/home/alice", []string{"node", "--data", "/home/alice/.outpost/node"})
	for _, bad := range []string{"ProtectSystem", "ProtectHome", "NoNewPrivileges", "PrivateTmp", "ReadWritePaths"} {
		if strings.Contains(u, bad) {
			t.Errorf("node unit must not contain %s:\n%s", bad, u)
		}
	}
	if !strings.Contains(u, "User=alice") {
		t.Errorf("node unit lost its user:\n%s", u)
	}
}
