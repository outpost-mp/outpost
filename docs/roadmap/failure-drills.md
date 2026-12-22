---
title: Failure drills (node, model server, network and controller lost mid-answer)
status: Built (PR 717 and a follow-up); rig drills pass; on the real cluster (2026-12-21, node01) unload and hard reset pass, restart passes on a later run after one blank answer; the controller comes back from a clean restart and a hard reset; netdrop not run there
size: M
release: 1.5
e2e: chaos.py
stages: chaos
---
Reliability under failures, found by breaking the e2e rig on purpose and fixed in the same change.
**Fixed:** when the only node dropped out mid-answer, the chat blamed a missing Vision model (no picture was sent) and said it
"was answered again on another node"; now it says what happened to the node and that no other node could take over, without the
"lost:" code in front. A node that went away was cooled down for a minute, so after a node restart a one-node cluster made the next
chat wait out the minute; now only a node still on the same connection is left out, for 15 seconds, and a reconnect clears it. When
the model server died mid-answer and closed its connection, the half-written answer was saved as a whole one; now a stream that ends
without a finish reason is a node problem and another node answers. A node restarted from the Nodes page cut its answer off with
"inference cancelled" and then told the next chat it was "installing an update"; now the answer waits for the node to come back and
finishes there, chats are not sent to a node that is restarting, and a job that reaches it hears "node is restarting".
**Tests:** `testing/e2e/chaos.py` (nightly) kills the fake llama-server, kills the node and starts it again, freezes the node for
45 s and stops and kills the controller, each mid-answer. The lab stage `chaos` (`testing/lab_chaos.py`) runs the same on a real node:
`restart` and `unload` through the API, and `netdrop`, `reset`, `ctl-restart`, `ctl-kill` through commands the owner sets for his own
network (hypervisor, ssh). Go tests in `cmd/outpost/chaos_test.go`.
**Real cluster, 2026-12-21:** the restart, unload and reset drills ran on node01 before and after PR 717. Before, a restart ended the answer with "inference cancelled"; after, the answer finished. The unload then showed llama-server's own "server is shutting down" with an `inference_failed:` code in front; the follow-up treats that message as the node dropping out and drops such codes from every chat error. A hard-reset VM came back in about 15 s, inside the heartbeat timeout, so the controller never showed it offline: the chat moved to another node when the node reconnected without its job.
**Third run, 2026-12-22 (1.5.10-dev.285):** unload passes (another node answered, with a note). After a restart the chat was answered again, but the answer was blank and saved without an error, and the drill passed it. The drill now fails on a blank answer and prints what else the message holds; one way to get such a message is closed (see `empty-answer-guard.md`), and the restart drill has to run again to confirm it. A `NameError` in the drill script (PR 731) stopped the stage from running at all and is fixed.
**Later on 2026-12-22 (1.5.10-dev.290):** the restart drill passed twice with full answers. That does not prove what caused the blank one.
**Reconnect after a crash:** the controller went on trusting the crashed node's last heartbeat ("model ready") until the first new one, so a chat sent in that moment failed with "no model is loaded and ready on this node" (3 chats over 8 crashes on the rig, sending one about every 25 ms). A reconnected node is now not ready until its first new heartbeat, and the chat waits for it.
**Controller drills, 2026-12-22 (1.5.10-dev.290, seven nodes online):** a clean shutdown and start of the controller VM took it away for about 26 s, a hard reset for about 14 s. Both times every node reconnected with its model still loaded within about 31 s, and chats, projects and settings were unchanged. The chat cut off by the hard reset ended with "The controller restarted while this was being answered. Send it again." and kept no half answer. In the clean restart the answer finished before the break, so that case is only covered on the rig; the stage now asks for a longer answer, waits 2 s instead of 8, and fails without breaking anything when the answer has already ended.
**Untested:** netdrop on the real cluster (the Proxmox token cannot change a VM's network), a chat cut off by a clean controller restart there, Windows and macOS nodes (a killed node's llama-server: the Windows service and
launchd end it with the node, a node run in a terminal leaves it running), pooled models mid-drill, tasks mid-drill.
