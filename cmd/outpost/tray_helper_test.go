package main

import (
	"os"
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
