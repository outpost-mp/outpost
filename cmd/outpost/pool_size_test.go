package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestPoolDevices(t *testing.T) {
	cpu := &Hello{OS: "linux", Arch: "amd64"}
	gpus := func(n int) *Hello {
		return &Hello{OS: "linux", Arch: "amd64", VulkanAvailable: true, GPUs: make([]GPUInfo, n)}
	}
	igpu := &Hello{OS: "linux", Arch: "amd64", VulkanAvailable: true, IntegratedGPUs: make([]GPUInfo, 1)}
	both := gpus(1)
	both.IntegratedGPUs = make([]GPUInfo, 1)
	noDriver := &Hello{OS: "linux", Arch: "amd64", GPUs: make([]GPUInfo, 2)}
	mac := &Hello{OS: "darwin", Arch: "arm64", GPUs: []GPUInfo{{Vendor: "apple"}}}
	for _, tc := range []struct {
		what    string
		main    *Hello
		helpers []*Hello
		want    int
	}{
		{"processors only", cpu, []*Hello{cpu, cpu}, 3},
		{"a card on the main node", gpus(1), []*Hello{cpu}, 3},
		{"a helper lends every card", cpu, []*Hello{gpus(4)}, 5},
		{"built-in graphics count alone", igpu, []*Hello{igpu}, 3},
		{"next to a card only a helper's count", both, []*Hello{both}, 4},
		{"cards without a driver are not used", noDriver, []*Hello{noDriver}, 2},
		{"a Mac has its processor, Accelerate and Metal", mac, []*Hello{mac}, 4},
		{"a node that never reported", nil, []*Hello{nil}, 2},
	} {
		if got := poolDevices(tc.main, tc.helpers); got != tc.want {
			t.Errorf("%s: %d devices, want %d", tc.what, got, tc.want)
		}
	}
}

// Sixteen helpers made llama-server abort (measured with llama.cpp built from source); fifteen work.
func TestPoolTooBigIsRefused(t *testing.T) {
	c := testController(t)
	c.nodes, c.conns = map[string]*NodeRec{}, map[string]*nodeConn{}
	add := func(id string) {
		c.nodes[id] = &NodeRec{ID: id, Name: id, Hello: &Hello{OS: "linux", Arch: "amd64", Peer: &PeerInfo{Port: 1, Fingerprint: "f", Stream: true}}}
		c.conns[id] = &nodeConn{}
	}
	add("main")
	var pool []string
	for i := range 16 {
		id := fmt.Sprintf("h%02d", i)
		add(id)
		pool = append(pool, id)
	}
	if err := c.checkPool("main", pool[:15]); err != nil {
		t.Errorf("15 helpers: %v", err)
	}
	if err := c.checkPool("main", pool); err == nil || !strings.Contains(err.Error(), "too big") || !strings.Contains(err.Error(), "Leave out 1,") {
		t.Errorf("16 helpers: %v", err)
	}
}
