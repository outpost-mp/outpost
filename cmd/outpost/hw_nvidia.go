package main

import (
	"context"
	"errors"
	"log"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// nvidiaStat is one row of nvidia-smi's query output. NVIDIA's Linux driver
// exposes no memory, load or temperature in sysfs, so these come from the
// nvidia-smi tool when it is installed (it ships with the driver).
type nvidiaStat struct {
	Slot    string // PCI slot like 0000:01:00.0, as in the sysfs device link
	TotalB  uint64
	UsedB   uint64
	UtilPct int
	TempC   int
	PowerW  float64 // board power draw; 0 when the card does not report it
}

// parseNvidiaSMI parses the output of
// nvidia-smi --query-gpu=pci.bus_id,memory.total,memory.used,utilization.gpu,temperature.gpu[,power.draw] --format=csv,noheader,nounits
// ("[N/A]" and unparsable fields count as 0).
func parseNvidiaSMI(out string) []nvidiaStat {
	var res []nvidiaStat
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(strings.TrimSpace(line), ",")
		if len(f) < 5 {
			continue
		}
		num := func(s string) uint64 {
			v, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
			if v < 0 {
				return 0
			}
			return uint64(v)
		}
		slot := strings.ToLower(strings.TrimSpace(f[0]))
		// nvidia-smi prints an 8-digit PCI domain ("00000000:01:00.0"); sysfs uses 4.
		if i := strings.Index(slot, ":"); i > 4 {
			slot = slot[i-4:]
		}
		st := nvidiaStat{
			Slot: slot, TotalB: num(f[1]) << 20, UsedB: num(f[2]) << 20,
			UtilPct: int(num(f[3])), TempC: int(num(f[4])),
		}
		if len(f) > 5 {
			if w, err := strconv.ParseFloat(strings.TrimSpace(f[5]), 64); err == nil && w > 0 && w < 5000 {
				st.PowerW = w
			}
		}
		res = append(res, st)
	}
	return res
}

// nvidiaSMI runs nvidia-smi and returns its rows keyed by PCI slot; nil when
// the tool is missing or fails (the node then falls back to Vulkan).
func nvidiaSMI() map[string]nvidiaStat { return nvidiaSMIRun.get()() }

var nvidiaSMIRun = swappableOf(runNvidiaSMI)

func runNvidiaSMI() map[string]nvidiaStat { return querySMI(smiTool) }

func querySMI(tool *hwTool) map[string]nvidiaStat {
	asked := time.Now()
	// power.draw is asked for with the rest; a driver that rejects it falls back to the plain query.
	out, hung := tool.ask("--query-gpu=pci.bus_id,memory.total,memory.used,utilization.gpu,temperature.gpu,power.draw", "--format=csv,noheader,nounits")
	rows := parseNvidiaSMI(out)
	if len(rows) == 0 && !hung && time.Since(asked) < tool.limit/3 { // a driver that rejects a field says so at once
		out, _ = tool.ask("--query-gpu=pci.bus_id,memory.total,memory.used,utilization.gpu,temperature.gpu", "--format=csv,noheader,nounits")
		rows = parseNvidiaSMI(out)
	}
	if !hung && !tool.hangs() {
		smiProblem.Store(smiProblemIn(out, len(rows) > 0))
	}
	if len(rows) == 0 {
		return nil
	}
	m := map[string]nvidiaStat{}
	for _, r := range rows {
		m[r.Slot] = r
	}
	return m
}

// hwTool is a program that asks the graphics driver, and with a driver that hangs, hangs itself. The heartbeat and the
// hello wait for its answer, and a node that is silent for half a minute counts as offline. So a run that takes longer
// than limit is given up, and from then on nobody waits: everyone is told at once that it hangs, while every quiet one
// run beside them finds out whether it answers again. A program stuck in the driver cannot even be killed, so no
// other is started while one is still there.
type hwTool struct {
	name         string
	limit, quiet time.Duration

	mu      sync.Mutex
	hung    bool
	next    time.Time // when it is tried again
	running int       // runs that have not ended
	// saysWhy: what it printed when it failed is returned too (smiProblemIn). Half a report of another tool says nothing.
	saysWhy bool
}

var (
	smiTool    = &hwTool{name: "nvidia-smi", limit: cmdOutLimit, quiet: 5 * time.Minute, saysWhy: true}
	vulkanTool = &hwTool{name: "vulkaninfo", limit: cmdOutLimit, quiet: 5 * time.Minute}
)

