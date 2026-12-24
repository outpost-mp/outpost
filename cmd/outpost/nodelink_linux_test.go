package main

import (
	"net"
	"testing"

	"golang.org/x/sys/unix"
)

// Without the option Linux keeps trying for about 15 minutes when the controller vanishes without a word.
func TestNodeLinkGivesUpOnASilentController(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	conn, err := linkTransport("").DialContext(t.Context(), "tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	rc, err := conn.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var got int
	var gerr error
	if err := rc.Control(func(fd uintptr) { got, gerr = unix.GetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT) }); err != nil || gerr != nil {
		t.Fatal(err, gerr)
	}
	if want := int(linkSilence.Milliseconds()); got != want {
		t.Fatalf("the link waits %d ms for an answer, want %d", got, want)
	}
}
