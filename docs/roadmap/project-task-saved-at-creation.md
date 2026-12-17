---
title: A task started inside a project is saved at creation
status: Built (this PR); checked on the local rig with a controller restart
size: S
manual: Go test TestProjectTaskIsSavedAtCreation; the restart check was done by hand on the stub rig.
---
A task started inside a project (with no attachment or picture) had no folder of its own, because its working files are the project's: every save of `task.json` failed with "no such file or directory" until a later step happened to create the folder, so such a task waiting for plan approval or an answer was gone after a controller restart or update, and two failed saves in a row raised the "controller cannot save" line. Task creation now makes the task's own folder by name (`Task.makeDirs`, `cmd/outpost/tasks_http.go`). From the 2026-12 improvements list, FIX-6. Not tried on the real cluster.
