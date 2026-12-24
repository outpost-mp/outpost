---
title: One record per node for what the controller knows while it runs
status: Step 1 built (this PR); steps 2 to 4 follow; untested on the real cluster
size: M
manual: Nothing to see in the web UI; no behaviour changes. On a cluster, the things to watch after an update are the ones these facts drive: a sleeping node is woken once and not flooded with packets, a node rests after a failed job, a restart asked from the Nodes page shows "restarting", a pool re-forms after a helper reconnects, and a removed node leaves nothing behind (remove a node, add it again, and it starts clean)
---
The controller kept what it knows about a node while it runs in one map per fact: 24 maps keyed by node id.
Removing a node cleared twenty of them by hand in `handleNodeDelete`, and a new fact had to be remembered there.
The design review of 2026-12-24 (stage 2 of its plan) moves them into one record per node, in small steps that
each leave Outpost working. No lock is added or split: the record is guarded by the main lock like the maps were.

- **Step 1 (this PR): the record and the ten least-used facts.** `nodeLive` in `cmd/outpost/nodelive.go` holds
  when a node was last warmed, woken, asked to restart, told about a failed update or asked for a decision, until
  when it rests after a failed job or is skipped as a source of model files, when its pool went stale, and how far
  its clock is off. `c.lives` replaces ten maps. Removing a node is one `delete(c.lives, id)` for all of them.
- **How to use it.** `c.liveLocked(id)` returns the record to set a fact in and makes it when there is none.
  `c.peekLiveLocked(id)` is for reading and for clearing a time: for a node without a record it returns an empty
  one that nothing keeps, so looking at a node never makes a record. Setting a fact through it would be lost;
  `TestNothingIsSetThroughPeek` fails on the plain forms of that mistake (it reads lines, so it is not proof). A zero time means "never" or "not now"; the clock difference has
  `setSkew` and `skew()` because zero is a real value there.
- **Nothing here is saved to disk.** These ten facts were memory only and still are, so an older data folder and a
  rollback to the last stable version see no difference from this step. The saved per-node data (history and
  last seen) moves in steps 2 and 3, and the tests of both cases come with them.
- **Kept as it was on purpose.** A fact can still be set for an id that is not in the node list, as with the maps.
  Refusing that is left to step 4, after every map has moved, so that this step changes no behaviour.

Steps to come: 2) update state, running operations, tuning, history and reports; 3) heartbeats, last seen and
connections (the node link, the riskiest); 4) the rest, removal as one delete, and a test that fails on a new map
keyed by node id.

Untested: the real cluster, real Windows and real Macs. Checked here: the full fast test set, the affected tests
under the race detector, and the tests that read the source for lock use (`TestGuardedFieldsAreUsedUnderTheirLock`,
`TestLockOrder`, `TestNoWaitingUnderLock`).
