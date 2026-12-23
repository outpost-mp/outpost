//go:build windows

package main

// The Windows tray always runs the installed outpost.exe, whatever version the node is on: Windows cannot replace a
// running program, and the tray only talks to the node over its control port.
func traySwitchToNewest(string, []string) {}
func cliSwitchToNewest([]string)          {}
