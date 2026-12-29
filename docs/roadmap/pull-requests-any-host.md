---
title: Pull requests on GitLab, Gitea, Forgejo and GitHub Enterprise
status: Built (PR 1160 and a follow-up); tested against stubs of the servers' APIs, no real server yet
size: M
release: 1.6
e2e: taskbranches.py
---
A project's pull requests worked with github.com only. Now Outpost opens them, finds one that is open already and notices a merged one on GitLab (as merge requests), Gitea, Forgejo and GitHub Enterprise Server too, also where the server lives under a path of its host. Which kind a server is comes from the code that already serves update sources (`update_source.go`). A plain git server gets branches only, and turning pull requests on there is refused at once with the reason instead of a warning after each round.

Commits carry the token's account as author on these servers as well: GitLab's address for commits, and on Gitea and Forgejo the account's address unless it is hidden. Links to pull requests are put together by Outpost, never taken from the server's answer.

New links to a repository default to a branch and a pull request for each task: typing a token ticks pushing, pull requests and a branch per task, until one of them is touched.

Also: a commit whose push failed is pushed by the next round even if that changes nothing (`waitingCommits`), and commits others pushed to the branch are merged in before a push (`pushRound`).

A second PR followed the checks and merged from the project chat on GitLab, Gitea and Forgejo (`forgeHost`, one more `codeHost`).

Code: `cmd/outpost/projects_hosts.go`, `projects_pr_forges.go`, `projects_trees.go`. Not built: following checks on GitHub Enterprise Server, drafting reviews outside github.com, and logs of failed jobs on Forgejo, which has no way to fetch them.
