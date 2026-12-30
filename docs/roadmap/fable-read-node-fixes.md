---
title: Node faults from the whole-repo read of 2026-12-29
status: Built (this PR); untested on the real cluster, Windows and macOS
size: M
manual: Unit tests in node_trials_linux_test.go, node_jobtemp_test.go, transfer/gaps_test.go and internal/sandbox/linux_test.go; each failed before its fix
---
Ten faults in the node's code, found by reading (N1-1 to N1-4, N2-1 to N2-5, X-2) and all reproduced by a test first.

- **Speed trials no longer cut answers.** While a node times drafting or the place of a model's experts it stops and starts llama-server. A question that came then was taken and cut off. Now none is taken from the start of the check to its end (`testingErrLocked`, asked in the locked step that counts the request) and the heartbeat says that the model is not ready. A question that was taken before is answered, and the check is left for a later load.
- **The graphics card's speed check** (`gpuBench` in `node_gpucheck.go`): llama-bench is a `child` like the model servers, so it ends with the node, also after a crash. One check runs at a time, a replaced load ends its own, and a check that was ended early writes nothing down.
- **Temporary files of commands without the sandbox** (every command on Windows and macOS, and on Linux with the sandbox off) go to the folder beside the job's and are deleted with it (`node_jobtemp.go`). On Linux and macOS the command sees a short link in `/tmp`, because the real path is too long for unix sockets and has a space on a Mac.
- **A node that is told to stop** deletes the job folders before it stops the model servers, and once more when its time is over. On Windows it has 4 seconds, and they went last.
- **Smaller:** the peer server forgets the hashes and paths of job files with the files; the files of a shared workspace are dropped with that workspace (no controller sends one today); key files of picture servers left by a crash are deleted at the start; the only NVIDIA card keeps its memory size beside a card of another make when `nvidia-smi` gives nothing; a path in `OUTPOST_SANDBOX_EXTRA_RW` that does not exist is no longer made as a folder.

**Rules for new code:** whatever stops and starts the chat model's server for its own purposes runs inside `beginCheck`. A program that uses the graphics card is a `child` that `stopServers` stops.

**Left:** without the sandbox a program that writes to `/tmp` or the home folder by name still leaves files. A program that a command left running loses the short name of its temporary folder when the command ends. The tuning run's benchmark programs are ended by the run itself and are not noted for a node that crashed.

**Untested:** Windows (`TEMP`, the 4 second end), macOS (the link in `/tmp`, Java), a real llama-bench and real speed trials, the real cluster.
