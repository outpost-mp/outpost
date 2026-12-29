//go:build linux

package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// The watcher. A command can start a program in a session of its own (setsid, any daemon), which is then
// in no process group the node knows and would keep running after the job. So the node starts the sandbox
// child through a watcher: the same binary, outside the sandbox, whose only work is to start the child,
// adopt every process that loses its parent below it (PR_SET_CHILD_SUBREAPER), and kill what is left when
// the command ends. It has no children left exactly when nothing of the job is left.
// A PID namespace would do the same, but needs user namespaces, which some systems block.

const (
	watchFlag             = "--watch"
	prSetChildSubreaper   = 36
	watchGrace            = 3 * time.Second // from the node's SIGTERM to SIGKILL
	watchLeftoversTimeout = 3 * time.Second

	// WatchLimit is how long after a cancel the watcher may need. Killed sooner, it could not end the rest.
	WatchLimit = watchGrace + watchLeftoversTimeout + 4*time.Second
)

// runWatcher is "sandbox-child --watch". It leaves with the command's own exit code.
func runWatcher(args []string) {
	die := func(format string, a ...any) {
		fmt.Fprintf(os.Stderr, "outpost sandbox: "+format+"\n", a...)
		os.Exit(125)
	}
	if len(args) != 0 {
		die("missing policy")
	}
	p, policy, err := takePolicy()
	if err != nil {
		die("%v", err)
	}
	giveUp := die
	die = func(format string, a ...any) { p.unlinkTmp(); giveUp(format, a...) }
	if _, _, e := syscall.Syscall6(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0, 0, 0, 0); e != 0 {
		die("watch the command: %v", e)
	}
	// The node cancels a job with SIGTERM to this process, which passes it on. The command is in a group of its
	// own: a script that signals its whole group ("kill 0") must not be taken for the node.
	runtime.LockOSThread() // Pdeathsig is about the thread that starts the child
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	cmd := exec.Command(selfExe, "sandbox-child")
	cmd.Args[0] = "outpost"
	cmd.ExtraFiles = []*os.File{policy} // policyFD
	cmd.Env = []string{}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if p.NetNS {
		setNS(cmd, syscall.CLONE_NEWNET)
	}
	if p.Root {
		setNS(cmd, syscall.CLONE_NEWNS)
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL // should the watcher itself be killed
	if err := cmd.Start(); err != nil {
		die("start the command: %v", err)
	}
	policy.Close()
	var stopped atomic.Bool
	var graceEnd atomic.Int64 // when the programs told to stop have had their time
	go func() {
		<-term
		graceEnd.Store(time.Now().Add(watchGrace).UnixNano())
		stopped.Store(true)
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		time.Sleep(watchGrace)
		for { // the main loop below ends once the command is gone
			killDescendants()
			time.Sleep(20 * time.Millisecond)
		}
	}()
	// Not cmd.Wait: adopted processes must be collected as well, or a long command that starts many of
	// them would run into its process limit.
	var status syscall.WaitStatus
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, 0, nil)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			die("wait for the command: %v", err)
		}
		if pid == cmd.Process.Pid {
			status = ws
			break
		}
	}
	if stopped.Load() {
		waitForGroup(cmd.Process.Pid, time.Unix(0, graceEnd.Load()))
	}
	if !killLeftovers(watchLeftoversTimeout) {
		fmt.Fprintln(os.Stderr, "outpost sandbox: a program this command started could not be stopped")
	}
	p.unlinkTmp()
	if status.Exited() {
		os.Exit(status.ExitStatus())
	}
	// Ended by a signal: end the same way, so the node sees no exit code, as without the watcher.
	if !stopped.Load() {
		fmt.Fprintln(os.Stderr, "outpost: "+SignalText(status.Signal().String()))
	}
	_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	select {}
}

// waitForGroup gives the rest of a stopped command's process group until end to finish: a shell ends at the signal at
// once, while the server it started may still be saving. Programs in a session of their own were not told to stop.
func waitForGroup(pgid int, end time.Time) {
	for ; time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		for { // an ended process counts as one of the group until it is collected
			if pid, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil); pid <= 0 && err != syscall.EINTR {
				break
			}
		}
		if syscall.Kill(-pgid, 0) == syscall.ESRCH {
			return
		}
	}
}

// killLeftovers ends every process below this one. False: some would not go in time.
func killLeftovers(limit time.Duration) bool {
	for end := time.Now().Add(limit); ; time.Sleep(5 * time.Millisecond) {
		for {
			pid, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil)
			if err == syscall.ECHILD {
				return true // and so no grandchildren: they would have been adopted
			}
			if pid <= 0 && err != syscall.EINTR {
				break
			}
		}
		if time.Now().After(end) {
			return false
		}
		killDescendants()
	}
}

type procStat struct {
	pid, ppid int
	start     string // start time in clock ticks; with the pid it names one process
}

func readProcStat(pid string) (procStat, bool) {
	b, err := os.ReadFile("/proc/" + pid + "/stat")
	if err != nil {
		return procStat{}, false
	}
	// "pid (comm) state ppid ... starttime(22nd)"; comm may hold spaces and brackets.
	s := string(b)
	f := strings.Fields(s[strings.LastIndex(s, ")")+1:])
	if len(f) < 20 {
		return procStat{}, false
	}
	n, err1 := strconv.Atoi(pid)
	pp, err2 := strconv.Atoi(f[1])
	return procStat{n, pp, f[19]}, err1 == nil && err2 == nil
}

// killDescendants sends SIGKILL to every process below this one.
func killDescendants() {
	d, err := os.Open("/proc")
	if err != nil {
		return
	}
	names, _ := d.Readdirnames(-1)
	d.Close()
	below := map[int][]procStat{}
	for _, name := range names {
		if name[0] < '0' || name[0] > '9' {
			continue
		}
		if st, ok := readProcStat(name); ok {
			below[st.ppid] = append(below[st.ppid], st)
		}
	}
	todo := []int{os.Getpid()}
	seen := map[int]bool{}
	for len(todo) > 0 {
		pid := todo[0]
		todo = todo[1:]
		if seen[pid] {
			continue
		}
		seen[pid] = true
		for _, c := range below[pid] {
			todo = append(todo, c.pid)
			killExactly(c)
		}
	}
}

// killExactly kills the process that st describes, not a later one that was given the same pid: the
// handle (a pidfd where the kernel has them) is taken first and the pid checked after.
func killExactly(st procStat) {
	h, err := os.FindProcess(st.pid)
	if err != nil {
		return
	}
	defer h.Release()
	if now, ok := readProcStat(strconv.Itoa(st.pid)); ok && now.start == st.start {
		_ = h.Kill()
	}
}
