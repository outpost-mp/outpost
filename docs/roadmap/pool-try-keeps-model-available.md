---
title: A model stays available for questions while its node's pool is tried
status: Built (this PR); the fault was seen on the real cluster, the fix is untested there
size: S
stages: pool
manual: With a model running on the main node and a helper's peer port blocked, load the model's pool, then ask API questions that name the running model during the automatic retries: they are answered by that node at once. Go test `TestAModelAnswersWhileItsPoolIsTried`
---
The cluster check of pool-left-faults (2026-12-27) found that while the pool keeper tried a pool, the controller counted
the model that still answered on the main node as not there. A question that named it was sent to another node, which
loaded the model over its own (47 seconds), or was refused with `model_not_found` when there was no other node. The rule
is older, but since pool-left-faults a pool behind a firewall is retried for as long as the port stays blocked, so it
happened at every retry.

A node with a setup under way no longer counts as leaving its model when the setup is the pool keeper's own try of a pool
that failed while another model answers there (`setupTakesModelLocked` in `cmd/outpost/pool_serving.go`): the node looks
for its helpers first, stops the model only when it reaches them, and reports that at once. This holds for the list of
models, for "is this model served" and for the nodes a question may go to. A person's Load, a task's models and every
other setup take the node as before.

The pool's error no longer says "unless another model runs on the node then" when the helper was not reached; it says
that the model stays until the helper is reached.

**Left:** a question that starts in the seconds in which the node finds its helpers is cut off when the node then stops
the model for the pool, as any question is that runs when a pool is tried.

**Untested:** the real cluster with this fix, Windows and macOS nodes.
