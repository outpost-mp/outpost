package main

import (
	"flag"
	"strings"
	"testing"
)

func TestStartMenuArgs(t *testing.T) {
	data := `C:\ProgramData\outpost\node`
	if got, want := startMenuArgs(data, true), `tray --data "C:\ProgramData\outpost\node" --service open`; got != want {
		t.Errorf("service: got %s, want %s", got, want)
	}
	if got, want := startMenuArgs(data, false), `tray --data "C:\ProgramData\outpost\node" open`; got != want {
		t.Errorf("per user: got %s, want %s", got, want)
	}
}

// A tray from before the Start menu entry knows only --data and --service. It must still start.
func TestStartMenuArgsWorkWithOlderTray(t *testing.T) {
	fs := flag.NewFlagSet("tray", flag.ContinueOnError)
	data, service := fs.String("data", "", ""), fs.Bool("service", false, "")
	if err := fs.Parse([]string{"--data", "x", "--service", trayOpenArg}); err != nil {
		t.Fatal(err)
	}
	if *data != "x" || !*service || fs.Arg(0) != trayOpenArg {
		t.Errorf("data %q, service %v, rest %v", *data, *service, fs.Args())
	}
}

func TestStartMenuScriptQuotes(t *testing.T) {
	s := startMenuScript(`C:\Users\O'Neil\Outpost.lnk`, `C:\x\outpost.exe`, `C:\x`, `tray --data "C:\x\node" open`)
	for _, want := range []string{`CreateShortcut('C:\Users\O''Neil\Outpost.lnk')`, `$s.Arguments='tray --data "C:\x\node" open'`, `$s.TargetPath='C:\x\outpost.exe'`} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in %s", want, s)
		}
	}
}
