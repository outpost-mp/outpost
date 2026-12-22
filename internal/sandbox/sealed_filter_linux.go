//go:build linux && (amd64 || arm64)

package sandbox

import (
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// System call filter of a sealed space. The command sandbox's list (seccompDeny) stays short because
// build tools do odd things; a server that answers calls over a pipe has no use for any of these.

// sealedMissing look as if this kernel did not have them. Programs then use the older call, which the
// filter can look into: clone3 takes its flags through memory, where a filter cannot read them.
var sealedMissing = []uint32{unix.SYS_CLONE3, unix.SYS_IO_URING_SETUP, unix.SYS_IO_URING_ENTER, unix.SYS_IO_URING_REGISTER}

var sealedDeny = []uint32{
	// other processes
	unix.SYS_PTRACE, unix.SYS_PROCESS_VM_READV, unix.SYS_PROCESS_VM_WRITEV, unix.SYS_KCMP, unix.SYS_PIDFD_GETFD,
	unix.SYS_PROCESS_MADVISE, unix.SYS_PROCESS_MRELEASE,
	// mounts, roots and namespaces
	unix.SYS_MOUNT, unix.SYS_UMOUNT2, unix.SYS_PIVOT_ROOT, unix.SYS_CHROOT, unix.SYS_SETNS, unix.SYS_UNSHARE,
	unix.SYS_OPEN_TREE, unix.SYS_OPEN_TREE_ATTR, unix.SYS_MOVE_MOUNT, unix.SYS_FSOPEN, unix.SYS_FSCONFIG, unix.SYS_FSMOUNT,
	unix.SYS_FSPICK, unix.SYS_MOUNT_SETATTR,
	// the machine
	unix.SYS_SWAPON, unix.SYS_SWAPOFF, unix.SYS_REBOOT, unix.SYS_INIT_MODULE, unix.SYS_DELETE_MODULE, unix.SYS_FINIT_MODULE,
	unix.SYS_KEXEC_LOAD, unix.SYS_KEXEC_FILE_LOAD, unix.SYS_SYSLOG, unix.SYS_ACCT, unix.SYS_PERSONALITY,
	// kernel parts with a history of holes
	unix.SYS_ADD_KEY, unix.SYS_REQUEST_KEY, unix.SYS_KEYCTL, unix.SYS_PERF_EVENT_OPEN, unix.SYS_BPF, unix.SYS_USERFAULTFD,
	unix.SYS_NAME_TO_HANDLE_AT, unix.SYS_OPEN_BY_HANDLE_AT, unix.SYS_MEMFD_SECRET,
}

// sealedNewest is the last call this list was checked against. A newer one looks missing, as it does on
// an older kernel, until someone has read what it does. It also covers the x32 calls, which are the
// ordinary ones with a high bit set.
const sealedNewest = unix.SYS_RSEQ_SLICE_YIELD

const nsFlags = unix.CLONE_NEWNS | unix.CLONE_NEWCGROUP | unix.CLONE_NEWUTS | unix.CLONE_NEWIPC |
	unix.CLONE_NEWUSER | unix.CLONE_NEWPID | unix.CLONE_NEWNET

// bpfStep is one instruction whose jumps are names of labels; "" is the next instruction.
type bpfStep struct {
	label  string
	code   uint16
	k      uint32
	jt, jf string
}

func sealedProgram() ([]unix.SockFilter, error) {
	const (
		ld  = unix.BPF_LD | unix.BPF_W | unix.BPF_ABS
		and = unix.BPF_ALU | unix.BPF_AND | unix.BPF_K
		jeq = unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K
		jgt = unix.BPF_JMP | unix.BPF_JGT | unix.BPF_K
		jst = unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K
		ret = unix.BPF_RET | unix.BPF_K
	)
	arg := func(n uint32) uint32 { return 16 + 8*n } // low half, both machines are little-endian
	s := []bpfStep{
		{code: ld, k: 4},
		{code: jeq, k: seccompArch, jf: "kill"},
		{code: ld, k: 0},
		{code: jgt, k: sealedNewest, jt: "missing"},
	}
	for _, nr := range sealedMissing {
		s = append(s, bpfStep{code: jeq, k: nr, jt: "missing"})
	}
	for _, nr := range sealedDeny {
		s = append(s, bpfStep{code: jeq, k: nr, jt: "deny"})
	}
	s = append(s,
		bpfStep{code: jeq, k: unix.SYS_CLONE, jt: "clone"},
		bpfStep{code: jeq, k: unix.SYS_SOCKET, jt: "socket"},
		bpfStep{code: jeq, k: unix.SYS_SOCKETPAIR, jt: "pair", jf: "allow"},

		bpfStep{label: "clone", code: ld, k: arg(0)},
		bpfStep{code: jst, k: nsFlags, jt: "deny", jf: "allow"},

		// Only the families that a network namespace closes off, or that stay in it. AF_VSOCK would reach
		// the hypervisor and AF_ALG the kernel's crypto code, from any namespace.
		bpfStep{label: "socket", code: ld, k: arg(0)},
		bpfStep{code: jeq, k: unix.AF_UNIX, jt: "allow"},
		bpfStep{code: jeq, k: unix.AF_INET, jt: "inet"},
		bpfStep{code: jeq, k: unix.AF_INET6, jt: "inet"},
		bpfStep{code: jeq, k: unix.AF_NETLINK, jt: "netlink", jf: "family"},
		bpfStep{label: "netlink", code: ld, k: arg(2)},
		bpfStep{code: jeq, k: unix.NETLINK_ROUTE, jt: "allow", jf: "family"},
		bpfStep{label: "inet", code: ld, k: arg(1)},
		bpfStep{code: and, k: 0xf},
		bpfStep{code: jeq, k: unix.SOCK_STREAM, jt: "tcp"},
		bpfStep{code: jeq, k: unix.SOCK_DGRAM, jt: "udp", jf: "family"},
		bpfStep{label: "tcp", code: ld, k: arg(2)},
		bpfStep{code: jeq, k: 0, jt: "allow"},
		bpfStep{code: jeq, k: unix.IPPROTO_TCP, jt: "allow", jf: "family"},
		bpfStep{label: "udp", code: ld, k: arg(2)},
		bpfStep{code: jeq, k: 0, jt: "allow"},
		bpfStep{code: jeq, k: unix.IPPROTO_UDP, jt: "allow", jf: "family"},
		bpfStep{label: "pair", code: ld, k: arg(0)},
		bpfStep{code: jeq, k: unix.AF_UNIX, jt: "allow", jf: "family"},

		bpfStep{label: "allow", code: ret, k: unix.SECCOMP_RET_ALLOW},
		bpfStep{label: "deny", code: ret, k: unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)},
		bpfStep{label: "missing", code: ret, k: unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS)},
		bpfStep{label: "family", code: ret, k: unix.SECCOMP_RET_ERRNO | uint32(unix.EAFNOSUPPORT)},
		bpfStep{label: "kill", code: ret, k: unix.SECCOMP_RET_KILL_PROCESS},
	)
	at := map[string]int{}
	for i, x := range s {
		if x.label != "" {
			at[x.label] = i
		}
	}
	prog := make([]unix.SockFilter, len(s))
	for i, x := range s {
		jump := func(label string) (uint8, error) {
			if label == "" {
				return 0, nil
			}
			to, ok := at[label]
			if d := to - i - 1; ok && d >= 0 && d < 256 {
				return uint8(d), nil
			}
			return 0, fmt.Errorf("filter: jump from step %d to %q", i, label)
		}
		jt, err := jump(x.jt)
		if err != nil {
			return nil, err
		}
		jf, err := jump(x.jf)
		if err != nil {
			return nil, err
		}
		prog[i] = unix.SockFilter{Code: x.code, Jt: jt, Jf: jf, K: x.k}
	}
	return prog, nil
}

// applySealedFilter puts the filter on this thread. no_new_privs must be set.
func applySealedFilter() error {
	prog, err := sealedProgram()
	if err != nil {
		return err
	}
	f := unix.SockFprog{Len: uint16(len(prog)), Filter: &prog[0]}
	err = unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER, uintptr(unsafe.Pointer(&f)), 0, 0)
	runtime.KeepAlive(prog)
	return err
}
