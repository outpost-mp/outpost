---
title: Full run-through of 2026-12-12 (follow-up fixes)
status: Built (this PR); looked at on the e2e rig in Chromium and Firefox; untested on real phones
size: S
release: 1.5
e2e: browserpass.py
---
Small items from the 2026-12-12 run-through:

- **Images and 3D open with a quiet line**, like the chat page, in place of the large "What should the cluster draw?" heading (`.new-title` in `web/style.css`, `web/index.html`, `web/images.js`).
- **Larger tap areas on touch screens and at phone width** for the "More" links, the row arrow on the Nodes list and the message arrows; nothing moves (`web/style.css`).
- **A chat's search vectors are written without holding the chat's lock**, so a slow disk does not delay its next message (`recallIndexPass` in `cmd/outpost/recall_index.go`).
- **Browser scripts keep the dark colour scheme in Firefox**: Playwright's Firefox dropped it after the first page load, so every dark Firefox run was really light (`testing/e2e/pwlaunch.py`).
- `docs/chat-and-api.md` notes that `outpost exec` on a node whose shell is `cmd` cannot stop `%NAME%` from being filled in.
