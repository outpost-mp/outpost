//go:build linux || windows

package main

import (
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