// ask runs the program and returns what it printed, "" when it is not there or failed. hung says that it gave no answer in time.
func (h *hwTool) ask(args ...string) (out string, hung bool) {
	h.mu.Lock()
	if h.hung {
		if h.running == 0 && !time.Now().Before(h.next) {
			h.running++
			go h.run(args)
		}
		h.mu.Unlock()
		return "", true
	}
	h.running++
	h.mu.Unlock()
	type answer struct {
		out  string
		hung bool
	}
	got := make(chan answer, 1)
	go func() {
		out, hung := h.run(args)
		got <- answer{out, hung}
	}()
	select {
	case a := <-got:
		return a.out, a.hung
	case <-time.After(h.limit + 1500*time.Millisecond): // it was killed at the limit and has not even ended
		h.mu.Lock()
		h.gaveNoneLocked()
		h.mu.Unlock()
		return "", true
	}
}

// run is one run, counted in running by its caller. It ends when the program has ended, however long that takes.
func (h *hwTool) run(args []string) (out string, hung bool) {
	ctx, cancel := context.WithTimeout(context.Background(), h.limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, h.name, args...)
	cmd.WaitDelay = time.Second // do not wait on a child that keeps the pipe open
	b, err := cmd.Output()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.running--
	if ctx.Err() != nil {
		h.gaveNoneLocked()
		return "", true
	}
	if h.hung {
		log.Printf("%s answers again", h.name)
	}
	h.hung = false
	if err != nil {
		if !h.saysWhy {
			return "", false
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			b = append(b, exit.Stderr...)
		}
		return string(b), false
	}
	return string(b), false
}

func (h *hwTool) gaveNoneLocked() {
	if !h.hung {
		log.Printf("%s did not answer within %s: the graphics driver may hang. The node goes on without its readings and asks again every %s", h.name, h.limit, h.quiet)
	}
	h.hung, h.next = true, time.Now().Add(h.quiet)
}

func (h *hwTool) hangs() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hung
}

// smiTotals is the memory of each NVIDIA card as nvidia-smi gave it last, by PCI slot, for the time it hangs.
var smiTotals sync.Map

// (nvidiaDriverVersion is in cuda.go.)

// parseVulkanHeap returns the size of the largest device-local memory heap of an NVIDIA card in `vulkaninfo`
// output, or 0 if none is found. Used as the VRAM total of an NVIDIA card when nvidia-smi does not give it.
//
// Only an NVIDIA device counts. Without a working driver vulkaninfo still lists Mesa's software renderer (llvmpipe),
// whose "video memory" is the machine's RAM: a node with an 8 GB card was shown with 65 GB of it.
func parseVulkanHeap(out string) uint64 {
	var best, size uint64
	other := false // the device being read is not an NVIDIA card
	for _, line := range strings.Split(out, "\n") {
		l := strings.TrimSpace(line)
		if v, ok := vulkanVendor(l); ok {
			other = v != 0x10de
		}
		if strings.HasPrefix(l, "deviceType") && strings.HasSuffix(l, "_CPU") {
			other = true
		}
		if strings.HasPrefix(l, "size") && strings.Contains(l, "=") {
			rest := strings.TrimSpace(l[strings.Index(l, "=")+1:])
			if i := strings.IndexAny(rest, " ("); i > 0 {
				rest = rest[:i]
			}
			size, _ = strconv.ParseUint(rest, 10, 64)
		}
		if strings.Contains(l, "MEMORY_HEAP_DEVICE_LOCAL_BIT") && size > best && !other {
			best = size
		}
	}
	return best
}

// vulkanVendor reads a "vendorID = 0x10de" line of vulkaninfo.
func vulkanVendor(line string) (uint64, bool) {
	k, v, ok := strings.Cut(line, "=")
	if !ok || strings.TrimSpace(k) != "vendorID" {
		return 0, false
	}
	n, err := strconv.ParseUint(strings.TrimSpace(v), 0, 64)
	return n, err == nil
}

// nvidiaVRAMTotal is the VRAM of the NVIDIA card in sysfs dir dev: nvidia-smi
// if present, else the Vulkan heap size when there is a single NVIDIA card.
func nvidiaVRAMTotal(slot string, smi map[string]nvidiaStat, single bool) uint64 {
	if r, ok := smi[slot]; ok && r.TotalB > 0 {
		smiTotals.Store(slot, r.TotalB)
		return r.TotalB
	}
	if b, ok := smiTotals.Load(slot); ok && smiTool.hangs() {
		return b.(uint64)
	}
	if single {
		out, _ := vulkanTool.ask()
		return parseVulkanHeap(out)
	}
	return 0
}
