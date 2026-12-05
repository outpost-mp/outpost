---
title: A chat says when a restart cut off its answer
status: Built (this PR)
size: S
manual: Unit test TestLoadChatsNotesCutOffAnswer covers it; the line on the page was not looked at in a browser.
---
When the controller restarted while a chat was being answered, the message stayed there unanswered without a word. Loading the chats now adds an error line in the answer's place: "The controller restarted while this was being answered. Send it again." (`cmd/outpost/chat.go`, `loadChats`, `chatRestartNote`). It uses the same error line as a failed answer, so the page needs no change. From the polish list (B2, item 7); the one-click resend is not built.
