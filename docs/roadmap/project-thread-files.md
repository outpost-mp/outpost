---
title: A file beside its thread, next thread, pinned threads
status: Built (this PR); untested in Safari and on a real phone
size: M
release: 1.0
e2e: threadfile.py, fileview.py, chatpane.py
---
The files a thread's task wrote are listed under it (`feedTask.Files`, the first eight) and open beside the conversation (`web/filebeside.js`): from the pane the file covers the page left of it, from a conversation in the middle the right side, and under 480 px of room the whole page. Find uses the browser's highlights (a selection where it has none), Copy takes the text, and a selected part is quoted into the message box with its path and lines. The frame of a thread asks the page around it by messages of the same origin, and only addresses of this Outpost are opened. **↑ / ↓** and Alt+↑ / Alt+↓ go through the threads in the list's order, and **Pin to top** (`Chat.Pinned`) keeps a thread under Pinned until it is resolved (`web/threadstep.js`).

Untested: Safari; a real phone.
