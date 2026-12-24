package main

import "fmt"

// How many machines one pool can hold. llama.cpp spreads a model over at most 16 devices (GGML_SCHED_MAX_BACKENDS in
// ggml-backend.cpp). One of them is always the main node's own processor. Each graphics card of the main node counts as
// one, a Mac's Accelerate library as one more, and a helper as many as its RPC server offers: its graphics cards, or
// its processor when it has none. Past the limit llama-server does not say no, it aborts (GGML_ASSERT) after every
// helper has given up its own model, so such a pool is refused before anything is touched.
const maxPoolDevices = 16

// poolGPUs is how many graphics cards llama.cpp uses on a node: as the main node, or as a helper, whose RPC server
// also offers built-in graphics next to a card.
func poolGPUs(h *Hello, helper bool) int {
	if h == nil {
		return 0
	}
	switch v, _ := nodeVariant(h); v {
	case "linux-x64-vulkan", "linux-arm64-vulkan", "win-x64-vulkan":
		switch {
		case helper:
			return len(h.GPUs) + len(h.IntegratedGPUs)
		case len(h.GPUs) > 0:
			return len(h.GPUs)
		}
		return min(len(h.IntegratedGPUs), 1) // the main node uses a built-in one only without a card
	case "win-x64-cuda": // only picked when every card is NVIDIA's (cudaUsable), and does not see built-in graphics
		return len(h.GPUs)
	case "macos-arm64", "macos-x64", "macos-x64-compat-metal":
		return 1 // Metal drives one
	}
	return 0
}

// poolDevices is how many of llama.cpp's devices a pool needs.
func poolDevices(main *Hello, helpers []*Hello) int {
	n := 1 + poolGPUs(main, false)
	if main != nil && main.OS == "darwin" {
		n++
	}
	for _, h := range helpers {
		n += max(poolGPUs(h, true), 1)
	}
	return n
}

// poolTooBigLocked says why a pool has more devices than llama.cpp can use, or "". c.mu must be held.
func (c *Controller) poolTooBigLocked(main string, pool []string) string {
	hello := func(id string) *Hello {
		if n := c.nodes[id]; n != nil {
			return n.Hello
		}
		return nil
	}
	var hs []*Hello
	for _, id := range pool {
		hs = append(hs, hello(id))
	}
	n := poolDevices(hello(main), hs)
	if n <= maxPoolDevices {
		return ""
	}
	return fmt.Sprintf("this pool is too big: llama.cpp spreads a model over at most %d graphics cards and processors, and these %d nodes have %d. Leave out %d, starting with the ones that lend least", maxPoolDevices, len(pool)+1, n, n-maxPoolDevices)
}
