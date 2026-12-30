package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Faults that reviews of the node had written down and left (docs/roadmap, "Found and left").

// loadedStartNode is a node with model m loaded, whose next starts of llama-server fail while noStart is set.
func loadedStartNode(t *testing.T) (s *startNode, sent func() []Envelope, noStart *atomic.Bool) {
	t.Helper()
	s = newStartNode(t)
	sent = recordNodeSends(t, s.Node)
	noStart = new(atomic.Bool)
	s.pickPort = func() (int, error) {
		if noStart.Load() {
			return 0, errors.New("no port to be had")
		}
		return freePort()
	}
	s.model("m", "m.gguf")
	s.loadAsked(ModelLoad{Name: "m", GPULayers: "0", Ctx: 2048}, s.llama.beginLoad("m"))
	if m, ready, _, _ := s.llama.status(); m != "m" || !ready {
		t.Fatalf("the model did not load: %s", s.lastErr())
	}
	waitFor(t, func() bool { return slices.Contains(statusesOf(sent(), "model.load"), "ready") })
	return s, sent, noStart
}

func (s *startNode) killServer() {
	s.llama.mu.Lock()
	proc := s.llama.srv.cmd.Process
	s.llama.mu.Unlock()
	proc.Kill()
}

// noRestart waits until the node knows that the server could not be started again.
func (s *startNode) noRestart(t *testing.T) {
	t.Helper()
	waitFor(t, func() bool {
		s.llama.mu.Lock()
		defer s.llama.mu.Unlock()
		return s.llama.againErr != nil
	})
}

// llama-server ends by itself and cannot be started again: the controller must hear that, as it does for a load
// that fails. Before, the node just showed no model.
func TestServerThatCannotBeStartedAgainIsReported(t *testing.T) {
	s, sent, noStart := loadedStartNode(t)
	noStart.Store(true)
	s.killServer()
	waitFor(t, func() bool {
		return slices.ContainsFunc(statusesOf(sent(), "model.load"), func(st string) bool {
			return strings.HasPrefix(st, "failed: ") && strings.Contains(st, "could not be started again") && strings.Contains(st, "no port to be had")
		})
	})
	if m, ready, _, e := s.llama.status(); m != "" || ready || !strings.Contains(e, "could not be started again") {
		t.Errorf("the node says model %q, ready %v, error %q", m, ready, e)
	}
	// The next load works and is not touched by what was before it.
	noStart.Store(false)
	s.llama.load(ModelLoad{Name: "m", GPULayers: "0", Ctx: 2048})
	if m, ready, _, e := s.llama.status(); m != "m" || !ready || e != "" {
		t.Errorf("a load after that: model %q, ready %v, error %q", m, ready, e)
	}
}

// The server of a load ends after it was ready and cannot be started again, while the load is still on its way to its
// last report. The controller hears one end of the load, or "ready" and then "failed", never the other way round.
func TestLoadDoesNotSayReadyAfterFailed(t *testing.T) {
	for point, want := range map[string][]string{
		"load:done":      {"failed"},          // before the load has looked: it does not say ready
		"load:reporting": {"ready", "failed"}, // after it: it corrects itself
	} {
		t.Run(point, func(t *testing.T) {
			s, sent, noStart := loadedStartNode(t)
			before := len(statusesOf(sent(), "model.load"))
			s.llama.pause = once(point, func() {
				noStart.Store(true)
				s.killServer()
				s.noRestart(t)
			})
			s.loadAsked(ModelLoad{Name: "m", GPULayers: "0", Ctx: 4096}, s.llama.beginLoad("m"))
			ends := func() (out []string) {
				for _, st := range statusesOf(sent(), "model.load")[before:] {
					if st, _, _ := strings.Cut(st, ":"); st == "ready" || st == "failed" {
						out = append(out, st)
					}
				}
				return out
			}
			waitFor(t, func() bool { return len(ends()) >= len(want) })
			time.Sleep(100 * time.Millisecond) // a report too many would come now
			if got := ends(); !slices.Equal(got, want) {
				t.Errorf("the controller heard %q, want %q", got, want)
			}
			if ml := s.savedAutoload(); ml == nil || ml.Ctx != 2048 {
				t.Errorf("saved for the next start: %+v, want the load before", ml)
			}
		})
	}
}

