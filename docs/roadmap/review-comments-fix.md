---
title: Review comments with a fix button
status: Built (this PR); untested with real GitHub, Gitea, Forgejo and GitLab, real models and the real cluster
size: M
release: 1.0
e2e: gitwalk.py
---
A task's thread shows what reviewers wrote on its pull request, with **Fix this** on each comment and **Fix all**. The
click makes a follow-up request on the task's branch; nothing starts by itself and nothing is posted back.
Code: `cmd/outpost/projects_pr_comments.go` (reading, per host), `cmd/outpost/review_fix.go` (routes and the request),
`web/reviewcomments.js`.

A comment is somebody else's text ([owners-word.md](owners-word.md)): the message holds only the app's line as the
owner's (`Mixed`, `Own`), its links are not read, it cannot be edited, the task is held as holding outside text
(`HoldReason`), and the controller reads the comment again itself, so the page cannot supply its text.

Left: no count in the project's thread list, no check for new comments in the background, no replying or resolving, and
only pull requests of tasks that have their own branch. On GitHub, resolved threads come from GraphQL (first 100).
