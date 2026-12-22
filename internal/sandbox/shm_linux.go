//go:build linux

package sandbox

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

// Shared memory without a private file tree. A command that has one (root_linux.go) gets a /dev/shm of its
// own that ends with it. Elsewhere commands use the machine's, because Python's multiprocessing, PostgreSQL
// and others cannot do without, so what they leave there is deleted once no sandboxed command runs.

type shmKeeper struct {
	dir    string
	mu     sync.Mutex
	active int
	before map[string]bool // what was there when the first of the running commands started
}

var shm = &shmKeeper{dir: "/dev/shm"}

// CleanShared is called before a wrapped command starts; the returned func when it has ended.
func CleanShared(p *Policy) func() {
	if p.Root {
		return func() {}
	}
	shm.begin()
	var once sync.Once
	return func() { once.Do(shm.end) }
}

func shmKey(name string, st *syscall.Stat_t) string { return fmt.Sprintf("%s\x00%d", name, st.Ino) }

func (k *shmKeeper) each(f func(name, key string, st *syscall.Stat_t)) {
	entries, _ := os.ReadDir(k.dir)
	for _, e := range entries {
		var st syscall.Stat_t
		if syscall.Lstat(filepath.Join(k.dir, e.Name()), &st) == nil {
			f(e.Name(), shmKey(e.Name(), &st), &st)
		}
	}
}

func (k *shmKeeper) begin() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.active++; k.active > 1 {
		return
	}
	k.before = map[string]bool{}
	k.each(func(_, key string, _ *syscall.Stat_t) { k.before[key] = true })
}

// end deletes the new entries of this account that no process has open. The account's other programs
// (a desktop session) use /dev/shm too; theirs are open or mapped while they are in use.
func (k *shmKeeper) end() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.active--; k.active > 0 {
		return
	}
	var left []string
	k.each(func(name, key string, st *syscall.Stat_t) {
		if !k.before[key] && int(st.Uid) == os.Getuid() {
			left = append(left, name)
		}
	})
	if len(left) == 0 {
		return
	}
	used := k.inUse()
	for _, name := range left {
		if used[name] {
			continue
		}
		if err := os.RemoveAll(filepath.Join(k.dir, name)); err != nil {
			log.Printf("sandbox: shared memory left by a command: %v", err)
		}
	}
}

// inUse lists the entries of the folder that some process has open, mapped, or as its working folder.
func (k *shmKeeper) inUse() map[string]bool {
	used := map[string]bool{}
	note := func(path string) {
		if rest, ok := strings.CutPrefix(path, k.dir+"/"); ok {
			name, _, _ := strings.Cut(rest, "/")
			used[strings.TrimSuffix(name, " (deleted)")] = true
		}
	}
	procs, _ := filepath.Glob("/proc/[0-9]*")
	for _, p := range procs {
		fds, _ := os.ReadDir(p + "/fd")
		for _, fd := range fds {
			if t, err := os.Readlink(p + "/fd/" + fd.Name()); err == nil {
				note(t)
			}
		}
		if t, err := os.Readlink(p + "/cwd"); err == nil {
			note(t)
		}
		maps, _ := os.ReadFile(p + "/maps")
		for _, line := range strings.Split(string(maps), "\n") {
			if i := strings.Index(line, "/"); i >= 0 {
				note(line[i:])
			}
		}
	}
	return used
}
