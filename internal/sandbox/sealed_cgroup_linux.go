//go:build linux && (amd64 || arm64)

package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Control groups (cgroup v2) for sealed spaces: one memory and process limit for everything in a run,
// and a way to end all of it at once. systemd has to give the node's service its own part of the tree
// (Delegate= in the unit, see install.go); the node then moves itself one level down, because a group
// may hold either processes or limits for the groups below it, not both.

const (
	groupMount = "/sys/fs/cgroup"
	groupNode  = "node" // DelegateSubgroup= in the unit
	groupRun   = "run-"
)

// SealedLimits is what one run may use.
type SealedLimits struct {
	Memory    int64 // bytes
	Processes int   // threads count too
}

// SealedGroups makes the control groups of this node's runs.
type SealedGroups struct{ base string }

// SealedGroup is the control group of one run.
type SealedGroup struct {
	Dir  *os.File
	path string
}

// OpenSealedGroups readies the node's part of the cgroup tree and ends what an earlier node left in it.
func OpenSealedGroups() (*SealedGroups, error) {
	var fs unix.Statfs_t
	if err := unix.Statfs(groupMount, &fs); err != nil || fs.Type != unix.CGROUP2_SUPER_MAGIC {
		return nil, errors.New("this machine has no cgroup v2 at " + groupMount)
	}
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return nil, err
	}
	own, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "0::/")
	if !ok || strings.Contains(own, "\n") || strings.Contains(own, "..") {
		return nil, errors.New("cannot tell which cgroup Outpost runs in")
	}
	return openGroups(filepath.Join(groupMount, own))
}

func openGroups(own string) (*SealedGroups, error) {
	base := own
	if filepath.Base(own) == groupNode {
		base = filepath.Dir(own)
	}
	// Anywhere else, such as a terminal's scope, there are other people's processes to move and groups to end.
	if !strings.HasSuffix(base, ".service") {
		return nil, errors.New("Outpost does not run as a service of its own on this machine")
	}
	if base == own {
		if err := stepDown(base); err != nil {
			return nil, fmt.Errorf("Outpost's service has no cgroup of its own; reinstall the node's service once: %w", err)
		}
	}
	g := &SealedGroups{base: base}
	have, err := os.ReadFile(filepath.Join(base, "cgroup.controllers"))
	if err != nil {
		return nil, err
	}
	for _, c := range []string{"memory", "pids"} {
		if !slices.Contains(strings.Fields(string(have)), c) {
			return nil, fmt.Errorf("Outpost's service may not limit %s; reinstall the node's service once", c)
		}
		if err := g.write("cgroup.subtree_control", "+"+c); err != nil {
			return nil, fmt.Errorf("Outpost's service may not limit %s; reinstall the node's service once: %w", c, err)
		}
	}
	_ = g.write("cgroup.subtree_control", "+cpu") // only for the lower priority
	old, _ := filepath.Glob(filepath.Join(base, groupRun+"*"))
	for _, d := range old {
		if err := removeGroup(d); err != nil {
			return nil, fmt.Errorf("a program from an earlier run is still there: %w", err)
		}
	}
	return g, nil
}

// stepDown moves this service's processes into a group below base.
func stepDown(base string) error {
	node := filepath.Join(base, groupNode)
	if err := os.Mkdir(node, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	for range 10 { // a process started meanwhile lands in the old group
		b, err := os.ReadFile(filepath.Join(base, "cgroup.procs"))
		if err != nil {
			return err
		}
		pids := strings.Fields(string(b))
		if len(pids) == 0 {
			return nil
		}
		for _, p := range pids {
			if err := groupWrite(node, "cgroup.procs", p); err != nil && !errors.Is(err, unix.ESRCH) {
				return err
			}
		}
	}
	return errors.New("processes keep appearing in it")
}

func groupWrite(dir, file, v string) error {
	f, err := os.OpenFile(filepath.Join(dir, file), os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(v)
	return errors.Join(err, f.Close())
}

func (g *SealedGroups) write(file, v string) error { return groupWrite(g.base, file, v) }

// New makes the group of one run. id names it and must be new.
func (g *SealedGroups) New(id string, lim SealedLimits) (*SealedGroup, error) {
	if id == "" || strings.Trim(id, "abcdefghijklmnopqrstuvwxyz0123456789") != "" {
		return nil, errors.New("bad run name")
	}
	dir := filepath.Join(g.base, groupRun+id)
	if err := os.Mkdir(dir, 0o755); err != nil {
		return nil, err
	}
	for _, l := range [][2]string{
		{"memory.max", strconv.FormatInt(lim.Memory, 10)},
		{"memory.swap.max", "0"}, // its memory holds secrets, and swap would be a way around the limit
		{"memory.oom.group", "1"},
		{"pids.max", strconv.Itoa(lim.Processes)},
	} {
		if err := groupWrite(dir, l[0], l[1]); err != nil {
			// A kernel without swap accounting has no such file. Then there must be no swap either.
			if l[0] == "memory.swap.max" && errors.Is(err, os.ErrNotExist) && noSwap() {
				continue
			}
			_ = os.Remove(dir)
			return nil, fmt.Errorf("%s: %w", l[0], err)
		}
	}
	_ = groupWrite(dir, "cpu.weight", "10")
	f, err := os.OpenFile(dir, unix.O_DIRECTORY|os.O_RDONLY, 0)
	if err != nil {
		_ = os.Remove(dir)
		return nil, err
	}
	return &SealedGroup{Dir: f, path: dir}, nil
}

func noSwap() bool {
	b, err := os.ReadFile("/proc/swaps")
	return err == nil && strings.Count(string(b), "\n") <= 1 // the header line
}

// OutOfMemory reports whether the kernel ended the run for using more than its memory.
func (g *SealedGroup) OutOfMemory() bool {
	b, _ := os.ReadFile(filepath.Join(g.path, "memory.events"))
	for l := range strings.Lines(string(b)) {
		if k, v, _ := strings.Cut(strings.TrimSpace(l), " "); k == "oom_kill" && v != "0" {
			return true
		}
	}
	return false
}

// Remove ends everything in the group and deletes it.
func (g *SealedGroup) Remove() error {
	g.Dir.Close()
	return removeGroup(g.path)
}

func removeGroup(dir string) error {
	if err := groupWrite(dir, "cgroup.kill", "1"); errors.Is(err, os.ErrNotExist) {
		if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
			return nil
		}
	}
	var err error
	for wait := time.Millisecond; wait < 3*time.Second; wait *= 2 { // killed processes take a moment to go
		if err = os.Remove(dir); err == nil || errors.Is(err, os.ErrNotExist) {
			return nil
		}
		time.Sleep(wait)
	}
	return err
}
