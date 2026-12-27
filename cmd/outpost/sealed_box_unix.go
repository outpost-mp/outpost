//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"syscall"
)

// sealedBecome turns the box's first process from root into account number uid, for good, and starts the program anew as
// that. systemd would do it with User=, but refuses a number that is in nobody's list of accounts. Up to here nothing
// from outside was read, and root in the box has no right but to do this (sealedProps).
func sealedBecome(uid string) error {
	n, err := strconv.Atoi(uid)
	if err != nil || n < sealedKinds[0].UIDs {
		return errors.New("sealed-box is for Outpost's own use")
	}
	if os.Getuid() == n {
		return nil
	}
	if err := errors.Join(syscall.Setgroups(nil), syscall.Setgid(n), syscall.Setuid(n)); err != nil {
		return fmt.Errorf("give up root: %w", err)
	}
	if os.Getuid() != n || os.Geteuid() != n || os.Getgid() != n || syscall.Setuid(0) == nil {
		return errors.New("could not give up root")
	}
	return syscall.Exec("/outpost", []string{"/outpost", "sealed-box", uid}, envNoSecrets(os.Environ()))
}
