---
title: Load any model from chat; release guards
status: Built (this PR); untested on the real cluster
size: S
release: 1.0
manual: Needs a real cluster to download, remove and load models from chat and to release a copy while nodes fetch it; unit tests cover the planning, cards and guards.
---
Extends row 61 (load from chat) and row 66 (chat cluster tools), and the Release button from row 13 (Mark, 2026-12-21). `/load` now runs on the controller (`chat_commands.go`, `cluster_tools.go`: `findLoadModel`, `planNamedLoad`, `loadNote`): library first, then the built-in catalog (added to the library, downloaded by the node). Disk space is made by the Auto chat-switch removal rules (`planOnNodeFilter`, `removeForRoom` in `chat_switch.go`). A typed `/load` shows a card when it downloads, removes files or replaces the loaded model; a removal never rides on Always allow. A plain "load X on node" line runs as `/load` when the last word names an online node (`chatTypedLoad` in `web/chat.js`). `/load` runs in the background with the chat busy, so Stop cancels the card. Release guards (`model_release_guard.go`): **Release to a node** and **Free controller space** are refused while a node copies the model (a file streaming from the controller, or a push or load still fetching, ignoring ops quiet for 10 minutes) or a release of it runs; a release waits up to 6 hours for other nodes' copies before freeing; automatic freeing also waits. The Models page greys the buttons and says why (`transfers`, `releasing` in `GET /api/models`). Untested: the real cluster, Firefox and Safari.
