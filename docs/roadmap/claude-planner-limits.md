---
title: Claude planner answer limits and spending caps
status: Built (this PR); untested against the real Claude and OpenRouter APIs
size: M
manual: Needs a paid cloud key, which the lab runs and the e2e rig do not have; unit tests use a stub API (cmd/outpost/cloud_limits_test.go).
---
Found by running real tasks with Claude as the planner: thinking counts toward `max_tokens`, so larger plans were cut at
8,000 tokens three times, paid each time. Cloud planners now ask for up to 32,000 tokens for a plan and 64,000 once
after a cut answer; agent steps, fix rounds, written files, project chat, advice and other short paid calls have more room
too (`cmd/outpost/cloud_limits.go`). Local planners are unchanged.

Spending caps now estimate the whole output limit, cut a call's `max_tokens` to what is left under the cap, and pause the
task when that is too little. A Claude call that is stopped or breaks off is counted with what its stream had reported.

Left: OpenRouter reports nothing for a stopped call; two calls of one task running at once each see the same room;
web search results are not in the estimate.
