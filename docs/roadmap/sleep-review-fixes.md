---
title: Sleep when idle: two gaps from the merge review
status: Built (this PR); unit tests only, never run on a real machine
size: S
manual: Sleep needs a real machine that suspends; the lab nodes are virtual machines without suspend
---
Two fixes to "Sleep idle nodes" (`sleep-idle-nodes`), found by the cross-PR review of 2026-12-09 (ids MR-1 and MR-2 in the review file).

- **A late message cancels the sleep** (`cmd/outpost/node_sleep.go`, `usedSinceAsk`): the controller's yes covers only what it knew when it answered. A message it sent the node just before (a tool install, a GPU recheck, a model copy that has not reported yet) resets the node's idle clock, and `goToSleep` now checks that clock against the time of the request before it unloads and suspends. A yes the node did not ask for, and a setting turned off meanwhile, are refused the same way. The node closes the connection and reconnects, as for any changed mind.
- **The last node that runs commands stays awake** (`cmd/outpost/sleep.go`, `onlyExecNodeLocked`): nothing wakes a sleeping node because a command needs one (task tests, Run code, 3D renders look at connected nodes only), so the controller refuses the sleep of a node with commands on when no other connected node has them on. With several such nodes all but one may sleep.
- **Untested**: on real hardware, like the rest of sleep. Tests: `TestSleepCancelledByLateMessage`, `TestSleepKeepsOneExecNode`, `TestSleepRefusals`.
