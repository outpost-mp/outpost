---
title: Streamed chat answer stays on screen until saved
status: Built (this PR); untested on the real cluster
size: S
manual: A timing gap in the live view between the model call ending and the saved answer arriving; the e2e rig's fake model answers too fast to show it.
---
In a project chat (and plain chats) the streamed text used to vanish when the model call ended and only reappear once the controller had saved the answer (after it parsed action blocks, and any memory suggestion call). `web/chat.js` now keeps the last finished call's text and thinking on screen (`chatLast`) while the chat is still busy, and drops it when the next call starts or the saved answer loads.
