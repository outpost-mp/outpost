---
title: A newer model request replaces an older one on a node
status: Built (this PR); untested on the real cluster
size: M
manual: Needs real llama-server processes and overlapping load, unload and idle-wake requests; the unit tests use a stand-in server.
---
Findings CP-3 to CP-6 of the 2026-12-05 concurrency review. Every request that changes the node's model (`model.load`, `model.unload`, the idle wake, boot autoload) takes a ticket in the order it arrived (`llamaMgr.begin`, taken in the read loop, not in the goroutine). When two requests both reach the point of stopping the server, the newer ticket wins (`stopIf`); a request that fails early and never stops anything (a refused load) does not disturb a load that is already running. A server has an epoch that moves only when it is stopped: `start` and `waitReady` stop quietly with `errSuperseded` when it moved, and `start` kills the process it just launched instead of storing it. An unconditional stop (a switch to lending memory, an update) makes every earlier request stale. Before, two loads at once left a stray llama-server holding memory; an unload during a load could start the model again (the automatic-settings retry took the stop for a failed start); a replaced load could report itself ready because another load's server answered `/health`; and an unload during a wake put the idle-unloaded model back. A crash restart by the watcher does not change the ticket, so a model that crashes and comes back is still waited for. `watch` no longer writes `lastErr` without the lock.

A replaced load reports nothing to the controller: the newer request owns the node, and a "failed" for the older model would show as a failure on the Nodes page.

Untested: real llama-server, Windows process signals, GPU yield, the full `loadAt` path (the unit tests cover `start`, `stopIf` and `waitReady`).
