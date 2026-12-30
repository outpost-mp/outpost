---
title: A task pauses when Claude is unavailable
status: Built (this PR); untested against the real Claude and OpenRouter APIs
size: M
release: 1.0
manual: Needs an account with no credit or a service outage; unit tests stand in for both (cmd/outpost/claude_away_test.go)
---
A paid call of a task (planning, fix round, visual review, a subtask the planner writes) that fails because the account
has no credit or has reached a spending limit, or because the service is busy, failing or unreachable, no longer fails
the task. The task pauses (the `paused_cap` status with `cap_kind` "credit" or "down", and `paused_why`), and Resume or
a change to a local planner goes on with that call. A service that was down is asked again by itself (2 minutes,
doubling up to 30) when the failed try used nothing. Code: `internal/llm/away.go`, `pauseForAway` in
`cmd/outpost/tasks_calls.go`. A visual review that was finished is not paid for again when a task goes on after a
restart. Chats and project chats are unchanged: they show the error.
