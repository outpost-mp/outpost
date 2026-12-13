---
title: Live lab checks for Projects
status: Built (this PR); untested on the real cluster
size: S
release: 1.5
checks: live.project-instructions, live.project-chat-task, live.project-lifecycle
---
Mark asked on 2026-12-12 for lab checks of Outpost Projects in the live runs, which send real chats. `testing/lab_checks/live_projects.py` adds three checks:
- `live.project-instructions`: the project's instructions reach the project chat's answer (an answer must end with a set word).
- `live.project-chat-task`: asked to add a greet module and its test, the project chat starts a task. The check approves the plan, waits up to 30 minutes, and then checks that the file is in the project, the task is filed under the project, its tests did not fail, and the chat keeps the task's card.
- `live.project-lifecycle`: rename, pin and unpin, and duplicate, where the copy keeps the files and instructions and its chat reads its own files. Deleting the copy takes its files and chats with it and leaves the original untouched.

The existing `live.project-files` (project files and Artifacts) and `live.task-fix` (a task started from the API) stay. Every project is deleted at the end, after any running task in it is cancelled (`_clean_project`).
