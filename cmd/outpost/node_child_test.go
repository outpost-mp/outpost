package main

import "os/exec"

// fakeChild stands for a running server program in tests that never stop it.
func fakeChild() *child { return &child{cmd: &exec.Cmd{}, exited: make(chan struct{})} }
