---
title: Work a small model fails to start, start as asked
status: Built (this PR); untested with real models and on the real cluster
size: M
release: 1.0
manual: Unit tests with a fake node (cmd/outpost/project_own_words_test.go, project_say_start_test.go); how often real models need it, and what the free reports save, needs a cluster run
---
Faults of the project chat found with a local 35B, Haiku and Sonnet on the real cluster:

- **A task that is only said to be started is started.** When a model says "Started a task to …" and has no block for it,
  and says so again when asked once more ([project-chat-ask-again](project-chat-ask-again.md)), Outpost starts the task with the
  owner's own words (`startOwnWords` in `cmd/outpost/project_own_words.go`). Only for a plain order that can be understood
  without the chat; "fix it" stays with "This answer started nothing." Every reason that makes a plan wait still counts.
  "Outpost started a task" is read as such a claim too.
- **"Two separate tasks please: 1. … 2. …"** put into one task by the model becomes one task for each point.
- **A newer plan replaces the older one** that waits in the same thread, when its request says that it replaces that task
  or it is called the same and more. A plan that a person started or wrote about stays. The older one is stopped, not deleted, once the newer plan is there.
- **Fewer paid reports.** Numbered points, or "First, … Second, …", for each of which a thread was started, no longer
  count as steps that wait for a result, and a report before this one no longer counts as "in the middle of several
  steps" when its answer started nothing (`project_report_free.go`). A report's answer is told to leave out what was
  said before.
- **`POST /api/tasks`** takes `project_id` as well as `project` and refuses a field it does not know, by name.
  `POST /api/nodes/{id}/load` takes `extra_args` as a list too, as `load_prefs` has it, and names a field of the wrong type.

Limits: English only. A list with other words of order in a point ("then", "after", "also") still goes to the model.
