package main

// What an Outpost process itself uses, for GET /metrics: a goroutine, memory or open-file count that only
// ever rises is a leak, and it can be seen here days before it stops anything. A node sends its own
// numbers with each heartbeat; the controller reads its own when asked. testing/lab_soak.py watches them.

import (
	"os"
	"runtime"
	"runtime/metrics"
	"strconv"
	"strings"
	"time"
)

var procStarted = time.Now()

// ProcStats describes the sending process. RSSBytes and OpenFiles are 0 where they are not read (only Linux has them).
type ProcStats struct {
	Goroutines int    `json:"goroutines"`
	HeapBytes  uint64 `json:"heap_bytes"` // live objects and garbage not collected yet
	RSSBytes   uint64 `json:"rss_bytes,omitempty"`
	OpenFiles  int    `json:"open_files,omitempty"`
	Started    int64  `json:"started"` // unix seconds
}

func readProcStats() *ProcStats {
	// runtime/metrics, not ReadMemStats: this runs with every heartbeat and must not stop the program.
	s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(s)
	p := &ProcStats{Goroutines: runtime.NumGoroutine(), Started: procStarted.Unix()}
	if s[0].Value.Kind() == metrics.KindUint64 {
		p.HeapBytes = s[0].Value.Uint64()
	}
	if runtime.GOOS != "linux" {
		return p
	}
	if b, err := os.ReadFile("/proc/self/statm"); err == nil {
		if f := strings.Fields(string(b)); len(f) > 1 {
			pages, _ := strconv.ParseUint(f[1], 10, 64)
			p.RSSBytes = pages * uint64(os.Getpagesize())
		}
	}
	if d, err := os.Open("/proc/self/fd"); err == nil {
		if names, err := d.Readdirnames(-1); err == nil {
			p.OpenFiles = max(len(names)-1, 0) // without the one just opened to look
		}
		d.Close()
	}
	return p
}

// clean brings a node's report into range (nodemsg_clean.go).
func (p *ProcStats) clean() {
	if p == nil {
		return
	}
	p.Goroutines, p.OpenFiles = clampI(p.Goroutines, 0, maxReportedCounter), clampI(p.OpenFiles, 0, maxReportedCounter)
	p.HeapBytes, p.RSSBytes = clampU(p.HeapBytes), clampU(p.RSSBytes)
	p.Started = clampI(p.Started, 0, time.Now().Add(24*time.Hour).Unix())
}

type procRow struct {
	labels string
	stats  *ProcStats
}

// procSamples writes one process's numbers per row, under the given name prefix.
func (p *promWriter) procSamples(prefix, who string, rows []procRow) {
	for _, m := range []struct {
		name, help string
		value      func(*ProcStats) float64
		linuxOnly  bool // 0 means not read on this system
	}{
		{"goroutines", "Goroutines running in", func(s *ProcStats) float64 { return float64(s.Goroutines) }, false},
		{"heap_bytes", "Go heap in use by", func(s *ProcStats) float64 { return float64(s.HeapBytes) }, false},
		{"resident_bytes", "Memory held (RSS, Linux only) by", func(s *ProcStats) float64 { return float64(s.RSSBytes) }, true},
		{"open_files", "Open files and connections (Linux only) of", func(s *ProcStats) float64 { return float64(s.OpenFiles) }, true},
		{"start_time_seconds", "Unix time of the start of", func(s *ProcStats) float64 { return float64(s.Started) }, false},
	} {
		for _, r := range rows {
			if r.stats == nil || m.linuxOnly && m.value(r.stats) == 0 {
				continue
			}
			p.sample(prefix+m.name, "gauge", m.help+" "+who+".", r.labels, m.value(r.stats))
		}
	}
}
