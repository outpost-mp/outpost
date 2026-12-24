---
title: Uses less when nobody uses it
status: Built (this PR); measured on a cloud machine with simulated nodes, untested on the real cluster, Windows, macOS and NVIDIA cards
size: M
e2e: idletab.py
---
A controller and its nodes run all day and are used for a small part of it. This measured what they use the rest of the time (processor time, wake-ups, memory, disk writes, traffic) and cut what nobody needs, without a slower page or a lost node being noticed later.

- **Node list on disk.** Each node's "last seen" time was saved at its own moment, and each save wrote the whole list. With 200 nodes that was about 300 KB/s all day, some 26 GB a day. The times are now saved together, at most every 5 minutes (`lastSeenSaveEvery`, `sweepOnce`). After a crash a node that was offline may show a "last seen" up to that much too old.
- **What a page is sent.** With 200 nodes an open page got the whole state every second (35 KB/s compressed). It now gets only the parts and the node records that changed (`state_stream.go`): 3.3 KB/s, and 10 nodes went from 2.2 to 0.2 KB/s. Projects with the same name or other ties used to swap places at random, which sent the whole list again each second.
- **A tab in the background** is updated every 10 seconds and draws nothing (`tabQuiet`, `web/app.js`). Back in front it shows everything as it is now at once. Browser notifications still arrive from there, up to 10 seconds later.
- **The model list** on the Nodes and Models pages is not sent again while it is the same (`writeJSONIfNew`): 1.5 MB each time with 200 nodes.
- **Timers.** Picture jobs and triggers are only looked at every few seconds while one waits. An idle controller with one node wakes about 3 times a second instead of 11.
- **macOS nodes** ask for the memory size once instead of starting a program for it with each report.

Idle now, on a cloud machine: controller 0.1 ms of processor time per second and 30 MB, node 0.2 ms and 30 MB, controller with 200 nodes and a page open 8 to 11 ms and 70 MB.

The check: `testing/idle_use.py`, nightly as part of `sh testing/run_all.sh perf`, fails when any of this grows past about three times what it is now. `TestLastSeenTimesAreSavedTogether` holds the disk writes, `testing/e2e/idletab.py` the browser side.

Left alone: a node with an NVIDIA card starts `nvidia-smi` every 10 seconds and a Mac node four small programs, probably the largest idle cost there, which needs real machines to measure. The visible Nodes page with 200 nodes still takes about 8% of a processor core to redraw. With 5,000 tasks an open page costs the controller about 20 ms per second, as before.
