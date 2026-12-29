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
	troubleBroken  = "The NVIDIA driver could not be started. Restart this computer. If that does not help, install the driver again."
	troubleVulkan  = "The graphics driver does not work with Vulkan, which llama.cpp needs. Restart this computer. If that does not help, install the driver again."
)

// smiProblem is what nvidia-smi last said was wrong, one of the reasons above, "" when it answered with its cards or
// said nothing that is known.
var smiProblem atomic.Value

func smiSays() string {
	s, _ := smiProblem.Load().(string)
	return s
}

// smiProblemIn reads nvidia-smi's words. rows says that it gave figures for a card: it works then.
func smiProblemIn(out string, rows bool) string {
	if rows {
		return ""
	}
	l := strings.ToLower(out)
	for _, p := range []struct{ words, reason string }{
		{"driver/library version mismatch", troubleUpdated},
		{"couldn't communicate with the nvidia driver", troubleNoTalk},
		{"no devices were found", troubleNoCard},
		{"gpu is lost", troubleLost},
		{"unable to determine the device handle", troubleLost},
		{"failed to initialize nvml", troubleBroken},
	} {
		if strings.Contains(l, p.words) {
			return p.reason
		}
	}
	return ""
}

// usableGPUs takes the NVIDIA cards that cannot be used out of the sysfs folders of the discrete GPUs, and says why.
func usableGPUs(devs []string) (usable, broken []string, why string) {
	var nvidia []string
	for _, d := range devs {
		// nouveau is the kernel's own driver: nvidia-smi says nothing about a card that it drives.
		drv, _ := os.Readlink(filepath.Join(d, "driver"))
		if readUint(filepath.Join(d, "vendor")) == 0x10de && filepath.Base(drv) != "nouveau" {
			nvidia = append(nvidia, d)
		}
	}
	if len(nvidia) == 0 {
		return devs, nil, ""
	}
	why = smiSays()
	// Without figures from nvidia-smi: does Vulkan, which llama.cpp goes through, see the card at all? Only with an
	// NVIDIA driver file for Vulkan: without one, the node already says that the driver is missing (hw_driver.go).
	if why == "" && !smiHasAnswered(nvidia) && vendorHasICD("nvidia", icdFileNames()) {
		out, _ := vulkanTool.ask()
		if vulkanMissesNvidia(out) {
			why = troubleVulkan
		}
	}
	if why == "" {
		return devs, nil, ""
	}
	for _, d := range devs {
		if slices.Contains(nvidia, d) {
			broken = append(broken, d)
		} else {
			usable = append(usable, d)
		}
	}
	return usable, broken, why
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
