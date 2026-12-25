---
title: Small faults the reviews left: the controller
status: Built (this PR); untested on the real cluster
size: S
manual: Each needs a stalled browser, a full line of scripts or a cut-off backup; unit tests build those (`controller_hangs_test.go`, `chat_script_test.go`, `node_removed_test.go`, `hardening_test.go`).
---
December's reviews and bug hunts each wrote down faults they found and did not fix. This is the part of them about the controller; the lists they came from now say what is fixed and what stays ([controller-hangs](controller-hangs.md), [skipped-code-read](skipped-code-read.md), [risky-code-third-read](risky-code-third-read.md), [bug-hunt-2026-12-25](bug-hunt-2026-12-25.md), [bug-hunt-2026-12-24b](bug-hunt-2026-12-24b.md), [restart-leftovers](restart-leftovers.md), [moving-the-controller](moving-the-controller.md)).

- **A removed node's key** stayed in `nodes.json.bak`, the copy of the save before, until the node list was next saved. Removing a node now writes both copies, also when that save is overtaken by a newer one or waits for a full disk. The copies kept for a rollback (`agent/state-before-<version>/`) and backups still hold it until they age out.
- **Scripts that wait for a yes.** Eight tool scripts that each waited for their person to allow a tool call held every place scripts have on the controller, and a ninth waited without a word. A script that waits for its person now gives its place to others and takes one again before it goes on (`scriptAsksPerson` in `chat_script.go`). The two places per person are kept all along.
- **An upload that stops arriving.** A browser that stopped sending a release or a piece of a model and stayed connected counted as a transfer for good, which holds a controller restart, and the same model file was refused as "already uploading". Reading now ends after two minutes with nothing arriving (`untilQuiet` in `http_stuck.go`); a slow upload that keeps moving is not cut.
- **`/v1/embeddings`, speech and reranking while every node is offline** answered "no online node has llama.cpp installed", with advice to load a model. They now say that no node is online.
- **A finished task's report to a busy project chat** was dropped after six minutes. It now waits up to two hours, and stops when the conversation or project is removed. A controller restart in that time still loses it.
- **Part files of cut-off scheduled backups** stayed in the backup folder. The next scheduled backup removes those nothing has written to for 12 hours, by the folder's own clock, and only files with a scheduled backup's exact name.
- **A queued task** said "another task is working" also when the task ahead waited for an answer or at its spending cap. It now says the one ahead may need its person.
- **Settings** refreshed their second copy twice per save.

Checked, nothing to fix: a join code from before a controller restart is refused with a message that says to make a new one.

**Found and left:** a scheduled run is lost when the controller ends between saving its next time and making the task; the other order could make an unattended run twice. Messages to a busy thread have the same six-minute limit and tell the project chat when they give up. Other request bodies (project files, attachments) have no limit on a sender that goes quiet; they hold no restart. `/v1/embeddings` can still say that no online node has llama.cpp when the online nodes are only paused or outside their hours. A new key for the built-in node leaves the old one in `nodes.json.bak` until the next save.

**Untested:** the real cluster, Windows, macOS, a real browser that stalls, a real network share for backups.
