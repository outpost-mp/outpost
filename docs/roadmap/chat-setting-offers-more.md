---
title: More setting offer cards (past-chat lookups, cluster tools, skills)
status: Built (this PR); untested with real local models and on the real cluster
size: S
e2e: recall.py
---
Mark asked (2026-12-12) whether a chat could turn the past-chat lookup setting on by asking, after a node model answered "I cannot look at your previous chats" with no card, and then which other settings should do the same. Three entries join the setting offer registry (`cmd/outpost/setting_offers.go`): `past_chats` (per person: only the chat's owner may click it, also caught by phrases like "I don't have access to chat history" and "each conversation starts fresh", with Markdown emphasis ignored), `cluster_tools` and `skills` (cluster settings). Cluster-setting cards are now offered only in an admin's conversations and only an admin may click them; `POST /api/setting-offer` is reachable by plain users for their own conversations (before, it was admin-only, so a plain user could not even answer the Run code card). Skipped on purpose: API keys, a node's Allow commands, pooling, connectors, stashes, turned-off skills, Local-only mode, Allow private addresses. Untested: how often real local models add the mark or use the phrases, the real cluster, Firefox, Safari.
