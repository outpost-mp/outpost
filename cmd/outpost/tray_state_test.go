//go:build linux || windows

package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// "Start Outpost" whose password question was cancelled: the icon says "starting" for a while and then "stopped" again.
func TestTrayStopsSayingStarting(t *testing.T) {
	tr := &trayApp{}
	for _, it := range []**trayItem{&tr.mStatus, &tr.mCtl, &tr.mModel, &tr.mWork, &tr.mFinish, &tr.mStop, &tr.mUnload, &tr.mWeb, &tr.mJoin, &tr.mStart, &tr.mQuit, &tr.mQuitTray} {
		*it = trayAddItem("", "")
	}
	tr.render(nil)
	tr.starting = time.Now()
	tr.render(nil)
	if s := tr.mStatus.String(); !strings.Contains(s, "starting") {
		t.Fatalf("while it starts: %s", s)
	}
	tr.starting = time.Now().Add(-time.Minute)
	tr.render(nil)
	if s := tr.mStatus.String(); !strings.Contains(s, "stopped") {
		t.Errorf("a minute after a start that did not happen: %s", s)
	}
}

// On Windows without the service the tray starts a node that is gone, but not one that was removed in the web UI.
func TestTrayLeavesARemovedNodeStopped(t *testing.T) {
	tr := &trayApp{dataDir: t.TempDir()}
	cfg := filepath.Join(tr.dataDir, "node.json")
	if err := writeNodeConfig(cfg, NodeConfig{Controller: "https://192.0.2.10:8443", NodeID: "n1", NodeKey: "k"}); err != nil {
		t.Fatal(err)
	}
	if !tr.mayStart() {
		t.Error("a node that belongs to a controller is not started")
	}
	markNodeRemoved(cfg)
	if tr.mayStart() {
		t.Error("a removed node is started again and again")
	}
	if err := writeNodeConfig(cfg, NodeConfig{Controller: "https://192.0.2.10:8443", NodeID: "n2", NodeKey: "k"}); err != nil {
		t.Fatal(err)
	}
	if !tr.mayStart() {
		t.Error("a node that joined again is not started")
	}
}
