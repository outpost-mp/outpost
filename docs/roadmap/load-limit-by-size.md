---
title: The time limit of a model load follows the model's size
status: Built (this PR); untested on the real cluster
size: S
manual: Needs a model of 100 GB or more on a slow disk; unit tests replay a slow and a stuck server (`loadlimit_test.go`)
---
Idea 4 of the 2026-12-24 look at similar projects (LocalAI, Olla issue 163). Every load had 15 minutes on the node and 20 minutes in the controller, and the message said that the model was too big. The catalog's 233 GB DeepSeek V4.1 Flash needs 39 minutes on a disk that reads 100 MB/s, so it could never load there.

- **The limit** (`loadLimit` in `cmd/outpost/loadlimit.go`): 15 minutes plus 20 seconds per GiB of the model's and its draft model's files, 40 seconds per GiB for a pool, 6 hours at most. A small model keeps the 15 minutes it had.
- **The controller's own wait** (`loadWait`) is four times that plus 5 minutes: a load may start its server again with other settings. The node says itself how a load ended and a node that goes offline ends the wait, so this is a backstop. A chat, an allowed action and an undo that load a model get the same extra time on top of their 40 minutes (`chatLoadLimit`).
- **Slow or stuck.** On a Linux node the server's disk reads and computing time are watched (`loadProgress`). After the first 15 minutes, a server that did nothing for 10 minutes is given up at once as stuck. One that runs out of its time while still working is reported as slow. It is started once more at most, when Outpost had added settings of its own, and its file is not checked for damage (that would take as long again). Windows and macOS nodes do not measure this: they get the whole time and a message that names both causes.

An older controller still gives up after 20 minutes, so big loads need the controller updated too.

Untested: a real load of over 15 minutes, a real stuck llama-server, Windows and macOS, the real cluster. vLLM keeps its fixed 15 minutes a start.

**Found and left:** a chat's 40 minutes also cover the download of a model that is not on the node yet, and that part does not follow the size.
