---
title: Auto picks the local planner by how well models plan
status: Built (this PR); untested on the real cluster
size: S
release: 1.0
checks: tasks.grade
---
**Auto** took the ready node with the biggest loaded model. On the lab cluster that was Qwen3-Coder-Next 80B, which plans worse than the smaller Qwen4 35B on another node.

Now measured results go before size (`planner_rank.go`). The measure is whole tasks of `testing/task_grade`, graded by hidden checks with the model as the planner:

| Planner (Q4) | Tasks right | Builds |
| --- | --- | --- |
| Qwen4 35B-A3B | 11 of 15 | 1.6.15-dev.850 |
| Qwen3.6 35B-A3B | 16 of 27 | dev.391 and dev.493, a different and longer list of tasks |
| Qwen3-Coder-Next 80B-A3B | 11 of 30 (5 and 6 of 15) | dev.651 and dev.804/806 |

- **One order for all models.** A measured model's file size is multiplied by a weight, so that the measured ones share out their own sizes by result: the best stands where the biggest of them would. All others count by size. So the order never goes in a circle, and a bigger model that nobody measured still goes before Qwen4 35B, because nothing says it is worse.
- **Only builds of the measured model** count, by name. Another maker's version of it goes by size.
- **What uses it:** new tasks, the project chat (the same Auto) and tasks whose planner left the cluster. A planner picked by name always wins. Which node writes a subtask is still by size. The advisor's Auto keeps its own rule (size class, then another family than the writer's): nobody measured opinions, and a different model is the point there.
- **Adding a result:** at least 15 tasks, a line in `measuredPlanners`, best first, with a weight that puts its usual build in the right place. `TestPlannerWeightsFollowTheResults` checks the order.

**Limits:** one or two runs a model on different builds; chance alone moves a run of nine tasks by about two. Not measured: other quantizations, and how well these models run a project chat.

**Untested:** the real cluster.
