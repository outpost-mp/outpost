---
title: A plan or a "go ahead" ends in a task, and approvals are not made up
status: Built (this PR); untested with real models and on the real cluster
size: S
release: 1.0
manual: Unit tests (cmd/outpost/project_go_ahead_test.go); how often real models need it needs a cluster run
---
In a project chat with a local 35B a plan was written only in the chat, so there was nothing to approve; "JSON … Go ahead"
then led to one more question and nothing was built. A status answer said that three plans were "approved by you" that
nobody had approved.

- **A plan in the chat only** (`cmd/outpost/project_go_ahead.go`): when the owner asked for a plan of work and the answer
  has neither a task nor a question, the model is asked once more. If it starts nothing again, Outpost starts a "Plan
  only" task with the owner's words, when they can be understood without the chat. The plan waits for approval.
- **"Go ahead" answered with a question:** asked once more too. If it starts nothing again, Outpost starts the task from
  the plan request and what the owner said after it, but only when nothing else was started or reported in between.
- **Approvals:** an answer that speaks of something approved while plans wait gets a line above it, written by Outpost,
  that names the plans not approved yet. The model is also told of every task whose plan is not approved, or that started
  by itself.

Every reason that makes a plan wait still counts: "Go ahead" sent with an API token answers no question for the owner.
Asking once more is one more call; a paid model is held to its spending caps as before.

Limits: English only. Other false claims about a task ("tests passed") are not checked here.
