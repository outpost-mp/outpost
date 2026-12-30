---
title: A finished task is reported without asking its thread's model
status: Built (this PR); untested with real models and on the real cluster
size: S
release: 1.0
manual: cmd/outpost/project_report_free_test.go covers it with stand-in models; no lab check or browser script yet
---
On build 767, 60 to 70% of what a paid project chat cost went on talking about work. A thread that the project chat started with a task had its model asked when the task ended, whenever nothing else was at work, though that model had never been asked anything and the project chat, which knows the whole request, was asked next. Such a thread's model is no longer asked (`onlyStarted` in `cmd/outpost/project_work.go`): the report goes to the project chat from the task's record, as it already did while other work was open. A thread whose model has answered carries on as before.

The project chat then posts that record without its own model (`cmd/outpost/project_report_free.go`) when the tests passed or the project has none, nothing waits or failed, the findings of an investigation ask nothing and leave nothing open, and the owner and the chat named no further step. Other work still going on no longer prevents it, and the chat's "I'll add it" above the thread it started no longer counts as a further step ("then", "next", "after" still do). The controller's log says why a report went to the model, so a paid test can count it.
