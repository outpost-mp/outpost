---
title: Paused tasks show in the project chat
status: Built (this PR); untested on the real cluster
size: S
manual: Covered by cmd/outpost/project_pause_chat_test.go
---
A task that stops to wait for the person (spending cap, Claude or OpenRouter unavailable, or a controller restart with
no automatic resume) is posted in the project chat with why it stopped and what to do. A task in a thread already got a
post there, but its line only said "It is waiting on you."; a task that no thread started, and a task stopped by a
restart, got none. No model is called for the post. Asked by the owner: "messages like that should be sent to the main
thread too".

Not covered: a task paused because its project is paused (the person did that), and a task that resumes by itself.
