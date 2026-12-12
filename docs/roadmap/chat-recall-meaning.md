---
title: Search past chats by meaning
status: Built (this PR); untested with a real embedding model and on the real cluster
size: M
manual: Needs a real embedding model on a node to judge match quality; unit tests use a stand-in model (recall_index_test.go)
---
Mark asked (2026-12-12, item 4 of the coordinator's list) for chat lookups to find past chats that used different words. `search_chats` (`cmd/outpost/recall.go`) now ranks by meaning and by words together (reciprocal rank fusion, like the stash). The controller keeps one embedding vector per piece of each chat (title, then each question with its answer; at most 64 pieces a chat, 50,000 in all, the oldest chats giving way) for people who turned "Let chats look up my past chats and memory" on, in `chats/<id>.recall` (vectors and hashes, no text), built in the background by ordinary embed jobs (`cmd/outpost/recall_index.go`): settled chats only, changed pieces only, 512 pieces a pass. Deleted with the chat and for anyone who turns the switch off. Falls back to words when there is no embedding model, no node, or no index yet. Untested: real embedding models (the 0.55 closeness threshold), the real cluster, how much a node is kept busy by the first indexing of many chats.
