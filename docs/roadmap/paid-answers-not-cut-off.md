---
title: Paid answers are not cut off and paid for twice
status: Built (this PR); untested against the real Claude and OpenRouter APIs
size: S
release: 1.0
manual: Needs a real Claude or OpenRouter key; cloud_limits_test.go and the stand-ins in internal/llm cover the rules
---
On the real cluster a plan by Claude Fable ended at exactly the 32,000 token limit ($1.34, thinking included) and
was made again from scratch. Plans now get 128,000 tokens from the start (`cloud_limits.go`), writing, fixing and
project conversations 64,000, short answers 16,000. Only what is written is charged and the spending caps still cut
the limit to what is left, but a task call now holds a bigger estimate, so under a tight monthly cap other task
calls may wait for it. Claude calls are always streamed, and one that outlasts the program's own time limit is not
sent again. A cut, refused or empty paid answer says why (`cutReason`, `paidEmptyReason`). A refused plan is not
asked for again. OpenRouter: a `max_tokens` above what the credit covers is lowered to what OpenRouter says it does.
Continuing a cut answer was not an option: current Claude models refuse a prefilled answer, and a cut thought
cannot be sent back.
