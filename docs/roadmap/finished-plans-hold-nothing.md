---
title: A plan that is settled holds no other task
status: Built (this PR); untested with real models and on the real cluster
size: S
release: 1.0
manual: Unit tests (cmd/outpost/project_open_ask_look_test.go); the real chat that showed it has to be repeated on a cluster
---
On the real cluster two tasks waited because "the plan "stats" that you asked to see first still waits for you", minutes
after that plan was approved and built. The reason was worked out once, when the task was made
([plans-follow-owners-words](plans-follow-owners-words.md)), and never again.

A task now keeps the ids of the plans it waits for (`Task.OpenAskPlans`), and `cmd/outpost/project_open_ask_look.go` looks
at them again when a plan is approved, stopped or deleted, when the controller starts, every minute, and when the task's
own plan is ready:

- **All approved:** the task starts by itself, unless something else makes its plan wait (deletions, outside text, a plan
  asked for, a file the owner said to leave alone), the owner wrote since to hold this work back, or they already wrote
  something about its plan.
- **Stopped (also after a yes), could not be made, or deleted:** the task does not start by itself, because that was no yes to more of the
  same work. Its reason says what happened to the plan, and one click starts it.
- **Replaced by a newer plan (`Task.ReplacedBy`):** it waits for the newer one.
- A task that also waits for an answer names the question, not the plan, and is not started by a plan's approval.

Tasks saved by an older version, which kept only the sentence, are matched by the plan's name. When that plan was approved
before the update, only their reason is corrected: they may have waited for days, so a click starts them. A sentence that
names no plan (its words came from outside) stays as it was saved.

Limits: only plans are looked at again. A task that waits for an answer to a question still waits for a click after the
answer, because its plan was made before it and may not fit; its reason keeps naming the question.
