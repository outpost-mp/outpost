---
title: Paid models in project chats get attached files, and their threads keep the model
status: Built (this PR); untested against the real Claude and OpenRouter APIs and on the real cluster
size: S
release: 1.0
manual: Covered by Go tests against a stub Claude API (chat_cloud_files_test.go); the live APIs need a key.
---
A project conversation answered by Claude or OpenRouter now gets the attached documents (up to about
400,000 characters, newest first) and the newest 3 pictures (`cmd/outpost/chat_cloud_files.go`). Before,
they were stored but never sent, and a picture was refused unless a node had a Vision model. What is cut or
left out is named under the answer. A thread started from such a conversation is answered by the model picked
for the message, not the project's planner. What a thread is given of the parent's files is in thread-gets-files.md.
