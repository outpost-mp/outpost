---
title: Try a model on my own chats
status: Built (this PR); real cluster and real models untested
size: M
release: 1.0
e2e: tryout.py
---
Survey rank 10. Models page, **Try a model on my chats…**: pick a node that has the candidate model loaded and 3, 5 or 10 chats; the controller replays the last plain question of each recent chat (own chats only; no project chats, attachments, connectors, stashes, code runs, outside text or slash commands) on that node one after the other, waiting for a free slot like chat does, and shows Before and Now side by side with tok/s and an average speed line. Only the question is sent, not the chat's history or instructions, so it is a quick look, not an exact repeat. No judge model: the person reads and decides. Results live in memory for an hour, belong to the person who started them (another person gets 404 on get or stop) and are never written to disk. Max 3 running per person. Code: `cmd/outpost/tryout.go` (+ test), `web/tryout.js`. Untested: real models and a busy cluster, long answers on slow nodes.
