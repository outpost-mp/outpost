---
title: Clusters with mixed Outpost versions
status: Built (this PR); untested on the real cluster, Windows and macOS
size: M
e2e: mixed_drill.py
---
Published releases from 0.8.8 to 1.5.15 were run as nodes under a new controller, and new nodes under controllers 0.16.16, 1.0.0, 1.3.18, 1.5.0 and the newest: chats, tools, tasks (stub Claude), commands with files, model copies between nodes, pools (real llama.cpp and a small model), cut links, embeddings, benchmarks, and updates and rollbacks of one node at a time.

**What held.** Everyday work did, back to 0.8.8, the oldest release still published. Copies between nodes worked in all 32 pairs tried. Pools worked with members on 1.3.18, 1.5.0, 1.5.14 and new; nodes too old for them were refused with the reason. Updating nodes one by one lost no chat on the others.

**What was wrong, and is fixed.**

- A setting that an old node does not know was saved, shown and not obeyed, without a word: the sandbox (before 0.9.12 commands run without one), Local-only mode, memory to keep free, the storage limit, top-k and min-p. The Nodes page now marks such a node **Old version** and names them.
- *Experts in system RAM: Off* and the `f8_e4m3` cache were passed on as they are, and llama-server on an old node did not start. They are now replaced with what the node knows.
- One node from before 0.19.6 could make every embedding call fail, with a newer node beside it that could do the work.
- Pausing a download, *Re-check* of the GPU and a tensor split were accepted for nodes that ignore them. They are refused with the reason.
- The Nodes page said "Everything runs v1.6.0", and the update table "up to date", with old nodes for which no newer build was stored.
- A job lost by a cut link on a node too old to tell was blamed on a restart.

**Rules for new code.** What a node must understand gets a word in `Hello.Features`; `node_behind.go` holds only the older things that came without one. A new node setting or load option needs an answer for a node that does not know it: refuse, replace, or name it in `versionGapLocked`.

**Left as it is.** A new node (1.5.2 or later) in a pool under a controller from before 1.3.0 refuses to lend and says to update the controller. An old node loses its running work when its link is away for longer than about half a minute; a new one does not. An old node is warned about, never shut out. A 0.8.8 controller with new nodes was not tried.
