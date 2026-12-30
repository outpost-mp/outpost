---
title: A finished thread is reported without a second model call
status: Built (this PR); untested with real models and on the real cluster
size: S
release: 1.0
manual: cmd/outpost/project_report_free_test.go covers it with stand-in models; no lab check or browser script yet
---
Each finished task took two paid answers that said nearly the same: one in its thread and one in the project chat, the second growing with the chat's length. When every thread of a report ran a task whose tests passed, its answer has no question and leaves nothing open, nothing else on the report waits (see report-without-thread-call.md for what changed since), and the owner's words name no further step, the project chat now posts the threads' answers as they are (`cmd/outpost/project_report_free.go`): a lone one in full up to about 1,500 characters, several as one line each. The post keeps the outside mark, and it is in the project chat's history, so later answers there know what was done. In any doubt, and for messages that are not in English, the project chat's model is asked as before: it is also what starts a next step. The word lists are a guess and are wide on purpose.

Also: a question keeps its card when a short paragraph that waits for the owner ("I'll start once you've picked.") follows its choices; the card shows that paragraph above the question (`splitAsk`, `project_ask.go`).

Untested: how often real Claude answers pass the word lists (the saving depends on it), real local models, the real cluster.
