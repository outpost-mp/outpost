---
title: Race tests and browser tests run on nodes
status: Built (this PR); untested on the real cluster
size: M
manual: Unit tests cover the install and the variables; the repository's race and browser tests were run in the node's sandbox by hand
---
Nodes rarely have a C compiler and the command sandbox has no `apt`, so `go test -race` and cgo failed. Zig now serves as one: one folder, no root, no system headers (`ensureCC` and `unpackCC` in `cmd/outpost/toolreg.go`). It is installed by itself when a command needs it, on Linux. Chosen over a GCC toolchain, which has no official build that runs from any folder. For browser tests, commands learn the path of the node's Chromium (`withBrowserEnv`). Playwright stays the project's own dependency. Zig's version and hashes are raised by hand (`zigPins`), like those of uv and Node.js.
