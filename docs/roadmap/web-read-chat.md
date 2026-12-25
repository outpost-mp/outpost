---
title: Fixes from reading the chat page's code
status: Built (this PR); checked in Chromium on the test rig, untested on the real cluster and with a real second account
size: S
release: 1.0
e2e: read_chat.py
---
A read of `web/chat.js`, `chatskills.js`, `chatpolish.js`, `chatcmds.js`, `composer.js` and `speech.js` for bugs. Fixed:

- Files, a picked skill and an open image or 3D card stay with the chat they belong to; another chat opens without them. A page still being fetched from a link does not land in the next chat either. The card's text goes back to the box it came from.
- `/skill-name text` and Enter sends the text with the skill, instead of leaving it in the box.
- **Make it** and **Install OpenSCAD** can be pressed again after a refusal.
- A chat set to one node keeps that choice while the node is offline or has no model, and the model button says so. It used to change to Auto, or in a project to the project's planner, which can be a paid model.
- Closing the 3D or image card with ✕ puts its text back in the box.
- The bar of a queued message shows only in its own chat.
- A slash command that starts a new chat takes the instructions, Run code, Internet for code, Artifacts and connectors set for it.
- Dictated words go to the chat they were said in, and leaving the chat pages stops the recording.
- When a slow send is accepted, the caret stays where the person is typing.
- The 3D and image cards look again each time they open, and the 3D card also waits for a model to be loaded.
- An export has the part of an answer written before it was stopped or failed, with a note.
- The countdown on an approval card opened late shows the time that is really left.
- A double click on **Send** under an edited message sends it once.
- **Answer in chat instead** keeps what was typed in the box since the card opened.
- In Task mode the button says **Start task** and stays on while an answer runs.
- A file alone can be queued.
- A queued message that comes back into the box has its skill and quote again.
- "Try on…" names the project's planner properly, `/ssh` is not offered in projects, and people who are not admins are told to ask an admin when no model or node is there.

Found and left:

- Editing a message that was sent with a skill answers without the skill: that is in the controller.
- `/status` as the first line of a new chat does not take the person's own Run code default (only a switch set by hand): the controller leaves it off for commands on purpose.
- In Research mode, a pinned node that goes away is forgotten when the switch goes back to Ask.
