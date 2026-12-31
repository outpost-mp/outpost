---
title: A push refused for an old workflow file is retried with the base branch merged in
status: Built (this PR); untested against real GitHub, a real test node, Windows and macOS
size: S
manual: Needs a GitHub token without the workflow scope and a base branch whose workflow changed mid-task; covered by Go tests with a local git server
---
GitHub lets a token without the workflow scope push a workflow file only if the same content is on another branch, so a task started before the base changed a workflow was refused. Only for that refusal, Outpost merges the newest base branch in a temporary copy, runs the tests once and pushes once, never forced. The task's branch moves only after that push succeeds. It stops and explains when the task changed a workflow file itself, on a merge conflict, when tests fail or cannot run, or when the second push is refused; the task stays finished and has the Try again button. A project with no tests is pushed after the merge and the thread says so. Code: `cmd/outpost/projects_push_workflow.go`.
