//go:build linux

package main

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// osSleepSupport reports whether this Linux machine can suspend and be woken:
// the kernel offers suspend, systemd is there to ask, and Wake-on-LAN (magic
// packet) is switched on for a network card the controller knows.
func osSleepSupport() (bool, string) {
	b, err := os.ReadFile("/sys/power/state")
	if err != nil || !strings.Contains(" "+strings.TrimSpace(string(b))+" ", " mem ") {
		return false, "This machine does not offer suspend (virtual machines and some servers do not)."
	}
	if _, err := exec.LookPath("systemctl"); err != nil {
		return false, "Sleep needs systemd (systemctl was not found)."
	}
	if os.Geteuid() != 0 {
		return false, "Sleep needs the node to run as root (the installed service does)."
	}
	if len(wolArmed()) == 0 {
		return false, "Wake-on-LAN is off for this machine's network card, so it could not be woken. Turn it on in the firmware setup and with: ethtool -s <card> wol g"
	}
	return true, ""
}

// wolArmed lists the wired interfaces (up, with an IPv4 address: the ones
// whose MAC the controller holds, see wakeMACs) that wake on a magic packet.
func wolArmed() []string {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil
	}
	defer unix.Close(fd)
	var out []string
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || len(ifc.HardwareAddr) != 6 || len(ifc.Name) >= unix.IFNAMSIZ {
			continue
		}
		addrs, _ := ifc.Addrs()
		v4 := false
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
				v4 = true
			}
		}
		if v4 && wolMagicOn(fd, ifc.Name) {
			out = append(out, ifc.Name)
		}
	}
	return out
}

// ethtoolWol is struct ethtool_wolinfo.
type ethtoolWol struct {
	Cmd       uint32
	Supported uint32
	Wolopts   uint32
	Sopass    [6]byte
	_         [2]byte
}

// ifreqPtr is struct ifreq with the pointer member of its union (40 bytes on
// the 64-bit platforms Outpost builds for).
type ifreqPtr struct {
	Name [unix.IFNAMSIZ]byte
	Data unsafe.Pointer
	_    [16]byte
}

// wolMagicOn asks the driver (ETHTOOL_GWOL) whether the card wakes on a magic
// packet. Any error (no such call on Wi-Fi and virtual cards, no permission)
// counts as no.
func wolMagicOn(fd int, name string) bool {
	wol := ethtoolWol{Cmd: unix.ETHTOOL_GWOL}
	var ifr ifreqPtr
	copy(ifr.Name[:], name)
	ifr.Data = unsafe.Pointer(&wol)
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.SIOCETHTOOL, uintptr(unsafe.Pointer(&ifr))); errno != 0 {
		return false
	}
	return wol.Wolopts&unix.WAKE_MAGIC != 0
}

// osSleepCheck is why the machine must not be suspended right now ("" = it
// may): someone is logged in and active, or a program holds an idle inhibitor
// (a film playing, a long copy in a desktop file manager). systemd-logind
// keeps that as one flag, IdleHint: true when every session is idle (a text or
// SSH session after about five quiet minutes, a desktop session when its
// screen saver says so) or there is none. If the question cannot be asked the
// answer is "do not sleep".
//
// A program may also hold a sleep inhibitor (a package upgrade, a backup run
// under systemd-inhibit). `systemctl suspend` run by root from a service does
// not honour those, so BlockInhibited is read too and "sleep" in it means no.
func osSleepCheck() string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "busctl", "get-property", "org.freedesktop.login1", "/org/freedesktop/login1",
		"org.freedesktop.login1.Manager", "IdleHint", "BlockInhibited")
	cmd.WaitDelay = childWaitDelay
	out, err := cmd.Output()
	if err != nil {
		return "could not ask systemd whether someone is using the machine"
	}
	return logindSleepCheck(string(out))
}

// osSuspend asks systemd to suspend the machine. The call returns before or
// after the suspend depending on the system; goToSleep measures what happened.
func osSuspend() error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "systemctl", "suspend")
	cmd.WaitDelay = childWaitDelay
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		msg = clipBytes(msg, 200)
		if msg == "" {
			msg = err.Error()
		}
		return errors.New("systemctl suspend: " + msg)
	}
	return nil
}
