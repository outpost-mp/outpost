---
title: Pause a project
status: Built (this PR); untested on the real cluster
size: M
release: 1.0
manual: Covered by cmd/outpost/project_pause_test.go and testing/e2e/pause.py
---
**Pause project** in a project's menu holds everything Outpost would start in it: tasks (a running one after its current
step, or at once with **Stop it now**), research, CI fixes, schedules, triggers and automatic follow-ups. Messages are
still answered. A task waiting at a cap or for Claude keeps its own pause. Code: `project_pause.go`.
