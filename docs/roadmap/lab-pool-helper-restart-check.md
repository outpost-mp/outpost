---
title: Lab pooling check no longer misses a quick helper restart
status: Built (this PR); the changed step has not yet passed on the real cluster
size: S
stages: pool
---
Step 5b of the lab's pooling stage (`_helper_restart` in `testing/lab_pool.py`) restarts the helper in the middle of a pool. It first waited to see the helper stop lending, polling every 5 seconds, but a restart is over sooner: on the lab on 2026-12-20 (1.5.9-dev.245) the helper was lending again after 4 seconds and the pool was rebuilt in 17, and the step waited 180 seconds for a gap that had already passed, the stage's only failure. The step now goes straight to the check that follows, which needs a new load on the main node after the restart, the helper lending to it again and a chat answer. Untested on the real cluster: the step with this change, and so also that the rebuilt pool answers a chat (the failed run stopped before that).
