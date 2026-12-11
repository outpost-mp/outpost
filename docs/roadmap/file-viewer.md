---
title: Open uploaded files in a viewer inside Outpost
status: Built (this PR); checked in Chromium on the e2e rig; untested in Firefox and Safari
size: S
e2e: fileview.py
---
Pictures and viewable files open in a viewer over the page instead of a new browser tab (Mark, 2026-12-11: "opening an image a user uploaded should open in a window in the same outpost window", then "make it multipurpose, for text, video, csv, json"). One delegated listener in `web/fileview.js` catches a click on any picture thumbnail (an `<img>` or `<video>` inside a same-origin `target="_blank"` link) and on any same-origin link marked `data-view`: chat attachments and run outputs, a document's Text link, task and project screenshots, Artifacts resources and the Images page. Pictures and video sit on a dark backdrop, sound gets a player, CSV and TSV become a table (first 1000 rows, the file browser's `fbParseCSV`), JSON is pretty-printed, text and code get line numbers (`numbered`, first 2 MB). ← / → move through the viewable files on the page, Esc or a backdrop click closes, Download and Open in new tab are in the top bar, and Ctrl/⌘/Shift-click or middle-click still opens a tab. PDF, Office files, archives and models keep their own behaviour. Nothing is rendered as HTML. Untested in Firefox (Mark's main browser) and Safari.
