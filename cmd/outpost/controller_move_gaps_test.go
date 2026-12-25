package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func readWhere(t *testing.T, c *Controller) (w whereFile) {
	t.Helper()
	b, err := os.ReadFile(c.wherePath())
	if err != nil || json.Unmarshal(b, &w) != nil {
		t.Fatalf("where.json: %v %s", err, b)
	}
	return w
}

func putWhere(t *testing.T, c *Controller, w whereFile) {
	t.Helper()
	b, _ := json.Marshal(w)
	if err := os.WriteFile(c.wherePath(), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// startAgain is the next start of the controller on c's data.
func startAgain(t *testing.T, c *Controller, change func(*Controller)) *Controller {
	t.Helper()
	next := moveController(t)
	next.dataDir = c.dataDir
	if change != nil {
		change(next)
	}
	next.noteMoves()
	return next
}

// The built-in node is on the controller's own machine: nobody has to run anything on it after a move.
func TestAMoveWithOnlyTheBuiltInNode(t *testing.T) {
	builtin := func(c *Controller) { c.nodes = map[string]*NodeRec{"nd_l": {ID: "nd_l", Local: true}} }
	c := startAgain(t, moveController(t), builtin)
	if n := startAgain(t, c, func(x *Controller) { builtin(x); x.advertise = "https://192.0.2.20:8443" }).moveNotes(); len(n) != 0 {
		t.Errorf("another address: %v", n)
	}
	w := readWhere(t, c)
	w.Host, w.Machine = "old-box", "0000"
	putWhere(t, c, w)
	n := startAgain(t, c, func(x *Controller) { builtin(x); x.advertise = w.Advertise }).moveNotes()
	if len(n) != 1 || !strings.Contains(n[0], "old-box") || strings.Contains(n[0], "may not exist here") {
		t.Errorf("another machine of the same kind: %v", n)
	}
}

// A changed address on record is only kept back when it was worked out from the network of this same machine.
func TestWhenAnAddressCountsAsChanged(t *testing.T) {
	for name, tc := range map[string]struct {
		auto  bool
		moved bool
		notes int
	}{
		"worked out, same machine": {true, false, 0},
		"given by hand":            {false, false, 1},
		"another machine":          {true, true, 2},
	} {
		c := startAgain(t, moveController(t), nil)
		w := readWhere(t, c)
		if tc.moved {
			w.Machine, w.Host = "0000", "old-box"
			putWhere(t, c, w)
		}
		next := startAgain(t, c, func(x *Controller) { x.advertise, x.advertiseAuto = "https://127.0.0.1:8443", tc.auto })
		if n := next.moveNotes(); len(n) != tc.notes {
			t.Errorf("%s: %v, want %d notices", name, n, tc.notes)
		}
	}
	// An address this machine still has is no change either, on the same port only.
	ips := localIPs()
	if len(ips) == 0 {
		t.Skip("this machine has no network")
	}
	was := "https://" + ips[0].String()
	if !sameMachineAddress(was+":8443", "https://192.0.2.99:8443") || sameMachineAddress(was+":8443", "https://192.0.2.99:9443") || sameMachineAddress(was+":8443", "") {
		t.Errorf("%s is this machine's", was)
	}
}

// The list of starts stays short however long the controller lives, and it is the newest ones that stay.
func TestStartsAreKeptUpToALimit(t *testing.T) {
	c := startAgain(t, moveController(t), nil)
	w := readWhere(t, c)
	w.Starts = nil
	for i := range maxStarts {
		w.Starts = append(w.Starts, fmt.Sprint("s", i))
	}
	w.BlindUntil = time.Now().Add(-time.Minute)
	putWhere(t, c, w)
	next := startAgain(t, c, nil)
	got := readWhere(t, c)
	if len(got.Starts) != maxStarts || got.Starts[0] != "s1" || got.Starts[maxStarts-1] != next.startLine() {
		t.Errorf("%d starts, from %s to %s", len(got.Starts), got.Starts[0], got.Starts[len(got.Starts)-1])
	}
	// A node that names this very start, or one just dropped from the list in this run, is no surprise.
	next.sawLine("nd_1", "one", next.startLine())
	next.sawLine("nd_1", "one", "s0")
	if n := next.moveNotes(); len(n) != 0 {
		t.Errorf("a start of this data: %v", n)
	}
	next.sawLine("nd_1", "one", "elsewhere")
	if n := next.moveNotes(); len(n) != 1 {
		t.Errorf("a start of another copy: %v", n)
	}
	if ev := next.nodeEventsStore().events["nd_1"]; len(ev) != 1 || !strings.Contains(ev[0].Text, "another copy") {
		t.Errorf("the node's history: %+v", ev)
	}
}

// When where.json cannot be written, no node is told this start: the next start would not know it.
func TestAStartThatCannotBeRecorded(t *testing.T) {
	c := moveController(t)
	if err := os.MkdirAll(filepath.Join(c.wherePath(), "in the way"), 0o700); err != nil {
		t.Fatal(err)
	}
	c.noteMoves()
	if c.startLine() != "" {
		t.Error("nodes are told a start that is on no record")
	}
	if c.saveWhere(nil) {
		t.Error("a save that did not happen counts as done")
	}
	os.RemoveAll(c.wherePath())
	os.WriteFile(c.wherePath(), []byte("{"), 0o600)
	if c.saveWhere(nil) {
		t.Error("a damaged file was written again from nothing")
	}
}

// Notices about strangers' keys are not kept over a restart, the others are; the same notice is said once and the
// list has an end.
func TestWhichMoveNoticesStay(t *testing.T) {
	c := startAgain(t, moveController(t), nil)
	c.noteUnknownNode("192.0.2.7:5000")
	c.noteUnknownNode("not an address")
	c.noteMove("keep me")
	c.noteMove("keep me")
	c.saveWhere(nil)
	if n := c.moveNotes(); len(n) != 3 || !strings.Contains(n[1], "not an address") {
		t.Fatalf("%v", n)
	}
	if n := startAgain(t, c, nil).moveNotes(); !slices.Equal(n, []string{"keep me"}) {
		t.Errorf("after a restart: %v", n)
	}
	for i := range 40 {
		c.noteMove(fmt.Sprint("notice ", i))
	}
	if n := len(c.moveNotes()); n != 30 {
		t.Errorf("%d notices", n)
	}
	c.dropNotes("notice")
	if n := c.moveNotes(); len(n) != 3 {
		t.Errorf("after dropping some: %v", n)
	}
}

// After a restore the old port and address are said, when the backup knows them.
func TestWhereTheBackupRan(t *testing.T) {
	c := startAgain(t, moveController(t), nil)
	w := readWhere(t, c)
	w.Host = "old-box"
	putWhere(t, c, w)
	got := restoredWhere(c.dataDir)
	for _, want := range []string{"ran on old-box", "--listen :8443", "--advertise https://192.0.2.10:8443", "outpost uninstall controller"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in: %s", want, got)
		}
	}
	w.Advertise = ""
	putWhere(t, c, w)
	if got := restoredWhere(c.dataDir); got != "" {
		t.Errorf("without an address: %s", got)
	}
	os.WriteFile(c.wherePath(), []byte("{"), 0o600)
	if got := restoredWhere(c.dataDir); got != "" {
		t.Errorf("a damaged where.json: %s", got)
	}
	if got := restoredWhere(t.TempDir()); got != "" {
		t.Errorf("a backup without where.json: %s", got)
	}
}
