//go:build linux && arm64

package main

import "outpost"

var bundledLibs = map[string][]byte{"libatomic.so.1": outpost.Libatomic}
