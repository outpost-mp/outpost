---
title: Sixteen faults in apps, messaging, checks and documents
status: Built (this PR); untested on the real cluster
size: M
manual: Covered by Go tests that fail on the old code; a real Hermes or OpenClaw, Telegram, Discord, GitLab and Gitea are not reached by them
---
From a read of build v1.6.10-dev.724; all 16 reports were real.

- **Apps** (`sealed_web.go`, `sealed_run.go`): a copy that fails after its launch now stays on screen with its reason instead of being replaced by the waiting page's own reload, and the loop no longer stops a copy that is starting for a first visit.
- **Messaging** (`messaging*.go`): after `/new` the earlier answer is still sent and `/stop` reaches it; an alert or an answer the app wants later is tried again while connected; Discord keeps a place per chat, so a restart during catch-up skips nothing.
- **Checks** (`projects_pr_forges.go`, `projects_ci_server.go`): a manual job or an allowed failure no longer hides GitLab's merged-result jobs; Gitea logs go to the job their status links to; a `.gitea/workflows` folder no longer hides GitHub's.
- **Answers and documents**: a search in a folder that is not in an archive says so; the passage limit counts characters; sources cited as `[1, 2]` are shown; an unfinished terminal title code no longer removes text; a title line does not make a semicolon or tab file read as comma-separated; the lost-text check reads Word's named main part.

Untested: the real apps and services above; how a browser treats the waiting page's cookie in Safari; a real Gitea's job page addresses (without a match, a log is attached only where the job name can mean one job).
