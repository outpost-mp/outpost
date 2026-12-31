---
title: A page from an older version says so, and "Old command" shows in the node list
status: Built (this PR); untested on the real cluster and in Firefox
size: S
e2e: staleui.py
---
An open page compares the version its files came from (written into `index.html` by `cmd/outpost/static.go`) with the
controller's (`versionWatch` in `web/app.js`). It reloads by itself as before; while it cannot (unsent text, an open
dialog, a reload that brought the old files again) a bar says which version the page is from, with a Reload button.
Before this, a tab restored from a browser's cache took the new controller's version for its own and stayed old.
The node list shows the **Old command** label in its compact rows too, and the Load model dialog says when the node's
llama.cpp is too old for the chosen model or its pictures. Target speed fields that a browser fills again no longer
send requests for no node.
