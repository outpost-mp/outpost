//go:build windows

package main

import (
	"errors"
	"log"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// Windows cannot replace a running process, so the first process acts as a
// small launcher: it runs the newest copy as a child and starts it again
// whenever the child exits with relaunchExitCode after installing an update.

func isChild() bool { return os.Getenv("OUTPOST_CHILD") == "1" }

func launchNewest(agentDir string, args []string) {
	if isChild() {
		keepRunningVersion(agentDir) // the service starts the installed outpost.exe as the child: without this the first update had no version to go back to
		return
	}
	if _, ok := newestCopy(agentDir); !ok {
		ensureSelfCopy(agentDir)
		adoptInstalledBinary(agentDir)
		return
	}
	runChildLoop(agentDir, args)
}

func runChildLoop(agentDir string, args []string) {
	releaseEnvLog() // the child writes node.log and must be able to rename it
	pick := newStartPicker(agentDir)
	for {
		c, ok := pick.next()
		if !ok {
			log.Printf("launcher: no installed version could be started")
			os.Exit(1)
		}
		log.Printf("launcher: starting %s", c.path)
		cmd := exec.Command(c.path, stripJoin(args)...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		cmd.Env = append(os.Environ(), "OUTPOST_CHILD=1")
		if err := cmd.Start(); err != nil {
			log.Printf("launcher: %s could not be started: %v", c.path, explainErr(err))
			pick.failed(c)
			time.Sleep(launchRetryWait)
			continue
		}
		pick.started(c)
		err := cmd.Wait()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			switch childExitAction(ee.ExitCode()) {
			case "relaunch":
				_ = os.Setenv(replacedRunningEnv, "1") // for the next child: what the last one started lives on (projects_git.go)
				pick.reset()
				continue
			case "quit":
				os.Exit(exitQuit) // quit from the tray icon, or a start the child refused
			}
		}
		if err != nil {
			log.Printf("launcher: child exited: %v", explainErr(err))
			os.Exit(1)
		}
		os.Exit(0)
	}
}

func relaunch(agentDir string, args []string) {
	if isChild() {
		os.Exit(relaunchExitCode)
	}
	// Not running under a launcher (the node started with no newer copy to
	// switch to). Running the child loop here would leave this process's
	// connection, control port and timers alive next to the new version, and
	// the two would keep replacing each other at the controller. Start a fresh
	// process instead (it becomes the launcher for the newest copy) and exit.
	self, err := os.Executable()
	if err != nil {
		log.Printf("relaunch: %v", explainErr(err))
		return
	}
	cmd := exec.Command(self, stripJoin(args)...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), replacedRunningEnv+"=1") // as in runChildLoop; the new process hands it to its child
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
	if err := cmd.Start(); err != nil {
		log.Printf("relaunch: starting %s: %v", self, explainErr(err))
		return
	}
	log.Printf("relaunch: started %s (pid %d); this process exits", self, cmd.Process.Pid)
	os.Exit(0)
}

// restartInto restarts into the pinned copy (rollback); the launcher picks it.
func restartInto(path string, args []string) { relaunch("", args) }
