---
title: A year without a restart
status: Built (this PR); untested on the real cluster, Windows and macOS
size: S
manual: Needs a build whose clock runs faster and about three hours; testing/year_drill.py does it by hand. nodehub_close_test.go, jobs_kept_test.go and transfer/close_test.go cover the fixes
---
One controller and three nodes ran for a simulated year without a restart, used every day by two people and some scripts, to find what keeps growing with uptime.

- **Every lost node connection stayed open.** When a node dropped out, the controller noticed but never closed its side: one open socket and about 20 KB for each, until the restart. A node on shaky Wi-Fi that drops 30 times a day would have left some 11,000 sockets and 200 MB after a year. `handleNodeWS` closes it now.
- **Every model copied from node to node left connections open** on both nodes until one of them was restarted: the fetching side never closed them, and the sharing side had no time limit for idle ones. `transfer.Fetch` closes them and the peer server gives up on idle ones after two minutes.
- **One command that runs for days kept every later one in memory**, each with up to 1 MB of output, because clean-up of the job list stopped at the oldest one still running. It skips that one now.
- **File counts of deleted projects and task folders** were never dropped (small: one line each). They are now.

Tests: `testing/year_drill.py`, with a build by `testing/year_build.py` in which the whole program's time runs up to 5,000 times faster.
