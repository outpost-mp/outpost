---
title: Follow-up steps go where their files fit; clearer test and fix logs
status: Built (this PR); untested on the real cluster
size: S
manual: Unit tests only; the faults were seen in Claude planner runs on the real cluster
---
Choosing a node for a subtask now counts the whole prompt (request, list of subtasks, instructions), not only the
file sizes, and best-of-N extra copies follow the same rule. The plan-time context warning goes by the biggest
loaded context, not the smallest. The task log says when tests timed out. A fix agent's command whose leading cd
names a folder that does not exist is told it is already in the project folder.
(`cmd/outpost/tasks_context.go`, `tasks_dispatch.go`, `tasks_fix.go`, `tasks_scope.go`.)
