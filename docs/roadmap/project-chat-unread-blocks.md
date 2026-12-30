---
title: Project chat says when an action block started nothing
status: Built (this PR); untested with a real model and on the real cluster
size: S
release: 1.0
manual: Which spelling a local model writes cannot be forced; unit tests cover the spellings and the line above the answer (project_blocks_unread_test.go)
---
A local model wrote `[task] … [/task]` instead of `[start task]` in the project chat: nothing started and nothing said so. `[task]` closed and on its own lines now counts as `[start task]`; the rules for quoted text and for answers that read outside text are the same. Any other line that still looks like a task, thread or research block gets a line above the answer saying nothing was started for it (`action_blocks.go`). A 35B model said "I started a task to …" with no block at all; such an answer now gets "This answer started nothing" above it (English only, narrow wording list). `list_tasks` in a project conversation lists that project's tasks only.
