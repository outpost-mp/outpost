//go:build darwin

package main

// The macOS menu bar item. There is no cgo in Outpost's builds, so the item
// is drawn by a small JavaScript-for-Automation script (tray_darwin.js) run
// with /usr/bin/osascript, which can reach AppKit through the ObjC bridge.
// This file keeps the menu state (tray_menu.go), sends it to the script as
// JSON lines, and turns the script's click lines back into ClickedCh events.

import (
	"bufio"
	"context"
	_ "embed"
	"log"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed tray_darwin.js
var trayHelperScript string

type trayItem = menuItem

var (
	macUI    = &menuModel{}
	macProc  *exec.Cmd
	macPipe  interface{ Write([]byte) (int, error) }
	macPipeM sync.Mutex
	macDone  = make(chan struct{})
	macOnce  sync.Once
)

func macSend() {
	macPipeM.Lock()
	defer macPipeM.Unlock()
	if macPipe == nil {
		return
	}
	if _, err := macPipe.Write(append(macUI.state(), '\n')); err != nil {
		log.Printf("tray: helper pipe: %v", explainErr(err))
	}
}

// endLeftoverHelpers stops helpers that an earlier version of this tray, or one that was ended, left running.
// It must run before this tray starts anything it will wait for itself.
func endLeftoverHelpers() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// -x without -a: this user's processes only, with or without a terminal.
	ps := exec.CommandContext(ctx, "/bin/ps", "-x", "-ww", "-o", "pid=,ppid=,stat=,command=")
	ps.WaitDelay = childWaitDelay
	out, err := ps.Output()
	if err != nil {
		log.Printf("tray: cannot look for old menu bar helpers: %v", explainErr(err))
		return
	}
	self := os.Getpid()
	kill, reap := leftoverHelpers(string(out), self)
	for _, pid := range kill {
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			log.Printf("tray: cannot end the old menu bar helper %d: %v", pid, explainErr(err))
			continue
		}
		log.Printf("tray: ended an old menu bar helper (process %d)", pid)
		var ws syscall.WaitStatus
		_, _ = syscall.Wait4(pid, &ws, 0, nil) // collects our own child; an error for one that is not
	}
	for _, pid := range reap {
		var ws syscall.WaitStatus
		_, _ = syscall.Wait4(pid, &ws, syscall.WNOHANG, nil)
	}
}

func trayRunUI(onReady func()) {
	endLeftoverHelpers()
	cmd := exec.Command("/usr/bin/osascript", "-l", "JavaScript", "-e", trayHelperScript)
	in, err := cmd.StdinPipe()
	if err != nil {
		log.Printf("tray: %v", explainErr(err))
		return
	}
	out, err := cmd.StderrPipe()
	if err != nil {
		log.Printf("tray: %v", explainErr(err))
		return
	}
	if err := cmd.Start(); err != nil {
		log.Printf("tray: cannot start the menu bar helper: %v", explainErr(err))
		return
	}
	macProc = cmd
	macPipeM.Lock()
	macPipe = in
	macPipeM.Unlock()
	macUI.onChange = macSend
	go func() { // clicks (and any error text) come back on stderr
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			line := sc.Text()
			if id, ok := strings.CutPrefix(line, "OUTPOST-CLICK:"); ok {
				if n, err := strconv.Atoi(strings.TrimSpace(id)); err == nil {
					macUI.click(n)
				}
			} else if line != "OUTPOST-READY" {
				log.Printf("tray helper: %s", line)
			}
		}
	}()
	go func() {
		err := cmd.Wait()
		if err != nil {
			log.Printf("tray: the menu bar helper stopped: %v", explainErr(err))
		}
		macOnce.Do(func() { close(macDone) })
	}()
	onReady()
	macSend()
	<-macDone
}

func trayQuitUI() {
	macPipeM.Lock()
	if c, ok := macPipe.(interface{ Close() error }); ok {
		c.Close() // end of input makes the script quit
	}
	macPipeM.Unlock()
	if macProc != nil && macProc.Process != nil {
		_ = macProc.Process.Kill()
	}
	macOnce.Do(func() { close(macDone) })
}

func traySetIcon(b []byte)    { macUI.setIcon(b) }
func traySetTitle(string)     {} // the menu bar item shows only its icon
func traySetTooltip(s string) { macUI.setTip(s) }
func trayAddSeparator()       { macUI.addSeparator() }

func trayAddItem(title, tip string) *trayItem { return macUI.add(title, tip, false, false) }
func trayAddCheckbox(title, tip string, checked bool) *trayItem {
	return macUI.add(title, tip, true, checked)
}
