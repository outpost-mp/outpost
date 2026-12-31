---
title: A change request starts a task even when the model only asks to read more
status: Built (this PR); untested with real models and on the real cluster
size: S
release: 1.0
manual: Unit tests with a fake node (cmd/outpost/project_bare_call_test.go)
---
Follow-up to [the ask-again fix](project-chat-last-round-call.md), which a real model ignored: on the cluster, Qwen3.6 35B
answered a request to fix a test with one more `read_file` call, also when asked again.

- In the project chat, an answer that is only a call, to a message that orders a change, is asked once more for a
  `[start task]` block. Without one, Outpost starts the task with the owner's own words. Nothing of the call is used.
- "Ask me first" and repeating orders start nothing; "show me first" and the like make a plan that waits. The holds for
  outside text and plan-only requests apply as for any task.
- A call that nothing ran is taken out of every project answer; a line says the model ran out of look-ups.
