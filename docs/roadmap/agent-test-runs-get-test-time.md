---
title: Agent test runs and the stall check follow the project's test time
status: Built (this PR); untested on the real cluster, Windows and macOS
size: S
manual: Needs a node running tests for more than 5 minutes; Go tests cover the detection, the limits sent to a node, the time accounting and the stall check
---
A command that an agent runs in a fix round or a subtask is stopped after 5 minutes. When it runs the project's tests (all or some), it may run as long as the project's test time limit (10 minutes when none is set), never less than 5. That time does not count towards the agent's working time, up to three times that limit per agent; after that, test commands get 5 minutes and count like any other. In the tries after the first, which share one hour, an agent's tests leave room for the rest of its work and for the test run that judges the try.

While a test run or an agent's test command is within its time limit (and a minute more, in which a stopped run reports), the task is not marked as stalled. Otherwise a task with no progress for 15 minutes is marked, and the notification states how many minutes.

Which commands count as tests is told by the project's own test command and its parts, by common test tools, and by "test" in the name of a script, make target or npm script. An unusual tool may still get 5 minutes, and a script with "test" in its name that hangs is stopped only after the test time. "check" in a name counts only in a folder of tests or in the project's own test command.

Code: `cmd/outpost/agent_testruns.go`, `agent.go` and `tasks_stalled.go`.
