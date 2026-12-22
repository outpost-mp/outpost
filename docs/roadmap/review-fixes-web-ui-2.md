---
title: Review fixes: choices and typed text a redraw used to undo in the web UI
status: Built (this PR); checked in Chromium on the local rig, not in Firefox or Safari, not on the real cluster
size: M
e2e: webfixes2.py
---
The medium findings still open for the web UI from the 2026-12 line-by-line review.

- **WA-2** A chat that loads again (a title, a memory suggestion, a task card) no longer puts the model and the Ask, Task or Research choice back. In a project, Research still goes back to Ask after the message it was chosen for.
- **WA-3** An open edit and a half-typed note under a thumbs-down survive a redraw, with the caret. A refused edit stays open.
- **WA-5** Compare closed while it runs picks the run up again when it is opened.
- **WA-6** Pressing Enter twice, or holding it, sends one message.
- **WA-7** A project opened before the first cluster state arrives loads its conversation, and a message is never sent into a new chat because the one on the page had not loaded.
- **WB-6** The code viewer no longer shows `&#39;` for a lone apostrophe, and `#` starts a comment only in Python, shell, Ruby and PHP.
- **WC-4** The node picked under **Download to node** stays while a download redraws the list.
- **WC-5** A connector keeps a header value or client ID typed and not saved yet when another control in it saves.
- **WD-3** The Settings save bar keeps a card whose save was refused (or whose question was answered with no), with what was typed and the reason on screen.
- **WD-4** Unsaved text in Defaults, storage and image limits also survives a reload of the form.
- **WH-4** A plain user can filter, sort and switch the view on Nodes, filter Recent jobs and open folded lists; buttons that change something stay off.

WB-5 and WD-6 were fixed before this PR by other work (WB-5 has one guard more here).
