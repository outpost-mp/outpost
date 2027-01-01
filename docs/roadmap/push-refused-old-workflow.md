---
title: Retry pushes refused over old workflows
status: Built (this PR); untested against real GitHub, a real test node, Windows and macOS
size: S
manual: Go tests play GitHub's refusal with a git hook (projects_push_workflow_test.go); a real token without the workflow scope needs a hand check
---
A token without the `workflow` scope is refused when the task's branch holds an older copy of a workflow file than the
base branch, although the task changed none. Outpost then merges the newest base into a temporary copy of the branch,
runs the tests once and pushes once more, without force. The task's branch moves only when that push succeeds; after a
conflict, tests that fail or cannot run, or a second refusal the task stays finished, keeps its commit, and the thread
says what to do. A project with no tests is pushed after the merge, and the thread says so. A task that changed a
workflow file itself is not retried. While the tests run the task is done already: a new request, `POST
/api/tasks/{id}/cancel` or a delete ends them without a push, an update that waits for tasks waits for them (`Task.Pushing`), and after
a restart the thread offers Try again (`endPushes`). They run again once when their node drops out. Code: `cmd/outpost/projects_push_workflow.go`.
