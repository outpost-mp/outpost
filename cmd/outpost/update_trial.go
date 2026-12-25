package main

// Update trial: after an update is installed, the new version is "on trial"
// until it has run for trialHealthyAfter. If it starts more than
// trialMaxStarts times without getting that far (it crashes on start), it
// rolls back to the version that installed it, the same way the Rollback
// button does. That catches crash loops. A node has a second rule further
// down: its trial ends on a connection, not on time. State lives in
// agent/trial.json.

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"time"
)

const (
	trialMaxStarts    = 3
	trialHealthyAfter = 90 * time.Second
)

type updateTrial struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Starts int    `json:"starts"`
}

func trialPath(agentDir string) string { return filepath.Join(agentDir, "trial.json") }

func readTrial(agentDir string) (updateTrial, bool) {
	var t updateTrial
	b, err := os.ReadFile(trialPath(agentDir))
	if err != nil || json.Unmarshal(b, &t) != nil || t.To == "" || t.From == "" {
		return t, false
	}
	return t, true
}

func writeTrial(agentDir string, t updateTrial) {
	if b, err := json.Marshal(t); err == nil {
		_ = writeFileAtomic(trialPath(agentDir), b, 0o644)
	}
}

// beginTrial is called when an update has been installed.
func beginTrial(agentDir, from, to string) {
	if from == "" || from == to {
		return
	}
	writeTrial(agentDir, updateTrial{From: from, To: to})
}

// trialRollbackTarget is looked at first thing at start-up (checkTrial). It returns the version to roll
// back to when this (trial) version has failed to start too often; it has
// then already pinned that version, and the caller restarts into it.
func trialRollbackTarget(agentDir, running string) (agentCopy, bool) {
	t, ok := readTrial(agentDir)
	if !ok || t.To != running {
		return agentCopy{}, false
	}
	t.Starts++
	if t.Starts <= trialMaxStarts {
		writeTrial(agentDir, t)
		return agentCopy{}, false
	}
	target, err := prepareRollback(agentDir, t.From) // also ends the trial; when it fails, the next start tries again
	if err != nil {
		log.Printf("update trial: %s failed to start %d times but cannot roll back to %s: %v", running, t.Starts-1, t.From, explainErr(err))
		return agentCopy{}, false
	}
	msg := "Outpost " + running + " started " + strconv.Itoa(t.Starts-1) + " times without staying up for " +
		strconv.Itoa(int(trialHealthyAfter/time.Second)) + " seconds, so this machine went back to " + t.From + "."
	log.Printf("update trial: %s", msg)
	noteTrialFailed(agentDir, running+"\n"+msg)
	clearStarts(filepath.Dir(agentDir)) // a controller's: the older version must not begin in safe mode for the failed one's crashes
	return target, true
}

// checkTrial rolls back and restarts when the trial failed. On Windows only the
// child process counts (the launcher process starts it each time).
func checkTrial(agentDir string, args []string) {
	if runtime.GOOS == "windows" && os.Getenv("OUTPOST_CHILD") != "1" {
		return
	}
	if target, ok := trialRollbackTarget(agentDir, Version); ok {
		restartInto(target.path, args)
		os.Remove(trialFailedPath(agentDir)) // the older version did not start: this one goes on, and must not report itself
	}
}

// trialStopped takes back the count of this start: somebody stopped the program, so it did not fail.
func trialStopped(agentDir string) {
	if t, ok := readTrial(agentDir); ok && t.To == Version && t.Starts > 0 {
		t.Starts--
		writeTrial(agentDir, t)
	}
}

// trialHealthy ends the trial once this version has stayed up long enough.
func trialHealthy(agentDir string) {
	time.Sleep(trialHealthyAfter)
	if t, ok := readTrial(agentDir); ok && t.To == Version {
		os.Remove(trialPath(agentDir))
		log.Printf("update trial: %s has stayed up %s; it is the kept version", Version, trialHealthyAfter)
	}
}

// ---- a node's trial also needs a connection ----
//
// Staying up is not enough for a node: the usual bad update does not crash,
// it starts and then cannot talk to the controller, and the node stays
// offline until someone logs in to it. So a node's trial ends on its first
// accepted connection (trialConnected), and trialWatch rolls the node back
// when the new version has had trialConnectWait without one although the
// controller is there. A controller that is down or being updated is never a
// reason to roll back: then the node just keeps waiting.

var (
	trialConnectWait  = 10 * time.Minute
	trialConnectCheck = 30 * time.Second
)

// trialConnected ends the trial: this version reached the controller.
func trialConnected(agentDir string) {
	if t, ok := readTrial(agentDir); ok && t.To == Version {
		os.Remove(trialPath(agentDir))
		log.Printf("update trial: %s connected to the controller; it is the kept version", Version)
	}
}

func trialFailedPath(agentDir string) string { return filepath.Join(agentDir, "trial_failed.json") }

// noteTrialFailed leaves a line for the version this machine goes back to. A node
// reports it to the controller in its next Hello (trialFailedNote), a controller holds
// the version back (holdOwnTrialFailed). A controller from before it read the note leaves it
// there, so the reader must expect one about a version it has long passed.
func noteTrialFailed(agentDir, msg string) {
	_ = writeFileAtomic(trialFailedPath(agentDir), []byte(msg), 0o644)
}

// takeTrialFailed returns the note once ("<failed version>\n<message>") and removes it.
func takeTrialFailed(agentDir string) string {
	b, err := os.ReadFile(trialFailedPath(agentDir))
	if err != nil {
		return ""
	}
	os.Remove(trialFailedPath(agentDir))
	return string(b)
}

// trialStayedUp is the node's 90-second mark: the new version is not crash
// looping, so later restarts (a reboot while the controller is away) start
// the count again. The trial itself stays open until a connection.
func trialStayedUp(agentDir string) {
	time.Sleep(trialHealthyAfter)
	if t, ok := readTrial(agentDir); ok && t.To == Version && t.Starts != 0 {
		t.Starts = 0
		writeTrial(agentDir, t)
	}
}

// trialWatchStep is one look at the trial. reachableFor is how long the
// controller has answered without a break while this version still had no
// accepted connection. It returns the copy to go back to when the time is up.
func trialWatchStep(agentDir string, reachableFor time.Duration) (agentCopy, bool) {
	t, ok := readTrial(agentDir)
	if !ok || t.To != Version {
		return agentCopy{}, false // no trial, or it ended (connected, or a deliberate rollback)
	}
	if reachableFor < trialConnectWait {
		return agentCopy{}, false
	}
	target, err := prepareRollback(agentDir, t.From) // also ends the trial and pins the old version
	if err != nil {
		log.Printf("update trial: %s cannot connect but cannot roll back to %s: %v", Version, t.From, explainErr(err))
		os.Remove(trialPath(agentDir)) // do not try again every 30 s
		return agentCopy{}, false
	}
	msg := "Outpost " + Version + " could not connect to the controller for " + trialWaitText() +
		" although the controller was reachable, so this node went back to " + t.From + "."
	log.Printf("update trial: %s", msg)
	noteTrialFailed(agentDir, Version+"\n"+msg)
	return target, true
}

func trialWaitText() string {
	return strconv.Itoa(int(trialConnectWait/time.Minute)) + " minutes"
}
