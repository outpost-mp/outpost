---
title: Less money and fewer false warnings in tasks with a paid planner
status: Built (this PR); untested against the real Claude API
size: S
manual: Unit tests cover both; whether the wrap-up now hits the cache shows only in the cost of a real Claude call
---
A fix or investigation that runs out of budget asks for its wrap-up with the same tools as the steps before it, so the call reads the conversation from the prompt cache instead of paying for all of it again (`cmd/outpost/agent.go`). A tool call made anyway is not run and the default summary is used.

A worker's prompt that only shows other files of the project in shortened form no longer warns that the node's context window is too small: that shortening has a fixed limit, so loading a bigger context would not change it (`cmd/outpost/tasks_dispatch.go`).
