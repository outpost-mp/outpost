---
title: A load that does not happen no longer leaves a task's model on a node
status: Built (this PR); untested on the real cluster
size: S
manual: Needs a node on loan to a task and a load that is refused or fails at the right moment; unit tests build both (`task_loans_refused_test.go`).
---
A load by a person or a chat replaced the node's saved load settings, and with them the note that says the node is on loan to a
task, before the node had said whether it would load. When it refused (it was answering a request) or the load failed, the node
could keep the task's model until somebody loaded another. The settings from before now come back with their note, and the node's
earlier model is put back after the task as usual (`giveBackLoan` in `task_loans.go`). This happens only when the node was never told
of the load (a failed or paused download), or reported itself that it failed; after a time limit or a lost connection the load may
still arrive, so nothing changes. Nor after a reload of the very model on loan, where the report could be about the older load.
If the failed load left the node with no model, the earlier one is loaded again after the task.

Not covered: pooled loads, which have their own way back, and a controller restarted in the middle of the load (see *Found and left*
in [cluster-drill.md](cluster-drill.md)). Untested on the real cluster.
