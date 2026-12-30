---
title: Agents do not rerun a test command that outlasts their command limit
status: Built (this PR); untested on the real cluster
size: S
manual: Needs a project whose tests take over 4 minutes; unit test for the note in cmd/outpost/agent_longtests_test.go
---
One command of an agent is stopped after 5 minutes. A fix round that follows a test run of over 4 minutes is told not to run the whole test command and to run single tests (`longTestNote` in `agent.go`). An agent whose command held the test command and timed out is told the same. The first pass of a task has no test run to go by, so it can still wait out the limit once.

Not built, a proposal: before the first fix round, run the tests once on the files from before the change, and tell the agent which tests already failed so that it leaves them alone.
