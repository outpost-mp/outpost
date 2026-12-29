---
title: Check and merge pull requests from project chat
status: Built (this PR); tested against a stand-in GitHub only, not github.com or the real cluster
size: M
release: 1.0
manual: Go tests play GitHub's part (projects_pr_test.go); real tokens and repository rules need a hand check
---
In a project chat the owner can ask whether the project's own pull requests passed their checks and ask to have one
merged. Merging always shows a card (pull request, target branch, commit, check state), has no *Always allow*, is offered
only on a message the person typed, and merges nothing if the branch, target or checks changed while the card waited.
With a fine-grained token on a private repository check runs cannot be read, so GitHub Actions runs and commit statuses
are read instead and the state says *unknown* rather than passed. The CI watch is noted in the task's folder and carries
on after a controller restart. GitHub only so far: the chat side talks to a `codeHost`, so another host (Gitea, Forgejo)
is one more implementation. Code: `projects_pr.go`, `projects_pr_github.go`, `projects_pr_chat.go`, `projects_ci_resume.go`.
