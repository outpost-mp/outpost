---
title: Let the scorecard steer routing
status: Built (this PR); untested on the real cluster
size: M
manual: Needs 20 or more scored subtasks per model and language, which only a real cluster accumulates; the choice logic is covered by unit tests in routing_test.go and scorecard_test.go.
---
Once a model has 20 or more scored subtasks in the task's language, its clean rate (Settings, model scorecard) nudges which node gets a subtask. Normal subtasks add up to one tier either way to the node's score (a model clean half the time gets nothing); hard subtasks use the same adjusted strength to pick the node and to decide whether to wait for the strongest one; easy subtasks weigh speed by the clean rate. With fewer than 20 samples, another language or an empty scorecard, routing is exactly as before. When the scorecard changes a pick, the task log says which node won over which and why. Reviewer choice and best-of-N extras are unchanged. Code: `scorecard.go` (`cleanRates`), `routing.go` (`nodeScore.steer`, `chooseNodeWhy`, `scoreNodesLang`), `tasks_dispatch.go`. Untested on the real cluster.
