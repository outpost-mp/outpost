---
title: Controller hangs and races from the line-by-line review
status: Built (this PR); untested on the real cluster, real Windows and real Macs
size: S
manual: Unit tests cover it (`TestTemplateViewsDoNotLockTasksUnderControllerLock`, `TestLockOrder` and its two table tests, `TestGetJobWritesAfterUnlock`, `TestDiagnosticsZipBesideChanges`, `TestTwoProjectDownloadsAtOnce`, `TestTwoTaskZipsAtOnce`), run with the race detector; a hang needs timing no lab stage produces on purpose.
---
Locking fixes from the December 2026 line-by-line review. No setting and no page changes.

- **TS-1.** The saved-task list in the cluster state and in `GET /api/templates` took a task's lock while the controller's main lock was held; task code takes the two in the other order, so a browser poll beside a working scheduled task could hang the whole controller. The task statuses are now read first, each under its own task's lock, and the main lock is taken only afterwards (`templateTaskSnaps` in `cmd/outpost/templates.go`).
- **GC-1, GC-2.** `TestLockOrder` (`cmd/outpost/lockcheck_test.go`) could not see that mistake. It now knows the type of a value read from a map, a slice or a range, checks a `...Locked` helper with its lock held and charges its callers with what it takes, has "never a task, chat, project or chat-list lock under the main lock" as a named rule, and follows calls to any depth in a fixed order, so it gives the same answer on every run.
- **CC-2.** `GET /api/jobs/{id}` wrote up to a megabyte of job output to the client while holding the main lock; a client that stopped reading held up every request. It now encodes under the lock and writes after it.
- **CC-4.** The diagnostics zip encoded the live settings, node and model records after releasing the main lock, a data race that could stop the controller. They are encoded while it is held.
- **PJ-6.** Two downloads of one project at once shared `download.zip` and damaged each other; the same for two first downloads of a task's `result.zip`. Each zip is now written to a file of its own (`zipDir` in `cmd/outpost/tasks_http.go`, `handleDownloadProject`).

Untested: the Windows path where a second task download cannot rename over a zip that is being sent (it then uses the zip already in place).
