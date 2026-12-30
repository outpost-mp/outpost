---
title: Example text of the project chat's prompts is never a request
status: Built (this PR); untested with real models and on the real cluster
size: S
release: 1.0
checks: live.project-chat-conversation
---
A local model copied the words of the `[start task]` example into a block or in front of its request. A block of an
answer that holds nothing but the example's words now starts and sends nothing, with a line above the answer saying so;
labels copied in front of a real request are taken off, so thread names and status lists do not repeat them
(`cmd/outpost/project_template.go`, whose phrases a test keeps in step with the prompts).

The lab check of a whole conversation was wrong in two ways: it sent while the project chat was still writing (the app
queues such a message; the check got a 409), and it took the last message for the answer, which can be a list the chat
posted afterwards (`testing/lab_checks/live_util.py`).
