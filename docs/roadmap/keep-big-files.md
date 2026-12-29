---
title: Tasks never throw away a big file
status: Built (this PR); untested with real models and on the real cluster
size: M
e2e: bigfiles.py
---
A task that was to change one sentence in a 113 KB document replaced it with 71 invented lines, because the worker had room for a part of it and was asked for all of it.

- A file is written whole only by a model that was shown all of it. A longer one is changed with edit blocks (`<<<EDIT path>>>`, old lines, new lines), from the parts of it that have to do with the request (`cmd/outpost/partfiles.go`). It holds for subtasks, best-of copies, Redo, subtasks the planner writes, reviews, one-request fixes, the visual check, and agents (`agentRun.unread`).
- An answer that cannot be used goes back to the model with the reason; when none fits, the subtask fails and says why.
- A reviewer sees what a change removed, and a warning when most of a file is gone. The best-of judge compares big files by their changes.
- A finished request that lost most of a file, though the request did not ask for it, is not committed or pushed until its owner says so (`cmd/outpost/tasks_losses.go`, `POST /api/tasks/{id}/commit`). Text that moved to another file of the change, a new indent and a rename all over a file do not count.
- A planner or fixer that cannot hold a big file sees the places in it that the request or the test output is about, so that the plan can quote the words to change and the fix can edit them (`plannerFiles`, `wantedFiles`, `repoSnapshotFirst`). A node with room for the whole file is still preferred (`roomyNodes`).
- An answer that was cut off in a file that exists is not asked for again with more room: the next request is for the lines that change. When Claude writes such a file itself, its answer may have 12,000 tokens, not 32,000 (`editOut`). A one-sentence edit in a 114 KB file had cost 55 minutes on three nodes and $0.46 for an answer that could not fit.
- A plan's `rewrite` counts only when the person's own request asks to write that file anew (`asksRewrite`), and never for a file the model saw only in part. A local planner had listed a handbook in which one sentence was to change; that switched the guards off, and 73 of 818 lines were left. A result that was cut down as asked says so.
