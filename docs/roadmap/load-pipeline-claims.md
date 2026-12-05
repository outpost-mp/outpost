---
title: Model load requests claim a node once and stop sending when cancelled
status: Built (this PR); untested on the real cluster
size: M
manual: Needs a real pool (form, unload during setup, a failed load); the unit tests drive the controller with a recording node.
---
Findings CP-7 to CP-9, PL-3 (gap) and T2-9 of the 2026-12-05 concurrency review. `handleLoadModel` now claims the node, and the helpers of a pool, in one locked section that checks again (model ready, node online, no other setup, pooling on, `checkPoolLocked`), so two requests, or a request and the pool keeper, cannot both pass and the second can no longer overwrite the first's cancel handle (which made Unload unable to stop it) or give one helper to two main nodes. A cancelled setup checks its context before every message it sends to a node (`rpc.start`, `runtime.install`, `model.fetch`, `model.push`, `model.load`), and Unload and "pooling off" wait up to 5 seconds for the cancelled setup to finish (`pipeline.done`) before they send their own stop, so a late "start lending" or "load" can no longer land after the unload. The wait for a helper to lend accepts only "ready": "done" is what a helper reports after `rpc.stop`, and used to end the wait at once. A pooled load that fails after helpers started stops them (the pool keeper starts them again on its next try). A node that is configured as a helper is kept out of the exec node list before its first heartbeat reports lending.

Untested: the real cluster (forming a pool, unloading during setup, a failed pooled load), and the failed-load helper release (no unit test: it needs a node that answers runtime and RPC steps).
