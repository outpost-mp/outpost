---
title: Lab attack stage and the three gaps it found
status: Built (this PR); run against the local rig and the second lab cluster on 2026-12-22
size: M
e2e: attack.py
stages: attack
---
A lab stage that attacks a running controller instead of reading its code (`testing/lab_attack.py`, stage `attack`, rig version `testing/e2e/attack.py`): every `/api/` route with no, made-up, limited, plain-account and switched-off credentials; marker words in other people's private items; copied cookies after sign-out, password change, reset and *sign out everywhere*; writes from another origin; and a node that joined properly and then forges reports. Its first run found two gaps and reading the node code for it a third, all closed here: `crossSiteSessionWrite` now judges a browser without `Sec-Fetch-Site` by its `Origin` header (`security_headers.go`); a plain account's limited token is nobody at the `/api/` gate, so it gets 401 instead of a 403 or 404 that showed which ids exist (`identifyAPI` in `userdata.go`); and only the node that was asked may answer a `node.ask` (`node_ask.go`, covered by `TestAnswerFromAnotherNodeIsDropped`, not by the stage). A saved-task token is its owner only on its two routes (`runTokenRoutes`). A node that only says it has a model loaded is sent chats: recorded as an accepted risk in `docs/threat-model.md` (section 5), reported by the stage on every run. Untested: the `Origin` rule behind a real reverse proxy and in a real old browser.
