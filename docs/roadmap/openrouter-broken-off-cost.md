---
title: Broken-off OpenRouter calls count against the caps
status: Built (this PR); untested against the real OpenRouter API
size: S
manual: Needs an OpenRouter key; covered by unit tests against a stub (openrouter_broken_test.go)
---
An OpenRouter call that is stopped, loses its connection or ends with an error part way is counted in the task, the
monthly total and the Usage page. Outpost reads the figure OpenRouter has on record for the call
 (its generation lookup), and if there is none yet estimates it from the model's price, the size of what was sent and
what had arrived. Every OpenRouter call is now streamed, so its ID is known at once and stopping it can stop the billing.
Some providers (Google, Amazon Bedrock, Groq and others) finish and bill a stopped answer in full; when the record is
not there within a few seconds, the estimate is lower than the bill. Code: `internal/llm/openrouter.go`.
