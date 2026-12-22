---
title: Web UI fixes from the line-by-line review
status: Built (this PR); checked in Chromium on the local rig, not in Firefox or Safari, not on the real cluster
size: M
e2e: webfixes.py, projfiles.py
---
Fixes for the web UI findings of the 2026-12 line-by-line review. High: **Connect a git repository…** in a project's Settings did nothing (its two actions were missing from the click switch in `web/dialogs.js`); after Back with unsaved changes, **Discard** or **Save** left the old page on screen under the new address (`web/guard.js` drew before the browser had moved; it now lets the move draw the page); the same file opened twice in Files stayed on "Loading…" (`fbPlain` in `web/files.js` clears what `setHTML` remembers); a chat naming a deleted Artifacts folder asked for `/api/stash` without end (`shNamesLoad` in `web/stash.js` runs one at a time and names what the list does not, as "Removed folder"); typing a Claude or other API key raised the Settings save bar, whose Save did not save the key (a box with its own Save beside it stays out of the bar, `ownSave` in `web/settings.js`); the leave prompt closed by its backdrop or Esc left every page change dead until reload (closing it now means Stay).

Medium: Markdown patterns that could hang the tab on a short hostile line (link label, headings, emphasis on a very long line, file references in project chats); a weekly schedule on Sunday read "Every undefined" and its dialog moved it to Monday; the Nodes summary row shared the class `strip` with task progress bars and restyled them (it is `nsum` now); on a phone a dialog opened from the drawer appeared behind it (opening a dialog closes the drawer); the "/" list, the Draft model list in Load model, Set hours and the triggers of Edit saved task could show nothing or the last visit's unsaved edits (their `setHTML` memory is cleared when they are redrawn). **Publish release** on a task's build outputs is shown to admins only (the server already refused others).

Untested: Firefox and Safari; the phone drawer fix and the Markdown timings were not run in a browser (the Markdown ones were timed in node).
