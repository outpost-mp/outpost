---
title: Planner notes use names, and unknown planners are refused
status: Built; untested on the real cluster
size: S
manual: Covered by Go tests (TestPlannerNames, TestProjectSettingsAreAllSaved)
---
Reported by the owner on 2026-12-30: a project chat showed "Planner changed to" followed by a node's id. The note now names the model and machine, or the Claude or OpenRouter model, and notes saved earlier read as words too. A planner value that names nothing (a node id without `node:`, a removed node) is refused with a message that lists the accepted values.
