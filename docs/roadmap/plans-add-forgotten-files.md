---
title: A step gets the files its own instructions change
status: Built (this PR); untested with a real model
size: S
release: 1.0
manual: Unit tests in cmd/outpost/tasks_tuning_test.go cover the wording; whether a real planner's plan now comes out whole needs a graded run on a cluster
---
A plan could say "In main.go's run function, add a case for 'export'" and list only export.go, so nobody changed
main.go. The model's own tests called the new function directly, passed, and the task counted as finished (lab cluster,
dev build 804, local planner, task feature-go-export).

Outpost already added a named file to the step for "update main.go" and "add … to main.go". It now also reads the
other order ("In main.go, add …", also after "and" or "then"), finds `main.go` in a subfolder when only one file has
that name, and adds a file of any size (a long one is changed in place). No model call is made. Files that are only
read, given as an example, or named after "do not" are left alone. English wording only; `filesToChange` in
`cmd/outpost/tasks_plan.go`.
