---
title: Small review findings in tasks and projects
status: Built (this PR)
size: S
manual: Undo a request that changed an executable script, then run it; press Try again on a task that picks models for each node
---
The Low findings of the December 2026 line-by-line review about tasks and projects (TK-11 to TK-18, PJ-9 to PJ-12, PJ-14; PJ-13 was already fixed).

- **Undo** gives a file its permission bits back, so a script stays executable, and treats two spellings of one path as one file.
- **Deletes and renames** of a plan run once for each approval. A file that a fix or a person put back afterwards stays when the task goes on.
- **Pick models for each node** also works on Try again, Redo and Re-run once the previous models are back, and the previous models come back when a running task is deleted.
- **A task that waits for an answer** is no longer reported as having made no progress.
- **A deleted task** writes nothing any more, so its folder does not come back as damaged. Redo of an unknown subtask adds nothing to the task.
- **Projects:** connecting git, duplicating and starting a project from files copy every file with its permission bits, or say what could not be copied. The git server's host key from the clone is kept for the first push.
- **Messages to a thread** that stays busy are reported in the project chat instead of being dropped. A saved task that does not start tells the person who owns it, not the admin.
