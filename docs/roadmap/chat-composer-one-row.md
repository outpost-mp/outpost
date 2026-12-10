---
title: Chat composer toolbar stays on one row
status: Built (this PR); layout only, checked in CSS review, not on real browsers
size: S
manual: Pure CSS layout fix; no automated check covers toolbar wrapping.
---
"Make this a task" moved out of the chat composer toolbar into the chat's sidebar menu (right-click or ⋯, open chat with a reply), so Send no longer wraps onto its own line after a first reply. The toolbar also stays on one row; the model picker shrinks and truncates instead (`.chat-bar` in `web/style.css`). Project chats on a phone keep their existing wrapped layout.
