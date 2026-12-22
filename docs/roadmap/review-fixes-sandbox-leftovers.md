---
title: Review fixes: what a command leaves behind on a node
status: Built (this PR); untested on the real cluster and on Windows
size: M
manual: Unit tests cover each fix (named below), with the namespaces of the build machine and with them switched off. The Windows test needs a real Windows machine.
---
The medium findings on the command sandbox that the line-by-line review (2026-12) left open.

- **SB-4** Every program a sandboxed command started ends with it, also one in a session of its own (`setsid`, daemons): a watcher process between the node and the command adopts orphans and kills what is left (`internal/sandbox/watch_linux.go`). From Linux 6.12 on a command cannot signal processes outside its sandbox; the node reports the layer `signals`. Tests: `TestNothingOutlivesTheCommand`, `TestCancelEndsTheWholeTree`, `TestCommandCannotSignalOutside`, `TestWatcherPassesOnHowTheCommandEnded`, `TestCommandMaySignalItsOwnGroup`.
- **SB-6** The package store keeps an npm package only when npm fetched it from the public registry and the registry publishes the same hash for that version (`promoteNPM` in `node_pkgcache.go`). Private packages and anything else in npm's cache are not kept, and what older versions kept is deleted at the first start. Tests: `TestPromoteNPM`, `TestPromoteNPMRegistryDown`, `TestParseNPMKey`, `TestSweepRemovesUncheckedNPM`.
- **SB-7** A command without a task (Run code, a command typed by hand) no longer starts with a copy of the whole npm store, and only packages a task fetched count as used when the store is trimmed. Tests: `TestCacheSeededFromStore`, `TestPromoteNPM`.
- **SB-8** On Windows a cancelled or timed-out command takes the programs it started with it (a Job Object, also with the sandbox off). Test: `TestStoppedCommandTakesItsTreeAlong` (Windows only).
- **SB-10** Where a command cannot have a `/dev/shm` of its own (see [sandbox-local-sockets](sandbox-local-sockets.md)), what the programs known to use shared memory (Python, PyTorch, PostgreSQL, Chromium) leave in the machine's is deleted once no sandboxed command runs and no program has it open; terminals of the node's account are no longer reachable. Tests: `TestSharedMemoryIsCleaned`, `TestTerminalsAreNotShared`.

**Choices:** on a node without the `sockets` layer a test that needs a terminal now fails unless the owner lists `/dev/pts` in `OUTPOST_SANDBOX_EXTRA_RW`. On Windows a command that ends by itself may still leave a program running, as on Linux with the sandbox off.

**Not covered:** below Linux 6.12 a command can still signal the account's other processes, its watcher included. Commands that run at the same time on a node without the `sockets` layer share `/dev/shm`, and a file with another name that a command leaves there stays until the machine restarts: nothing tells it from a file of the node's owner. Packages that a lockfile install takes from the store are not marked as used, so the store drops the npm packages it has had longest. **Untested:** Windows, a node with namespaces blocked by AppArmor (tested with them switched off in the code), npm versions other than 10.
