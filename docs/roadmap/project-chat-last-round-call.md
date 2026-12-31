---
title: A tool call written after the last round is asked again
status: Built (this PR); untested with real models and on the real cluster
size: S
release: 1.0
manual: Unit tests with a fake model (cmd/outpost/chat_rounds_gaps_test.go); what a real model does when asked again needs a model
---
A project chat on a local model (seen with Qwen3-Coder-Next and Qwen3.6 35B) read files until it had no rounds left.
No tools are offered in that last request, so the model wrote one more `read_file` call as text, after a sentence about
its plan. Only an answer that was nothing but a call was asked again, so the raw call was shown with "Outpost could not
read a block", and the request for a change was lost.

- The last request in a project now says to start requested work with the `[start task]` (or thread) block.
- A final answer that still holds a call, with or without words around it, is asked once more. Nothing of that call
  runs. If the second request fails, the first answer is kept.
- While tools are still offered, a call that nothing can read is asked for once more.
