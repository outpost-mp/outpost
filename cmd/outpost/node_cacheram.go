package main

// A limit on the old prompts llama-server keeps in RAM. When the next prompt does not carry on from the last one,
// llama-server saves the old one's state in system RAM to pick it up again later, and keeps up to 8192 MiB of them
// by default, whatever the machine has. A small node ran out: the lab's 8 GB jetson01 (qwen3.5-4b) climbed from 82%
// to 96% of its RAM over a few calls, never came back down, and dropped off four times in a day (2026-12-22).
// Measured with a real llama-server (b13209, Qwen3.5 0.8B, 2,400-token prompts): about 106 MiB more per prompt,
// flat with the cache off, and level once a limit is reached. So the node gives it a sixteenth of the RAM.

import (
	"slices"
	"strconv"
	"strings"
	"sync"
)

const (
	cacheRAMFlag   = "--cache-ram"
	cacheRAMMaxMiB = 8192 // llama-server's own default: never raise it
)

// machineRAM is the RAM of this machine in bytes (0 when unknown); it does not change while the node runs.
var machineRAM = sync.OnceValue(func() uint64 { return detectHardware().RAMBytes })

// cacheRAMLimit is the prompt cache limit in MiB for a machine with ram bytes; 0 when llama-server's default stands.
func cacheRAMLimit(ram uint64) int {
	if mib := int(ram >> 20 / 16); mib < cacheRAMMaxMiB {
		return mib
	}
	return 0
}

// hasCacheRAMArg is true when the extra arguments already set the prompt cache limit.
func hasCacheRAMArg(args []string) bool {
	return slices.ContainsFunc(args, func(a string) bool {
		return a == "-cram" || a == cacheRAMFlag || strings.HasPrefix(a, cacheRAMFlag+"=")
	})
}

// cacheRAMArgs are the arguments that limit the prompt cache: none when the person set it themselves, the machine
// has RAM enough for the default, or this llama-server is too old to know the flag.
func (n *Node) cacheRAMArgs(serverPath string, extra []string, ram uint64) []string {
	limit := cacheRAMLimit(ram)
	if limit == 0 || hasCacheRAMArg(extra) || !n.hasServerFlag(serverPath, cacheRAMFlag) {
		return nil
	}
	return []string{cacheRAMFlag, strconv.Itoa(limit)}
}
