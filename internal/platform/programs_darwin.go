package platform

import (
	"strings"
	"time"
)

// ProgramsEvery is longer here than elsewhere: each look starts a program.
const ProgramsEvery = 30 * time.Second

// Programs lists the path of every running program.
func Programs() [][]string {
	var out [][]string
	// ww: without it ps may cut long paths
	for _, line := range strings.Split(macText("/bin/ps", "-axwwo", "comm="), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, []string{line})
		}
	}
	return out
}
