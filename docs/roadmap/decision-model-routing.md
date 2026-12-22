---
title: Decision model checks project chat routing
status: Built (this PR); lab probe on CPU only, untested on the real cluster
size: M
release: 1.0
checks: live.route-decision
e2e: routedecide.py
manual: Needs a real decision model on a node and real project chats; the probe in testing/decision_probe is run by hand (Mac mini speed run pending)
---
Survey idea 13 (2026-12-21). A **decision model** scores a short list of answers instead of writing text. llama.cpp's own server answers them at `POST /v1/systemone` (Nemotron 3.5 Decision 8B since b13209, Liquid d1 and others), so it runs under the llama-server Outpost already installs.

- **Probe (`testing/decision_probe`).** 86 hand-labelled easy cases (project routing, chat model kind, 3D or chat, review or change) and 40 hard project-routing cases (14 overlapping threads, terse messages, replies that need the previous answer). On 4 cloud CPU cores: Nemotron 3.5 Decision 8B Q4_K_M 85/86 easy, 35/40 hard, and 32/32 right when 80% or more sure, about 4 to 15 s a call; Liquid d1 2B 85/86 easy but 27/40 hard, about 1.7 s. Today's rules on the same easy cases: `classifyNeed` 15/24, `cadIntent` 11/16, `reviewIntent` 14/16. Labels are one person's reading.
- **Node (`node_decide.go`).** Job kind `decide` (feature `job.decide`): a fourth on-demand CPU llama-server of `embedMgr`, started with `-c`, `-b` and `-ub` 4096 (a bidirectional read must fit one batch), stopped when idle, nothing written to disk. A 404 or 501 from an old llama.cpp says it needs b13209.
- **Controller (`decide.go`).** `Decide` runs one multiple-choice question on a node that has the model (copied in the background the first time, like the reranker), with a 10-minute cooldown after a failure. For each new owner message in a project chat (not threads, not Outpost's own reports) the routing question runs beside the chat model's answer, with the ten newest threads as options plus new task, new thread and answer here. `projectBlocks` applies the pick only at 80% or more, and only when it is about the message being answered and its thread still exists for that person: a message that continues a thread goes there instead of a single new task or thread (or as well as a plain answer), and tasks for a review become a thread. A `[to thread]` block, or an answer that started several things, always stands; the pick never starts a task, and Regenerate does not ask again. Options go in a fixed order (threads, then new task, new thread, answer here), as in the probe. Nodes are picked only with llama.cpp b13209 or newer and the catalog's RAM. The answer waits at most 20 s after the owner's message; a late or slow call is not cancelled on the node (a cold start finishes loading) and does not cool down.
- **Catalog.** `nemotron-3.5-decision-8b-q4` (5.8 GB, `MinRAMGB` 10), marked Decision: kept out of chat, task, fallback, placement and Load lists, shown with a *Routing* pill.

Not built: using the decision model for chat model kind, 3D or review choices elsewhere (the probe shows it would beat the rules; each is its own change), GPU placement for it, a setting. **Untested:** real nodes (node01 CPU speed, the Mac mini's Metal is not used since it runs on the CPU), real project chats with a local chat model, the chat-model comparison on the cluster, Windows and macOS nodes.
