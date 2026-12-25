package main

// The port of a program this node starts. Outpost picks a free one and names it on the program's command line, so another
// program can take it before ours opens it. That is nobody's fault and says nothing about the model: ours is started
// again with another port (maxPorts in all). Each manager does that in its own place, because each has its own way to wait.

import (
	"errors"
	"net/http"
	"strings"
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

// vllmPortTaken looks at the end of what vLLM wrote only: it writes much, and an earlier line is not why it ended.
func vllmPortTaken(out string) bool {
	return strings.Contains(strings.ToLower(lastLines(out, 20)), portTakenVLLM)
}
