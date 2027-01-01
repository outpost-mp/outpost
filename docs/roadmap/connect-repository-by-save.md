---
title: Save connects the repository, and chats know about it
status: Built (this PR); untested on the real cluster
size: S
e2e: webfixes.py
---
In a project made as a plain folder, **Save** in Project settings dropped a Git URL and token typed under Repository
and said "Saved"; only the **Connect repository** button used them. Save now connects the repository too
(`pjConnectRepo` in `web/project.js`). While the clone runs and after it fails, the window says so, also when opened
again (`connecting`, `connectErr` on the project, not saved across a restart). A connected project with no files says
so. The project chat and its threads are told the repository's address, or that none is connected and where to add
one (`repoGuidance` in `cmd/outpost/projects_chat.go`). Untested: a real private repository, a slow clone, and what
real models answer.
