---
title: Chats look up past chats and memory
status: Built (this PR); untested with real local models and on the real cluster
size: M
e2e: recall.py
---
Mark asked (2026-12-12) for a chat to be able to view previous chats and memory, behind a setting that is off by default, and added that it should help when making skills. Per-person switch "Let chats look up my past chats and memory" in Settings → Memory (`UserPrefs.ChatRecall`, or `Settings.ChatRecall` without accounts; `chat_recall` in `/api/me/prefs`). When on, node models get `search_chats`, `read_chat` and `read_memory` (`cmd/outpost/recall.go`, riding the cluster tools in `cluster_tools.go`, so never cloud models and never small models). Scope: only chats whose owner is the person (admins included), project conversations only while the person can still open the project, never the chat being answered, deleted chats excluded; reading another person's chat answers the same as a missing one. A past chat that held outside text taints the answer (Always allow ignored). Each lookup is a chip; an opened chat's chip links to it. Untested: real local models choosing these tools, the real cluster, Firefox, Safari, real phones.
