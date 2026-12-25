---
title: One owner type for every server program a node starts
status: Built; untested on the real cluster, real Windows and real Macs
size: M
manual: Nothing to see in the web UI; no behaviour changes. On a node, embeddings, speech, reranking and decisions still start on the first request, stop after five minutes without one, and start again after their server was killed by hand; a picture can be made, and a pool of two nodes loads and answers; a vLLM model loads, unloads and is replaced by another one; a chat model loads, unloads, wakes after an idle unload and comes back after its llama-server was killed by hand; an update or restart of the node leaves none of its server programs running
---
Stage B of the node's design review of 2026-12-24 (`docs/roadmap/node-design-guards.md`). A node keeps five kinds
of server program running, and the rules for doing that right were written out in each of their managers: wait for a
process exactly once, ask whether the node is on its way out before the start and again when the program is made
known, and do not return from a stop before the program has ended. Five of the eight timing faults of December 24
were such a rule that one manager followed and another did not.

- **`child`** (`cmd/outpost/node_child.go`) holds the process, the one `Wait`, both questions and the stop. How a
  program is stopped (asked first or killed at once, with its process group or alone, how long to wait) is a
  `childStop` that each manager writes down once.
- **The managers stay.** What to start, when it is ready, whether it is started again and who wins when two requests
  meet is different for each, and stays where it was.
- **`TestChildProgramsFollowTheRules`** checks what is left to forget: every program the node keeps is a `child`, one
  place starts it, `keep` is asked before it is made known, and `stopServers` stops its manager.
- vLLM's manager writes down how its server ended in a step of its own after the end, and a load that waits for the
  server waits for that step, as before.

Untested: the real cluster, real Windows and real Macs.
