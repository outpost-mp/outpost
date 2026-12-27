---
title: Big files from Run command go to the controller
status: Built (this PR); untested on the real cluster and on Windows and macOS nodes
size: S
release: 1.0
e2e: again_rest.py
---
A file over 1 MB that **Run command** brought back stayed on the node for 30 minutes for a download. The owner chose on 2026-12-27 that it goes to the controller, so that a node keeps nothing readable after a job.

- When the command ends, the controller copies its big files from the node (hash-checked, over the node's port 8444, as for builds), and the node then deletes the job's folder. The dialog shows that the copy is running, then the links. Code: `cmd/outpost/job_files.go`; nothing changed on the node, so older nodes work the same way.
- The controller keeps them for a day. They go earlier when the controller restarts (it forgets the commands too), when 200 newer jobs have run, or when all of them together pass 8 GB (the oldest go first).
- If the copy fails (port closed, disk full), the dialog says why. The node deletes the files anyway, so the command has to run again.
- A controller restart for an update waits for a copy that is running.
- A result that reaches the controller after it gave the job up, or after a restart, makes the node delete its big files at once instead of after 30 minutes.
