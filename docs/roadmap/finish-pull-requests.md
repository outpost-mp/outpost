---
title: Outpost finishes its own pull requests
status: Merging by itself, repairing the base branch and the review of its own pull request built; untested on real GitHub and the real cluster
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

**Reviewing its own pull request** (`projects_finish_review.go`): between the green checks and the merge, as a run of the task. What makes it useful with a weak model: the change is read in parts
that fit the model; a remark must quote a line of the change (or words of the request) exactly or it is dropped; each one left is looked at again, with tools and by another node when one is free, with the task to
show that it is wrong; a dismissed one is not raised again; the fixer may refuse one, and a third look decides. An answer that cannot be read is asked for once more and then holds the merge: it never counts as
clean. The review is of the change and not of the commit, so bringing the base branch in does not repeat it. At most 3 rounds of fixes in one request. Tried with a 35B model at 2 bits on a change that local models had written, with three known faults: it found the
browser test that waits for a text nothing shows and (once documents were read alone) the sentence that contradicts its paragraph. It took that browser test for the test that was asked for, also when told not to, so `missingTest` looks for that without a model. A key of a file format that a model had made up, in another change, cannot be seen in the change alone: `newNames` shows such names beside those the repository uses in the same place. Two more faults that the model did not see are looked for without one: a browser test for an element that no page has (`missingElements`) and, when the request says that something stays as it was, a refusal below lines that have changed it already (`lateRefusals`). These three stand without a second look, because the model talked itself out of right ones. Left out on purpose: comments on the pull request itself.

**A review without a merge** (`projects_review_only.go`): **Review it** (`POST /api/tasks/{id}/review`) runs the same review and fixes for a pull request that Outpost does not merge. `Task.ReviewOnly` is set from
the click to the end, and `finishes` is false while it is. The watch on the checks of each fix leads to the next reading, whatever they say; failing ones are repaired first, as always.

**Repairing the base branch** (`projects_finish_base.go`): after its merge the task watches the checks of the merge commit. What failed before the merge too (looked up on the
last 6 commits before it) is left alone, a failure is run again once, a newer commit that passes ends it, cancelled checks move on to the newest commit. A repair is a new
round of the task on a branch started over from the newest base, with the change and the logs shown to the planner, and goes through the same tests, checks and merge rules. At most
3 in a row, one repairing task per project. A restart or a pause in the middle takes the unfinished repair back and goes on from the watch (`Task.CIBack`).
Not covered: a branch that turns red because two changes only fail together is repaired by whichever of the two tasks looks first.

**Server errors** (`projects_git_retry.go`): found on the first real run, where GitHub answered 500 to a new pull request and nobody tried again. A push, a new pull request and a
merge are tried up to 4 more times with growing waits when the server gave no answer, a 5xx or a 429; a refusal is not. What is still missing is kept in `Task.GitRetry`
(`POST /api/tasks/{id}/push`, the **Try again** button).

**Solving conflicts** (`projects_conflicts.go`): a server runs no checks on a pull request that conflicts with its base, and the watch used to end with "no checks, so nothing to watch". The watch now reads the pull
request at every look. A conflict counts only when the fetched base has commits the branch lacks. The task merges the base in (`diff3`), has the planner solve one place at a time, commits, tests and pushes, as one
of the CI fix attempts. The merge is committed or taken back before the run goes on. Shared-branch projects (no branch per task) are not covered. Untested with a real model and a real server.

A conflict that appears after the watch ended is looked for every 30 minutes (`projects_conflicts_later.go`), only after the base branch moved (`Task.ClashBase`). A node's planner solves it by itself; a paid one
waits for **Try again**.
