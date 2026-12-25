//go:build !windows

package main

import (
	"os/exec"
	"testing"
	"time"
)

// A restart, rollback or update replaces the node's process. Every server program it started must be
// stopped first: the new process cannot see them, so one left running keeps its memory and port.
func TestStopServersStopsEveryServer(t *testing.T) {
	n := &Node{dataDir: t.TempDir(), stats: newStatSampler()}
	n.llama, n.embed, n.speech, n.rerank, n.sd, n.rpc = newLlamaMgr(n), newEmbedMgr(n), newSpeechMgr(n), newRerankMgr(n), newSDMgr(n), newRPCMgr(n)
	start := func() (*exec.Cmd, chan struct{}) {
		cmd := exec.Command("sleep", "300")
		if err := cmd.Start(); err != nil {
			t.Skipf("cannot start a test program: %v", err)
		}
		exited := make(chan struct{})
		go func() { _ = cmd.Wait(); close(exited) }()
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		return cmd, exited
	}
	var cmds []*exec.Cmd
	var exits []chan struct{}
	add := func() (*exec.Cmd, chan struct{}) {
		c, e := start()
		cmds, exits = append(cmds, c), append(exits, e)
		return c, e
	}
	n.llama.cmd, n.llama.exited = add()
	keep := func(how childStop) *child {
		c, e := add()
		return &child{n: n, cmd: c, exited: e, how: how}
	}
	n.embed.srv, n.speech.srv, n.rerank.srv = keep(smallStop), keep(smallStop), keep(smallStop)
	n.sd.srv, n.rpc.srv = keep(sdStop), keep(rpcStop)

	done := make(chan struct{})
	go func() { n.stopServers(false); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("stopServers did not return")
	}
	names := []string{"chat model", "embedding", "speech", "rerank", "picture", "lending"}
	for i, e := range exits {
		select {
		case <-e:
		case <-time.After(5 * time.Second):
			t.Errorf("the %s server (pid %d) is still running after stopServers", names[i], cmds[i].Process.Pid)
		}
	}
}
