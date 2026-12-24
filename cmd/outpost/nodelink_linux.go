package main

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// setLinkTimeout ends a connection once something sent on it has gone unanswered for linkSilence.
func setLinkTimeout(_, _ string, rc syscall.RawConn) error {
	return rc.Control(func(fd uintptr) {
		_ = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT, int(linkSilence.Milliseconds()))
	})
}
