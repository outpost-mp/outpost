package main

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// The macOS menu bar helper has to see that `outpost tray` is gone. JXA returns NSData's length as a string, so a
// bare `=== 0` never matched and every replaced tray left a helper that kept one core busy.
func TestMacTrayHelperSeesEndOfInput(t *testing.T) {
	b, err := os.ReadFile("tray_darwin.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "Number(data.length) === 0") {
		t.Error("tray_darwin.js must compare Number(data.length) with 0")
	}
}

// An update must end the helpers that older versions left spinning, and nothing else.
func TestLeftoverHelpers(t *testing.T) {
	js, err := os.ReadFile("tray_darwin.js")
	if err != nil {
		t.Fatal(err)
	}
	first, _, _ := strings.Cut(string(js), "\n")
	cmd := "/usr/bin/osascript -l JavaScript -e " + first
	if !strings.HasPrefix(cmd, macHelperCommand) {
		t.Fatalf("macHelperCommand does not match the script's first line %q", first)
	}
	ps := strings.Join([]string{
		"  200   100 R    " + cmd,            // left by this tray before it replaced itself
		"  201     1 R    " + cmd + `\012//`, // its tray ended; ps may show the newlines as \012
		"ObjC.import('Cocoa');",              // or as they are
		"  202   555 S    " + cmd,            // another tray's live helper
		"  203   100 Z    (osascript)",       // exited, not collected
		"  204   100 S    /usr/bin/osascript -l JavaScript -e // something else",
		"  205     1 S    /bin/sh -c echo " + cmd,
		"  100     1 S    /usr/local/bin/outpost tray",
		"",
	}, "\n")
	kill, reap := leftoverHelpers(ps, 100)
	if !slices.Equal(kill, []int{200, 201}) || !slices.Equal(reap, []int{203}) {
		t.Errorf("kill %v, reap %v; want [200 201] and [203]", kill, reap)
	}
}
