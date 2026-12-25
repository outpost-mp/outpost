//go:build linux

package sandbox

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// How the policy gets from the node to the watcher and from there to the child: in a nameless file in memory, open as
// descriptor policyFD in both. An argument would not do. Linux takes at most 128 KiB in one, so a command that writes a
// file from its own text failed to start, and every account on the machine can read the arguments of a process, with
// the command's environment in them.
//
// The file is sealed before anything is started: from then on nobody can change or cut it, the node included. Both
// readers check the seals, so whatever else is open as that descriptor, or nothing, is refused and no command
// runs. The child closes it before the command starts, so the command neither inherits nor finds it.

const (
	policyFD    = 3 // after stdin, stdout and stderr
	policyName  = "outpost-policy"
	policySeals = unix.F_SEAL_SEAL | unix.F_SEAL_SHRINK | unix.F_SEAL_GROW | unix.F_SEAL_WRITE
)

func policyFile(p *Policy) (*os.File, error) {
	b, err := p.Encode()
	if err != nil {
		return nil, err
	}
	fd, err := unix.MemfdCreate(policyName, unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING|unix.MFD_NOEXEC_SEAL)
	if errors.Is(err, unix.EINVAL) { // before Linux 6.3; later ones may insist on the last flag
		fd, err = unix.MemfdCreate(policyName, unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	}
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), policyName)
	if _, err = f.Write(b); err == nil {
		_, err = unix.FcntlInt(uintptr(fd), unix.F_ADD_SEALS, policySeals)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// takePolicy reads the policy this process was started with. The caller closes the file.
func takePolicy() (*Policy, *os.File, error) {
	seals, err := unix.FcntlInt(policyFD, unix.F_GET_SEALS, 0)
	if err != nil || seals&policySeals != policySeals {
		return nil, nil, errors.New("missing policy")
	}
	syscall.CloseOnExec(policyFD)
	f := os.NewFile(policyFD, policyName)
	st, err := f.Stat()
	if err != nil {
		return nil, nil, fmt.Errorf("bad policy: %w", err)
	}
	b := make([]byte, st.Size())
	// Not Read: the watcher and the child share one position in the file.
	if _, err := f.ReadAt(b, 0); err != nil && err != io.EOF {
		return nil, nil, fmt.Errorf("bad policy: %w", err)
	}
	p, err := DecodePolicy(b)
	if err != nil {
		return nil, nil, fmt.Errorf("bad policy: %w", err)
	}
	return p, f, nil
}
