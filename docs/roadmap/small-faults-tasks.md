---
title: Small spending, task and tool faults from the whole-repo read
status: Built (this PR); untested on the real cluster
size: S
manual: Each fault has a unit test that fails without its fix; none needs a running cluster.
---
Found by reading (2026-12-29), each first reproduced by a test (`cmd/outpost/review_small_tasks_test.go`,
`internal/llm/review_small_test.go`): spending moved back from a future month keeps its project's total and its
provider split; the visual review judges against what is asked now; picking a best-of version notes what the result
lost; a setup step with an unclosed here-document no longer swallows the test command; a deleted chat leaves the
recall index's skip list; a background skill that cannot be saved stays as it was; `outpost launch` completes hermes
and openclaw; the cost estimate covers Haiku's long-prompt price; a broken OpenRouter answer that is billed is tried
three times, not six; a Claude answer without a stream counts what broken tries before it used.
