package main

// A graphics card that is in the machine but cannot be used. The usual case: a package manager updates the NVIDIA
// driver while the old kernel module is still loaded. The card is still listed by the kernel, nothing can use it, and
// llama.cpp runs on the processor, or on Mesa's software renderer, until the computer is restarted.
//
// Such a card is left out of the node's cards and the node says why (Hello.GPUTrouble). From there it is treated like a
// card that was not found: the node goes on looking (node_gpulook.go), the controller keeps its llama.cpp build and
// loads the model again once the card works (gpu_unused.go).

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
)

// The reasons, as the person reads them.
const (
	troubleUpdated = "The NVIDIA driver was updated while this computer was running. Restart this computer to use the graphics card again."
	troubleNoTalk  = "The NVIDIA driver is not running. Restart this computer. If that does not help, install the driver again."
	troubleNoCard  = "The NVIDIA driver does not find the graphics card. Restart this computer. If that does not help, check the card and its power cables."
	troubleLost    = "The graphics card has stopped answering. Restart this computer."
	troubleBroken  = "The NVIDIA driver could not be started. Restart this computer (in a container: the container). If that does not help, install the driver again."
	troubleVulkan  = "The graphics driver does not work with Vulkan, which llama.cpp needs. Restart this computer. If that does not help, install the driver again."
)

// smiProblem is what nvidia-smi last said was wrong.
var smiProblem atomic.Value

type smiTrouble struct {
	why  string // one of the reasons above, "" when nothing is known to be wrong
	slot string // the PCI slot of the one card it names, "" for all of them
}

func smiLast() smiTrouble {
	s, _ := smiProblem.Load().(smiTrouble)
	return s
}

// smiSays is smiLast in one word, to see that it changed.
func smiSays() string {
	s := smiLast()
	return strings.TrimSpace(s.why + " " + s.slot)
}

var smiSlotRe = regexp.MustCompile(`(?i)GPU ?(?:[0-9a-f]{4})?([0-9a-f]{4}:[0-9a-f]{2}:[0-9a-f]{2}\.[0-9a-f])`)

// smiProblemIn reads nvidia-smi's words. rows says that it gave figures for a card: the driver works then, and only a
// single card that it names can be the trouble.
func smiProblemIn(out string, rows bool) smiTrouble {
	l := strings.ToLower(out)
	for _, p := range []struct {
		words, reason string
		oneCard       bool
	}{
		{"driver/library version mismatch", troubleUpdated, false},
		{"couldn't communicate with the nvidia driver", troubleNoTalk, false},
		{"no devices were found", troubleNoCard, false},
		{"gpu is lost", troubleLost, true},
		{"unable to determine the device handle", troubleLost, true},
		{"failed to initialize nvml", troubleBroken, false},
	} {
		if !strings.Contains(l, p.words) {
			continue
		}
		t := smiTrouble{why: p.reason}
		if p.oneCard {
			if m := smiSlotRe.FindStringSubmatch(out); m != nil {
				t.slot = strings.ToLower(m[1])
			}
		}
		if rows && t.slot == "" {
			return smiTrouble{}
		}
		return t
	}
	return smiTrouble{}
}

// brokenGPUs lists the NVIDIA cards that cannot be used, and says why.
func brokenGPUs(all []sysGPU) (broken []string, why string) {
	var nvidia []string
	for _, d := range all {
		// nouveau is the kernel's own driver: nvidia-smi says nothing about a card that it drives.
		drv, _ := os.Readlink(filepath.Join(d.dir, "driver"))
		if d.vendor == 0x10de && filepath.Base(drv) != "nouveau" {
			nvidia = append(nvidia, d.dir)
		}
	}
	if len(nvidia) == 0 {
		return nil, ""
	}
	if t := smiLast(); t.why != "" {
		if t.slot == "" {
			return nvidia, t.why
		}
		for _, d := range nvidia {
			if devSlot(d) == t.slot {
				return []string{d}, t.why
			}
		}
		return nil, "" // it names a card that this machine does not list
	}
	// Without figures from nvidia-smi: does Vulkan, which llama.cpp goes through, see the card at all? Only with an
	// NVIDIA driver file for Vulkan: without one, the node already says that the driver is missing (hw_driver.go).
	if !smiHasAnswered(nvidia) && vendorHasICD("nvidia", icdFileNames()) {
		if out, _ := vulkanTool.ask(); vulkanMissesNvidia(out) {
			return nvidia, troubleVulkan
		}
	}
	return nil, ""
}

// smiHasAnswered says whether nvidia-smi has given the memory of one of these cards since the node started. Then it
// works, and what goes wrong later it says in words (smiProblemIn).
func smiHasAnswered(devs []string) bool {
	return slices.ContainsFunc(devs, func(d string) bool { _, ok := smiTotals.Load(devSlot(d)); return ok })
}

// vulkanMissesNvidia says whether vulkaninfo listed devices and no NVIDIA card is among them. Output without any device,
// also none at all, says nothing.
func vulkanMissesNvidia(out string) bool {
	any := false
	for _, line := range strings.Split(out, "\n") {
		if v, ok := vulkanVendor(strings.TrimSpace(line)); ok {
			if v == 0x10de {
				return false
			}
			any = true
		}
	}
	return any
}
