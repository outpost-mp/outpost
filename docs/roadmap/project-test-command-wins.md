---
title: A project's own test command always runs
status: Built (this PR); untested on the real cluster
size: S
manual: Unit tests cover which command is chosen; whether planners write plans that fit it shows only with real models
---
A test command set in the project's settings is now what every task in the project runs. Before, it was a hint to the planner and the plan's own command won. It is written into the plan when the plan is made, so the plan card, the hand-off file and the estimate name it, and the task log says when it replaced another command. A person who changes the test command in the plan decides for that plan (`TestEdited`). Mockups, and plans that only look at the project and change no file, run no tests because of it. Code: `ownTestCommand` and `useOwnTestCommand` in `cmd/outpost/tasks_fix.go`.
