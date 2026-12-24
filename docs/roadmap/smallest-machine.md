---
title: The smallest machine Outpost runs on
status: Built (this PR); measured in control groups on a cloud machine, untested on a real board, on real Arm hardware and on the real cluster
size: M
manual: Needs a machine with little memory; testing/small_machine.py makes one with a control group (by hand, as root), and memlimit_test.go covers the fixes
---
The controller and a node were run with less and less memory, processor time and disk speed until they stopped working. The
result for people is the table in [install.md](../install.md#how-small-a-machine-can-be). Method: control groups on a 4-core
cloud machine (Xeon, 2.3 GHz), a made-up `/proc/meminfo` for the node, a real llama-server (b13636, CPU) with real
Qwen models, 150 MB set aside for the system on the pretend boards, no swap.

**The controller** (smallest that got through a page load, a chat, a task, five program uploads and a backup):

| Data | Before | Now |
| --- | --- | --- |
| Empty | 128 MB (64 MB failed on the uploads) | 32 MB |
| About one year (1,600 chats, 1,000 tasks) | 256 MB | 128 MB |
| Five years (8,000 chats, 5,000 tasks) | 1 GB | 640 MB, slow; 1 GB comfortably |

Processor and disk, with a year of data: half a core changes nothing a person notices; a tenth of a core starts in 4 s and
loads the page in 3 s; empty, a twentieth still works. An SD card (40 MB/s read, 10 MB/s written) starts in 10 s and backs up in
19 s, a very slow one (10 and 4 MB/s, 50 writes a second) in 29 s and 67 s. Five years on the first card: 25 s and 78 s. A pretend hard
disk of 150 reads a second needs 95 s to start with a year of data (a real one reads neighbouring files faster).

**A node** itself takes about 10 MB; the model is everything else. Most RAM in use, context 8,192, four different prompts of
1,600 tokens: Qwen3.5 0.8B 0.9 to 1.2 GB, 2B 1.7 GB, 4B 3.6 GB.
On 1 GB the 0.8B loads and is then killed at the first long prompt; Qwen2.5-Coder 0.5B stays under 0.5 GB and works. Outpost's own
"does it fit" check agrees, always on the careful side: it does not suggest the 0.5B on 1 GB, the 2B on 2 GB or the 4B on 4 GB, which all
just worked. The "as both" column in the table is that check's answer, not a run. A node held to a third of a processor core with 1.9 GB still
worked with the 0.8B, at 1.4 tokens a second; its first load took over five minutes because of the one-time speed check.

**Fixed:**

- **A node held up to 512 MB for minutes after each start**, left over from timing its memory, just when it loads its model. On a
  pretend 1 GB board that was enough to make the load of a 0.8B model fail. It is given back at once, and a small machine
  times less memory (`node_membw.go`).
- **The controller read each uploaded Outpost program whole** to find its version: 100 MB for five. It reads 1 MB at a time.
- **The controller lets go of memory earlier when RAM is short** (`memlimit.go`: a soft limit of 60% of the machine's RAM).
  Go otherwise grows to twice what the data takes. `GOMEMLIMIT` in the service's environment overrides it.
- **When memory runs out, the model server goes first**, not the node or the controller (`oom_score_adj`). A failed load
  says that this was the reason (it said "signal: killed"), and a model that has no room to come back is not tried again.
- **Out of memory on a one-machine cluster stopped the controller too**: systemd by default ends a service when the kernel ends any
  program in it. New installs, and running `install controller` again, set `OOMPolicy=continue`, as nodes have.
- **A very slow node waited two minutes longer at every load** for a speed check it can never finish. It now notes that and
  tries again only with a newer llama.cpp.

Left alone: all chats and tasks are kept in memory (see [years-of-data.md](years-of-data.md)).
