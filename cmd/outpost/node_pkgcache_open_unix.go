//go:build !windows

package main

import "syscall"

const openNoWait = syscall.O_NONBLOCK // opening a named pipe returns at once