// A load of the running model with other settings is refused because a request is being answered. The settings that
// run stay the ones that are loaded at the next start.
func TestRefusedLoadIsNotSavedForTheNextStart(t *testing.T) {
	wasPatience := answerPatience
	t.Cleanup(func() { answerPatience = wasPatience })
	answerPatience = 0 // the model stays busy here, so waiting for it to finish only takes time
	s, _, _ := loadedStartNode(t)
	load := func(ctx int) {
		s.loadAsked(ModelLoad{Name: "m", GPULayers: "0", Ctx: ctx}, s.llama.beginLoad("m"))
	}
	saved := func(want int) {
		t.Helper()
		if ml := s.savedAutoload(); ml == nil || ml.Ctx != want {
			t.Errorf("saved for the next start: %+v, want a context of %d", ml, want)
		}
	}
	saved(2048)
	if e := s.llama.takeTurn("m"); e != nil {
		t.Fatal(e.Message)
	}
	load(4096)
	saved(2048)
	s.llama.mu.Lock()
	s.llama.busy--
	s.llama.mu.Unlock()
	load(4096)
	saved(4096)
}

// A model unloaded for idleness does not start again for a request, and is put back so that the next request tries once
// more. An Unload, or a stop such as lending memory makes, that arrives in that moment wins.
func TestUnloadAfterAFailedWakeIsKept(t *testing.T) {
	for name, tc := range map[string]struct {
		meanwhile func(l *llamaMgr)
		want      string
	}{
		"nothing": {func(l *llamaMgr) {}, "m"},
		"unload":  {func(l *llamaMgr) { l.stopIf(l.begin()) }, ""},
		"lending": {func(l *llamaMgr) { l.stop() }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			s, _, noStart := loadedStartNode(t)
			if _, err := s.llama.unloadNow("test"); err != nil {
				t.Fatal(err)
			}
			noStart.Store(true)
			s.llama.pause = once("wake:failed", func() { tc.meanwhile(s.llama) })
			if e := s.llama.wake("m"); e == nil {
				t.Fatal("the model woke without a port")
			}
			if got := s.llama.coldModel(); got != tc.want {
				t.Errorf("the model to load at the next request is %q, want %q", got, tc.want)
			}
		})
	}
}

// The forwarders of a pooled model are closed when its server is given up, after the last restart and when it cannot be
// started at all.
func TestForwardersCloseWhenTheServerIsGivenUp(t *testing.T) {
	for _, cannotStart := range []bool{false, true} {
		t.Run(fmt.Sprintf("cannot start %v", cannotStart), func(t *testing.T) {
			s, _, noStart := loadedStartNode(t)
			restarts := 0
			if !cannotStart {
				restarts = 3
			}
			epoch, _ := s.llama.stopIf(s.llama.begin())
			ml := ModelLoad{Name: "m", RPCPeers: []RPCPeer{{Name: "helper", Addr: "127.0.0.1:9", Fingerprint: "x", Token: "t"}}}
			if err := s.llama.start(s.rt, ml, "/models/m.gguf", restarts, epoch); err != nil {
				t.Fatal(err)
			}
			if err := s.llama.waitReady(epoch, 20*time.Second); err != nil {
				t.Fatal(err)
			}
			s.llama.mu.Lock()
			addr := s.llama.fwds[0].ln.Addr().String()
			s.llama.mu.Unlock()
			open := func() bool {
				c, err := net.Dial("tcp", addr)
				if err == nil {
					c.Close()
				}
				return err == nil
			}
			if !open() {
				t.Fatal("the forwarder does not listen while the model runs")
			}
			noStart.Store(cannotStart)
			s.killServer()
			waitFor(t, func() bool { return !open() })
		})
	}
}

