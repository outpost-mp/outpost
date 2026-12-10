---
title: Chat composer toolbar stays on one row
status: Built (this PR); layout only, checked in CSS review, not on real browsers
size: S
manual: Pure CSS layout fix; no automated check covers toolbar wrapping.
---
The chat composer toolbar no longer wraps Send onto its own line once "Make this a task" appears after a first reply. The row stays on one line; the model picker shrinks and truncates instead (`.chat-bar` in `web/style.css`). Project chats on a phone keep their existing wrapped layout.
