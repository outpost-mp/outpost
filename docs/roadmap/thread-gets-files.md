---
title: A thread started from the project chat gets the attached files
status: Built (this PR); untested on the real cluster and against the real Claude and OpenRouter APIs
size: S
release: 1.0
manual: Covered by Go tests against a stub Claude API (thread_files_test.go).
---
"Look at this screenshot and fix it" failed in a thread, which got only the brief. `startProjectThreads` and
`sendToThreads` now copy the files of the owner's message into the thread (`cmd/outpost/thread_files.go`), so
they follow the thread's usual rules: size limits, what a paid model is given, nodes see them only in the request.
Earlier documents go when the brief names them; pictures keep no file name, so the newest earlier ones go when the
brief points at one ("the screenshot", "that photo") and the message has none, at most four of the owner's messages
back. An existing thread on a paid service that did not answer the message is not given the files, also when its model
is changed while they wait.
