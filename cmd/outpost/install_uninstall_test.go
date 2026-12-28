package main

import (
	"strings"
	"testing"
)

// Uninstalling keeps chats and models: the person has to be told where they are to get rid of them.
func TestUninstallNamesWhatItKeeps(t *testing.T) {
	unixOnly(t) // reads a systemd unit
	unit := unitText("node", "Outpost node", "admin", "/home/admin", []string{"node", "--data", "/srv/my models/node"})
	got := uninstalledText("node", unit)
	for _, want := range []string{"outpost-node service", "/srv/my models/node", installedBinary} {
		if !strings.Contains(got, want) {
			t.Errorf("%q does not name %q", got, want)
		}
	}
	if got := uninstalledText("controller", ""); strings.Contains(got, "  ") || !strings.Contains(got, "was kept") {
		t.Errorf("without a unit: %q", got)
	}
}
