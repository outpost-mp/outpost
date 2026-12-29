---
title: A setup command per project
status: Built (this PR); untested on the real cluster, strict sandbox runs and Windows
size: S
manual: Covered by the Go test TestProjectSetupCommand with a stub node; no lab check sets one yet
---
A project has a setup command beside its test command (project settings and the new-project form, owner only). It runs
before the tests, the build and each command an agent runs, in the same shell, and takes the place of the planner's
setup command; a plan the person edits wins. Network rules are those of the tests. Code: `ownSetupCommand` and
`agentSetupCommand` in `tasks_fix.go`, `agent.go`.
