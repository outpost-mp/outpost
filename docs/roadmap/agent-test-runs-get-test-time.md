---
title: Agent test runs and the stall check follow the project's test time
status: Built (this PR); untested on the real cluster, Windows and macOS
size: S
manual: Needs a node running tests for more than 5 minutes; Go unit tests cover the detection, limits, time accounting and stall check
---
A command that an agent runs in a fix round or a subtask is normally stopped after 5 minutes. When the command runs the project's tests (all or some), it may run as long as the project's test time limit (10 minutes when none is set). Test run time does not count towards the agent's working time, up to three times the test limit per agent; after that, test commands get 5 minutes and count like any other.

While a test run or an agent's test command is within its time limit, the task is not marked as stalled. Otherwise a task with no progress for 15 minutes is marked and a notification states how many minutes.

Which commands count as tests is recognised from common test runners and the project's own test command, so an unusual runner may still get 5 minutes. The wiring into real test runs is not covered by an automated test.

Code: `cmd/outpost/agent_testruns.go`, `agent.go` and `tasks_stalled.go`.
