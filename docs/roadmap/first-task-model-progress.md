---
title: Model load progress on the first-task card
status: Built (this PR); untested on the real cluster
size: S
e2e: usability2.py
---
On the chat page's "Get ready for your first task" checklist, the model row now shows live progress once a node starts setting up a model: the step (installing llama.cpp, downloading, copying from the controller, loading into memory), percent and bytes, a bar, and what it is waiting on, from the same `state.ops` data the Nodes tab uses. The Pick button returns with the error shown inline when setup fails, and the card goes away when a model is ready, as before. Code: `setupCardHTML` in `web/chat.js`.
