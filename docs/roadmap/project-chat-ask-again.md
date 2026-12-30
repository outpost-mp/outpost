---
title: The project chat asks again when it starts nothing, and one choice gets a card
status: Built (this PR); untested with real models and on the real cluster
size: S
release: 1.0
manual: Unit tests with a fake node (cmd/outpost/project_say_start_test.go, project_ask_test.go); how a real model answers the second time needs a model
---
- A project chat answer that says it is starting a task, thread or research but has no block for it makes Outpost ask the
  model once more (`cmd/outpost/project_say_start.go`), for a message the owner wrote. The second answer is used only
  when it has a block; otherwise the first stays with "This answer started nothing." A paid model is asked only within
  the spending caps. A note on the answer says that it was asked again.
- A question with one lettered choice gets a card. The project chat never picks a lone choice from the owner's earlier
  words, and a message elsewhere does not count as its answer.
