//go:build linux && amd64

package main

import "outpost"

// Small system libraries embedded by the root package; see embed_linux_amd64.go there.
var bundledLibs = map[string][]byte{"libgomp.so.1": outpost.Libgomp, "libatomic.so.1": outpost.Libatomic}
