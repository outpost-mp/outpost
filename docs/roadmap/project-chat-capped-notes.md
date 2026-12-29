---
title: The project chat says when a message was never sent
status: Built; untested on the real cluster
size: S
manual: covered by the unit test TestProjectChatSaysWhatWasNotSentAtTheCap; it needs a thread busy for two hours to happen by hand
---
The project chat answers at most five Outpost messages in a row without the owner. A sixth one about a thread's message that was never delivered (the thread stayed busy for two hours) was only logged, so the owner kept believing it had been sent. It is now written into the project chat as it is, without asking the model (`tellNotSent`, `cmd/outpost/projects_continue.go`).
