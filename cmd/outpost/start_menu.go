package main

import "fmt"

// The Windows Start menu entry "Outpost" brings the tray icon back after "Close this icon only" or Quit,
// without signing in again. Windows services cannot show icons, so the entry runs the tray as the person who
// clicked it. The files are placed and removed in start_menu_windows.go.

// trayOpenArg is the last word of the entry's command: a person asked for Outpost, so a stopped service is
// started too (the sign-in entry does not do that: a node somebody quit stays stopped). It is a plain word and
// not a flag because the installed outpost.exe can be releases older than the node that wrote the entry, and
// an older tray ignores extra words but refuses to start on a flag it does not know.
const trayOpenArg = "open"

// startMenuArgs is what the entry passes to outpost.exe.
func startMenuArgs(data string, service bool) string {
	s := fmt.Sprintf(`tray --data "%s"`, data)
	if service {
		s += " --service"
	}
	return s + " " + trayOpenArg
}

// startMenuScript is the PowerShell that writes the shortcut file. Windows has no plain file format for it
// that a program could simply write, so it goes through the scripting object every Windows has.
func startMenuScript(lnk, exe, folder, args string) string {
	return "$ErrorActionPreference='Stop'; " +
		"$s=(New-Object -ComObject WScript.Shell).CreateShortcut(" + psQuote(lnk) + "); " +
		"$s.TargetPath=" + psQuote(exe) + "; " +
		"$s.Arguments=" + psQuote(args) + "; " +
		"$s.WorkingDirectory=" + psQuote(folder) + "; " +
		"$s.Description='Show the Outpost tray icon'; " +
		"$s.WindowStyle=7; " + // minimized: the tray hides its console window a moment after it opens
		"$s.Save()"
}
