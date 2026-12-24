---
title: The same page open in several places
status: Built (this PR); untested on the real cluster and with real phones
size: L
e2e: manytabs.py
---
The same chat, project, task and settings page were opened in several tabs and on a phone, by one person and by two people who share a project, with the command line client beside them. Both sides sent, stopped, edited, renamed, deleted, approved and saved in the same moment, and one side lost its connection, slept, or got answers late. 17 of the first 22 checks failed (a few of them through the test itself). What was wrong, and what happens now:

- **Doubled messages.** When the answer to a send got lost, the message had arrived, but the page said it had not, and sending it again put it in the chat twice; a new chat was made twice. The web UI now gives each message an id (`Idempotency-Key`), and the controller does a repeated one once and gives the first answer again (`once.go`). So the page can safely try again by itself. The ids are in memory for 2 hours: a restart between the two tries still doubles.
- **Two actions on one task.** Handlers looked at the task's status, let go of the lock and then acted. Two messages to a finished task could start two rounds, and Undo could run beside a new plan. One action at a time goes through now (`taskact.go`), and a note to a planner that finishes in that moment goes to where the task is by then.
- **Approving a plan nobody read.** A tab that had missed a new plan approved it by its old button. Approvals, answers and plan edits now name the card on the screen, and an old one is refused. The API and the command line client may leave it out.
- **Old text over new.** The project dialog, the saved-task dialog, chat instructions and memory facts were saved whole from what the page read when it opened. Dialogs now send only what was changed, and a text that somebody else changed since is not replaced without a question.
- **Pages that stayed out of date.** A new name for a chat, a deleted chat or task, changed settings, and messages sent while a laptop slept did not show in the other places. A slow answer could put an older state over a newer one.
- **Lost text.** What was typed in the chat box was gone after a reload; it followed the person into another chat; and text typed while a message was on its way was wiped. Each chat now has its own draft in each tab. An empty tab no longer wipes another tab's task draft. A queued message, or an edit, that loses to another tab stays.
- **Another account in the same browser.** The other tabs kept showing the first person's pages while acting as the second one. They load again.

Left: with two edits of the same settings field, the last one wins; attachments in the chat box are not kept over a reload; tasks in a shared project are still seen by their owner only.
