---
title: Windows folder lock ignores a marker it did not write
status: Built (this PR); compiles for Windows; never run on a real Windows machine
size: S
release: 1.5
manual: Windows only: needs a real Windows machine with two local accounts (the hand test in testing/README.md, plus a marker file made by the second account before the first start).
---
From the 2026-12-12 run-through, reading `cmd/outpost/datalock_windows.go` line by line. The node's folder under `C:\ProgramData` is locked once, and a marker file (`.acl-v2` for the service, `.acl-user-v1` for a per-user install) says it was done. Before the lock first runs any local account can create files in that folder, so a marker left there by another account stood for "already locked" and the lock never ran. A marker now counts only when it belongs to SYSTEM, Administrators, the account that ran the installer or, for a per-user install, the account the node runs as (`markerTrusted`). The lock itself takes ownership of everything in the folder before it writes its marker, so it runs once more at most. Known and harmless: a per-user node started on a folder the service locked now tries its own lock at each start, fails (it may not change that folder) and logs one line.
