---
title: Small review findings in the web pages
status: Built (this PR); tried in Chromium on the local rig only
size: S
manual: testing/e2e/webfixes3.py covers the queued reply, the leave question, the JSON view and the list keys; the rest was read and run with the existing browser scripts
---
The Low findings of the December 2026 line-by-line review for the web pages that were still real (WA-8, WA-10 to WA-15, WA-17, WA-18, WB-7 to WB-15, WC-7 to WC-14, WD-7 to WD-16, WH-5 to WH-9). WB-17 needs no fix: browsers repair the tags.

- **Chat:** a message queued as a reply keeps its quote, and one that could not be sent stays queued instead of overwriting what was typed since. One failed read no longer blanks the conversation. Text of the previous chat cannot appear in the one just opened. 3D routing leaves Task and Research mode and slash commands alone.
- **Tasks and projects:** two quick Enters send one task message. A task deleted beside a chat closes its pane. Moving quickly between projects no longer leaves the second one empty. Project settings opened again right after a save show what was saved.
- **Nodes and models:** a refused setting goes back to what is saved. An offline node is listed once, and the Needs attention filter uses the same rule as the count above the list. The last slider position wins in Pick best.
- **Settings and setup:** after an import the form shows the imported values, so the next change does not save the old ones back. Clean up now refuses when clean-up is off. A starter model list that failed to load is asked for again.
- **Artifacts and skills:** pasted text stays when the upload is refused. Leaving the skill editor on a phone asks about unsaved text.
- **Everywhere:** the leave question is drawn above an open dialog. A page opened while the controller restarts tries again by itself. The JSON view keeps long numbers as they are in the file.
