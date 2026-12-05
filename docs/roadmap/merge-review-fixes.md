---
title: A llama.cpp install waits for its own result; the text browser reads pages full of markup
status: Built (this PR)
size: S
manual: Unit tests TestWaitNodeOpIgnoresEarlierRun and TestWaitedNodeOpsAreMarkedBeforeSending cover the wait; the browser output change has no test of its own and was not run against a real Chromium.
---
Two fixes from reviewing the day's merges. Since waits for a node's operation keep the last result of each operation, installing another llama.cpp build of the same kind on a node could take the earlier install's result as its own and go on (or fail) at once; the install is now marked as started before it is asked for, like every other waited operation, and a test reads the source so a new sender cannot forget it (`cmd/outpost/controller_models_pool.go`). The text browser for agent mode printed its answer with `<`, `>` and `&` escaped, which made a page full of markup too long for the node to keep whole, so the agent got "no readable answer"; it now prints them as they are and clips the title and address (`cmd/outpost/browse_driver.go`).
