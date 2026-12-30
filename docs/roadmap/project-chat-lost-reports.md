---
title: Thread reports and messages are no longer lost
status: Built; untested on the real cluster
size: S
manual: covered by the unit tests in project_reports_lost_test.go; no e2e script restarts the controller while a report waits
---
Found by the whole-repo read of 2026-12-29 and the drills before it.

- Messages waiting for a busy thread, and reports the project chat has not been told yet, are saved with the chat and taken up after a restart (`Queued`, `Unreported`, `resumeWaiting` in `cmd/outpost/project_threads_coord.go`). A version from before this drops the two fields at its next save of the chat.
- A post for a busy project chat waits until the chat is free instead of being dropped after two hours. A report for a thread that stays busy that long goes to the project chat.
- A follow-up round of a thread's task reports its end to the project chat.
- A second catch-up no longer replaces the lines of an earlier one.
- Task lines and results from outside text are marked for the project chat's model.
- A thread of a deleted project chat that is moved stops being a thread. Files handed to a thread keep the limits of one message. A node planner that cannot be used is not called a paid model. No message is added for an account that is switched off.

Still only in memory, so a restart drops them: the note that the project chat answered a question for you, the line about something you typed in a thread, a "not sent" note waiting for a busy project chat, and a task's result on its way to a busy thread.
