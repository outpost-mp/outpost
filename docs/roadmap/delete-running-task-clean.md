---
title: Deleting a running task or chat no longer saves into a removed folder
status: Built (this PR); untested on the real cluster
size: S
manual: Covered by a unit test (tasks_delete_test.go); the false "cannot save" banner needs a real busy task to see.
---
Deleting a task, or a project with running tasks, now marks each task deleted, cancels it and waits up to 5 seconds for its goroutine to end before the folder is removed (`Task.retire` in `tasks.go`). Saves of a deleted task do nothing, so the dying goroutine no longer logs "no such file or directory" saves that counted toward the red storage warning. A deleted chat also stops saving, so an answer still streaming cannot bring its file back. Found by the 2026-12-09 improvements list (FIX-4).
