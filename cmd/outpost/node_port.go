package main

// The port of a program this node starts. Outpost picks a free one and names it on the program's command line, so another
// program can take it before ours opens it. That is nobody's fault and says nothing about the model: ours is started
// again with another port (maxPorts in all). Each manager does that in its own place, because each has its own way to wait.

import (
	"errors"
	"log"
	"net/http"
	"strings"
	"time"
)

// What each program writes when it cannot listen on its port.
const (
	portTaken     = "couldn't bind HTTP server socket" // llama-server
	portTakenSD   = "failed to listen on"              // sd-server
	portTakenVLLM = "address already in use"           // vllm serve: Python's OSError, compared in lower case
	portTakenRPC  = "Failed to create server socket"   // ggml-rpc-server
)

// maxPorts is how many ports one start tries before it fails.
const maxPorts = 3

// errPortTaken says that a program ended because another one has its port.
var errPortTaken = errors.New("another program took the port")

// newPort picks the port of a server this node is about to start.
func (n *Node) newPort() (int, error) {
	if n.pickPort != nil {
		return n.pickPort()
	}
	return freePort()
}

// answersAnyone reports whether url gives its answer to a request without a key. Ours are started with a key and refuse
// that, so it is another program on the port that ours was to have, and its "ready" does not count.
func answersAnyone(client *http.Client, url string) bool {
	resp, err := client.Get(url)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// refusesNoKey reports whether url turns away a request without a key (401 or 403), as a llama-server started with a
// key does for /props. Any other answer, or none, is not our server: a program with no such page says 404, and one that
// says yes to everything 200.
func refusesNoKey(client *http.Client, url string) bool {
	resp, err := client.Get(url)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden
}

// ownAfter is how long a server that says it is ready, but does not turn away a request without its key, must go on
// running before it counts as ours after all. A server of ours that lost its port ends within moments of its start,
// so one that still runs after this has the port, and its build just does not ask for the key there (every llama.cpp
// build from b4000 to b13696 does: checked 2026-12-25). Without this, such a build would never get a model ready.
var ownAfter = 15 * time.Second

// ownCheck is the question "is the server that answers on our port the one we started?", for one started process.
type ownCheck struct {
	since time.Time // when it first said ready without refusing a request that has no key
	said  bool
}

// ours reports whether the server at base, which just said that it is ready, counts as the one this node started.
// The caller looks at its own process between two calls: this only answers for a process that still runs.
// lostPort: the process has written that it could not listen, so whatever answers is not it, however long it lingers.
func (o *ownCheck) ours(client *http.Client, base, what string, lostPort bool) bool {
	if refusesNoKey(client, base+"/props") {
		return true
	}
	if lostPort {
		return false
	}
	if o.since.IsZero() {
		o.since = time.Now()
	}
	if time.Since(o.since) < ownAfter {
		return false
	}
	if !o.said {
		o.said = true
		log.Printf("%s answers a request without its key and has kept running for %s, so it is taken for the server this node started: this llama.cpp build does not ask for the key on /props", what, ownAfter)
	}
	return true
}

// vllmPortTaken looks at the end of what vLLM wrote only: it writes much, and an earlier line is not why it ended.
func vllmPortTaken(out string) bool {
	return strings.Contains(strings.ToLower(lastLines(out, 20)), portTakenVLLM)
}
