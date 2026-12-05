---
title: Read-only task share links
status: Built (this PR); untested on the real cluster
size: M
manual: Needs a second browser that is not signed in; the Go tests cover the routes and the e2e rig has no shared-page script yet.
---
Idea 46 from the top-50 list, kept to read-only task views. In a task's ⋯ menu, "Share read-only link…" makes a link with an expiry (1, 7 (default), 30 days or never). Anyone with the link sees a plain server-rendered page (no sign-in, no script, no form): title, status, conversation, plan titles, file list, text files escaped, and the .zip once the task has finished. Never shown: activity log, test and build output, costs, models, nodes, images. Code in `cmd/outpost/taskshare.go`, tests in `taskshare_test.go`, page style `web/share.css`, dialog in `web/thread.js`.

Safety: 32 random bytes per link, only the SHA-256 is stored (`task_shares.json`), so the link is shown once. Create, list and revoke are owned-task routes (owner or admin; a plain user gets 404 for someone else's task), and create and revoke need a browser session, not an API token. Each request re-checks that the link exists, has not expired, the task exists and its owner is still active; every failure is the same 404. Files go through `safeJoin`, only regular files, never `.git`. At most 20 links per task; deleting a task drops its links. Create and revoke are written to the audit log.

Untested: other browsers, and a controller behind a reverse proxy (the link uses the address the owner's browser used).
