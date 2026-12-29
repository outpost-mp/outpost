//go:build linux

package sandbox

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
)

// Shared memory without a private file tree. A command that has one (root_linux.go) gets a /dev/shm of its
// own that ends with it. Elsewhere commands use the machine's, because Python's multiprocessing, PostgreSQL
// and others cannot do without. What such programs leave there when they are killed is deleted once no
// sandboxed command runs. Nothing tells which process made a file, so only the names those programs use are
// touched: a file that the node's owner or another program put there meanwhile must stay.

var shmNames = regexp.MustCompile(`^(psm_|pym-|sem\.(mp|loky)-|loky-|joblib_memmapping_folder_|torch_|PostgreSQL\.|\.?(org|com)\.(chromium|google)\.|ob[0-9]+$)`) // ob: our own browse driver

// shmOwner finds the number of the process that made an entry, which Python's arenas, loky, joblib and PyTorch put in its name.
var shmOwner = regexp.MustCompile(`^(?:pym-|sem\.loky-|loky-|joblib_memmapping_folder_|torch_)([0-9]+)(?:[^0-9]|$)`)

// ownerRuns: the name carries a process that ran before the commands began and still does. It is another program's then,
// which may use the entry again although nothing has it open now.
func (k *shmKeeper) ownerRuns(name string) bool {
	m := shmOwner.FindStringSubmatch(name)
	if m == nil {
		return false
	}
	st, ok := readProcStat(m[1])
	return ok && k.ran[m[1]] == st.start
}

type shmKeeper struct {
	dir    string
	mu     sync.Mutex
	active int
	before map[string]bool   // what was there when the first of the running commands started
	ran    map[string]string // the processes that ran then, and when each started: a job's number may be given out again
}

var shm = &shmKeeper{dir: "/dev/shm"}

// CleanShared is called before a wrapped command starts; the returned func when it has ended.
func CleanShared(p *Policy) func() {
	if p.Root {
		return func() {}
	}
	shm.begin()
	var once sync.Once
	return func() { once.Do(func() { p.unlinkTmp(); shm.end() }) }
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
	k.before, k.ran = map[string]bool{}, map[string]string{}
	procs, _ := filepath.Glob("/proc/[0-9]*")
	for _, p := range procs {
		if st, ok := readProcStat(filepath.Base(p)); ok {
			k.ran[filepath.Base(p)] = st.start
		}
	}
	k.each(func(_, key string, _ *syscall.Stat_t) { k.before[key] = true })
}

// end deletes new entries with such a name that belong to this account and that no process has open.
func (k *shmKeeper) end() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.active--; k.active > 0 {
		return
	}
	var left []string
	k.each(func(name, key string, st *syscall.Stat_t) {
		if shmNames.MatchString(name) && !k.before[key] && int(st.Uid) == os.Getuid() && !k.ownerRuns(name) {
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
	dir := k.dir
	if d, err := filepath.EvalSymlinks(dir); err == nil {
		dir = d // /proc names files by their real path, and /dev/shm is a link to /run/shm on some machines
	}
	note := func(path string) {
		if rest, ok := strings.CutPrefix(path, dir+"/"); ok {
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
