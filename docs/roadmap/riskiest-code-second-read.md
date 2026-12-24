---
title: Second read of the riskiest code
status: Built (this PR); untested on the real cluster, Windows and macOS
size: M
manual: Faults of timing, power cuts and hostile files; each has a unit test that fails without its fix, except the two power-cut syncs
---
The node link, pooling, sign-in, updates, sandbox and locking code read again from start to end, after the line-by-line review of 2026-12-22.

- **Package store** (`node_pkgcache.go`). What a sandboxed command leaves in its Go or npm cache is read by the node itself. Only plain files of a sensible size are now opened, and a module zip is checked only up to the size the go command allows and 200,000 files.
- **Canary updates** (`rollout.go`). The nodes after the first get exactly the build the first one tested. A newer build that arrives meanwhile waits for its own test, also on the controller (**Update everything**, automatic install).
- **Silent controller** (`nodelink_*.go`). A node whose controller vanished without closing the connection (power cut, cable) gives up after 45 seconds instead of about 15 minutes (Linux; macOS has the same option; Windows does so by itself).
- **Pooled models** (`controller_nodehub.go`) are no longer loaded again after every controller restart, only when a helper itself was away or restarted, or the pool was not whole (`PoolDue`, saved with the nodes).
- **Sign-in.** A proxy that adds an `X-Forwarded-For` line of its own (HAProxy) is read correctly. An old password that is being checked while it is changed no longer signs in. A made-up invite link is refused before the slow password hash.
- **Power cuts.** A new program file is on disk before it takes its place (`copyFile`, `installRelease`).
- **Model copies between nodes** (`transfer/`). A half-fetched older file of the same name is not continued as the new one, and no peer is blamed for bytes from before a restart.
- **Attached engines.** A tool call with a nonsense number is ignored instead of ending the node's program.

Not changed: a pool whose connection broke while the controller was away, with the helper's program running on, is not noticed until the model is used.
