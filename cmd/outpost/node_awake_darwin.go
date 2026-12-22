//go:build darwin

package main

import (
	"log"
	"os"
	"os/exec"
	"strconv"
	"time"
)

// keepAwake stops macOS from idle-sleeping the Mac while the node runs, so it
// stays reachable for jobs and keeps its heartbeat (a sleeping Mac drops off
// the controller every few minutes). It runs `caffeinate -i -w <our pid>`: the
// idle-sleep assertion only, so the display can still sleep, and caffeinate
// exits by itself when the node does. If caffeinate quits early it is started
// again after a pause. An update or rollback re-executes the node with the
// same pid, so the caffeinate from before is reused rather than doubled.
func keepAwake() {
	const bin = "/usr/bin/caffeinate"
	if _, err := os.Stat(bin); err != nil {
		log.Printf("keep awake: %s not found; the Mac may sleep and drop off the controller", bin)
		return
	}
	pid := strconv.Itoa(os.Getpid())
	logged := false
	for {
		if out, err := exec.Command("/bin/ps", "-axo", "ppid=,command=").Output(); err == nil && caffeinateFor(string(out), os.Getpid()) {
			time.Sleep(time.Minute)
			continue
		}
		start := time.Now()
		err := exec.Command(bin, "-i", "-w", pid).Run()
		if !logged || time.Since(start) > time.Hour {
			log.Printf("keep awake: caffeinate stopped (%v); starting it again", explainErr(err))
			logged = true
		}
		time.Sleep(time.Minute)
	}
}
