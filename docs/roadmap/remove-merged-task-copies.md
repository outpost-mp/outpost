---
title: A merged task's copy of the repository is removed after a week
status: Built (this PR); real GitHub, GitLab and Gitea, the real cluster, Windows and macOS controllers untested
size: M
release: 1.6
manual: It happens a week after a merge, which no lab check or browser script can wait for; Go tests (projects_trees_tidy_test.go) run it against a local git remote and a stand-in GitHub
---
Each task of a project with a branch per task kept its checkout until it was deleted. Now, a week after the task's pull request merged, the controller removes `<task>/repo` and `result.zip`, but only when the task is done, `git status` is clean, every file there is one git has (so ignored files and files inside a submodule's folder keep it), HEAD is in the merged pull request's head, and the merge is in the freshly fetched base branch. Anything that cannot be read keeps the copy.

git's record of the worktree and the local branch stay, so `restoreTree` puts the files back with one checkout, without the network, before anything reads or changes them (opening the task, its files and downloads, share links, MCP, messaging apps, follow-ups). It looks every 6 hours; there is no setting.

Code: `cmd/outpost/projects_trees_tidy.go`.
