---
title: A follow-up keeps the task's test command
status: Built (this PR); untested on the real cluster
size: S
release: 1.0
manual: Needs a local planner that leaves the command out; keep_test_command_test.go covers the rules
---
On the real cluster a follow-up planned by a local model had an empty `test_command`, so it was finished as done without
running a test, though the first request had run `node --test`. A follow-up's plan without one now gets the command of the
task's last plan that had one, and that plan's setup command if it has none itself (`keepTestCommand` in `tasks_fix.go`).
Not for mockups and plans that change nothing, and not when a person removed the command from the earlier plan.
