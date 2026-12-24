---
title: One record per node for what the controller knows while it runs
status: Built; untested on the real cluster
size: M
manual: Nothing to see in the web UI; no behaviour changes. On a cluster, the things to watch after an update are the ones these facts drive: a sleeping node is woken once and not flooded with packets, a node rests after a failed job, a restart asked from the Nodes page shows "restarting", a pool re-forms after a helper reconnects, and a removed node leaves nothing behind (remove a node, add it again, and it starts clean)
---
The controller kept what it knows about a node while it runs in one map per fact: 24 maps keyed by node id.
Removing a node cleared twenty of them by hand in `handleNodeDelete`, and a new fact had to be remembered there.
The design review of 2026-12-24 (stage 2 of its plan) moves them into one record per node, in small steps that
each leave Outpost working. No lock is added or split: the record is guarded by the main lock like the maps were.

- **Step 1 (PR 923): the record and the ten least-used facts.** `nodeLive` in `cmd/outpost/nodelive.go` holds
  when a node was last warmed, woken, asked to restart, told about a failed update or asked for a decision, until
  when it rests after a failed job or is skipped as a source of model files, when its pool went stale, and how far
  its clock is off. `c.lives` replaces ten maps. Removing a node is one `delete(c.lives, id)` for all of them.
- **How to use it.** `c.liveLocked(id)` returns the record to set a fact in and makes it when there is none.
  `c.peekLiveLocked(id)` is for reading and for clearing a time: for a node without a record it returns an empty
  one that nothing keeps, so looking at a node never makes a record. Setting a fact through it would be lost;
  `TestNothingIsSetThroughPeek` fails on the plain forms of that mistake (it reads lines, so it is not proof). A zero time means "never" or "not now"; the clock difference has
  `setSkew` and `skew()` because zero is a real value there.
- **Step 2 (PR 925): seven more facts.** The update sent to a node and how far it got, the operation it reported last and
  the final result of each operation, its last tuning run, its charts, its counts of drops and crashes, and which
  of its reports have arrived move into the record (`update`, `op`, `opFinal`, `tune`, `hist`, `why`, `mail`).
  The web UI still gets the operations as one list by node (`opsViewLocked`). A fact that is a pointer is cleared
  through `peekLiveLocked` with `= nil`.
- **Older data and rollback.** Of all these facts only the charts are saved (`nodehist.json`), and the file does
  not change: the record is where the charts live in memory, not part of the file. Checked both ways with the
  code of the last stable version (1.5.16): it reads a file this version wrote, and this version reads a file it
  wrote, with no point lost. `TestNodeHistFileKeepsItsShape` holds the file's shape from now on. The other facts
  were memory only and still are.
- **Step 3, first half: last seen.** When a node was last heard from in this run moves into the record
  (`lastSeen`). The copy that survives a restart is `last_seen_at` in `nodes.json`, written as before. Checked
  both ways with the code of 1.5.16: each reads the node list the other wrote and finds the same time.
  `TestLastSeenSurvivesRestart` holds the save and load.
- **Step 3, second half: the last heartbeat.** `c.lastHB` becomes the field `hb` of the record. It is read in
  about ninety places and set in two (a node's hello and its heartbeat). Not saved to disk.
- **Step 3, last part: the connections.** `c.conns` becomes the field `conn` of the record: nil while the node is
  offline. "Is it online" is `c.peekLiveLocked(id).conn != nil`, the loops over online nodes go over the records
  and skip those without a connection, and `onlineCountLocked` counts them. The test that no code waits for a
  node while holding a lock (`TestNoWaitingUnderLock`) follows the record now, with cases that hold it to that:
  without them it would have stopped seeing a write to a node the moment the connection moved. Three tests had
  stored an empty entry to mean "online"; that only worked in loops over the map and never happened outside
  tests, and they now store a connection.
- **Step 4: slots, copies, automatic loads, and the guard.** The calls holding a node (`reserved`), the nodes it
  copies a model from (`peerCopies`) and an automatic load under way on it (`placing`) move into the record.
  `TestNoNewMapByNodeOnTheController` reads the `Controller` and fails on a new map with a string key until its
  key is written down, and on one keyed by node id: that is a field of `nodeLive`. Left as maps on purpose:
  `pipelines` (a model setup under way, cancelled and waited for through its own helpers) and `repinAcks` (it
  belongs to one certificate swap and is made and dropped with it).
- **The one change in behaviour, in step 4.** Removing a node did not clear these three before; a call still
  running on the removed node kept its slot count until it ended. Now the count goes with the node. A call that
  ends later finds nothing to give back and does nothing, and a removed node's id is not used again, so no count
  can be lost or given back twice.
- **A hidden fault in a test, found by step 2.** `TestTypedLoadAsksWhenItDownloadsOrReplaces` started a real
  load in the background on a controller without the list of operations. The load crashed inside the main lock
  and then waited for that lock for ever, so the crash never showed. With the record there is no list to forget,
  the load ran on, and the test's half-made build cache showed. The test now has a whole one and waits for the
  load to end. No app code was at fault.
- **Kept as it was on purpose.** A fact can still be set for an id that is not in the node list, as with the maps.
  Refusing that was not built: nothing was found that does it for a removed node and matters, and it would be a
  change in behaviour.

Untested: the real cluster, real Windows and real Macs. Checked here: the full fast test set, the affected tests
under the race detector, and the tests that read the source for lock use (`TestGuardedFieldsAreUsedUnderTheirLock`,
`TestLockOrder`, `TestNoWaitingUnderLock`).
