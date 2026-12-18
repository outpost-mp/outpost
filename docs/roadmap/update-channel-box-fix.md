---
title: Update channel box keeps the channel you picked
status: Built; untested on the real cluster, Firefox and Safari
size: S
e2e: updchannel.py
---
Reported by the owner on 2026-12-18: after moving from one branch channel to another, the Update channel box (Nodes page, update bar Details) showed the old channel again, although the new one was saved and its build was offered.

Cause, in `web/updates.js`: the pick was remembered only after the confirm question was answered, so a page redraw while the question was open put the saved (old) channel back in the box. When the question closed, the focus returned to the box, which stops redraws from touching it, and the branch list was read again and put back the box's own (old) value. Nothing was wrong on the controller.

Fix: the pick is held from the moment it is made until the save is answered, the box is set to the saved channel after the save even while it has the focus, and reading the branch list again shows the saved channel, never the box's earlier value.
