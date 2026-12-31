---
title: Outpost finishes its own pull requests
status: Merging by itself built (this PR); watching the base branch and self-review next; untested on real GitHub
size: L
manual: Go tests on a stand-in GitHub in front of a real git repository (projects_finish_test.go); a real server and token need a hand check.
---
A project's owner can let Outpost take a task's pull request all the way. Asked for by the owner on 2026-12-30, as the
proof that Outpost can work on its own repository with local models.

**Merging by itself** (`projects_finish.go`): the watch on the checks goes on to merge once they are green. The permission is
`Project.Finish`, given by the owner at the web page for one repository and one base branch, and gone when either or the owner changes. No model
takes part in the decision. Every condition is looked at twice, the second time with `actMu` held right before the merge: the exact commit pushed and seen green (two looks in a
row), open, unchanged files, no commits by others, no open review comment, no change to the files that define the checks, no outside text in the task, the second
server's runs. A refused merge is tried three times. `POST /api/projects/{id}/finish` and `POST /api/tasks/{id}/finish`.
