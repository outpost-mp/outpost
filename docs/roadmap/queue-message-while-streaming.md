---
title: Queue a message while an answer streams
status: Built (this PR); untested on a real phone and on the real cluster
size: S
release: 1.0
e2e: chatqueue.py
---
Plain chat had no queue: Send was disabled during an answer and the server answered 409 ("wait for the answer (or stop it) first"). Now Send turns into Queue while the chat is busy, one message waits in a bar above the box with a cancel button, and `chatQueueFlush` (`web/chat.js`) posts it once the saved chat reports idle (after the answer, or after Stop). Browser-only on purpose: no server queue, no stored message, nothing to lose or leak on a node; the cost is that closing the page drops it. Task mode and slash commands are unchanged. Untested: phone browsers and Safari.
