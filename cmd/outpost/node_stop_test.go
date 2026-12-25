//go:build !windows

package main

import (
	"testing"
	"time"
)

// A restart, rollback or update replaces the node's process. Every server program it started must be
// stopped first: the new process cannot see them, so one left running keeps its memory and port.
func TestStopServersStopsEveryServer(t *testing.T) {
	n := &Node{dataDir: t.TempDir(), stats: newStatSampler()}
	n.llama, n.embed, n.speech, n.rerank, n.sd, n.rpc = newLlamaMgr(n), newEmbedMgr(n), newSpeechMgr(n), newRerankMgr(n), newSDMgr(n), newRPCMgr(n)
	start := func(how childStop) *child { return testChild(t, n, how, "exec sleep 300") }
	n.llama.srv = start(llamaStop)
	n.embed.srv, n.speech.srv, n.rerank.srv = start(smallStop), start(smallStop), start(smallStop)
	n.sd.srv, n.rpc.srv = start(sdStop), start(rpcStop)
	all := []*child{n.llama.srv, n.embed.srv, n.speech.srv, n.rerank.srv, n.sd.srv, n.rpc.srv}

	done := make(chan struct{})
	go func() { n.stopServers(false); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("stopServers did not return")
	}
	names := []string{"chat model", "embedding", "speech", "rerank", "picture", "lending"}
	for i, c := range all {
		select {
		case <-c.exited:
		case <-time.After(5 * time.Second):
			t.Errorf("the %s server (pid %d) is still running after stopServers", names[i], c.cmd.Process.Pid)
		}
	}
}
