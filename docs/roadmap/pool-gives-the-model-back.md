---
title: A pool that cannot form no longer costs the node its running model
status: Built (this PR); untested on the real cluster
size: S
stages: pool
manual: With a pool whose helper's port is blocked and another model running on the main node, restart the controller or the main node: the model stays. Unit tests in `cmd/outpost/node_loadback_test.go`
---
A run on a real cluster (2026-12-26) showed two faults.

- **A pool that could not form took down the model that ran in its place.** After a failed pool the main node goes on with
  the model it had before, and the pool is tried once more when something changed (a new version, a restarted node). That
  try stopped the running model first and only then found that a helper was not reached, so the node was left with nothing.
  Now the main node checks that it reaches every helper **before** it stops anything. When the try fails later, the
  controller asks the node to load the earlier model again (`model.back`; older nodes ignore it).
- **Load was refused for some seconds after an answer had ended** ("the model is answering a request"), while the node
  saved the chat's cache or wrote the chat's title. A load now waits up to 20 seconds for that (`answerPatience`). An
  Unload or a newer load ends the wait at once.

**Found and left:** a vLLM model that a failed pool took down does not come back by itself, because taking the card from
vLLM forgets what was saved for the next restart. It stays when a helper is simply not reached.
