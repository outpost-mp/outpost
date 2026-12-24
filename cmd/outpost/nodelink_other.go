//go:build !linux && !darwin

package main

import "syscall"

// setLinkTimeout does nothing: Windows gives an unanswered connection up by itself after about 20 seconds.
func setLinkTimeout(_, _ string, _ syscall.RawConn) error { return nil }
