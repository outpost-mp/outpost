//go:build !linux || (!amd64 && !arm64)

package main

var bundledLibs = map[string][]byte{}
