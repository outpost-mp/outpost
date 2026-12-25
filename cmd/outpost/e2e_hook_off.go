//go:build !e2e

package main

func (*Node) mcpTestBuild()       {} // see e2e_hook.go
func (*Node) powerTestBuild()     {}
func (*Controller) mcpTestBuild() {}
