---
title: Full run-through of 2026-12-12 (fixes)
status: Built (this PR); untested on the real cluster
size: S
release: 1.5
manual: Two small fixes with unit tests each; meaning search with several people's chats needs a real embedding model and more than one account.
---
Fixes from the 2026-12-12 whole-repo run-through (security, UI, function):

- **Searching past chats by meaning could miss a person's own chats when someone else had a closer one.** The search keeps chats that are close to the closest match, and the closest was picked among everyone's indexed chats before the owner check, so another person's chat could push a person's own matches out (the other chat itself was never returned). Only the chats the search may return are scored now (`recallMeaning` in `cmd/outpost/recall_index.go`, `search` in `cmd/outpost/recall.go`). Test: `TestRecallFindsChatsByMeaning`.
- **The command line client sent its API token over plain http when the controller address began with `http://`.** It now takes `https://` only, and plain http for this machine alone (`newCLIClient` in `cmd/outpost/cli.go`). Test: `TestCLIRefusesPlainHTTP`.