// A small model server that dies while nobody asks for it is not counted as running, and starts again when needed.
func TestSmallServerThatDiesIsForgotten(t *testing.T) {
	s := newStartNode(t)
	s.model("small", "small.gguf")
	s.embed = newEmbedMgr(s.Node)
	t.Cleanup(s.embed.stop)
	if _, ei := s.embed.ensure(context.Background(), "small"); ei != nil {
		t.Fatal(ei.Message)
	}
	if m := s.embed.modelName(); m != "small" {
		t.Fatalf("running with %q", m)
	}
	s.embed.mu.Lock()
	proc := s.embed.srv.cmd.Process
	s.embed.mu.Unlock()
	proc.Kill()
	waitFor(t, func() bool { return s.embed.modelName() == "" })
	if _, ei := s.embed.ensure(context.Background(), "small"); ei != nil || s.embed.modelName() != "small" {
		t.Errorf("it did not start again: %v", ei)
	}
}

// A picture server that never answers is stopped when its time is up.
func TestPictureServerThatNeverAnswersIsStopped(t *testing.T) {
	old := sdReadyLimit
	sdReadyLimit = 1500 * time.Millisecond
	t.Cleanup(func() { sdReadyLimit = old })
	n := sdTestNode(t, "b1")
	dir := filepath.Join(n.sdDir(), "b1-linux-x64-cpu")
	os.Remove(filepath.Join(dir, "sd-server"))
	pidFile := filepath.Join(dir, "pid")
	writeAt(t, filepath.Join(dir, "sd-server"), "#!/bin/sh\ncase \"$*\" in *--listen-port*) ;; *) exit 0;; esac\necho $$ > '"+pidFile+"'\nexec sleep 60\n")
	if err := os.Chmod(filepath.Join(dir, "sd-server"), 0o755); err != nil {
		t.Fatal(err)
	}
	res, _ := runGenJob(t, n, fluxSpec())
	if res.Status != "failed" || res.Error == nil || !strings.Contains(res.Error.Message, "timed out waiting") {
		t.Fatalf("%+v %v", res, res.Error)
	}
	if _, err := os.Stat(pidFile); err != nil {
		t.Fatal("the picture server was never started")
	}
	if n.sd.running() {
		t.Error("the picture server is left running")
	}
}

// Reports about operations have a limit too, for a node that is away for long: the oldest go, after what jobs left.
func TestOperationReportsHaveALimit(t *testing.T) {
	swap(t, mailMax, 100)
	n := &Node{}
	n.mail.add(mailItem{seq: 1, typ: "job.result", job: "a", b: make([]byte, 30)})
	for seq := int64(2); seq <= 20; seq++ {
		n.mail.add(mailItem{seq: seq, typ: "node.op_status", b: make([]byte, 20)})
	}
	var left []int64
	for _, it := range n.mail.items {
		left = append(left, it.seq)
	}
	if !slices.Equal(left, []int64{16, 17, 18, 19, 20}) || n.mail.bytes != 100 {
		t.Errorf("left %v, %d bytes", left, n.mail.bytes)
	}
}

// systemd reads % and $ in a service's command line as its own, so a new data folder with one is refused. One that the
// installed service uses already is not: it runs.
func TestInstallRefusesAFolderSystemdMisreads(t *testing.T) {
	unixOnly(t)
	unit := func(dir string) string {
		return unitText("node", "Outpost node", "alice", "/home/alice", []string{"node", "--data", dir})
	}
	for _, tc := range []struct {
		dir, unit string
		ok        bool
	}{
		{"/srv/outpost data", "", true},
		{"/srv/50% x", "", false},
		{"/srv/${HOME}", "", false},
		{"/srv/50% x", unit("/srv/other"), false},
		{"/srv/50% x", unit("/srv/50% x"), true},
		{"/srv/50% x/", unit("/srv/50% x"), true},
	} {
		err := unitFolderOK(tc.dir, tc.unit)
		if (err == nil) != tc.ok || err != nil && (!strings.Contains(err.Error(), tc.dir) || !strings.Contains(err.Error(), "--data DIR")) {
			t.Errorf("%s: %v", tc.dir, err)
		}
	}

	// Before anything is made and before the join code is used.
	u, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	dir := filepath.Join(t.TempDir(), "50% x")
	if err := installNode([]string{"--user", u.Username, "--data", dir, "--join", "not a code"}); err == nil || !strings.Contains(err.Error(), "--data DIR") {
		t.Errorf("install node: %v", err)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("the folder was made")
	}
}
