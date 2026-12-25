---
title: A year without a restart
status: Built (PR 857); untested on the real cluster, Windows and macOS
size: S
manual: Needs a build whose clock runs faster and about three hours; testing/year_drill.py does it by hand. nodehub_close_test.go, jobs_kept_test.go and transfer/close_test.go cover the fixes
---
One controller and three nodes ran for a simulated year without a restart, used every day by two people and some scripts, to find what keeps growing with uptime.

- **Every lost node connection stayed open.** When a node dropped out, the controller noticed but never closed its side: one open socket and about 20 KB for each, until the restart. A node on shaky Wi-Fi that drops 30 times a day would have left some 11,000 sockets and 200 MB after a year. `handleNodeWS` closes it now.
- **Every model copied from node to node left connections open** on both nodes until one of them was restarted: the fetching side never closed them, and the sharing side had no time limit for idle ones. `transfer.Fetch` closes them and the peer server gives up on idle ones after two minutes.
- **One command that runs for days kept every later one in memory**, each with up to 1 MB of output, because clean-up of the job list stopped at the oldest one still running. It skips that one now.
- **File counts of deleted projects and task folders** were never dropped (small: one line each). They are now.

The year on the fixed version (365 days in 176 minutes; 6,205 chat answers, 1,434 tasks, 18,214 dropped and returned node connections, 364 models copied between nodes), measured with nothing else going on:

| | Day 10 | Day 190 | Day 365 |
| --- | --- | --- | --- |
| Controller: memory in use | 10.0 MB | 10.5 MB | 10.6 MB |
| Controller: memory held | 69 MB | 84 MB | 87 MB |
| Controller: goroutines / open files | 36 / 12 | 34 / 11 | 36 / 12 |
| Node: memory in use (highest of three) | 3.6 MB | 4.2 MB | 4.5 MB |
| Node: goroutines / open files | 18 / 14 | 18 / 14 | 18 / 14 |
| Slowest of seven pages | 4.7 ms | 2.2 ms | 3.0 ms |

Three browser tabs left open for 75 days did not grow either (about 4 MB each); they ask for the password again every seven days, when a sign-in ends. What still grows is small and on purpose: one line a day of local usage, the audit log up to its limit, and on nodes a few bytes for each deleted chat, up to 50,000.

It does not show real models, a graphics driver or the kernel, disk wear, or races that depend on real speed.

Tests: `testing/year_drill.py`, with a build by `testing/year_build.py` in which the whole program's time runs up to 5,000 times faster.

**Again on 2026-12-25**, after the code of the controller and of the nodes was simplified: 190 days in 92 minutes without an error. Memory in use went from 11.1 MB (day 10) to 11.9 MB on the controller and from 4.2 MB to 4.6 MB on the largest node; connections, goroutines (38 and 21), open files (14) and the time of the pages stayed level. Two short lists still filled up towards their limits: ids of deleted items (`forget.go`) and file counts of folders (`repocount.go`).
