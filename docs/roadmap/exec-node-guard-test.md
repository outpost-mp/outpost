---
title: Exec-node guard test
status: Built (this PR); Go test in CI
size: S
manual: A Go test (cmd/outpost/exec_guard_test.go), nothing for the lab to check
---
Fable review job J-10. `TestExecNodesIsOnlyCalledWhereItIsFiltered` parses the controller source and fails when a function other than the filters (`execNodesFor`, `execNodesForOwner`) and a short list of counting or describing callers calls the raw `execNodes()`, so work that runs a command on a node cannot skip the sandbox rules for plain users and unattended tasks (the review found one, F-3). It also fails when a listed caller stops calling it. Checked by adding a stray caller. Untested: nothing beyond the test itself.
