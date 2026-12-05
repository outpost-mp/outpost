---
title: Sandboxed commands see only named devices
status: Built (this PR); real nodes and GPU tests untested
size: S
release: 1.0
manual: On a Linux node run a test command that writes /dev/null and /dev/shm (works) and one that opens /dev/sda (refused); GPU test with OUTPOST_SANDBOX_EXTRA_RW. Covered by TestSandboxDevNarrowed, TestPolicyDevIsNarrow
---
Fable review T1-3, owner approved 2026-12-05 ("build 1-4"). The Linux sandbox no longer makes all of `/dev` writable: only `/dev/null`, `/dev/zero`, `/dev/full`, `/dev/random`, `/dev/urandom`, `/dev/tty`, `/dev/ptmx`, `/dev/shm` and `/dev/pts`. New node environment variable `OUTPOST_SANDBOX_EXTRA_RW` adds device files or folders (GPU tests). Code: `internal/sandbox/policy.go` (`sandboxDevRW`), `linux.go` (never creates a missing `/dev` path), `cmd/outpost/node.go`. Docs: install.md, known-limits.md.
