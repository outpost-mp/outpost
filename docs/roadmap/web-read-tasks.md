---
title: Task page, saved tasks and groups read line by line
status: Built (this PR); untested on the real cluster
size: S
e2e: read_tasks.py
---
Faults found by reading `web/thread.js`, `new-task.js`, `planner.js`, `scheduled.js` and `groups.js`, and fixed:

- A file being edited in one task could be saved over the same file of another task. The Files pane now starts empty in another task, and an edit is saved only to the task it was made in.
- Edits in the file editor were lost without a question. Opening another file asks first, and leaving the task (or the page) asks as it does for the plan editor, with Save. Closing the pane keeps the edit. What is typed while a save is on its way stays too.
- Saving a file with Windows line ends changed all of them; they are kept now, and Save without a change saves nothing.
- Edit schedule always showed 02:00 or the time last left in the dialog, and Save moved the schedule to it. It shows the saved time.
- A spending cap typed on the plan or the pause card went back to the old one when the card was drawn again or its adjustments were hidden. It stays, and is what Approve sends.
- A later request that only added files could not be undone or rewound: Show changes gave only the toast. It opens the dialog now.
- An image attached in one task's reply box went with a message in another. Each task keeps its own until the page is reloaded.
- Text or images added while a task message is being sent were wiped, and so were attachments added in a chat while Start task was being answered. Only what was sent goes.
- An own answer to a one-choice question was sent together with the suggested choice. It replaces it.
- The Activity list jumped to its end while being read. It opens at the end and follows new lines only from there.
- Late answers no longer land in the dialog or card of another task (Show changes, Share, the model proposal, the list of requests with changes).
- The Enter that picks a word with an input method (Japanese, Chinese, Korean) no longer creates or renames a group.
- Move to project… with no other project threw an error.

**Found and left:**

- The toast for a first run stays, also when later requests exist. "Rewind to after this request" is therefore not offered for a first request that only created files; undoing the later requests one by one, newest first, puts the same files back.
- Scheduled times on the other side of a summer time change are shown an hour off, and the sidebar search does not say when it leaves out matches. Both need a change in the controller.
- The file pane tells late answers apart by the file's path only, so a very slow answer for a file of one task can still be shown for the file of the same name in the next (`fbShow` in `web/files.js`).
