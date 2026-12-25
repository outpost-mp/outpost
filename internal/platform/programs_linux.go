package platform

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ProgramsEvery is how often Programs may be asked.
const ProgramsEvery = 10 * time.Second

// Programs lists the command line of every running program, as its words.
func Programs() [][]string {
	var out [][]string
	files, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil || len(b) == 0 { // gone, or a kernel thread
			continue
		}
		out = append(out, strings.Split(strings.TrimRight(string(b), "\x00"), "\x00"))
	}
	return out
}
