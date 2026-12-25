---
title: Automatic retries of a pool give way to a person and get rarer
status: Built (this PR); untested on the real cluster
size: S
stages: pool
manual: The unit tests in `cmd/outpost/pool_retry_test.go` cover the rules; the lab's pool stage only loads a pool that works
---
A pool that does not load is started again by the pool keeper as long as all its nodes are online. A run on a real cluster with a helper behind a firewall (2026-12-25) showed three faults; all are fixed in `cmd/outpost/pool_retry.go`.

- **A person's load was refused.** While a retry ran, loading any model on the main node answered "this node is already setting up a model" until somebody pressed Unload. Now the load stops the retry, waits until it has sent its last message, stops a download it had started that the new load does not need, and goes on. The Models page no longer shows such a node as busy. A setup that a person or a task started is still never replaced.
- **A deleted model came back.** Deleting the pool's model (or its draft model) from the main node while the pool was not loaded left the pool in place, and the next retry copied the model there again. Deleting it now ends the pool as Unload does.
- **Retries never got rarer.** They came every 90 seconds for ever, each with a *Model failed* notification. Now the wait doubles with each failure up to an hour, and the error says when the next try is. The first retry also waits 90 seconds, where it used to follow a failed load at once. A node of the pool that comes back, a load by a person and a load that works start the count again.

**Found and left:** the count is kept in memory only, so a restarted controller tries at once. A pool whose helper restarts with every try is still tried each time the helper is back. **Pause** on the download of a pool lasts only until the next retry, and **Resume** loads the model without its helpers; both were so before. A copy from the controller or another node cannot be stopped on the way, so one that a retry started finishes even when the pool has ended.
